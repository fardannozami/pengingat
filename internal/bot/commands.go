package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/fardannozami/pengingat/internal/ai"
	"github.com/fardannozami/pengingat/internal/store"
	"github.com/fardannozami/pengingat/internal/telegram"
)

func (b *Bot) onCommand(ctx context.Context, u store.User, m *telegram.Message, cmd, arg string) error {
	chat := u.TelegramID
	switch cmd {
	case "start":
		if code, ok := strings.CutPrefix(arg, "g_"); ok {
			return b.finishGoogle(ctx, u, code)
		}
		s := "Halo, " + esc(u.Name) + ". Saya mengingatkan hal yang gampang lupa: SIM, pajak, listrik, janji, dan ganti oli.\n\n" + helpText
		if len(u.AIKey) == 0 {
			s += "\n\n<b>Langkah pertama:</b> pasang API key gratis lewat /ai."
		}
		b.say(ctx, chat, s)
	case "bantuan", "help":
		b.say(ctx, chat, helpText)
	case "tambah":
		return b.addManual(ctx, u, arg)
	case "oli":
		return b.addOil(ctx, u, arg)
	case "km":
		p := kmArg.FindStringSubmatch(arg)
		km, ok := 0, false
		if p != nil {
			km, ok = parseKM(p[2])
		}
		if !ok {
			b.say(ctx, chat, "Formatnya: <code>/km Beat 13500</code>")
			return nil
		}
		return b.kmFor(ctx, u, strings.TrimSpace(p[1]), km)
	case "daftar":
		return b.list(ctx, u, 0)
	case "kendaraan":
		vs, err := b.Store.Vehicles(ctx, u.ID)
		if err != nil {
			return err
		}
		if len(vs) == 0 {
			return b.askVehicle(ctx, u, 0)
		}
		for _, v := range vs {
			b.say(ctx, chat, vehicleText(v), []telegram.Button{
				{Text: "Sudah ganti oli", Data: fmt.Sprintf("oil:%d:%d", v.ID, v.LastOilKM)}, {Text: "Hapus", Data: fmt.Sprintf("vdel:%d", v.ID)}})
		}
	case "ai":
		return b.cmdAI(ctx, u, m, arg)
	case "google":
		return b.cmdGoogle(ctx, u)
	case "email":
		return b.cmdEmail(ctx, u, arg)
	case "zona":
		tz := map[string]string{"wib": "Asia/Jakarta", "wita": "Asia/Makassar", "wit": "Asia/Jayapura"}[strings.ToLower(arg)]
		if tz == "" && strings.Contains(arg, "/") {
			for _, name := range []string{arg, titleZone(arg)} {
				if _, err := time.LoadLocation(name); err == nil {
					tz = name
					break
				}
			}
		}
		if tz == "" {
			b.say(ctx, chat, "Zona waktu sekarang: "+esc(u.TZ)+"\nUbah dengan <code>/zona WIB</code>, <code>/zona WITA</code>, <code>/zona WIT</code>, atau nama seperti <code>/zona Asia/Tokyo</code>.")
			return nil
		}
		if err := b.Store.SetTZ(ctx, u.ID, tz); err != nil {
			return err
		}
		b.say(ctx, chat, "Zona waktu diubah ke "+esc(tz)+" untuk pengingat baru. Pengingat lama tetap memakai zona waktunya semula.")
	case "hapusakun":
		b.say(ctx, chat, "Hapus semua pengingat, data kendaraan, API key, dan koneksi Google? Ini tidak bisa dibatalkan.\n\nKalender Pengingat di akun Google Anda tidak ikut terhapus.",
			[]telegram.Button{{Text: "Hapus semua data", Data: "wipe"}, {Text: "Batal", Data: "close"}})
	default:
		b.say(ctx, chat, "Perintah itu tidak ada. Lihat /bantuan.")
	}
	return nil
}

// titleZone mengubah "america/new_york" menjadi "America/New_York".
func titleZone(s string) string {
	b, up := []byte(strings.ToLower(s)), true
	for i, c := range b {
		if up && c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
		up = c == '/' || c == '_' || c == '-'
	}
	return string(b)
}

