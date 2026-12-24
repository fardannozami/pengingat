# Pengingat

Bot Telegram untuk hal yang jatuh tempo: SIM tiap 5 tahun, listrik tiap bulan, pajak tahunan, janji, dan ganti oli.

- Ketik kalimat biasa. Bot menunjukkan hasil bacaannya dan baru menyimpan setelah disetujui.
- Berulang harian, mingguan, bulanan, atau tahunan, dengan jarak bebas seperti tiap 5 tahun.
- Ganti oli: KM ditanyakan sebulan sekali, lalu dihitung sisa jarak dan perkiraan tanggalnya.
- Google Calendar: disalin ke kalender terpisah dengan izin `calendar.app.created`.
- Email: pengguna meneruskan email ke alamat pribadinya, lalu mengonfirmasi usulannya di Telegram.
- AI memakai API key Gemini atau Groq milik tiap pengguna. Tanpa key, `/tambah` tetap jalan.

## Menjalankan

```bash
cp .env.example .env   # isi bagian wajib
docker compose up -d --build
```

Buat bot di [@BotFather](https://t.me/BotFather) untuk mendapat token. Bot memakai long polling, jadi bisa dicoba tanpa domain. Jalankan satu instance saja per token.

### Google Calendar

1. Di Google Cloud Console, aktifkan Google Calendar API.
2. Buat OAuth client jenis Web application dengan redirect URI `BASE_URL/google/callback`.
3. Tambahkan izin `https://www.googleapis.com/auth/calendar.app.created` di layar persetujuan.
4. Isi `GOOGLE_CLIENT_ID` dan `GOOGLE_CLIENT_SECRET`.

Selama aplikasi berstatus Testing, Google membatasi pengguna uji dan masa berlaku token. Publikasikan aplikasinya sebelum dipakai umum.

### Email

Butuh domain di Cloudflare dengan Email Routing aktif. Pakai domain tersendiri: catch-all Cloudflare tidak berlaku untuk subdomain, dan Email Routing mengambil alih MX domain itu.

```bash
cd deploy/email-worker
npm install
# ubah WEBHOOK_URL di wrangler.toml
npx wrangler secret put WEBHOOK_SECRET   # sama dengan EMAIL_WEBHOOK_SECRET
npm run deploy
```

Arahkan catch-all Email Routing ke worker tersebut, lalu isi `EMAIL_DOMAIN` dengan domain itu.

Inbox Gmail sengaja tidak dibaca langsung. Izin itu termasuk *restricted* dan mewajibkan audit keamanan bila datanya lewat server.

## Pengembangan

```bash
docker run -d --rm --name pengingat-test-pg -e POSTGRES_PASSWORD=test -p 127.0.0.1:25499:5432 postgres:18-alpine
TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:25499/postgres go test -race ./...
```

Tanpa `TEST_DATABASE_URL`, tes integrasi dilewati.

| Paket | Isi |
|---|---|
| `internal/schedule` | Perhitungan kejadian berulang dan RRULE |
| `internal/bot` | Percakapan Telegram dan pekerjaan latar |
| `internal/store` | PostgreSQL |
| `internal/ai` | Ekstraksi lewat Gemini atau Groq |
| `internal/gcal` | Google Calendar |
| `internal/web` | Halaman publik, OAuth, webhook email |

## Belum ada

WhatsApp ditunda. Rencananya usulan dari WhatsApp memakai alur konfirmasi yang sama dengan email.
