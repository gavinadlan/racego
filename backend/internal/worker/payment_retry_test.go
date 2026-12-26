package worker

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gavinadlan/racego/backend/internal/checkout"
	"github.com/gavinadlan/racego/backend/internal/payment"
)

// Satu order Midtrans bisa dicoba bayar beberapa kali: percobaan yang ditolak (deny) ikut dikirim sebagai
// notifikasi, lalu percobaan berikutnya bisa berhasil. Uang yang masuk harus selalu berujung tiket atau refund.

const testKey = "kunci-uji"

// pendingOrder: order pending 1 peserta dengan hold sungguhan di Redis.
func (e *guardEnv) pendingOrder() uuid.UUID {
	e.t.Helper()
	ctx := context.Background()
	if err := checkout.SyncCategory(ctx, e.db, e.inv, e.cat); err != nil {
		e.t.Fatal(err)
	}
	now := time.Now()
	res, err := e.inv.Reserve(ctx, checkout.ReserveRequest{CategoryID: e.cat.String(), UserID: e.user.String(), Qty: 1,
		MaxPerUser: 5, TTL: 10 * time.Minute, Now: now, LimitUntil: now.Add(time.Hour)})
	if err != nil {
		e.t.Fatal(err)
	}
	id := e.order(1)
	if _, err := e.db.Exec(ctx, `UPDATE orders SET status = 'pending', paid_at = NULL, snap_token = 'tok-uji',
		expires_at = now() + interval '10 minutes', reservation_id = $2 WHERE id = $1`, id, res.ID); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.db.Exec(ctx, `DELETE FROM outbox WHERE payload->>'order_id' = $1`, id.String()); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() {
		if _, err := e.db.Exec(ctx, `DELETE FROM payment_events WHERE order_id = $1`, id); err != nil {
			e.t.Error(err)
		}
		if _, err := e.db.Exec(ctx, `DELETE FROM audit_logs WHERE entity = 'order' AND entity_id = $1`, id.String()); err != nil {
			e.t.Error(err)
		}
	})
	return id
}

func (e *guardEnv) notify(id uuid.UUID, status string) payment.Outcome {
	e.t.Helper()
	return e.notifyTx(id, status, uuid.NewString())
}

func (e *guardEnv) notifyTx(id uuid.UUID, status, txID string) payment.Outcome {
	e.t.Helper()
	n := payment.Notification{OrderID: id.String(), TransactionID: txID, TransactionStatus: status,
		FraudStatus: "accept", StatusCode: "200", GrossAmount: payment.FormatAmount(100000), PaymentType: "credit_card"}
	n.SignatureKey = payment.Signature(n.OrderID, n.StatusCode, n.GrossAmount, testKey)
	out, err := payment.NewProcessor(e.db, testKey).Process(context.Background(), n, []byte(`{}`))
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *guardEnv) state(id uuid.UUID) (status string, tickets, journals int) {
	e.t.Helper()
	if err := e.db.QueryRow(context.Background(), `SELECT status, (SELECT count(*) FROM tickets WHERE order_id = o.id),
		(SELECT count(*) FROM ledger_journals WHERE ref_id = o.id::text) FROM orders o WHERE id = $1`, id).Scan(&status, &tickets, &journals); err != nil {
		e.t.Fatal(err)
	}
	return
}

func (e *guardEnv) want(id uuid.UUID, status string, tickets, journals int) {
	e.t.Helper()
	if s, n, j := e.state(id); s != status || n != tickets || j != journals {
		e.t.Fatalf("status=%s tiket=%d jurnal=%d; mau %s/%d/%d", s, n, j, status, tickets, journals)
	}
}

func (e *guardEnv) setStock(n int) {
	e.t.Helper()
	if err := e.mr.Set("{cat:"+e.cat.String()+"}:stock", fmt.Sprint(n)); err != nil {
		e.t.Fatal(err)
	}
}

func (e *guardEnv) wantStock(n int) {
	e.t.Helper()
	if got, _, err := e.inv.Available(context.Background(), e.cat.String()); err != nil || got != n {
		e.t.Fatalf("stok Redis = %d (%v), mau %d", got, err, n)
	}
}

func TestDeniedAttemptThenPaid(t *testing.T) {
	e := newGuardEnv(t, 3)
	id := e.pendingOrder()
	if out := e.notify(id, "deny"); out != payment.OutcomeRecorded {
		t.Fatalf("deny: %s, mau recorded", out)
	}
	e.drain(1)
	e.want(id, "pending", 0, 0)
	e.wantStock(2) // slot tetap dipegang selama timer order berjalan
	if out := e.notify(id, "settlement"); out != payment.OutcomePaid {
		t.Fatalf("settlement setelah deny: %s, mau paid", out)
	}
	e.notify(id, "settlement") // notifikasi dobel
	e.drain(1)
	e.want(id, "paid", 1, 1)
	e.wantStock(2)
}

func TestCancelledThenPaid(t *testing.T) {
	for _, first := range []string{"cancel", "failure"} {
		t.Run(first+"/stok ada", func(t *testing.T) {
			e := newGuardEnv(t, 3)
			id := e.pendingOrder()
			if out := e.notify(id, first); out != payment.OutcomeReleased {
				t.Fatalf("%s: %s, mau released", first, out)
			}
			e.drain(1)
			e.want(id, "cancelled", 0, 0)
			e.wantStock(3)
			if out := e.notify(id, "settlement"); out != payment.OutcomePaid {
				t.Fatalf("settlement: %s, mau paid", out)
			}
			e.drain(1)
			e.want(id, "paid", 1, 1)
			e.wantStock(2) // slot diambil ulang
		})
		t.Run(first+"/kuota habis", func(t *testing.T) {
			e := newGuardEnv(t, 1)
			id := e.pendingOrder()
			e.notify(id, first)
			e.drain(1)
			e.setStock(0) // slot yang dilepas sudah diambil pembeli lain
			e.notify(id, "settlement")
			e.drain(1)
			e.want(id, "needs_refund", 0, 0) // muncul di alur refund, uang tidak hilang diam-diam
		})
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Webhook settlement hilang setelah deny: pengecekan berkala worker tetap harus menemukannya.
func TestReconcileFindsPaymentAfterDeny(t *testing.T) {
	e := newGuardEnv(t, 3)
	id := e.pendingOrder()
	e.notify(id, "deny")

	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		body := `{"status_code":"404"}`
		if strings.Contains(r.URL.Path, id.String()) {
			body = fmt.Sprintf(`{"status_code":"200","order_id":%q,"transaction_status":"settlement","gross_amount":"100000.00","payment_type":"qris"}`, id)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	e.w.WithReconciler(payment.NewReconciler(payment.NewProcessor(e.db, testKey), testKey, false))
	e.w.reconcilePayments(context.Background())
	e.drain(1)
	e.want(id, "paid", 1, 1)
}
