// Package worker menjalankan pekerjaan asinkron: memproses outbox (tiket, ledger, email)
// dan job berkala (muat stok, kembalikan slot kedaluwarsa, tandai order expired).
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gavinadlan/racego/backend/internal/checkout"
	"github.com/gavinadlan/racego/backend/internal/finance"
	"github.com/gavinadlan/racego/backend/internal/ledger"
	"github.com/gavinadlan/racego/backend/internal/metrics"
	"github.com/gavinadlan/racego/backend/internal/notify"
	"github.com/gavinadlan/racego/backend/internal/partner"
	"github.com/gavinadlan/racego/backend/internal/payment"
	"github.com/gavinadlan/racego/backend/internal/queue"
	"github.com/gavinadlan/racego/backend/internal/ticket"
)

const (
	// MaxAttempts: pesan outbox berhenti dicoba setelah sekian kali gagal.
	MaxAttempts = 10
	maxAttempts = MaxAttempts
	// Grace period: slot baru dikembalikan 2 menit setelah timer habis, memberi waktu
	// webhook settlement yang terlambat datang lebih dulu.
	releaseGrace = 2 * time.Minute
)

type Worker struct {
	db          *pgxpool.Pool
	inv         *checkout.Inventory
	signer      *ticket.Signer
	mailer      *notify.Mailer
	frontendURL string
	reconciler  *payment.Reconciler // nil di mode mock
	queue       *queue.Runner
	finance     *finance.Service
	stock       *checkout.StockReconciler
}

// WithFinance mengaktifkan rilis saldo (tiap jam) serta eksekusi & cek status pencairan/refund.
func (w *Worker) WithFinance(f *finance.Service) *Worker {
	w.finance = f
	return w
}

// WithQueue mengaktifkan pemanggilan antrian virtual tiap detik.
func (w *Worker) WithQueue(r *queue.Runner) *Worker {
	w.queue = r
	return w
}

// WithReconciler mengaktifkan pengecekan berkala status order ke Midtrans.
func (w *Worker) WithReconciler(r *payment.Reconciler) *Worker {
	w.reconciler = r
	return w
}

func New(db *pgxpool.Pool, inv *checkout.Inventory, signer *ticket.Signer, mailer *notify.Mailer, frontendURL string) *Worker {
	return &Worker{db: db, inv: inv, signer: signer, mailer: mailer, frontendURL: frontendURL, stock: checkout.NewStockReconciler(db, inv)}
}

// Run berjalan sampai ctx dibatalkan.
func (w *Worker) Run(ctx context.Context) {
	outbox := time.NewTicker(500 * time.Millisecond)
	holds := time.NewTicker(15 * time.Second)
	sync := time.NewTicker(30 * time.Second)
	reconcile := time.NewTicker(time.Minute)
	money := time.NewTicker(15 * time.Second)
	release := time.NewTicker(time.Hour)
	defer money.Stop()
	defer release.Stop()
	defer outbox.Stop()
	defer holds.Stop()
	defer sync.Stop()
	defer reconcile.Stop()

	// Antrian di goroutine sendiri: email/outbox yang lambat tidak boleh menahan pemanggilan.
	go w.runQueues(ctx)
	w.syncStock(ctx)
	w.reconcilePayments(ctx)
	w.releaseBalances(ctx)
	w.runFinance(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-outbox.C:
			metrics.Step("outbox", func() { w.drainOutbox(ctx) })
		case <-reconcile.C:
			metrics.Step("reconcile", func() { w.reconcilePayments(ctx) })
		case <-holds.C:
			metrics.Step("expire_orders", func() { w.expireOrders(ctx) })
			metrics.Step("release_holds", func() { w.releaseExpiredHolds(ctx) })
			metrics.Step("reconcile_stock", func() {
				if _, err := w.stock.Run(ctx); err != nil {
					slog.ErrorContext(ctx, "rekonsiliasi stok", "err", err)
				}
			})
		case <-sync.C:
			metrics.Step("sync_stock", func() { w.syncStock(ctx) })
		case <-money.C:
			metrics.Step("finance", func() { w.runFinance(ctx) })
		case <-release.C:
			metrics.Step("release_balances", func() { w.releaseBalances(ctx) })
			w.cleanupInvitations(ctx)
		}
	}
}

