// Package runner menyimpan profil pelari: data peserta yang diisi sekali lalu dipakai mengisi form pendaftaran.
// Nomor identitas dienkripsi (secretbox) dan hanya dikembalikan ke pemilik akunnya.
package runner

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gavinadlan/racego/backend/internal/auth"
	"github.com/gavinadlan/racego/backend/internal/httpx"
	"github.com/gavinadlan/racego/backend/internal/secretbox"
)

type Handler struct {
	db  *pgxpool.Pool
	box *secretbox.Box
}

func NewHandler(db *pgxpool.Pool, box *secretbox.Box) *Handler { return &Handler{db: db, box: box} }

// Profile: semua kolom opsional; kosong = belum diisi.
type Profile struct {
	IDNumber       string `json:"id_number"`
	BirthDate      string `json:"birth_date"` // YYYY-MM-DD
	Gender         string `json:"gender"`     // M | F
	JerseySize     string `json:"jersey_size"`
	EmergencyName  string `json:"emergency_name"`
	EmergencyPhone string `json:"emergency_phone"`
}

var jerseySizes = []string{"XS", "S", "M", "L", "XL", "XXL"}

func (p *Profile) normalize(now time.Time) httpx.Fields {
	f := httpx.Fields{}
	for _, s := range []*string{&p.IDNumber, &p.BirthDate, &p.Gender, &p.JerseySize, &p.EmergencyName, &p.EmergencyPhone} {
		*s = strings.TrimSpace(*s)
	}
	if n := len(p.IDNumber); n > 0 && (n < 6 || n > 32) { // batas yang sama dengan data peserta saat checkout
		f["id_number"] = "Nomor identitas 6 sampai 32 karakter"
	}
	if p.BirthDate != "" {
		d, err := time.Parse(time.DateOnly, p.BirthDate)
		if err != nil || d.After(now) || d.Year() < 1900 {
			f["birth_date"] = "Tanggal lahir tidak valid"
		}
	}
	if p.Gender != "" && p.Gender != "M" && p.Gender != "F" {
		f["gender"] = "Pilih laki-laki atau perempuan"
	}
	if p.JerseySize != "" && !slices.Contains(jerseySizes, p.JerseySize) {
		f["jersey_size"] = "Ukuran jersey tidak dikenal"
	}
	if utf8.RuneCountInString(p.EmergencyName) > 100 {
		f["emergency_name"] = "Maksimal 100 karakter"
	}
	if utf8.RuneCountInString(p.EmergencyPhone) > 20 {
		f["emergency_phone"] = "Maksimal 20 karakter"
	}
	return f
}

func (h *Handler) load(ctx context.Context, userID uuid.UUID) (Profile, error) {
	var p Profile
	var enc string
	err := h.db.QueryRow(ctx, `
		SELECT coalesce(id_number_enc, ''), coalesce(to_char(birth_date, 'YYYY-MM-DD'), ''), coalesce(gender, ''),
		       coalesce(jersey_size, ''), coalesce(emergency_name, ''), coalesce(emergency_phone, '')
		FROM runner_profiles WHERE user_id = $1`, userID).
		Scan(&enc, &p.BirthDate, &p.Gender, &p.JerseySize, &p.EmergencyName, &p.EmergencyPhone)
	if errors.Is(err, pgx.ErrNoRows) {
		return Profile{}, nil
	}
	if err != nil || enc == "" {
		return p, err
	}
	if p.IDNumber, err = h.box.OpenString(enc); err != nil {
		// Kunci berganti atau data rusak: profil lain tetap berguna, pengguna tinggal mengisi ulang nomornya.
		slog.ErrorContext(ctx, "nomor identitas profil pelari tidak bisa dibuka", "user_id", userID, "err", err)
		p.IDNumber = ""
	}
	return p, nil
}

func (h *Handler) reply(w http.ResponseWriter, r *http.Request, userID uuid.UUID) {
	p, err := h.load(r.Context(), userID)
	if err != nil {
		httpx.Internal(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	httpx.JSON(w, http.StatusOK, p)
}

// Get: GET /v1/me/runner-profile — selalu 200; kolom kosong bila belum pernah diisi.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	userID, _ := auth.UserID(r.Context())
	h.reply(w, r, userID)
}

// Save: PUT /v1/me/runner-profile — mengganti seluruh isian; kolom kosong = dihapus.
func (h *Handler) Save(w http.ResponseWriter, r *http.Request) {
	var p Profile
	if !httpx.Decode(w, r, &p) {
		return
	}
	if f := p.normalize(time.Now()); len(f) > 0 {
		httpx.Validation(w, f)
		return
	}
	enc := ""
	if p.IDNumber != "" {
		enc = h.box.SealString(p.IDNumber)
	}
	userID, _ := auth.UserID(r.Context())
	if _, err := h.db.Exec(r.Context(), `
		INSERT INTO runner_profiles (user_id, id_number_enc, birth_date, gender, jersey_size, emergency_name, emergency_phone)
		VALUES ($1, NULLIF($2, ''), NULLIF($3, '')::date, NULLIF($4, ''), NULLIF($5, ''), NULLIF($6, ''), NULLIF($7, ''))
		ON CONFLICT (user_id) DO UPDATE SET id_number_enc = EXCLUDED.id_number_enc, birth_date = EXCLUDED.birth_date,
		  gender = EXCLUDED.gender, jersey_size = EXCLUDED.jersey_size, emergency_name = EXCLUDED.emergency_name,
		  emergency_phone = EXCLUDED.emergency_phone, updated_at = now()`,
		userID, enc, p.BirthDate, p.Gender, p.JerseySize, p.EmergencyName, p.EmergencyPhone); err != nil {
		httpx.Internal(w, r, err)
		return
	}
	h.reply(w, r, userID)
}

// Delete: DELETE /v1/me/runner-profile — menghapus semua data profil pelari (data di order lama tidak berubah).
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	userID, _ := auth.UserID(r.Context())
	if _, err := h.db.Exec(r.Context(), `DELETE FROM runner_profiles WHERE user_id = $1`, userID); err != nil {
		httpx.Internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
