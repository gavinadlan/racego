package payment

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/gavinadlan/racego/backend/internal/ledger"
)

// Reversal: untuk Permata VA, Mandiri Bill, dan Indomaret, transaksi yang sudah settlement dalam kasus langka
// berubah menjadi deny (biasanya 1–5 menit kemudian). Penyedia pembayaran menarik uangnya dan mengembalikannya
// sendiri ke pembeli, jadi order dianggap tidak pernah dibayar: tiket batal, jurnal dibalik, TANPA refund.
// https://docs.midtrans.com/docs/transaction-status-cycle

// settledEvent: pembayaran yang uangnya sudah masuk.
const settledEvent = `(transaction_status = 'settlement' OR (transaction_status = 'capture' AND fraud_status = 'accept'))`

// markDenied: "deny" biasanya hanya satu percobaan yang ditolak dan cukup dicatat. Bila transaksi yang SAMA sudah
// melunasi order, itu reversal. transaction_id wajib cocok: deny telat dari percobaan lain tidak membatalkan tiket sah.
func (p *Processor) markDenied(ctx context.Context, tx pgx.Tx, orderID uuid.UUID, n Notification) (Outcome, error) {
	if n.TransactionID == "" {
		return OutcomeRecorded, nil
	}
	var orgID uuid.UUID
	var status string
	err := tx.QueryRow(ctx, `SELECT org_id, status FROM orders WHERE id = $1 FOR UPDATE`, orderID).Scan(&orgID, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return OutcomeIgnored, nil
	}
	if err != nil {
		return "", err
	}
	// Dibaca setelah order terkunci, jadi settlement yang diproses bersamaan sudah terlihat. Order yang juga
	// dibayar lewat transaksi lain yang masih sah tidak dibatalkan.
	var reversed bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM payment_events WHERE order_id = $1 AND transaction_id = $2 AND `+settledEvent+`)
		   AND NOT EXISTS (
		     SELECT 1 FROM payment_events s WHERE s.order_id = $1 AND s.transaction_id <> $2 AND `+settledEvent+`
		       AND NOT EXISTS (SELECT 1 FROM payment_events d WHERE d.order_id = $1
		         AND d.transaction_id = s.transaction_id AND d.transaction_status = 'deny'))`,
		orderID, n.TransactionID).Scan(&reversed); err != nil {
		return "", err
	}
	if !reversed {
		return OutcomeRecorded, nil
	}
	switch status {
	case "paid", "needs_refund":
		return OutcomeReversed, p.reverse(ctx, tx, orderID, orgID, status, n)
	case "refunded":
		// Uangnya mungkin sudah (atau akan) dikirim lewat refund, padahal penyedia juga mengembalikannya.
		// Tidak bisa diputuskan otomatis: catat supaya ditangani manual.
		slog.ErrorContext(ctx, "pembayaran ditarik kembali setelah order di-refund: periksa manual", "order_id", orderID)
		return OutcomeRecorded, auditPayment(ctx, tx, orgID, "payment.reversed_after_refund", orderID, map[string]any{"transaction_id": n.TransactionID})
	}
	return OutcomeRecorded, nil
}

// reverse membatalkan order lunas yang uangnya ditarik kembali. Order sudah terkunci oleh pemanggil. Worker juga
// mengunci order sebelum menerbitkan tiket, jadi hasilnya sama baik tiket sudah maupun belum terbit.
func (p *Processor) reverse(ctx context.Context, tx pgx.Tx, orderID, orgID uuid.UUID, status string, n Notification) error {
	paid, booked, err := ledger.PaidOf(ctx, tx, orderID)
	if err != nil {
		return err
	}
	if booked {
		var released bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ledger_journals WHERE ref_type = 'balance.release' AND ref_id = $1)`,
			orderID.String()).Scan(&released); err != nil {
			return err
		}
		j, err := ledger.OrderReversed(orderID, orgID, paid, released)
		if err != nil {
			return err
		}
		if _, err := ledger.Post(ctx, tx, j); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET status = 'cancelled' WHERE id = $1`, orderID); err != nil {
		return err
	}
	var tickets, collected int
	if err := tx.QueryRow(ctx, `
		WITH t AS (UPDATE tickets SET status = 'cancelled' WHERE order_id = $1 RETURNING collected_at)
		SELECT count(*), count(collected_at) FROM t`, orderID).Scan(&tickets, &collected); err != nil {
		return err
	}
	// Refund yang masih menunggu keputusan tidak boleh disetujui: uangnya sudah tidak ada pada kita.
	refunds, err := tx.Exec(ctx, `
		UPDATE refunds SET status = 'rejected', reject_reason = 'Pembayaran sudah ditarik kembali oleh penyedia pembayaran', updated_at = now()
		WHERE order_id = $1 AND status = 'requested'`, orderID)
	if err != nil {
		return err
	}
	if err := auditPayment(ctx, tx, orgID, "payment.reversed", orderID, map[string]any{"transaction_id": n.TransactionID,
		"status_before": status, "tickets_cancelled": tickets, "tickets_collected": collected, "refunds_rejected": refunds.RowsAffected()}); err != nil {
		return err
	}
	slog.WarnContext(ctx, "pembayaran ditarik kembali, order dibatalkan", "order_id", orderID, "tiket", tickets, "sudah_diambil", collected)
	// order.released: mengembalikan hold bila slot belum sempat dikunci worker (tidak berbuat apa-apa bila sudah).
	if err := enqueue(ctx, tx, "order.released", map[string]any{"order_id": orderID}); err != nil {
		return err
	}
	return enqueue(ctx, tx, "order.reversed", map[string]any{"order_id": orderID})
}

// settlementBlocked: uang masuk yang tidak boleh melunasi order secara otomatis. Dipanggil dengan order terkunci.
func settlementBlocked(ctx context.Context, tx pgx.Tx, orderID uuid.UUID, status string, n Notification) (action string, err error) {
	// Notifikasi tidak berurutan: deny untuk transaksi ini sudah lebih dulu tiba, jadi uangnya sudah ditarik.
	var denied, reversed bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM payment_events WHERE order_id = $1 AND transaction_id = $2 AND transaction_id <> '' AND transaction_status = 'deny'),
		       EXISTS (SELECT 1 FROM ledger_journals WHERE ref_type = 'order.reversed' AND ref_id = $1::text)`,
		orderID, n.TransactionID).Scan(&denied, &reversed); err != nil {
		return "", err
	}
	if denied {
		return "payment.settled_after_deny", nil
	}
	// Tiket & jurnal order ini sudah pernah terbit lalu dibatalkan; keduanya hanya sekali per order.
	if reversed && status == "cancelled" {
		return "payment.paid_after_reversal", nil
	}
	return "", nil
}

func auditPayment(ctx context.Context, tx pgx.Tx, orgID uuid.UUID, action string, orderID uuid.UUID, after map[string]any) error {
	_, err := tx.Exec(ctx, `INSERT INTO audit_logs (org_id, action, entity, entity_id, after) VALUES ($1, $2, 'order', $3, $4)`,
		orgID, action, orderID.String(), after)
	return err
}
