package wallet

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func redeem(s *Service, user string, points int64, key string) (Redemption, error) {
	return s.Redeem(context.Background(), user, points, key)
}

func newTestService() *Service {
	return NewService(map[string]int64{"u1": 500})
}

func assertState(t *testing.T, s *Service, wantBalance int64, wantEntries int) {
	t.Helper()
	got, err := s.Balance("u1")
	if err != nil || got != wantBalance {
		t.Fatalf("balance = %d, err = %v; want %d", got, err, wantBalance)
	}
	if n := len(s.Ledger("u1")); n != wantEntries {
		t.Fatalf("ledger entries = %d; want %d", n, wantEntries)
	}
}

func TestRedeemSuccess(t *testing.T) {
	s := newTestService()
	r, err := redeem(s, "u1", 100, "k1")
	if err != nil {
		t.Fatal(err)
	}
	if r.ID == "" || r.BalanceAfter != 400 {
		t.Fatalf("unexpected result: %+v", r)
	}
	assertState(t, s, 400, 1)
}

func TestRedeemErrors(t *testing.T) {
	tests := []struct {
		name   string
		user   string
		points int64
		key    string
		want   error
	}{
		{"insufficient", "u1", 501, "k1", ErrInsufficientPoints},
		{"zero points", "u1", 0, "k1", ErrInvalidRequest},
		{"negative points", "u1", -10, "k1", ErrInvalidRequest},
		{"empty key", "u1", 10, "", ErrInvalidRequest},
		{"unknown user", "nobody", 10, "k1", ErrUserNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestService()
			if _, err := redeem(s, tc.user, tc.points, tc.key); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v; want %v", err, tc.want)
			}
			assertState(t, s, 500, 0)
		})
	}
}

func TestIdempotentReplay(t *testing.T) {
	s := newTestService()
	first, err := redeem(s, "u1", 500, "k1")
	if err != nil {
		t.Fatal(err)
	}
	again, err := redeem(s, "u1", 500, "k1")
	if err != nil || again != first {
		t.Fatalf("replay = %+v, %v; want %+v", again, err, first)
	}
	assertState(t, s, 0, 1)
}

func TestKeyConflict(t *testing.T) {
	s := newTestService()
	if _, err := redeem(s, "u1", 100, "k1"); err != nil {
		t.Fatal(err)
	}
	if _, err := redeem(s, "u1", 200, "k1"); !errors.Is(err, ErrKeyConflict) {
		t.Fatalf("err = %v; want %v", err, ErrKeyConflict)
	}
	assertState(t, s, 400, 1)
}

func TestConcurrentRedeem(t *testing.T) {
	s := newTestService()
	var wg sync.WaitGroup
	var success atomic.Int64
	for i := range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := redeem(s, "u1", 10, strconv.Itoa(i))
			switch {
			case err == nil:
				success.Add(1)
			case !errors.Is(err, ErrInsufficientPoints):
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if success.Load() != 50 {
		t.Fatalf("success = %d; want 50", success.Load())
	}
	assertState(t, s, 0, 50)
}

func TestConcurrentSameKey(t *testing.T) {
	s := newTestService()
	ids := make([]string, 50)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := redeem(s, "u1", 100, "same")
			if err != nil {
				t.Error(err)
			}
			ids[i] = r.ID
		}()
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("different ids: %q and %q", id, ids[0])
		}
	}
	assertState(t, s, 400, 1)
}

func TestHandler(t *testing.T) {
	h := NewHandler(newTestService())
	tests := []struct {
		name, key, body string
		want            int
	}{
		{"created", "k1", `{"user_id":"u1","points":100}`, http.StatusCreated},
		{"replay", "k1", `{"user_id":"u1","points":100}`, http.StatusCreated},
		{"key conflict", "k1", `{"user_id":"u1","points":50}`, http.StatusUnprocessableEntity},
		{"missing key", "", `{"user_id":"u1","points":100}`, http.StatusBadRequest},
		{"bad json", "k2", `{`, http.StatusBadRequest},
		{"unknown user", "k3", `{"user_id":"x","points":1}`, http.StatusNotFound},
		{"insufficient", "k4", `{"user_id":"u1","points":999}`, http.StatusConflict},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/redemptions", strings.NewReader(tc.body))
			if tc.key != "" {
				req.Header.Set("Idempotency-Key", tc.key)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d; want %d", rec.Code, tc.want)
			}
		})
	}
}
