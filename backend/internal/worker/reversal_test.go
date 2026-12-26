package worker

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/gavinadlan/racego/backend/internal/payment"
)

// Reversal: settlement yang berubah menjadi deny (Permata VA, Mandiri Bill, Indomaret).

func (e *guardEnv) count(sql string, id uuid.UUID) int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow(context.Background(), sql, id.String()).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *guardEnv) wantReversed(id uuid.UUID) {
	e.t.Helper()
	if s, _, _ := e.state(id); s != "cancelled" {
		e.t.Fatalf("order %s, mau cancelled", s)
	}
	if n := e.count(`SELECT count(*) FROM tickets WHERE order_id::text = $1 AND status <> 'cancelled'`, id); n != 0 {
		e.t.Fatalf("%d tiket masih berlaku", n)
	}
	if n := e.count(`SELECT count(*) FROM (SELECT e.account FROM ledger_entries e JOIN ledger_journals j ON j.id = e.journal_id
		WHERE j.ref_id = $1 GROUP BY e.account HAVING sum(e.debit) <> sum(e.credit)) x`, id); n != 0 {
		e.t.Fatalf("%d akun tidak kembali ke nol", n)
	}
}

func (e *guardEnv) audits(id uuid.UUID, action string) int {
	e.t.Helper()
	return e.count(`SELECT count(*) FROM audit_logs WHERE entity_id = $1 AND action = '`+action+`'`, id)
}

// Skenario terburuk: kartu ditolak dulu (deny transaksi A), lalu VA lunas (transaksi B) dan ditarik kembali (deny B).
func TestReversalAfterEarlierDeny(t *testing.T) {
	e := newGuardEnv(t, 3)
	id := e.pendingOrder()
	e.notifyTx(id, "deny", "kartu-A")
	e.notifyTx(id, "settlement", "va-B")
	e.drain(1)
	e.want(id, "paid", 1, 1)
	if out := e.notifyTx(id, "deny", "va-B"); out != payment.OutcomeReversed {
		t.Fatalf("reversal: %s", out)
	}
	if out := e.notifyTx(id, "deny", "va-B"); out != payment.OutcomeDuplicate {
		t.Fatalf("reversal dobel: %s", out)
	}
	e.drain(1)
	e.want(id, "cancelled", 1, 2)
	e.wantReversed(id)
	e.wantStock(2) // sama seperti refund: slot yang tiketnya sudah terbit tidak dijual lagi
	if n := e.count(`SELECT count(*) FROM outbox WHERE topic = 'order.reversed' AND payload->>'order_id' = $1`, id); n != 1 {
		t.Fatalf("email pembatalan: %d", n)
	}
	// Settlement yang dikirim ulang tidak menghidupkan order; pembayaran baru dicatat untuk ditangani manual.
	e.notifyTx(id, "settlement", "va-B")
	e.notifyTx(id, "settlement", "va-C")
	e.drain(1)
	e.want(id, "cancelled", 1, 2)
	if e.audits(id, "payment.paid_after_reversal") != 1 || e.audits(id, "payment.reversed") != 1 {
		t.Fatal("audit tidak lengkap")
	}
}

// Notifikasi deny kartu yang datang terlambat tidak boleh membatalkan tiket yang sah.
func TestLateDenyFromOtherAttemptKeepsTicket(t *testing.T) {
	e := newGuardEnv(t, 3)
	id := e.pendingOrder()
	e.notifyTx(id, "settlement", "va-B")
	e.drain(1)
	for _, tx := range []string{"kartu-A", ""} {
		if out := e.notifyTx(id, "deny", tx); out != payment.OutcomeRecorded {
			t.Fatalf("deny %q: %s", tx, out)
		}
	}
	// Dibayar dua kali: salah satu ditarik, yang lain masih sah.
	e.notifyTx(id, "settlement", "va-C")
	if out := e.notifyTx(id, "deny", "va-C"); out != payment.OutcomeRecorded {
		t.Fatalf("deny pembayaran kedua: %s", out)
	}
	e.want(id, "paid", 1, 1)
	if out := e.notifyTx(id, "deny", "va-B"); out != payment.OutcomeReversed {
		t.Fatalf("keduanya ditarik: %s", out)
	}
}

// Reversal sebelum worker menerbitkan tiket: tiket tidak pernah terbit dan slot kembali.
func TestReversalBeforeIssue(t *testing.T) {
	e := newGuardEnv(t, 3)
	id := e.pendingOrder()
	e.notifyTx(id, "settlement", "va-B")
	if out := e.notifyTx(id, "deny", "va-B"); out != payment.OutcomeReversed {
		t.Fatalf("reversal: %s", out)
	}
	e.drain(1)
	e.want(id, "cancelled", 0, 0)
	e.wantStock(3)
}

// Notifikasi terbalik: deny tiba sebelum settlement untuk transaksi yang sama.
func TestSettlementAfterDenySameTransaction(t *testing.T) {
	e := newGuardEnv(t, 3)
	id := e.pendingOrder()
	e.notifyTx(id, "deny", "va-B")
	if out := e.notifyTx(id, "settlement", "va-B"); out != payment.OutcomeRecorded {
		t.Fatalf("settlement terbalik: %s", out)
	}
	e.drain(1)
	e.want(id, "pending", 0, 0)
	if e.audits(id, "payment.settled_after_deny") != 1 {
		t.Fatal("tidak tercatat")
	}
}

// Settlement, deny, dan worker berjalan bersamaan: urutan apa pun tidak menyisakan tiket berlaku atau saldo.
func TestReversalConcurrent(t *testing.T) {
	for range 15 {
		e := newGuardEnv(t, 3)
		id := e.pendingOrder()
		var wg sync.WaitGroup
		for _, f := range []func(){
			func() { e.notifyTx(id, "settlement", "va-B") }, func() { e.notifyTx(id, "deny", "va-B") },
			func() { e.drain(2) }, func() { e.drain(2) },
		} {
			wg.Add(1)
			go func() { defer wg.Done(); f() }()
		}
		wg.Wait()
		e.drain(1)
		if s, n, _ := e.state(id); s == "pending" && n == 0 { // deny diproses lebih dulu
			continue
		}
		e.wantReversed(id)
	}
}
