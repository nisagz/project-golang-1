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

// คือ error สำหรับข้อมูลผิด ไม่พบผู้ใช้ แต้มไม่พอ และ key ซ้ำแต่ข้อมูลต่าง การประกาศไว้ข้างนอกทำให้เช็กด้วย errors.Is ได้
var (
	ErrInvalidRequest     = errors.New("invalid request")
	ErrUserNotFound       = errors.New("user not found")
	ErrInsufficientPoints = errors.New("insufficient points")
	ErrKeyConflict        = errors.New("idempotency key reused with different request")
)

type Redemption struct {
	ID           string `json:"id"` //คือ tag ที่กำหนดชื่อ field ใน JSON
	UserID       string `json:"user_id"`
	Points       int64  `json:"points"`
	BalanceAfter int64  `json:"balance_after"`
}

type UserBalance struct {
	UserID  string `json:"user_id"` //คือ tag ที่กำหนดชื่อ field ใน JSON
	Balance int64  `json:"balance"`
}

type Service struct {
	db *sql.DB
} //เก็บแค่ connection pool ข้อมูลทั้งหมดอยู่ใน PostgreSQL

func NewService(db *sql.DB) *Service {
	return &Service{db: db}
} //สร้าง Service จาก pool ที่ main.go ส่งมา

func (s *Service) Redeem(ctx context.Context, userID string, points int64, key string) (Redemption, error) {
	//ถ้าค่าว่างหรือแต้มไม่เป็นบวก return error
	if userID == "" || key == "" || points <= 0 {
		return Redemption{}, ErrInvalidRequest
	}

	//เริ่ม transaction โดยคำสั่ง SQL ทุกอันหลังจากนี้จะสำเร็จหรือถูกยกเลิกพร้อมกัน ctx ทำให้ยกเลิกกลางทางได้
	//และ LevelReadCommitted คือแต่ละคำสั่งเห็นข้อมูลที่ commit แล้วล่าสุด
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		//ห่อ error พร้อมบอกว่าพังที่ขั้นไหน และ %w ทำให้ errors.Is ยังตรวจ error ข้างในได้
		return Redemption{}, fmt.Errorf("begin: %w", err)
	}
	//ถ้าฟังก์ชันออกก่อน commit (เช่น return error) จะยกเลิกการเปลี่ยนแปลงทั้งหมด หลัง Commit สำเร็จแล้ว คำสั่งนี้ไม่ทำอะไร
	defer tx.Rollback() // does nothing after Commit

	// the row lock replaces the mutex and lasts until commit or rollback
	//อ่าน row ของ user และล็อก row นั้น transaction อื่นที่ขอล็อก row เดียวกันต้องรอจนกว่าเราจะ commit หรือ rollback
	//นี่คือส่วนที่ทำหน้าที่แทน Mutex แต่ล็อกเฉพาะ user คนนั้น
	//$1 คือ placeholder ที่กัน SQL injection และ Scan(&locked) คัดลอกค่าที่อ่านใส่ตัวแปร (เราไม่ได้ใช้ค่านี้ แค่ต้องการล็อก)
	//ใช้ FOR UPDATE ล็อกแถวก่อน แล้วค่อยเช็ก key ทำให้ request ที่มาพร้อมกันของ user เดียวกันถูกเรียงเป็นแถว
	//ตัวที่สองจึงเห็นผลของตัวแรกที่ commit แล้ว (ซึ่งเป็นเหตุผลที่ระดับ READ COMMITTED ใช้ได้)
	//และเพราะล็อกอยู่ที่ DB ไม่ใช่ในโปรแกรม จึงรันหลาย instance ได้
	var locked string
	err = tx.QueryRowContext(ctx,
		`SELECT user_id FROM wallets WHERE user_id = $1 FOR UPDATE`,
		userID).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		//ไม่พบ row แปลว่าไม่มี user นี้ return ErrUserNotFound
		return Redemption{}, ErrUserNotFound
	}
	if err != nil {
		//error อื่น เช่น DB ล่ม
		return Redemption{}, fmt.Errorf("lock wallet: %w", err)
	}

	//เตรียมผลลัพธ์ และตัวแปรรับเลข id ที่ DB สร้าง
	r := Redemption{UserID: userID}
	var id int64

	//หาว่าเคยแลกด้วย key นี้แล้วหรือยัง
	err = tx.QueryRowContext(ctx,
		`SELECT id, points, balance_after FROM redemptions
		  WHERE user_id = $1 AND idem_key = $2`,
		userID, key).Scan(&id, &r.Points, &r.BalanceAfter)
	switch {
	case err == nil:
		if r.Points != points {
			//ถ้าจำนวนแต้มต่างจากเดิมคืน ErrKeyConflict
			return Redemption{}, ErrKeyConflict
		}
		r.ID = formatID(id) //ถ้าเท่าเดิมคืนผลเก่า (formatID(id)) โดยไม่ตัดแต้มซ้ำ
		return r, nil
	case !errors.Is(err, sql.ErrNoRows):
		//error ที่ไม่ใช่ "ไม่พบ" ถือว่าพัง ถ้าเป็น ErrNoRows แปลว่ายังไม่เคยแลก จึงไม่เข้า case ไหนและไหลลงไปทำต่อ
		return Redemption{}, fmt.Errorf("find key: %w", err)
	}

	r.Points = points //บันทึกจำนวนแต้มลงผลลัพธ์

	//ตัดแต้มเฉพาะเมื่อแต้มพอ และ RETURNING ส่งยอดใหม่กลับมาใส่ r.BalanceAfter ถ้าแต้มไม่พอ จะไม่มีแถวถูกอัปเดต
	//และได้ ErrNoRows จึง return ErrInsufficientPoints เงื่อนไขนี้เป็นเกราะอีกชั้นนอกจาก CHECK (balance >= 0) ในตาราง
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

	//บันทึกประวัติ และรับ id ที่ DB สร้างให้ (bigserial) ส่วน UNIQUE (user_id, idem_key) คือตาข่ายกัน key ซ้ำ
	err = tx.QueryRowContext(ctx,
		`INSERT INTO redemptions (user_id, idem_key, points, balance_after)
		 VALUES ($1, $2, $3, $4) RETURNING id`,
		userID, key, points, r.BalanceAfter).Scan(&id)
	if err != nil {
		return Redemption{}, fmt.Errorf("insert redemption: %w", err)
	}

	///ยืนยัน ทั้ง UPDATE และ INSERT มีผลพร้อมกัน และปลดล็อก row ด้วย
	if err := tx.Commit(); err != nil {
		return Redemption{}, fmt.Errorf("commit: %w", err)
	}
	r.ID = formatID(id)
	return r, nil
}

