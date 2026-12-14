package wallet

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
)

var (
	ErrInvalidRequest     = errors.New("invalid request")
	ErrUserNotFound       = errors.New("user not found")
	ErrInsufficientPoints = errors.New("insufficient points")
	ErrKeyConflict        = errors.New("idempotency key reused with different request")
)

type Redemption struct {
	ID           string `json:"id"`
	UserID       string `json:"user_id"`
	Points       int64  `json:"points"`
	BalanceAfter int64  `json:"balance_after"`
}

type Service struct {
	db *sql.DB
}

func NewService(db *sql.DB) *Service {
	return &Service{db: db}
}

func (s *Service) Redeem(ctx context.Context, userID string, points int64, key string) (Redemption, error) {
	if userID == "" || key == "" || points <= 0 {
		return Redemption{}, ErrInvalidRequest
	}

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Redemption{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() // does nothing after Commit

	// the row lock replaces the mutex and lasts until commit or rollback
	var locked string
	err = tx.QueryRowContext(ctx,
		`SELECT user_id FROM wallets WHERE user_id = $1 FOR UPDATE`,
		userID).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return Redemption{}, ErrUserNotFound
	}
	if err != nil {
		return Redemption{}, fmt.Errorf("lock wallet: %w", err)
	}

	r := Redemption{UserID: userID}
	var id int64
	err = tx.QueryRowContext(ctx,
		`SELECT id, points, balance_after FROM redemptions
		  WHERE user_id = $1 AND idem_key = $2`,
		userID, key).Scan(&id, &r.Points, &r.BalanceAfter)
	switch {
	case err == nil:
		if r.Points != points {
			return Redemption{}, ErrKeyConflict
		}
		r.ID = formatID(id)
		return r, nil
	case !errors.Is(err, sql.ErrNoRows):
		return Redemption{}, fmt.Errorf("find key: %w", err)
	}

	r.Points = points
	err = tx.QueryRowContext(ctx,
		`UPDATE wallets SET balance = balance - $1
		  WHERE user_id = $2 AND balance >= $1
		  RETURNING balance`,
		points, userID).Scan(&r.BalanceAfter)
	if errors.Is(err, sql.ErrNoRows) {
		return Redemption{}, ErrInsufficientPoints
	}
	if err != nil {
		return Redemption{}, fmt.Errorf("deduct: %w", err)
	}

	err = tx.QueryRowContext(ctx,
		`INSERT INTO redemptions (user_id, idem_key, points, balance_after)
		 VALUES ($1, $2, $3, $4) RETURNING id`,
		userID, key, points, r.BalanceAfter).Scan(&id)
	if err != nil {
		return Redemption{}, fmt.Errorf("insert redemption: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return Redemption{}, fmt.Errorf("commit: %w", err)
	}
	r.ID = formatID(id)
	return r, nil
}

func formatID(id int64) string {
	return fmt.Sprintf("rdm-%d", id)
}

func (s *Service) Balance(ctx context.Context, userID string) (int64, error) {
	var b int64
	err := s.db.QueryRowContext(ctx,
		`SELECT balance FROM wallets WHERE user_id = $1`, userID).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrUserNotFound
	}
	return b, err
}

func (s *Service) Ledger(ctx context.Context, userID string) ([]Redemption, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, points, balance_after FROM redemptions
		  WHERE user_id = $1 ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []Redemption
	for rows.Next() {
		r := Redemption{UserID: userID}
		var id int64
		if err := rows.Scan(&id, &r.Points, &r.BalanceAfter); err != nil {
			return nil, err
		}
		r.ID = formatID(id)
		list = append(list, r)
	}
	return list, rows.Err()
}

func NewHandler(s *Service) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /redemptions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			UserID string `json:"user_id"`
			Points int64  `json:"points"`
		}
		body := http.MaxBytesReader(w, r.Body, 1<<10)
		if err := json.NewDecoder(body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		res, err := s.Redeem(r.Context(), req.UserID, req.Points, r.Header.Get("Idempotency-Key"))
		if err != nil {
			status, msg := statusFor(err)
			if status == http.StatusInternalServerError {
				log.Printf("redeem: %v", err)
			}
			writeJSON(w, status, map[string]string{"error": msg})
			return
		}
		writeJSON(w, http.StatusCreated, res)
	})
	return mux
}

func statusFor(err error) (int, string) {
	switch {
	case errors.Is(err, ErrInvalidRequest):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, ErrUserNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, ErrInsufficientPoints):
		return http.StatusConflict, err.Error()
	case errors.Is(err, ErrKeyConflict):
		return http.StatusUnprocessableEntity, err.Error()
	default:
		return http.StatusInternalServerError, "internal error"
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
