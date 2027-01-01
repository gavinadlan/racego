// Package server merangkai semua modul menjadi satu router HTTP.
package server

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/gavinadlan/racego/backend/internal/auth"
	"github.com/gavinadlan/racego/backend/internal/checkout"
	"github.com/gavinadlan/racego/backend/internal/config"
	"github.com/gavinadlan/racego/backend/internal/draw"
	"github.com/gavinadlan/racego/backend/internal/event"
	"github.com/gavinadlan/racego/backend/internal/finance"
	"github.com/gavinadlan/racego/backend/internal/httpx"
	"github.com/gavinadlan/racego/backend/internal/kyc"
	"github.com/gavinadlan/racego/backend/internal/metrics"
	"github.com/gavinadlan/racego/backend/internal/notify"
	"github.com/gavinadlan/racego/backend/internal/participant"
	"github.com/gavinadlan/racego/backend/internal/partner"
	"github.com/gavinadlan/racego/backend/internal/payment"
	"github.com/gavinadlan/racego/backend/internal/queue"
	"github.com/gavinadlan/racego/backend/internal/runner"
	"github.com/gavinadlan/racego/backend/internal/secretbox"
	"github.com/gavinadlan/racego/backend/internal/tenant"
	"github.com/gavinadlan/racego/backend/internal/ticket"
	"github.com/gavinadlan/racego/backend/internal/turnstile"
	"github.com/gavinadlan/racego/backend/internal/upload"
)

type Deps struct {
	Cfg    config.Config
	DB     *pgxpool.Pool
	Redis  *redis.Client
	Inv    *checkout.Inventory
	Snap   payment.SnapClient
	Signer *ticket.Signer
	Mailer *notify.Mailer
	Queue  *queue.Queue
	KYCBox *secretbox.Box // kunci enkripsi dokumen & data sensitif verifikasi mitra
	// Finance: keuangan mitra (pencairan, refund, laporan). nil = dibuat dari Cfg (DISBURSE_MODE).
	Finance *finance.Service
	// DrawSource: sumber acak undian. Hanya untuk tes; nil = crypto/rand (satu-satunya jalur produksi).
	DrawSource draw.Source
	// Turnstile: verifier anti-bot. nil = dibuat dari Cfg.Turnstile (kunci kosong = mati).
	Turnstile *turnstile.Verifier
}

