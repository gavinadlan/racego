-- Profil pelari mulai dipakai: nomor identitas disimpan terenkripsi (secretbox, kunci KYC_ENC_KEY).
-- Kolom teks polos lama belum pernah ditulis aplikasi (hanya data seed), jadi langsung dibuang.
ALTER TABLE runner_profiles
    DROP COLUMN id_number,
    ADD COLUMN id_number_enc text;

-- Daftar pesanan pembeli, terbaru dulu.
CREATE INDEX orders_buyer_idx ON orders (buyer_id, created_at DESC);