func (b *Bot) addManual(ctx context.Context, u store.User, arg string) error {
	p := strings.Split(arg, "|")
	for i := range p {
		p[i] = strings.TrimSpace(p[i])
	}
	if len(p) >= 2 {
		date, clock, _ := strings.Cut(p[1], " ")
		d, okDate := parseDate(date)
		f, every, okRep := parseRepeat(strings.Join(p[2:], " "))
		clock = strings.TrimSpace(strings.ReplaceAll(clock, ".", ":"))
		it := ai.Item{Kind: ai.KindReminder, Title: p[0], Date: d, Time: clock, Freq: f, Every: every}
		if okDate && okRep && it.Normalize() == nil {
			return b.propose(ctx, u, it)
		}
	}
	b.say(ctx, u.TelegramID, "Formatnya: judul | tanggal dan jam | pengulangan\n\n<code>/tambah Bayar listrik | 20-01-2027 | bulanan</code>\n<code>/tambah Perpanjang SIM | 12-03-2027 | 5 tahun</code>\n<code>/tambah Dokter gigi | 05-01-2027 10:00</code>")
	return nil
}

func (b *Bot) addOil(ctx context.Context, u store.User, arg string) error {
	p := strings.Split(arg, "|")
	if len(p) == 2 || len(p) == 3 {
		km, ok := parseNum(p[1]) // 0 sah untuk kendaraan baru
		it := ai.Item{Kind: ai.KindOil, Title: p[0], KM: km}
		if len(p) == 3 {
			var ok2 bool
			it.IntervalKM, ok2 = parseKM(p[2])
			ok = ok && ok2
		}
		if ok && it.Normalize() == nil {
			return b.propose(ctx, u, it)
		}
	}
	b.say(ctx, u.TelegramID, "Formatnya: nama | KM saat ganti oli | jarak ganti oli\n\n<code>/oli Beat | 12000 | 2000</code>")
	return nil
}

const pageSize = 8