func NewRouter(d Deps) http.Handler {
	events := event.NewHandler(d.DB, d.Inv, time.Duration(d.Cfg.Queue.LobbyMinutes)*time.Minute)
	co := checkout.NewHandler(d.DB, d.Inv, d.Snap, d.Cfg.ReservationTTL, d.Cfg.FrontendURL)
	if d.Queue != nil { // tanpa Queue, event ber-antrian selalu ditolak (403 queue_required)
		co.SetQueue(d.Queue)
	}
	waiting := queue.NewHandler(d.DB, d.Queue)
	// Turnstile (anti-bot): kunci kosong = mati, permintaan lolos tanpa token seperti sebelumnya.
	captcha := d.Turnstile
	if captcha == nil {
		captcha = turnstile.New(d.Cfg.Turnstile.SecretKey, d.Cfg.Turnstile.VerifyURL)
	}
	waiting.SetTurnstile(captcha)
	pay := payment.NewProcessor(d.DB, d.Cfg.SigningKey())
	if !d.Cfg.MidtransMock() {
		co.SetRefresher(payment.NewReconciler(pay, d.Cfg.MidtransServerKey, d.Cfg.MidtransIsProduction))
	}
	tickets := ticket.NewHandler(d.DB, d.Signer)
	tickets.SetOffline(d.Redis, d.Cfg.ScanManifestTTL)
	sessions := auth.NewSessionStore(d.DB)
	authH := auth.NewHandler(d.DB, auth.NewOTPStore(d.Redis), sessions, d.Mailer, d.Cfg.IsDev())
	authH.SetTurnstile(captcha)
	portal := partner.NewHandler(d.DB, d.Inv, d.Cfg.AutoVerifyOrgs)
	invites := partner.NewInvitations(d.DB, d.Redis, d.Mailer, d.Cfg.FrontendURL)
	uploads := upload.NewHandler(upload.Disk{Dir: d.Cfg.UploadDir})
	verif := kyc.NewHandler(d.DB, d.Redis, d.KYCBox, d.Cfg.KYCDir, d.Cfg.AutoVerifyOrgs)
	people := participant.NewHandler(d.DB, d.Redis)
	runners := runner.NewHandler(d.DB, d.KYCBox)
	draws := draw.NewHandler(d.DB)
	if d.DrawSource != nil { // hanya tes yang mengisi ini; produksi selalu crypto/rand
		draws.WithSource(d.DrawSource)
	}
	fin := d.Finance
	if fin == nil {
		fin = finance.FromConfig(d.DB, d.KYCBox, d.Cfg)
	}

	r := chi.NewRouter()
	r.Use(metrics.HTTP, middleware.RequestID, realIP(d.Cfg.TrustedProxyHops), middleware.Recoverer)
	r.Use(middleware.Timeout(15 * time.Second))
	r.Use(cors(d.Cfg.FrontendURL))
	r.Use(auth.Middleware(sessions.Lookup, d.Cfg.FrontendURL, d.Cfg.IsDev()))

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := d.DB.Ping(r.Context()); err != nil {
			httpx.Error(w, http.StatusServiceUnavailable, "db_down", err.Error())
			return
		}
		if err := d.Redis.Ping(r.Context()).Err(); err != nil {
			httpx.Error(w, http.StatusServiceUnavailable, "redis_down", err.Error())
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]any{"status": "ok", "env": d.Cfg.Env, "midtrans_mock": d.Cfg.MidtransMock()})
	})

	r.Get("/uploads/{name}", uploads.Serve)

	r.Route("/v1", func(r chi.Router) {
		// Publik
		r.Get("/events", events.List)
		r.Get("/events/filters", events.Filters)
		r.Get("/events/{eventID}", events.Get)
		r.Get("/organizers", events.Organizers)
		r.Get("/organizers/{slug}", events.Organizer)
		// Hasil undian publik: 404 kecuali penyelenggara mengaktifkan draw_public; hanya BIB + nama depan + kategori.
		r.Get("/events/{eventID}/draw-results", draws.PublicResults)
		r.Get("/qr/public-key", tickets.PublicKey)
		r.Post("/webhooks/midtrans", pay.WebhookHandler)
		r.Post("/auth/otp/request", authH.RequestOTP)
		r.Post("/auth/otp/verify", authH.VerifyOTP)
		r.Post("/auth/logout", authH.Logout)
		r.Get("/auth/session", authH.Session)
		// Undangan anggota tim: lihat publik (token), terima wajib login dengan email yang sama.
		r.Get("/invitations/{token}", invites.Show)
		r.With(auth.Require).Post("/invitations/{token}/accept", invites.Accept)

		// Pelari (wajib login)
		r.Group(func(r chi.Router) {
			r.Use(auth.Require)
			r.Get("/me", authH.Me)
			r.Patch("/me", authH.UpdateMe)
			r.Get("/me/runner-profile", runners.Get)
			r.Put("/me/runner-profile", runners.Save)
			r.Delete("/me/runner-profile", runners.Delete)
			r.Get("/me/orders", co.MyOrders)
			r.Get("/me/tickets", tickets.MyTickets)
			r.Post("/categories/{categoryID}/reservations", co.Reserve)
			r.Post("/orders", co.CreateOrder)
			r.Get("/orders/{orderID}", co.GetOrder)
			r.Post("/orders/{orderID}/pay", co.PayOrder)
			r.Post("/events/{eventID}/queue", waiting.Join)
			r.Get("/events/{eventID}/queue/me", waiting.Status)
			r.Delete("/events/{eventID}/queue/me", waiting.Leave)
			r.Post("/orgs", portal.CreateOrg)
			r.Get("/orgs/slug-check", portal.SlugCheck)
		})

		// Mitra (multi-tenant): setiap route di sini sudah terfilter ke satu org_id
		r.Route("/org/{org}", func(r chi.Router) {
			anyMember := tenant.RequireRole(d.DB, tenant.RoleOwner, tenant.RoleAdmin, tenant.RoleFinance, tenant.RoleRPCStaff)
			editors := tenant.RequireRole(d.DB, tenant.RoleOwner, tenant.RoleAdmin)
			ownerOnly := tenant.RequireRole(d.DB, tenant.RoleOwner)

			r.With(anyMember).Get("/events", events.OrgEvents)
			r.With(anyMember).Get("/profile", portal.GetProfile)
			r.With(anyMember).Get("/events/{eventID}", portal.GetEvent)
			r.With(tenant.RequireRole(d.DB, tenant.RoleOwner, tenant.RoleAdmin, tenant.RoleFinance)).
				Get("/events/{eventID}/queue", waiting.OrgSummary)
			r.Group(func(r chi.Router) {
				r.Use(tenant.RequireRole(d.DB, tenant.RoleOwner, tenant.RoleAdmin, tenant.RoleRPCStaff))
				r.Post("/events/{eventID}/scan", tickets.Scan)
				// Absen hari-H (terpisah dari pengambilan race pack); jendela waktu dicek di handler.
				r.Post("/events/{eventID}/attend", tickets.Attend)
				r.Get("/events/{eventID}/attendance/settings", tickets.AttendanceSettings)
				r.Get("/events/{eventID}/tickets", tickets.EventTickets)
				// Scanner offline: daftar tiket minimal untuk verifikasi lokal + sinkron antrean perangkat.
				r.Get("/events/{eventID}/scan-manifest", tickets.Manifest)
				r.Post("/events/{eventID}/scan/batch", tickets.Batch)
				// Ringkasan peserta tanpa data pribadi (jumlah per kategori/jersey/status): juga untuk staf RPC.
				r.Get("/events/{eventID}/participants/summary", people.Summary)
			})
			// Daftar & unduhan peserta (data pribadi): hanya owner & admin.
			r.With(editors).Post("/events/{eventID}/attend/cancel", tickets.CancelAttend)
			r.With(editors).Put("/events/{eventID}/attendance/settings", tickets.SetAttendanceSettings)
			// Undian doorprize: owner/admin mengelola dan mengundi; rpc_staff hanya membaca; finance ditolak.
			readers := tenant.RequireRole(d.DB, tenant.RoleOwner, tenant.RoleAdmin, tenant.RoleRPCStaff)
			r.With(readers).Get("/events/{eventID}/draw/settings", draws.Settings)
			r.With(readers).Get("/events/{eventID}/draw/prizes", draws.Prizes)
			r.With(readers).Get("/events/{eventID}/draw/winners", draws.Winners)
			r.With(editors).Put("/events/{eventID}/draw/settings", draws.SetSettings)
			r.With(editors).Post("/events/{eventID}/draw/prizes", draws.CreatePrize)
			r.With(editors).Put("/events/{eventID}/draw/prizes/{prizeID}", draws.UpdatePrize)
			r.With(editors).Delete("/events/{eventID}/draw/prizes/{prizeID}", draws.DeletePrize)
			r.With(editors).Get("/events/{eventID}/draw/pool", draws.Pool)
			r.With(editors).Post("/events/{eventID}/draw/prizes/{prizeID}/draw", draws.Draw)
			r.With(editors).Post("/events/{eventID}/draw/winners/{winnerID}/claim", draws.Claim)
			r.With(editors).Post("/events/{eventID}/draw/winners/{winnerID}/forfeit", draws.Forfeit)
			r.With(editors).Get("/events/{eventID}/draw/results.csv", draws.CSV)
			r.With(editors).Get("/events/{eventID}/participants", people.List)
			r.With(editors).Get("/events/{eventID}/participants.csv", people.CSV)
			r.Group(func(r chi.Router) {
				r.Use(editors)
				// Undangan: owner mengundang admin/finance/rpc_staff, admin hanya rpc_staff (dicek di handler).
				r.Get("/invitations", invites.List)
				r.Post("/invitations", invites.Create)
				r.Post("/invitations/{id}/resend", invites.Resend)
				r.Delete("/invitations/{id}", invites.Revoke)
				r.Patch("/profile", portal.UpdateProfile)
				r.Post("/uploads", uploads.Upload)
				r.Post("/events", portal.CreateEvent)
				r.Patch("/events/{eventID}", portal.UpdateEvent)
				r.Post("/events/{eventID}/publish", portal.Publish)
				r.Post("/events/{eventID}/unpublish", portal.Unpublish)
				r.Post("/events/{eventID}/close", portal.Close)
				r.Post("/events/{eventID}/categories", portal.CreateCategory)
				r.Patch("/events/{eventID}/categories/{categoryID}", portal.UpdateCategory)
				r.Delete("/events/{eventID}/categories/{categoryID}", portal.DeleteCategory)
			})
			// Keuangan: hanya owner & finance (admin dan rpc_staff ditolak).
			r.Group(func(r chi.Router) {
				r.Use(tenant.RequireRole(d.DB, tenant.RoleOwner, tenant.RoleFinance))
				r.Get("/finance/summary", fin.Summary)
				r.Get("/finance/ledger", fin.Ledger)
				r.Get("/payouts", fin.OrgPayouts)
				r.Post("/payouts", fin.RequestPayout)
				r.Get("/orders", fin.OrgOrders)
				r.Post("/orders/{id}/refund", fin.RequestRefund)
				r.Get("/refunds", fin.OrgRefunds)
				r.Get("/reports/sales", fin.SalesSummary)
				r.Get("/reports/sales.csv", fin.SalesCSV)
				r.Get("/reports/ledger.csv", fin.LedgerCSV)
			})
			r.Group(func(r chi.Router) {
				r.Use(ownerOnly)
				r.Delete("/events/{eventID}", portal.DeleteEvent)
				r.Get("/members", portal.ListMembers)
				r.Patch("/members/{userID}", portal.UpdateMember)
				r.Delete("/members/{userID}", portal.RemoveMember)
				r.Get("/verification", verif.Get)
				r.Put("/verification", verif.Save)
				r.Post("/verification/documents", verif.Upload)
				r.Get("/verification/documents/{kind}", verif.Document)
				r.Delete("/verification/documents/{kind}", verif.DeleteDocument)
				r.Post("/verification/submit", verif.Submit)
				r.Post("/verification/reopen", verif.Reopen)
			})
		})

		// Super admin platform: selain super admin dibalas 404 (keberadaan halaman tidak bocor).
		r.Route("/admin", func(r chi.Router) {
			r.Use(auth.Require, kyc.RequireSuperAdmin(d.DB))
			r.Get("/verifications", verif.AdminList)
			r.Get("/verifications/{id}", verif.AdminGet)
			r.Post("/verifications/{id}/reveal", verif.AdminReveal)
			r.Get("/verifications/{id}/documents/{kind}", verif.AdminDocument)
			r.Post("/verifications/{id}/approve", verif.AdminApprove)
			r.Post("/verifications/{id}/reject", verif.AdminReject)
			r.Get("/payouts", fin.AdminPayouts)
			r.Get("/payouts/{id}", fin.AdminPayout)
			r.Post("/payouts/{id}/reveal", fin.AdminRevealAccount)
			r.Post("/payouts/{id}/approve", fin.AdminApprovePayout)
			r.Post("/payouts/{id}/reject", fin.AdminRejectPayout)
			r.Get("/refunds", fin.AdminRefunds)
			r.Post("/refunds", fin.AdminCreateRefund)
			r.Post("/refunds/{id}/approve", fin.AdminApproveRefund)
			r.Post("/refunds/{id}/reject", fin.AdminRejectRefund)
			r.Post("/refunds/{id}/mark-done", fin.AdminMarkRefundDone)
			r.Get("/finance/overview", fin.AdminOverview)
			r.Get("/ledger/check", fin.AdminLedgerCheck)
		})

		// Simulasi pembayaran tanpa Midtrans: development, atau mode mock (MIDTRANS_SERVER_KEY kosong,
		// mis. demo). Di mode mock kunci tanda tangan webhook sudah publik, jadi rute ini tidak menambah celah.
		if d.Cfg.IsDev() || d.Cfg.MidtransMock() {
			r.With(auth.Require).Post("/dev/orders/{orderID}/simulate", pay.SimulateHandler)
		}
	})
	return r
}

func cors(origin string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Vary", "Origin")
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Idempotency-Key, X-User-ID, X-Queue-Pass")
			// Nama berkas unduhan CSV dibaca frontend dari header ini (development: beda origin).
			h.Set("Access-Control-Expose-Headers", "Content-Disposition")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
