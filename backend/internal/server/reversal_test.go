package server

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/gavinadlan/racego/backend/internal/payment"
)

// Reversal terhadap keuangan mitra: saldo, refund, scanner, dan laporan.
func TestFinancePaymentReversal(t *testing.T) {
	e := newFinEnv(t)
	ctx := context.Background()
	slug, orgID, owner := e.verifiedOrg("Org Reversal", finAccount)
	evID, catID := e.event(slug, owner, "Lari Reversal")
	buyer := e.user("pelari")
	base := "/v1/org/" + slug
	const key = "kunci-uji"

	send := func(id uuid.UUID, status, txID string, want payment.Outcome) {
		t.Helper()
		var total int64
		if err := e.db.QueryRow(ctx, `SELECT total FROM orders WHERE id = $1`, id).Scan(&total); err != nil {
			t.Fatal(err)
		}
		n := payment.Notification{OrderID: id.String(), TransactionID: txID, TransactionStatus: status, StatusCode: "200",
			GrossAmount: payment.FormatAmount(total), PaymentType: "bank_transfer"}
		n.SignatureKey = payment.Signature(n.OrderID, n.StatusCode, n.GrossAmount, key)
		if out, err := payment.NewProcessor(e.db, key).Process(ctx, n, []byte(`{}`)); err != nil || out != want {
			t.Fatalf("%s %s: %s %v, mau %s", status, txID, out, err, want)
		}
	}
	paid := func(qty int) uuid.UUID {
		id := e.paidOrder(orgID, evID, catID, buyer, qty)
		t.Cleanup(func() { e.db.Exec(ctx, `DELETE FROM payment_events WHERE order_id = $1`, id) }) //nolint:errcheck
		send(id, "settlement", "tx-"+id.String(), payment.OutcomeRecorded)
		return id
	}
	status := func(id uuid.UUID) (s string) {
		e.db.QueryRow(ctx, `SELECT status FROM orders WHERE id = $1`, id).Scan(&s) //nolint:errcheck
		return
	}

	// Sebelum rilis, dengan pengajuan refund yang belum diputuskan.
	keep, o1 := paid(1), paid(2)
	rid := e.must(e.do(owner, "POST", base+"/orders/"+o1.String()+"/refund", map[string]any{"reason": "Peserta batal ikut lomba"}), 201).body["id"].(string)
	send(o1, "deny", "tx-"+o1.String(), payment.OutcomeReversed)
	if b := e.balances(orgID); b.Held != 335060 || b.Available != 0 {
		t.Fatalf("saldo setelah reversal: %+v", b)
	}
	if r := e.do(e.sa, "POST", "/v1/admin/refunds/"+rid+"/approve", nil); r.code == 200 {
		t.Fatalf("refund atas uang yang sudah ditarik disetujui: %s", r.raw)
	}
	if r := e.do(owner, "POST", base+"/orders/"+o1.String()+"/refund", map[string]any{"reason": "Mencoba refund lagi order ini"}); r.body["error"] != "order_not_refundable" {
		t.Fatalf("refund baru: %s", r.raw)
	}
	var ticketID string
	e.db.QueryRow(ctx, `SELECT id FROM tickets WHERE order_id = $1 LIMIT 1`, o1).Scan(&ticketID) //nolint:errcheck
	if r := e.must(e.do(owner, "POST", base+"/events/"+evID.String()+"/scan", map[string]any{"ticket_id": ticketID}), 200); r.body["result"] != "cancelled" {
		t.Fatalf("scanner harus menolak: %s", r.raw)
	}
	e.checkLedger()

	// Laporan hanya memuat order yang uangnya benar-benar ada.
	it := e.must(e.do(owner, "GET", base+"/reports/sales", nil), 200).body["items"].([]any)[0].(map[string]any)
	if it["orders_paid"] != float64(1) || it["gross"] != float64(350000) || it["net"] != float64(335060) || it["orders_refunded"] != float64(0) {
		t.Fatalf("laporan: %v", it)
	}

	// Sesudah rilis: ditarik dari saldo tersedia, dan rilis berikutnya tidak menghidupkannya lagi.
	e.step(func(ctx context.Context) error { _, _, err := e.svc.Release(ctx, &orgID); return err })
	send(keep, "deny", "tx-"+keep.String(), payment.OutcomeReversed)
	e.step(func(ctx context.Context) error { _, _, err := e.svc.Release(ctx, &orgID); return err })
	if b := e.balances(orgID); b.Held != 0 || b.Available != 0 {
		t.Fatalf("saldo setelah reversal pasca-rilis: %+v", b)
	}
	e.checkLedger()

	// Sudah di-refund: tidak diubah otomatis, hanya dicatat untuk ditangani manual.
	o3 := paid(1)
	e.must(e.do(e.sa, "POST", "/v1/admin/refunds", map[string]any{"order_id": o3, "reason": "Event dipindah ke kota lain"}), 201)
	before := e.balances(orgID)
	send(o3, "deny", "tx-"+o3.String(), payment.OutcomeRecorded)
	if status(o3) != "refunded" || e.balances(orgID) != before {
		t.Fatalf("order refunded berubah: %s", status(o3))
	}
	var n int
	e.db.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE entity_id = $1 AND action = 'payment.reversed_after_refund'`, o3.String()).Scan(&n) //nolint:errcheck
	if n != 1 {
		t.Fatalf("audit reversed_after_refund: %d", n)
	}
	e.checkLedger()
}
