package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gavinadlan/racego/backend/internal/secretbox"
)

func TestRunnerProfile(t *testing.T) {
	e := newPortalEnv(t, true)
	box, err := secretbox.New([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	e.dep.KYCBox = box
	e.h = NewRouter(e.dep)
	a, b := e.user("pelari-a"), e.user("pelari-b")
	const path, nik = "/v1/me/runner-profile", "3170000000000001"
	full := map[string]any{"id_number": " " + nik + " ", "birth_date": "1995-06-15", "gender": "F", "jersey_size": "M", "emergency_name": "Kontak Uji", "emergency_phone": "081200000000"}

	if r := e.do(uuid.Nil, "GET", path, nil); r.code != 401 {
		t.Fatalf("tanpa login: %d", r.code)
	}
	if r := e.must(e.do(a, "GET", path, nil), 200); r.body["id_number"] != "" || r.body["birth_date"] != "" {
		t.Fatalf("profil baru harus kosong: %s", r.raw)
	}
	r := e.must(e.do(a, "PUT", path, full), 200)
	if r.body["id_number"] != nik || r.body["birth_date"] != "1995-06-15" || r.body["jersey_size"] != "M" || !strings.Contains(r.hdr.Get("Cache-Control"), "no-store") {
		t.Fatalf("simpan: %s %v", r.raw, r.hdr)
	}
	// Di database hanya ciphertext.
	var row string
	if err := e.db.QueryRow(context.Background(), `SELECT p::text FROM runner_profiles p WHERE user_id = $1`, a).Scan(&row); err != nil || strings.Contains(row, nik) || !strings.Contains(row, "v1:") {
		t.Fatalf("nomor identitas harus terenkripsi: %v", err)
	}
	if r := e.must(e.do(b, "GET", path, nil), 200); strings.Contains(r.raw, nik) {
		t.Fatal("profil bocor ke akun lain")
	}
	for field, v := range map[string]string{"id_number": "123", "birth_date": "2999-01-01", "gender": "X", "jersey_size": "JUMBO", "emergency_phone": strings.Repeat("0", 21)} {
		bad := map[string]any{}
		for k, x := range full {
			bad[k] = x
		}
		bad[field] = v
		if r := e.do(a, "PUT", path, bad); r.code != 422 || r.field(field) == "" {
			t.Fatalf("%s=%q harus ditolak: %d %s", field, v, r.code, r.raw)
		}
	}
	// Kunci enkripsi berganti: kolom lain tetap terbaca, bukan galat 500.
	e.dep.KYCBox, _ = secretbox.New([]byte(strings.Repeat("z", 32)))
	e.h = NewRouter(e.dep)
	if r := e.must(e.do(a, "GET", path, nil), 200); r.body["id_number"] != "" || r.body["jersey_size"] != "M" {
		t.Fatalf("kunci berganti: %s", r.raw)
	}
	// Mengosongkan kolom menghapus isinya.
	if r := e.must(e.do(a, "PUT", path, map[string]any{"jersey_size": "L"}), 200); r.body["emergency_name"] != "" || r.body["jersey_size"] != "L" {
		t.Fatalf("ganti seluruh isian: %s", r.raw)
	}
	e.must(e.do(a, "DELETE", path, nil), 204)
	if r := e.must(e.do(a, "GET", path, nil), 200); r.body["jersey_size"] != "" {
		t.Fatalf("setelah dihapus: %s", r.raw)
	}
}

func TestMyOrdersAndPay(t *testing.T) {
	e := newPortalEnv(t, true)
	snap := &scriptSnap{fail: 2}
	e.dep.Snap = snap
	e.h = NewRouter(e.dep)
	owner, buyer, other := e.user("owner"), e.user("pembeli"), e.user("orang-lain")
	base := "/v1/org/" + e.createOrg(owner, "Uji Pesanan "+e.tag)
	now := time.Now()
	ev := e.must(e.do(owner, "POST", base+"/events", eventBody("Uji Pesanan", "Bogor", now.Add(-time.Hour), now.Add(24*time.Hour), cat("10K", "10", 5))), 201)
	e.must(e.do(owner, "POST", base+"/events/"+ev.body["id"].(string)+"/publish", nil), 200)
	cid := catID(ev, "10K")
	if r := e.must(e.do(buyer, "GET", "/v1/me/orders", nil), 200); len(r.body["orders"].([]any)) != 0 {
		t.Fatalf("pesanan awal: %s", r.raw)
	}
	res := e.must(e.do(buyer, "POST", "/v1/categories/"+cid+"/reservations", map[string]any{"qty": 1}), 201)
	// Snap gagal: form tertutup, pembeli hanya punya daftar pesanan.
	e.must(e.doH(buyer, "POST", "/v1/orders", map[string]any{"category_id": cid, "reservation_id": res.body["reservation_id"], "participants": []map[string]any{
		{"full_name": "Budi Uji", "email": "budi@uji.test", "id_number": "3170000000000001", "jersey_size": "M"}}}, map[string]string{"Idempotency-Key": "k"}), 502)

	list := e.must(e.do(buyer, "GET", "/v1/me/orders", nil), 200)
	o := list.body["orders"].([]any)[0].(map[string]any)
	id := o["order_id"].(string)
	if o["status"] != "pending" || o["event_name"] != "Uji Pesanan" || o["category_code"] != "10K" || o["total"] != float64(150000) || strings.Contains(list.raw, "3170000000000001") {
		t.Fatalf("daftar: %s", list.raw)
	}
	if r := e.must(e.do(other, "GET", "/v1/me/orders", nil), 200); len(r.body["orders"].([]any)) != 0 {
		t.Fatal("pesanan bocor ke akun lain")
	}
	if r := e.do(other, "POST", "/v1/orders/"+id+"/pay", nil); r.code != 404 {
		t.Fatalf("akun lain membayar: %d", r.code)
	}
	e.must(e.do(buyer, "POST", "/v1/orders/"+id+"/pay", nil), 502)
	for range 2 {
		if r := e.must(e.do(buyer, "POST", "/v1/orders/"+id+"/pay", nil), 200); r.body["snap_token"] != "tok-"+id {
			t.Fatalf("token: %s", r.raw)
		}
	}
	if len(snap.reqs) != 3 {
		t.Fatalf("Snap dipanggil %d kali, mau 3", len(snap.reqs))
	}
	// Waktu habis, worker belum jalan: tampil expired dan tidak bisa dibayar.
	if _, err := e.db.Exec(context.Background(), `UPDATE orders SET expires_at = now() - interval '1 second' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if r := e.must(e.do(buyer, "GET", "/v1/me/orders", nil), 200); r.body["orders"].([]any)[0].(map[string]any)["status"] != "expired" {
		t.Fatalf("status waktu habis: %s", r.raw)
	}
	if r := e.do(buyer, "POST", "/v1/orders/"+id+"/pay", nil); r.code != 409 || r.body["error"] != "order_not_payable" {
		t.Fatalf("bayar setelah habis: %d %s", r.code, r.raw)
	}
}
