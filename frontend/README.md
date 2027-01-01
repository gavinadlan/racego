# RaceGo — Frontend (Next.js)

Next.js 16 (App Router) + TypeScript + Tailwind CSS v4. Semua halaman memanggil API Go di `NEXT_PUBLIC_API_URL`.

```bash
npm install
npm run dev      # http://localhost:3000  (backend harus jalan di :8080)
npm run lint
npm run build
```

## Halaman

| Route | Isi |
| --- | --- |
| `/` | Beranda: pencarian (kota, bulan, jarak), flag-off terdekat dengan hitung mundur, pendaftaran dibuka, segera dibuka, kalender, cara daftar, ajakan untuk penyelenggara, arsip, daftar penyelenggara |
| `/kalender` | Kalender bulanan atau daftar per bulan, filter kota & jarak, arsip (`?view=daftar&arsip=1`) |
| `/penyelenggara` | Direktori penyelenggara |
| `/penyelenggara/[slug]` | Profil penyelenggara: deskripsi, statistik, race mendatang, arsip |
| `/untuk-penyelenggara` | Halaman penawaran untuk calon mitra |
| `/events/[eventId]` | Detail event, hitung mundur, pilih kategori → reservasi slot (timer) → isi data peserta → bayar |
| `/orders/[orderId]` | Status order (polling); di mode mock ada tombol simulasi bayar |
| `/masuk` | Masuk/daftar dengan email + kode 6 digit; `?next=/path` (hanya path relatif) untuk kembali setelah login |
| `/akun` | Profil (nama, no. HP), profil pelari (isian otomatis pendaftaran), peran mitra, keluar; `?baru=1&next=…` = "Lengkapi profil" setelah daftar |
| `/tickets` | Tiket saya: tiket berbentuk BIB dengan QR |
| `/pesanan` | Pesanan saya: status, sisa waktu bayar, tautan lanjut bayar atau lihat tiket |
| `/daftar-mitra` | Daftarkan penyelenggara (login wajib): nama, alamat/slug dengan cek ketersediaan, kota, profil |
| `/org/[org]` | Dashboard mitra, tab **Event**: status (Draft/Terbit/Ditutup), penjualan, progres race pack, Buat/Edit (owner/admin), scanner. `?baru=1` = banner setelah mendaftar |
| `/org/[org]/tim` | Tab **Tim** (owner & admin): undang anggota via email, undangan tertunda (kirim ulang/cabut); owner juga ubah peran & hapus anggota |
| `/undangan/[token]` | Halaman penerima undangan: ringkasan, masuk dengan email yang sama, terima |
| `/org/[org]/verifikasi` | Tab **Verifikasi** (owner; peran lain melihat status): stepper 4 langkah (jenis & identitas, dokumen dengan unggah/progres/pratinjau, rekening, tinjau & kirim + persetujuan), simpan otomatis saat pindah langkah, peringatan bila meninggalkan halaman. Banner status (belum diajukan / menunggu / ditolak + Ajukan ulang / lencana Terverifikasi) tampil di semua tab dashboard |
| `/admin` | Super admin: antrean verifikasi (Menunggu/Disetujui/Ditolak + jumlah), cari nama org. Selain super admin melihat 404 |
| `/admin/verifikasi/[id]` | Detail pengajuan: data tersamar + "Tampilkan" (tercatat), penanda kecocokan nama rekening, pratinjau dokumen di halaman, anggota, riwayat, daftar periksa, dialog Setujui/Tolak (alasan + penghitung) |
| `/org/[org]/profil` | Tab **Profil**: deskripsi, kota, instagram, situs, warna, logo (slug tidak bisa diubah) |
| `/org/[org]/events/new`, `/org/[org]/events/[eventId]/edit` | Form event (`components/event-form.tsx`): informasi, poster, penjualan (WIB), tabel kategori (jadi kartu di HP), pratinjau kartu BIB, Simpan draft / Terbitkan / Tutup penjualan / Hapus draft dengan dialog konfirmasi |
| `/org/[org]/events/[eventId]/scan` | Scanner race pack + mode Absen hari-H (kamera via `@zxing/browser`, input manual, pencarian nama/BIB) + mode offline (`lib/offline-store.ts` IndexedDB, `lib/qr-verify.ts` WebCrypto Ed25519, `lib/offline-scanner.ts` antrean & sinkron). Tidak bisa dimuat ulang saat offline (lihat docs/05) |
| `/org/[org]/events/[eventId]/peserta` | Peserta: ringkasan (kategori, ukuran jersey, status tiket); owner/admin juga tabel berpaginasi + cari/filter + Unduh CSV. Staf RPC hanya ringkasan |
| `/org/[org]/events/[eventId]/undian` | Undian doorprize (`components/draw.tsx`): pengaturan kelayakan, jendela absen hari-H, hadiah, kolam, pemenang (Diterima/Tidak hadir), CSV. Tombol **Layar panggung** (`draw-stage.tsx`): reel BIB 4–6 detik dari hasil server, kunci idempoten per klik, hormati `prefers-reduced-motion`. Owner/admin kelola; staf RPC baca |
| `/events/[eventId]/hasil-undian` | Hasil undian publik (BIB + nama depan + kategori), `noindex`, 404 bila `draw_public` mati |

## Bahasa visual

Diambil dari race day, bukan template:

