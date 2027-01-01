package auth

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/redis/go-redis/v9"
)

// afterFirstHGet menjalankan fn tepat setelah HGET pertama selesai: meniru tebakan lain yang menyelip di antara
// pembacaan kode dan keputusan Verify.
type afterFirstHGet struct {
	done atomic.Bool
	fn   func()
}

func (h *afterFirstHGet) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *afterFirstHGet) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h *afterFirstHGet) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		if cmd.Name() == "hget" && h.done.CompareAndSwap(false, true) {
			h.fn()
		}
		return err
	}
}

// Batas 5 percobaan tetap berlaku untuk tebakan serentak: kode BENAR yang sempat dibaca sebelum lima tebakan
// salah selesai tetap ditolak, karena keputusan akhirnya adalah berhasil-tidaknya menghapus kunci.
func TestOTPCorrectGuessRacingPastLimitIsRejected(t *testing.T) {
	s, mr := newOTPStore(t)
	ctx := context.Background()
	code, err := s.Issue(ctx, "a@x.com")
	if err != nil {
		t.Fatal(err)
	}
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	rdb.AddHook(&afterFirstHGet{fn: func() {
		for range OTPMaxAttempts {
			_ = s.Verify(ctx, "a@x.com", wrong)
		}
	}})
	if err := NewOTPStore(rdb).Verify(ctx, "a@x.com", code); !errors.Is(err, ErrOTPExpired) {
		t.Fatalf("kode benar setelah batas terlampaui harus ditolak, dapat %v", err)
	}
}
