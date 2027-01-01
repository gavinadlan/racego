package checkout

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/gavinadlan/racego/backend/internal/auth"
	"github.com/gavinadlan/racego/backend/internal/httpx"
)

const myOrdersLimit = 100 // pesanan terbaru; cukup untuk satu akun tanpa halaman

type MyOrder struct {
	OrderID       uuid.UUID `json:"order_id"`
	Status        string    `json:"status"`
	Total         int64     `json:"total"`
	Qty           int       `json:"qty"`
	TicketsIssued int       `json:"tickets_issued"`
	CreatedAt     time.Time `json:"created_at"`
	ExpiresAt     time.Time `json:"expires_at"`
	EventID       uuid.UUID `json:"event_id"`
	EventName     string    `json:"event_name"`
	RaceDate      time.Time `json:"race_date"`
	CategoryCode  string    `json:"category_code"`
	OrgName       string    `json:"org_name"`
}

// MyOrders: GET /v1/me/orders — pesanan milik user yang login, terbaru dulu. Tanpa data peserta.
// Order pending yang waktunya sudah habis dilaporkan expired walau worker belum menandainya.
func (h *Handler) MyOrders(w http.ResponseWriter, r *http.Request) {
	userID, _ := auth.UserID(r.Context())
	rows, err := h.db.Query(r.Context(), `
		SELECT o.id, CASE WHEN o.status = 'pending' AND o.expires_at <= now() THEN 'expired' ELSE o.status END,
		       o.total, o.qty, (SELECT count(*) FROM tickets t WHERE t.order_id = o.id)::int, o.created_at, o.expires_at,
		       e.id, e.name, e.race_date, c.code, g.name
		FROM orders o
		JOIN events e ON e.id = o.event_id
		JOIN ticket_categories c ON c.id = o.category_id
		JOIN organizations g ON g.id = o.org_id
		WHERE o.buyer_id = $1
		ORDER BY o.created_at DESC, o.id LIMIT $2`, userID, myOrdersLimit)
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[MyOrder])
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	if list == nil {
		list = []MyOrder{}
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"orders": list})
}

// PayOrder: POST /v1/orders/{orderID}/pay — hanya pemilik. Mengembalikan order beserta token Snap;
// token dibuat bila belum ada. Aman diulang: order yang sudah punya token tidak memanggil Snap lagi.
func (h *Handler) PayOrder(w http.ResponseWriter, r *http.Request) {
	userID, _ := auth.UserID(r.Context())
	orderID, err := uuid.Parse(chi.URLParam(r, "orderID"))
	if err != nil {
		httpx.Error(w, http.StatusNotFound, "order_not_found", "Order tidak ditemukan")
		return
	}
	o, ok, err := h.findOrder(r.Context(), `id = $1 AND buyer_id = $2`, orderID, userID)
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	if !ok {
		httpx.Error(w, http.StatusNotFound, "order_not_found", "Order tidak ditemukan")
		return
	}
	if o.Status != "pending" || !time.Now().Before(o.ExpiresAt) {
		httpx.Error(w, http.StatusConflict, "order_not_payable", "Order ini sudah tidak bisa dibayar")
		return
	}
	if h.ensurePayment(w, r, &o) {
		httpx.JSON(w, http.StatusOK, o)
	}
}