func formatID(id int64) string {
	//แปลงเลข เป็นข้อความ เช่น rdm-7
	return fmt.Sprintf("rdm-%d", id)
}

func (s *Service) Balance(ctx context.Context, userID string) (UserBalance, error) {
	var b int64
	//อ่าน row เดียว
	err := s.db.QueryRowContext(ctx,
		`SELECT balance FROM wallets WHERE user_id = $1`, userID).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return UserBalance{}, ErrUserNotFound
	}
	result := UserBalance{
		UserID:  userID,
		Balance: b,
	}
	return result, err
}

func (s *Service) Ledger(ctx context.Context, userID string) ([]Redemption, error) {
	//อ่านรายการแลกเปลี่ยนทั้งหมดของผู้ใช้
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, points, balance_after FROM redemptions
		  WHERE user_id = $1 ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //ปิด rows เมื่อฟังก์ชันออก ไม่ว่าจะ return หรือ panic ก็ตาม

	var list []Redemption
	for rows.Next() {
		r := Redemption{UserID: userID}
		var id int64
		//ดึงค่าใส่ตัวแปร
		if err := rows.Scan(&id, &r.Points, &r.BalanceAfter); err != nil {
			return nil, err
		}
		r.ID = formatID(id)
		list = append(list, r) //เพิ่ม data เข้า list
	}
	return list, rows.Err() //คืนผล พร้อม error ที่อาจเกิดระหว่างวน
}

func NewHandler(s *Service) http.Handler {
	mux := http.NewServeMux() //สร้างตัวจับคู่ URL กับฟังก์ชัน

	// for endpoint redemptions, we expect a JSON body like:
	// {
	//   "user_id": "u1",
	//   "points": 100
	// }
	mux.HandleFunc("POST /redemptions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			UserID string `json:"user_id"`
			Points int64  `json:"points"`
		}
		body := http.MaxBytesReader(w, r.Body, 1<<10) //จำกัด body ไม่เกิน 1024 bytes

		//อ่าน JSON ใส่ req โดยส่ง & เพื่อให้แก้ค่าได้
		if err := json.NewDecoder(body).Decode(&req); err != nil {
			//ถ้า Decode ไม่สำเร็จ ตอบ 400 แล้ว return เพื่อไม่ให้ทำต่อ
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}

		//เรียก logic function Redeem โดยอ่าน key จาก header Idempotency-Key
		res, err := s.Redeem(r.Context(), req.UserID, req.Points, r.Header.Get("Idempotency-Key"))
		if err != nil {
			//ถ้ามี error ใช้ statusFor แปลงเป็น HTTP status และข้อความ error แล้วตอบกลับเป็น JSON
			status, msg := statusFor(err)
			if status == http.StatusInternalServerError {
				log.Printf("redeem: %v", err)
			}
			writeJSON(w, status, map[string]string{"error": msg})
			return
		}
		writeJSON(w, http.StatusCreated, res) //ถ้าสำเร็จ ตอบ 201 พร้อมผลลัพธ์
	})

	// for endpoint balance, we expect a GET request to /users/{id}/balance
	mux.HandleFunc("GET /users/{id}/balance", func(w http.ResponseWriter, r *http.Request) {
		userID := r.PathValue("id")
		res, err := s.Balance(r.Context(), userID)
		if err != nil {
			status, msg := statusFor(err)
			if status == http.StatusInternalServerError {
				log.Printf("balance: %v", err)
			}
			writeJSON(w, status, map[string]string{"error": msg})
			return
		}
		writeJSON(w, http.StatusCreated, res)
	})

	// for endpoint ledger, we expect a GET request to /users/{id}/ledger
	mux.HandleFunc("GET /users/{id}/ledger", func(w http.ResponseWriter, r *http.Request) {
		userID := r.PathValue("id")
		res, err := s.Ledger(r.Context(), userID)
		if err != nil {
			status, msg := statusFor(err)
			if status == http.StatusInternalServerError {
				log.Printf("ledger: %v", err)
			}
			writeJSON(w, status, map[string]string{"error": msg})
			return
		}
		writeJSON(w, http.StatusCreated, res)
	})

	return mux //คืน handler ไปใช้กับ server
}

func statusFor(err error) (int, string) {
	//switch แบบไม่มีตัวแปรทำงานเหมือน if/else ต่อกัน, แต่ละ case จับคู่ error กับ status: 400, 404, 409, 422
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
	w.Header().Set("Content-Type", "application/json") //บอกว่าคำตอบเป็น JSON ต้องตั้งก่อน WriteHeader
	w.WriteHeader(status)                              //ส่ง status code
	_ = json.NewEncoder(w).Encode(v)                   //แปลงเป็น JSON แล้วส่ง โดยตั้งใจไม่จัดการ error เพราะส่ง status ออกไปแล้ว
}