- **Motif BIB**: kartu event dan tiket berbentuk nomor dada — pita warna penyelenggara, tanggal/nomor besar, garis sobek, lubang peniti di empat sudut (`components/bib.tsx`).
- **Warna** (`app/globals.css`): putih kertas BIB `#F7F8F5`, aspal `#23272E`, oranye rompi marshal `#FF5B23` (aksen & tombol utama), hijau `#1F8A5B` untuk status dibuka. Setiap penyelenggara punya `theme_color`; warna teks di atasnya dipilih otomatis (`textOn`).
- **Huruf**: Big Shoulders Display (angka & judul, condensed seperti nomor dada) + Instrument Sans (teks), dipasang dari npm (`@fontsource-variable/*`) sehingga tidak bergantung pada Google Fonts saat build.
- Gerak hanya untuk informasi waktu: hitung mundur (flag-off, lobi antrian, masa giliran) dan bilah progres antrian; tidak ada animasi masuk per section.

## Struktur

```
src/
  app/          route (page.tsx tipis, membungkus komponen klien dengan <Suspense>)
  components/   UI & logika halaman (client components)
  lib/          api.ts (klien API + tipe), use-api.ts, snap.ts (Midtrans), format.ts
```

## Catatan

- **Login**: email + kode OTP; sesi berupa cookie HttpOnly dari backend, jadi `apiFetch` selalu memakai `credentials: "include"`. `components/session.tsx` (`useSession()`: `ready`, `userId`, `me`, `refresh`, `logout`) membaca `GET /v1/auth/session` (selalu 200, `me: null` bila belum masuk).
- **Akun contoh (dev)**: pemilih di header hanya muncul bila `NEXT_PUBLIC_DEV_LOGIN=true`; identitas dikirim lewat header `X-User-ID` yang hanya diterima backend saat `APP_ENV=development`. Set `false`/hapus saat deploy.
- **Kamera scanner** butuh HTTPS atau `localhost`. Untuk mencoba dari HP di jaringan yang sama, pakai tunnel HTTPS (mis. `cloudflared tunnel --url http://localhost:3000`).
- `cacheComponents` aktif (bawaan Next 16): komponen yang membaca `useParams`/`useSearchParams` dibungkus `<Suspense>` di `page.tsx`.
- Baca `AGENTS.md` sebelum memakai AI coding agent — API Next 16 berbeda dari versi lama.
- **Gambar unggahan** (poster, logo) dirender lewat `UploadedImage` (`components/ui-client.tsx`) dengan `API_URL + url`. Ukuran kotak ditentukan pemanggil, jadi gambar yang gagal dimuat tidak menggeser tata letak (fallback inisial/warna tema).
- **Peran mitra** dibaca dari `me.orgs` (`roleIn`, `canEdit` di `lib/api.ts`); tombol yang butuh peran owner/admin disembunyikan untuk staf, server tetap memeriksa ulang.
- **Antrian virtual** (`components/waiting-room.tsx`): kartu di halaman event ber-antrian. Polling mengikuti `poll_after_ms` dari server (tetap jalan saat tab tersembunyi, karena polling = tanda hidup), hitung mundur dikoreksi `server_time`, pass disimpan per event di `sessionStorage` dan dikirim sebagai `X-Queue-Pass` saat Daftar. Pembaca layar hanya diberi tahu saat status berubah atau posisi bergeser ≥ 10.
- **Tiket setelah bayar**: halaman order polling sampai `tickets_issued == qty`; `/tickets?order=<id>` polling `me/tickets` tiap 2 detik (maks 60 detik) sampai tiket order itu muncul.
- **Verifikasi mitra** (`components/verification.tsx`, `components/admin.tsx`): matriks dokumen & daftar bank datang dari API (`requirements`), tidak diduplikasi di frontend. NIK/rekening/NPWP tersimpan tidak pernah dikirim balik; kolom kosong = tidak diubah. Unggah dokumen memakai XHR (`uploadKycDocument`) demi progres. Pratinjau memakai URL API langsung dengan cookie sesi (pemilih akun contoh tidak bisa), PDF di `<iframe>` **tanpa** atribut `sandbox` karena Chrome memblokir PDF di iframe ber-sandbox; penguncinya header `Content-Security-Policy: sandbox` dari server. Halaman admin memanggil `notFound()` bila `me.is_super_admin` false.
- **Dialog + navigasi**: halaman sebelumnya tetap terpasang tersembunyi (`<Activity>`), jadi `<dialog>` modal yang masih terbuka ikut memblokir halaman baru. Semua modal memakai `ConfirmDialog` (`components/ui-client.tsx`): cleanup `useLayoutEffect` menutup `<dialog>` dan memanggil `onClose` saat halaman disembunyikan/dibongkar, jadi tautan/`router.push` dari dalam dialog aman dan dialog tidak terbuka lagi saat back. Latar terkunci lewat CSS `html:has(dialog:modal)`; Esc dan pengembalian fokus dari `<dialog>` bawaan browser.
- **Peserta** (`components/participants.tsx`, `/org/[org]/events/[eventId]/peserta`): owner/admin melihat tabel (layar lebar) atau kartu (HP), cari/filter, dan **Unduh CSV** (`downloadFile`, nama berkas dari `Content-Disposition`); staf RPC hanya ringkasan.
- **Turnstile** (`components/turnstile.tsx`, `useTurnstile()`): hanya aktif bila `NEXT_PUBLIC_TURNSTILE_SITE_KEY` diisi; kosong = tidak ada skrip Cloudflare yang dimuat. Dipakai di form Masuk (termasuk kirim ulang) dan tombol Masuk antrian. Token sekali pakai: widget di-reset (remount lewat `key`) setelah setiap pengiriman. Uji browser tanpa Cloudflare: stub `api.js` lewat `page.route` + `TURNSTILE_VERIFY_URL` ke server siteverify palsu.
- **Uji browser**: Next 16 menyimpan halaman sebelumnya tersembunyi di DOM (`<Activity>`), jadi locator Playwright perlu `.filter({ visible: true })` setelah navigasi di sisi klien.