// ===== Outbox =====

type message struct {
	ID      int64
	Topic   string
	Payload json.RawMessage
}

// drainOutbox memproses pesan satu per satu, masing-masing dalam transaksinya sendiri.
// FOR UPDATE SKIP LOCKED membuat beberapa instance worker aman berjalan bersamaan.
func (w *Worker) drainOutbox(ctx context.Context) {
	for i := 0; i < 100; i++ {
		done, err := w.processOne(ctx)
		if err != nil {
			slog.ErrorContext(ctx, "outbox", "err", err)
			return
		}
		if done {
			return
		}
	}
}

func (w *Worker) processOne(ctx context.Context) (empty bool, err error) {
	tx, err := w.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var m message
	err = tx.QueryRow(ctx, `
		SELECT id, topic, payload FROM outbox
		WHERE processed_at IS NULL AND attempts < $1 AND available_at <= now()
		ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED`, maxAttempts).Scan(&m.ID, &m.Topic, &m.Payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}

	handleErr := w.handle(ctx, tx, m)
	metrics.Outbox(m.Topic, handleErr)
	if handleErr != nil {
		_ = tx.Rollback(ctx)
		slog.WarnContext(ctx, "outbox gagal, akan dicoba lagi", "id", m.ID, "topic", m.Topic, "err", handleErr)
		// Backoff eksponensial: 2, 4, 8 ... detik, maksimal 10 menit.
		_, err = w.db.Exec(ctx, `
			UPDATE outbox SET attempts = attempts + 1, last_error = $2,
			       available_at = now() + make_interval(secs => least(power(2, attempts + 1), 600))
			WHERE id = $1`, m.ID, handleErr.Error())
		return false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE outbox SET processed_at = now(), attempts = attempts + 1 WHERE id = $1`, m.ID); err != nil {
		return false, err
	}
	return false, tx.Commit(ctx)
}

func (w *Worker) handle(ctx context.Context, tx pgx.Tx, m message) error {
	var p struct {
		OrderID     uuid.UUID `json:"order_id"`
		PaymentType string    `json:"payment_type"`
	}
	if err := json.Unmarshal(m.Payload, &p); err != nil {
		return fmt.Errorf("payload: %w", err)
	}
	switch m.Topic {
	case "order.paid":
		return w.onOrderPaid(ctx, tx, p.OrderID, p.PaymentType)
	case "order.released":
		return w.onOrderReleased(ctx, tx, p.OrderID)
	case "order.reversed":
		return w.onOrderReversed(ctx, tx, p.OrderID)
	case "ticket.email":
		return w.onTicketEmail(ctx, tx, p.OrderID)
	case "kyc.email":
		return w.onVerificationEmail(ctx, tx, m.Payload)
	case "payout.email":
		return w.sendMail(finance.PayoutMail(ctx, tx, m.Payload, w.frontendURL))
	case "refund.email":
		return w.sendMail(finance.RefundMail(ctx, tx, m.Payload, w.frontendURL))
	default:
		slog.WarnContext(ctx, "topic outbox tidak dikenal", "topic", m.Topic)
		return nil
	}
}

type orderRow struct {
	ID, OrgID, CategoryID, BuyerID uuid.UUID
	ReservationID, Status          string
	Qty                            int
	Total, PlatformFee             int64
}

func loadOrder(ctx context.Context, tx pgx.Tx, id uuid.UUID) (orderRow, error) {
	var o orderRow
	err := tx.QueryRow(ctx, `
		SELECT id, org_id, category_id, buyer_id, reservation_id, status, qty, total, platform_fee
		FROM orders WHERE id = $1 FOR UPDATE`, id,
	).Scan(&o.ID, &o.OrgID, &o.CategoryID, &o.BuyerID, &o.ReservationID, &o.Status, &o.Qty, &o.Total, &o.PlatformFee)
	return o, err
}

// onOrderPaid: kunci slot di Redis → terbitkan tiket → catat ledger → antrekan email.
// Setiap langkah idempotent, jadi aman bila pesan diproses ulang.
func (w *Worker) onOrderPaid(ctx context.Context, tx pgx.Tx, orderID uuid.UUID, paymentType string) error {
	o, err := loadOrder(ctx, tx, orderID)
	if err != nil {
		return err
	}
	if o.Status != "paid" {
		return nil
	}
	// Pagar database SEBELUM Redis: database adalah sumber kebenaran jumlah tiket sah, Redis hanya jalur cepat.
	// Bila Redis terlalu longgar (kosong/hilang tulisan) dan kuota sudah penuh, order ini tidak boleh terbit.
	if err := ticket.CheckQuota(ctx, tx, o.ID); err != nil {
		if !errors.Is(err, ticket.ErrQuotaExceeded) {
			return err
		}
		// Kembalikan hold bila masih ada (menurunkan hitungan pembeli di Redis); stok yang terlalu longgar
		// dijepit StockReconciler karena order needs_refund tidak lagi dihitung. Aman diulang.
		if hold, found, err := w.inv.GetHold(ctx, o.CategoryID.String(), o.ReservationID); err != nil {
			return err
		} else if found {
			if _, err := w.inv.Release(ctx, o.CategoryID.String(), o.ReservationID, hold); err != nil {
				return err
			}
		}
		metrics.StockGuardRejections.Inc()
		slog.WarnContext(ctx, "pagar kuota database menolak penerbitan → perlu refund", "order_id", o.ID, "category_id", o.CategoryID)
		_, err := tx.Exec(ctx, `UPDATE orders SET status = 'needs_refund' WHERE id = $1`, o.ID)
		return err
	}
	res, err := w.inv.Confirm(ctx, o.CategoryID.String(), o.ReservationID, o.BuyerID.String(), o.Qty)
	if err != nil {
		return err
	}
	if res == checkout.ConfirmNeedsRefund {
		slog.WarnContext(ctx, "bayar terlambat & kuota habis → perlu refund", "order_id", o.ID)
		_, err := tx.Exec(ctx, `UPDATE orders SET status = 'needs_refund' WHERE id = $1`, o.ID)
		return err
	}

	n, err := ticket.IssueForOrder(ctx, tx, w.signer, o.ID)
	if err != nil {
		return fmt.Errorf("terbitkan tiket: %w", err)
	}
	j, err := ledger.OrderPaid(o.ID, o.OrgID, o.Total, o.PlatformFee, ledger.EstimatePGFee(paymentType, o.Total))
	if err != nil {
		return err
	}
	if _, err := ledger.Post(ctx, tx, j); err != nil {
		return fmt.Errorf("ledger: %w", err)
	}
	if n > 0 {
		payload, _ := json.Marshal(map[string]any{"order_id": o.ID})
		if _, err := tx.Exec(ctx, `INSERT INTO outbox (topic, payload) VALUES ('ticket.email', $1)`, payload); err != nil {
			return err
		}
	}
	slog.InfoContext(ctx, "tiket terbit", "order_id", o.ID, "jumlah", n, "confirm", res)
	return nil
}

func (w *Worker) onOrderReleased(ctx context.Context, tx pgx.Tx, orderID uuid.UUID) error {
	o, err := loadOrder(ctx, tx, orderID)
	if err != nil {
		return err
	}
	hold, found, err := w.inv.GetHold(ctx, o.CategoryID.String(), o.ReservationID)
	if err != nil || !found {
		return err
	}
	_, err = w.inv.Release(ctx, o.CategoryID.String(), o.ReservationID, hold)
	return err
}

// onOrderReversed: order & tiket sudah dibatalkan di transaksi webhook; di sini hanya mengabari pembeli.
func (w *Worker) onOrderReversed(ctx context.Context, tx pgx.Tx, orderID uuid.UUID) error {
	var name, email, eventName string
	if err := tx.QueryRow(ctx, `
		SELECT u.name, u.email, e.name FROM orders o
		JOIN users u ON u.id = o.buyer_id JOIN events e ON e.id = o.event_id
		WHERE o.id = $1`, orderID).Scan(&name, &email, &eventName); err != nil {
		return err
	}
	subject, body := notify.OrderReversedEmail(name, eventName, orderID.String()[:8], w.frontendURL+"/orders/"+orderID.String())
	return w.mailer.Send(email, subject, body)
}

func (w *Worker) onTicketEmail(ctx context.Context, tx pgx.Tx, orderID uuid.UUID) error {
	var buyerName, buyerEmail, eventName string
	if err := tx.QueryRow(ctx, `
		SELECT u.name, u.email, e.name FROM orders o
		JOIN users u ON u.id = o.buyer_id JOIN events e ON e.id = o.event_id
		WHERE o.id = $1`, orderID).Scan(&buyerName, &buyerEmail, &eventName); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		SELECT p.full_name, c.code, t.bib_number FROM tickets t
		JOIN participants p ON p.id = t.participant_id JOIN ticket_categories c ON c.id = t.category_id
		WHERE t.order_id = $1 ORDER BY t.bib_number`, orderID)
	if err != nil {
		return err
	}
	lines, err := pgx.CollectRows(rows, pgx.RowToStructByPos[notify.TicketLine])
	if err != nil {
		return err
	}
	subject, body := notify.TicketEmail(buyerName, eventName, w.frontendURL+"/tickets", lines)
	return w.mailer.Send(buyerEmail, subject, body)
}

