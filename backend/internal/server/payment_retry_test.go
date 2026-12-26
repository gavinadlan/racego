package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gavinadlan/racego/backend/internal/payment"
)

// scriptSnap gagal sebanyak `fail` kali, lalu membuat token; mencatat setiap permintaan.
type scriptSnap struct {
	fail int
	reqs []payment.SnapRequest
}

func (s *scriptSnap) CreateTransaction(_ context.Context, req payment.SnapRequest) (payment.SnapResult, error) {
	s.reqs = append(s.reqs, req)
	if len(s.reqs) <= s.fail {
		return payment.SnapResult{}, errors.New("snap status 503")
	}
	return payment.SnapResult{Token: "tok-" + req.OrderID, RedirectURL: "https://snap.test/" + req.OrderID}, nil
}

// Snap gagal saat order dibuat: kirim ulang dengan Idempotency-Key yang sama harus menghasilkan token
// untuk order yang SAMA, bukan order pending tanpa jalan membayar.
func TestOrderPaymentRetryAfterSnapFailure(t *testing.T) {
	e := newPortalEnv(t, true)
	snap := &scriptSnap{fail: 2}
	e.dep.Snap = snap
	e.h = NewRouter(e.dep)

	owner, buyer := e.user("owner"), e.user("pembeli")
	base := "/v1/org/" + e.createOrg(owner, "Uji Snap "+e.tag)
	now := time.Now()
	ev := e.must(e.do(owner, "POST", base+"/events", eventBody("Uji Snap", "Bogor", now.Add(-time.Hour), now.Add(24*time.Hour), cat("10K", "10", 5))), 201)
	e.must(e.do(owner, "POST", base+"/events/"+ev.body["id"].(string)+"/publish", nil), 200)
	cid := catID(ev, "10K")

	order := func() (map[string]any, string) {
		res := e.must(e.do(buyer, "POST", "/v1/categories/"+cid+"/reservations", map[string]any{"qty": 1}), 201)
		return map[string]any{"category_id": cid, "reservation_id": res.body["reservation_id"], "participants": []map[string]any{
			{"full_name": "Budi Uji", "email": "budi@uji.test", "id_number": "3170000000000001", "jersey_size": "M"}}}, res.body["reservation_id"].(string)
	}
	post := func(body map[string]any, key string) resp {
		return e.doH(buyer, "POST", "/v1/orders", body, map[string]string{"Idempotency-Key": key})
	}

	body, rid := order()
	for i := 0; i < 2; i++ { // pembuatan pertama dan satu percobaan ulang sama-sama gagal
		if r := e.must(post(body, "kunci-a"), 502); r.body["error"] == nil && r.body["code"] == nil {
			t.Fatalf("502 tanpa kode galat: %s", r.raw)
		}
	}
	ok := e.must(post(body, "kunci-a"), 200)
	id := ok.body["order_id"].(string)
	if ok.body["snap_token"] != "tok-"+id || ok.body["redirect_url"] != "https://snap.test/"+id || ok.body["mock"] != false {
		t.Fatalf("percobaan ulang tidak memberi token: %s", ok.raw)
	}
	first, last := snap.reqs[0], snap.reqs[2]
	if last.OrderID != first.OrderID || last.GrossAmount != 150000 || last.GrossAmount != first.GrossAmount ||
		len(last.Items) != 1 || last.Items[0] != first.Items[0] || last.CustomerName != first.CustomerName ||
		last.CustomerEmail != first.CustomerEmail || last.FinishURL != first.FinishURL || last.ExpiryMinutes < 1 {
		t.Fatalf("permintaan Snap ulang berbeda:\n%+v\n%+v", first, last)
	}
	// Token tersimpan: halaman order bisa membuka pembayaran, dan kirim ulang tidak membuat token baru.
	if g := e.must(e.do(buyer, "GET", "/v1/orders/"+id, nil), 200); g.body["snap_token"] != "tok-"+id {
		t.Fatalf("token tidak tersimpan: %s", g.raw)
	}
	e.must(post(body, "kunci-a"), 200)
	if len(snap.reqs) != 3 {
		t.Fatalf("Snap dipanggil %d kali, mau 3", len(snap.reqs))
	}
	var n int
	if err := e.db.QueryRow(context.Background(), `SELECT count(*) FROM orders WHERE reservation_id = $1`, rid).Scan(&n); err != nil || n != 1 {
		t.Fatalf("order untuk reservasi = %d (%v), mau 1", n, err)
	}

	// Order yang waktunya sudah habis tidak boleh mendapat token baru.
	snap.fail = len(snap.reqs) + 1
	body, rid = order()
	e.must(post(body, "kunci-b"), 502)
	if _, err := e.db.Exec(context.Background(), `UPDATE orders SET expires_at = now() - interval '1 second' WHERE reservation_id = $1`, rid); err != nil {
		t.Fatal(err)
	}
	calls := len(snap.reqs)
	if r := e.must(post(body, "kunci-b"), 200); r.body["snap_token"] != nil || len(snap.reqs) != calls {
		t.Fatalf("order kedaluwarsa mendapat token: %s", r.raw)
	}
}