func (b *Bot) list(ctx context.Context, u store.User, from int) error {
	rs, err := b.Store.Reminders(ctx, u.ID)
	if err != nil {
		return err
	}
	if len(rs) == 0 {
		b.say(ctx, u.TelegramID, "Belum ada pengingat. Ketik misalnya: <i>bayar listrik tiap tanggal 20</i>.")
		return nil
	}
	from = min(max(from, 0), len(rs)-1)
	to := min(from+pageSize, len(rs))
	s, rows := fmt.Sprintf("<b>%d pengingat</b>, yang terdekat dulu\n", len(rs)), [][]telegram.Button{}
	for i, r := range rs[from:to] {
		s += fmt.Sprintf("\n%d. <b>%s</b>\n%s", from+i+1, esc(r.Title), nextText(r, u))
		if i%4 == 0 {
			rows = append(rows, nil)
		}
		rows[len(rows)-1] = append(rows[len(rows)-1], telegram.Button{Text: strconv.Itoa(from + i + 1), Data: fmt.Sprintf("show:%d", r.ID)})
	}
	s += "\n\nPilih nomor untuk melihat atau menghapus."
	nav := []telegram.Button{}
	if from > 0 {
		nav = append(nav, telegram.Button{Text: "Sebelumnya", Data: fmt.Sprintf("list:%d", max(from-pageSize, 0))})
	}
	if to < len(rs) {
		nav = append(nav, telegram.Button{Text: "Berikutnya", Data: fmt.Sprintf("list:%d", to)})
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	b.say(ctx, u.TelegramID, s, rows...)
	return nil
}

func (b *Bot) cmdAI(ctx context.Context, u store.User, m *telegram.Message, arg string) error {
	p, key, _ := strings.Cut(arg, " ")
	p, key = strings.ToLower(p), strings.TrimSpace(key)
	if kp := keyProvider(arg); kp != "" { // "/ai gsk_xxx" tanpa nama penyedia
		return b.saveKey(ctx, u, m.ID, kp, arg)
	}
	if p == "hapus" {
		if err := b.Store.SetAI(ctx, u.ID, "", nil); err != nil {
			return err
		}
		b.say(ctx, u.TelegramID, "API key dihapus. /tambah tetap bisa dipakai.")
		return nil
	}
	if _, ok := b.AI.Providers[p]; ok && key != "" {
		return b.saveKey(ctx, u, m.ID, p, key)
	}
	now := "Belum ada API key."
	if pr, ok := b.AI.Providers[u.AIProvider]; ok {
		now = "Sekarang memakai " + pr.Label + ". Hapus dengan <code>/ai hapus</code>."
	}
	b.say(ctx, u.TelegramID, now+`

API key adalah kode gratis yang membuat bot ini bisa memahami kalimat Anda. Buat di salah satu tempat ini, lalu tempel di chat:

<b>Gemini</b>: `+b.AI.Providers["gemini"].KeyURL+`
<code>/ai gemini KEY_ANDA</code>

<b>Groq</b>: `+b.AI.Providers["groq"].KeyURL+`
<code>/ai groq KEY_ANDA</code>

Pesan berisi key langsung saya hapus, dan key disimpan terenkripsi.

Isi chat dan email yang Anda teruskan dikirim ke penyedia yang dipilih. Pada paket gratis Gemini, Google memakai isi itu untuk mengembangkan produknya. Kalau keberatan, pilih penyedia lain atau paket berbayar.`)
	return nil
}

func (b *Bot) saveKey(ctx context.Context, u store.User, msg int64, provider, key string) error {
	deleted := b.TG.Delete(ctx, u.TelegramID, msg) == nil
	if err := b.AI.Check(ctx, provider, key); err != nil && !errors.Is(err, ai.ErrQuota) {
		if errors.Is(err, ai.ErrKey) {
			b.say(ctx, u.TelegramID, "Key itu ditolak "+b.AI.Providers[provider].Label+". Pastikan tersalin utuh, lalu kirim lagi.")
		} else {
			slog.Warn("cek API key", "provider", provider, "err", err)
			b.say(ctx, u.TelegramID, "Key belum bisa dicek karena "+b.AI.Providers[provider].Label+" sedang bermasalah. Coba lagi nanti.")
		}
		return nil
	}
	if err := b.Store.SetAI(ctx, u.ID, provider, b.Box.Seal(key, label("ai", u.ID))); err != nil {
		return err
	}
	s := b.AI.Providers[provider].Label + " terpasang. Coba ketik: <i>bayar listrik tiap tanggal 20</i>."
	if !deleted {
		s += "\n\nPesan berisi key gagal saya hapus. Hapus sendiri, ya."
	}
	b.say(ctx, u.TelegramID, s)
	return nil
}

func (b *Bot) finishGoogle(ctx context.Context, u store.User, code string) error {
	sealed, err := b.Store.TakeGoogle(ctx, u.ID, code)
	if errors.Is(err, store.ErrNotFound) || b.Cal == nil {
		b.say(ctx, u.TelegramID, "Tautan itu kedaluwarsa atau diminta oleh akun Telegram lain, jadi kalender tidak dihubungkan. Kirim /google untuk mulai dari akun ini.")
		return nil
	}
	if err != nil {
		return err
	}
	tok, err := b.Box.Open(sealed, label("google", u.ID))
	if err == nil {
		err = b.ConnectGoogle(ctx, u, tok)
	}
	if err != nil {
		slog.Error("hubungkan Google", "user", u.ID, "err", err)
		b.say(ctx, u.TelegramID, "Google Calendar gagal dihubungkan. Kirim /google untuk mencoba lagi.")
		return nil
	}
	b.say(ctx, u.TelegramID, "Google Calendar terhubung. Semua pengingat disalin ke kalender <b>Pengingat</b>.")
	return nil
}

func (b *Bot) cmdGoogle(ctx context.Context, u store.User) error {
	if b.Cal == nil {
		b.say(ctx, u.TelegramID, "Google Calendar belum diaktifkan di server ini.")
		return nil
	}
	if len(u.GoogleToken) > 0 {
		// Sekalian memeriksa apakah kalendernya terhapus; bila ya, dibuat dan diisi ulang.
		tok, err := b.Box.Open(u.GoogleToken, label("google", u.ID))
		if err == nil {
			err = b.ConnectGoogle(ctx, u, tok)
		}
		if err != nil {
			slog.Warn("periksa kalender", "user", u.ID, "err", err)
			b.say(ctx, u.TelegramID, "Koneksi Google Calendar bermasalah. Coba lagi nanti, atau putuskan lalu hubungkan ulang.", []telegram.Button{{Text: "Putuskan", Data: "goff"}})
			return nil
		}
		b.say(ctx, u.TelegramID, "Google Calendar terhubung. Pengingat disalin ke kalender <b>Pengingat</b>.", []telegram.Button{{Text: "Putuskan", Data: "goff"}})
		return nil
	}
	st, err := b.Store.NewState(ctx, u.ID)
	if err != nil {
		return err
	}
	link := b.Cfg.BaseURL + "/google/connect?state=" + st
	s := "Pengingat akan disalin ke kalender baru bernama <b>Pengingat</b>. Saya tidak bisa melihat kalender Anda yang lain.\n\nTautan ini berlaku 15 menit dan hanya untuk Anda."
	if strings.HasPrefix(link, "https://") {
		b.say(ctx, u.TelegramID, s, []telegram.Button{{Text: "Hubungkan Google Calendar", URL: link}})
	} else { // Telegram menolak tombol ke localhost
		b.say(ctx, u.TelegramID, s+"\n"+esc(link))
	}
	return nil
}

func (b *Bot) cmdEmail(ctx context.Context, u store.User, arg string) error {
	if b.Cfg.EmailDomain == "" {
		b.say(ctx, u.TelegramID, "Pengingat dari email belum diaktifkan di server ini.")
		return nil
	}
	if len(u.AIKey) == 0 {
		b.say(ctx, u.TelegramID, "Email dibaca dengan AI, jadi pasang dulu API key lewat /ai.")
		return nil
	}
	pre := ""
	if strings.EqualFold(arg, "ganti") {
		t, err := b.Store.RotateEmail(ctx, u.ID)
		if err != nil {
			return err
		}
		u.EmailToken, pre = t, "Alamat lama sudah mati.\n\n"
	}
	b.say(ctx, u.TelegramID, pre+"Teruskan email ke alamat pribadi ini:\n<code>"+u.EmailToken+"@"+esc(b.Cfg.EmailDomain)+`</code>

Supaya otomatis di Gmail:
1. Setelan, Penerusan dan POP/IMAP, tambahkan alamat di atas. Kode konfirmasinya saya kirim ke sini.
2. Buat filter untuk email yang perlu saja, misalnya dari PLN atau maskapai, lalu pilih teruskan ke alamat itu.

Saya hanya menerima email yang Anda teruskan, dan isinya dihapus setelah dibaca. Kalau alamat ini bocor, ganti dengan <code>/email ganti</code>.`)
	return nil
}

func (b *Bot) onCallback(ctx context.Context, q *telegram.Callback) {
	note := ""
	defer func() {
		if err := b.TG.Answer(ctx, q.ID, note); err != nil {
			slog.Warn("jawab tombol", "err", err)
		}
	}()
	if q.Message == nil || q.Message.Chat.Type != "private" {
		return
	}
	u, err := b.Store.EnsureUser(ctx, q.From.ID, q.From.FirstName)
	if err == nil {
		note, err = b.onButton(ctx, u, q)
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		note = "Sudah diproses atau sudah dihapus."
	case err != nil:
		slog.Error("tombol", "err", err)
		note = "Ada gangguan di server. Coba lagi."
	}
}

func (b *Bot) onButton(ctx context.Context, u store.User, q *telegram.Callback) (string, error) {
	p := strings.Split(q.Data, ":")
	arg := func(i int) int64 {
		if i >= len(p) {
			return 0
		}
		n, _ := strconv.ParseInt(p[i], 10, 64)
		return n
	}
	id, now := arg(1), b.Now()
	// callback_data bisa dipalsukan, jadi waktu di luar rentang wajar ditolak.
	due := time.Unix(arg(2), 0)
	if (p[0] == "done" || p[0] == "snz") && (due.Year() < 2000 || due.Year() > 2200) {
		return "", store.ErrNotFound
	}
	edit := func(html string) {
		if err := b.TG.Edit(ctx, u.TelegramID, q.Message.ID, html); err != nil {
			slog.Warn("ubah pesan", "err", err)
		}
	}
	switch p[0] {
	case "ok":
		it, r, v, err := b.Store.AcceptDraft(ctx, u, id, now)
		switch {
		case errors.Is(err, store.ErrPast):
			edit("Tidak disimpan karena waktunya sudah lewat.\n\n" + describe(it))
			return "", nil
		case errors.Is(err, store.ErrLimit):
			return "Batas jumlah tercapai. Hapus yang tidak dipakai dulu.", nil
		case err != nil:
			return "", err
		}
		if it.Kind == ai.KindOil {
			edit("Tersimpan.\n\n" + vehicleText(v))
		} else {
			edit("Tersimpan.\n\n" + savedText(r, u, now))
		}
		return "Tersimpan", nil
	case "no":
		it, err := b.Store.RejectDraft(ctx, u.ID, id)
		if err != nil {
			return "", err
		}
		edit("Tidak disimpan: " + esc(it.Title))
	case "done":
		r, err := b.Store.Complete(ctx, u.ID, id, due, now)
		if err != nil {
			return "", err
		}
		s := "Selesai: <b>" + esc(r.Title) + "</b>"
		if r.Due != nil {
			s += "\nBerikutnya " + dueText(r, *r.Due, u.TZ)
		}
		edit(s)
	case "snz":
		until := now.Add(time.Hour)
		if arg(3) == 1 {
			l := now.In(u.Loc())
			until = time.Date(l.Year(), l.Month(), l.Day()+1, 8, 0, 0, 0, l.Location())
			// Acara besok pagi buta: jangan sampai diingatkan setelah acaranya lewat.
			if h := due.Add(-time.Hour); due.After(now) && until.After(due) && h.After(now) {
				until = h
			}
		}
		if err := b.Store.Snooze(ctx, u.ID, id, due, until); err != nil {
			return "", err
		}
		return "Diingatkan lagi " + fmtDue(until.In(u.Loc()), false), nil
	case "list":
		return "", b.list(ctx, u, int(id))
	case "show":
		r, err := b.Store.Reminder(ctx, u.ID, id)
		if err != nil {
			return "", err
		}
		b.say(ctx, u.TelegramID, reminderText(r, u), []telegram.Button{{Text: "Hapus", Data: fmt.Sprintf("del:%d", id)}, {Text: "Tutup", Data: "close"}})
	case "del":
		r, err := b.Store.Reminder(ctx, u.ID, id)
		if err != nil {
			return "", err
		}
		if err := b.Store.DeleteReminder(ctx, u.ID, id); err != nil {
			return "", err
		}
		edit("Dihapus: " + esc(r.Title))
	case "oil":
		v, err := b.Store.OilChanged(ctx, u, id, int(arg(2)), now)
		if err != nil {
			return "", err
		}
		edit("Ganti oli dicatat.\n\n" + vehicleText(v) + "\n\nKM-nya beda? Kirim <code>/oli " + esc(v.Name) + " | KM | " + strconv.Itoa(v.IntervalKM) + "</code>")
	case "km", "kmf":
		if km := arg(2); km > 0 && km <= 5_000_000 {
			return "", b.recordKM(ctx, u, id, int(km), p[0] == "kmf")
		}
	case "vdel":
		if err := b.Store.DeleteVehicle(ctx, u.ID, id); err != nil {
			return "", err
		}
		edit("Kendaraan dihapus.")
	case "goff":
		note := b.revokeGoogle(ctx, u)
		if err := b.Store.ClearGoogle(ctx, u.ID); err != nil {
			return "", err
		}
		edit("Google Calendar diputuskan. Kalender yang sudah ada tidak dihapus." + note)
	case "wipe":
		note := b.revokeGoogle(ctx, u)
		if err := b.Store.DeleteUser(ctx, u.ID); err != nil {
			return "", err
		}
		edit("Semua data Anda sudah dihapus. Kirim /start kalau ingin mulai lagi." + note)
	case "close":
		if err := b.TG.Delete(ctx, u.TelegramID, q.Message.ID); err != nil {
			edit("Ditutup.")
		}
	}
	return "", nil
}

// revokeGoogle mengembalikan petunjuk tambahan bila pencabutan otomatis gagal.
func (b *Bot) revokeGoogle(ctx context.Context, u store.User) string {
	if b.Cal == nil || len(u.GoogleToken) == 0 {
		return ""
	}
	t, err := b.Box.Open(u.GoogleToken, label("google", u.ID))
	if err == nil {
		err = b.Cal.Revoke(ctx, t)
	}
	if err != nil {
		slog.Warn("cabut akses Google", "user", u.ID, "err", err)
		return "\n\nToken sudah dihapus dari server, tetapi Google belum mengonfirmasi pencabutannya. Cabut sendiri di https://myaccount.google.com/permissions"
	}
	return ""
}