// onVerificationEmail: kabar status verifikasi mitra ke satu owner (pesan outbox per owner).
func (w *Worker) onVerificationEmail(ctx context.Context, tx pgx.Tx, payload json.RawMessage) error {
	var p struct {
		VerificationID uuid.UUID `json:"verification_id"`
		Event          string    `json:"event"`
		UserID         uuid.UUID `json:"user_id"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return fmt.Errorf("payload: %w", err)
	}
	var email, orgName, slug string
	var reason *string
	err := tx.QueryRow(ctx, `
		SELECT u.email, o.name, o.slug, v.reject_reason FROM org_verifications v
		JOIN organizations o ON o.id = v.org_id, users u
		WHERE v.id = $1 AND u.id = $2`, p.VerificationID, p.UserID).Scan(&email, &orgName, &slug, &reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // org/akun sudah dihapus: tidak ada yang perlu dikirimi
	}
	if err != nil {
		return err
	}
	subject, body := notify.VerificationEmail(orgName, p.Event, deref(reason), w.frontendURL+"/org/"+slug+"/verifikasi")
	return w.mailer.Send(email, subject, body)
}

func (w *Worker) sendMail(m finance.Mail, ok bool, err error) error {
	if err != nil || !ok {
		return err
	}
	return w.mailer.Send(m.To, m.Subject, m.Body)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ===== Job berkala =====

// cleanupInvitations: hash token undangan berumur > 30 hari dibuang (status tetap dihitung dari kolom waktu).
func (w *Worker) cleanupInvitations(ctx context.Context) {
	if n, err := partner.CleanupInvitations(ctx, w.db); err != nil {
		slog.ErrorContext(ctx, "bersihkan undangan", "err", err)
	} else if n > 0 {
		slog.InfoContext(ctx, "token undangan lama dibuang", "jumlah", n)
	}
}

// releaseBalances: saldo tertahan → tersedia untuk order yang masa tahannya lewat (idempotent).
func (w *Worker) releaseBalances(ctx context.Context) {
	if w.finance == nil {
		return
	}
	n, amount, err := w.finance.Release(ctx, nil)
	if err != nil {
		slog.ErrorContext(ctx, "rilis saldo", "err", err)
	} else if n > 0 {
		slog.InfoContext(ctx, "saldo mitra dirilis", "order", n, "jumlah", amount)
	}
}

// runFinance: eksekusi pencairan approved, cek status yang processing, eksekusi refund approved.
// Panggilan gateway terjadi di luar transaksi; kegagalan dicatat dan diulang di putaran berikutnya.
func (w *Worker) runFinance(ctx context.Context) {
	if w.finance == nil {
		return
	}
	if err := w.finance.ExecutePayouts(ctx); err != nil {
		slog.ErrorContext(ctx, "eksekusi pencairan", "err", err)
	}
	if err := w.finance.CheckPayouts(ctx); err != nil {
		slog.ErrorContext(ctx, "cek status pencairan", "err", err)
	}
	if err := w.finance.ExecuteRefunds(ctx); err != nil {
		slog.ErrorContext(ctx, "eksekusi refund", "err", err)
	}
}

// runQueues memanggil peserta antrian virtual tiap detik. Gagal (mis. Redis sesaat putus) hanya
// dicatat; putaran berikutnya mencoba lagi.
func (w *Worker) runQueues(ctx context.Context) {
	if w.queue == nil {
		return
	}
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			var n int
			var errs []error
			metrics.Step("queue", func() { n, errs = w.queue.Tick(ctx, now) })
			for _, err := range errs {
				slog.ErrorContext(ctx, "antrian", "err", err)
			}
			if n > 0 {
				slog.DebugContext(ctx, "antrian: dipanggil", "jumlah", n)
			}
		}
	}
}

func (w *Worker) syncStock(ctx context.Context) {
	if n, err := checkout.SyncOpenEvents(ctx, w.db, w.inv); err != nil {
		slog.ErrorContext(ctx, "sinkron stok", "err", err)
	} else if n > 0 {
		slog.DebugContext(ctx, "sinkron stok", "kategori", n)
	}
}

// expireOrders menandai order pending yang lewat waktu lalu mengantrekan pengembalian slot.
// reconcilePayments menanyakan ke Midtrans status order yang belum lunas dalam 24 jam terakhir,
// selama Midtrans belum memberi status akhir. Menangkap pembayaran yang webhook-nya tidak sampai.
// "deny" bukan status akhir: pembeli bisa mencoba lagi pada order yang sama.
func (w *Worker) reconcilePayments(ctx context.Context) {
	if w.reconciler == nil {
		return
	}
	rows, err := w.db.Query(ctx, `
		SELECT o.id FROM orders o
		WHERE o.status IN ('pending', 'expired')
		  AND o.created_at > now() - interval '24 hours'
		  AND o.snap_token IS NOT NULL AND o.snap_token NOT LIKE 'mock-%'
		  AND NOT EXISTS (
		    SELECT 1 FROM payment_events pe
		    WHERE pe.order_id = o.id
		      AND pe.transaction_status IN ('settlement', 'capture', 'expire', 'cancel', 'failure'))
		ORDER BY o.created_at DESC
		LIMIT 50`)
	if err != nil {
		slog.ErrorContext(ctx, "reconcile: daftar order", "err", err)
		return
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		slog.ErrorContext(ctx, "reconcile: daftar order", "err", err)
		return
	}
	for _, id := range ids {
		if _, err := w.reconciler.Check(ctx, id.String()); err != nil {
			slog.WarnContext(ctx, "reconcile: cek status midtrans", "order_id", id, "err", err)
		}
	}
}

func (w *Worker) expireOrders(ctx context.Context) {
	expired := 0
	err := pgx.BeginFunc(ctx, w.db, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			UPDATE orders SET status = 'expired'
			WHERE status = 'pending' AND expires_at < now() - make_interval(secs => $1)
			RETURNING id`, releaseGrace.Seconds())
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, id := range ids {
			payload, _ := json.Marshal(map[string]any{"order_id": id})
			if _, err := tx.Exec(ctx, `INSERT INTO outbox (topic, payload) VALUES ('order.released', $1)`, payload); err != nil {
				return err
			}
		}
		expired = len(ids)
		return nil
	})
	if err == nil && expired > 0 {
		metrics.Orders.WithLabelValues("expired").Add(float64(expired))
		slog.InfoContext(ctx, "order kedaluwarsa", "jumlah", expired)
	}
	if err != nil {
		slog.ErrorContext(ctx, "expire orders", "err", err)
	}
}

// releaseExpiredHolds mengembalikan slot dari reservasi yang tidak pernah dijadikan order.
func (w *Worker) releaseExpiredHolds(ctx context.Context) {
	cats, err := w.inv.ActiveCategories(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "daftar kategori", "err", err)
		return
	}
	cutoff := time.Now().Add(-releaseGrace)
	released := 0
	for _, cat := range cats {
		ids, err := w.inv.ExpiredHolds(ctx, cat, cutoff, 500)
		if err != nil {
			slog.ErrorContext(ctx, "hold kedaluwarsa", "kategori", cat, "err", err)
			continue
		}
		for _, rid := range ids {
			hold, found, err := w.inv.GetHold(ctx, cat, rid)
			if err != nil || !found {
				continue
			}
			if ok, err := w.inv.Release(ctx, cat, rid, hold); err == nil && ok {
				released++
			}
		}
	}
	if released > 0 {
		slog.InfoContext(ctx, "slot dikembalikan ke stok", "jumlah", released)
	}
}
