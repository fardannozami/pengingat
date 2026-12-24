package bot

import (
	"fmt"
	"html"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fardannozami/pengingat/internal/ai"
	"github.com/fardannozami/pengingat/internal/schedule"
	"github.com/fardannozami/pengingat/internal/store"
)

var (
	esc    = html.EscapeString
	hari   = [...]string{"Minggu", "Senin", "Selasa", "Rabu", "Kamis", "Jumat", "Sabtu"}
	bulan  = [...]string{"", "Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"}
	kmText = regexp.MustCompile(`(?i)^(\d{1,3}(?:[.,]\d{3})+|\d{1,7})\s*(?:km)?$`)
)

func fmtDate(t time.Time) string {
	return fmt.Sprintf("%s, %d %s %d", hari[t.Weekday()], t.Day(), bulan[t.Month()], t.Year())
}

func fmtDue(t time.Time, allDay bool) string {
	if allDay {
		return fmtDate(t)
	}
	return fmtDate(t) + " pukul " + t.Format("15.04")
}

// dueText menyebut zona waktu bila berbeda dari zona pengguna sekarang.
func dueText(r store.Reminder, due time.Time, userTZ string) string {
	due = due.In(r.Anchor.Location())
	s := fmtDue(due, r.AllDay)
	if !r.AllDay && r.TZ != userTZ {
		s += " " + due.Format("MST")
	}
	return s
}

func num(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "." + s[i:]
	}
	return s
}

var kmArg = regexp.MustCompile(`(?i)^(?:(.*?)\s+)?([\d.,]+\s*(?:km)?)$`)

func parseKM(s string) (int, bool) {
	n, ok := parseNum(s)
	return n, ok && n > 0
}

func parseNum(s string) (int, bool) {
	m := kmText.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.NewReplacer(".", "", ",", "").Replace(m[1]))
	return n, err == nil && n <= 5_000_000
}

func parseDate(s string) (string, bool) {
	for _, f := range []string{time.DateOnly, "2-1-2006", "2/1/2006"} {
		if t, err := time.Parse(f, s); err == nil {
			return t.Format(time.DateOnly), true
		}
	}
	return "", false
}

var repeatText = regexp.MustCompile(`^(?:tiap |setiap )?(?:(\d{1,2}) )?(hari|harian|minggu|mingguan|bulan|bulanan|tahun|tahunan)$`)

func parseRepeat(s string) (schedule.Freq, int, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || s == "sekali" {
		return schedule.Once, 1, true
	}
	m := repeatText.FindStringSubmatch(s)
	if m == nil {
		return "", 0, false
	}
	n := 1
	if m[1] != "" {
		n, _ = strconv.Atoi(m[1])
	}
	f := map[byte]schedule.Freq{'h': schedule.Daily, 'm': schedule.Weekly, 'b': schedule.Monthly, 't': schedule.Yearly}[m[2][0]]
	return f, n, n > 0
}

var keyText = regexp.MustCompile(`(?:gsk_|AIza|AQ\.)[A-Za-z0-9_\-]{25,}`)

// findKey mencari API key di mana pun dalam pesan, supaya key tidak pernah
// diteruskan ke AI sebagai teks biasa.
func findKey(s string) (provider, key string) {
	key = keyText.FindString(s)
	switch {
	case key == "":
		return "", ""
	case strings.HasPrefix(key, "gsk_"):
		return "groq", key
	}
	return "gemini", key
}

func leadLabel(leads []int, allDay bool) string {
	leads = slices.Clone(leads)
	slices.Sort(leads)
	slices.Reverse(leads)
	out := []string{}
	for _, l := range slices.Compact(leads) {
		switch {
		case l == 0:
		case l%1440 == 0:
			out = append(out, fmt.Sprintf("H-%d", l/1440))
		case l%60 == 0:
			out = append(out, fmt.Sprintf("%d jam sebelumnya", l/60))
		default:
			out = append(out, fmt.Sprintf("%d menit sebelumnya", l))
		}
	}
	if allDay {
		return strings.Join(append(out, "hari H"), ", ") + " pukul 08.00"
	}
	return strings.Join(append(out, "saat waktunya"), ", ")
}

func describe(it ai.Item) string {
	if it.Kind == ai.KindOil {
		s := fmt.Sprintf("<b>Ganti oli %s</b>\nTerakhir di KM %s\nGanti lagi tiap %s km", esc(it.Title), num(it.KM), num(it.IntervalKM))
		if d, err := time.Parse(time.DateOnly, it.Date); err == nil {
			s += "\nTanggal " + fmtDate(d)
		}
		return s + "\nKM ditanyakan sebulan sekali"
	}
	t, _ := time.Parse(time.DateOnly, it.Date)
	when := fmtDate(t)
	if it.Time != "" {
		when += " pukul " + strings.Replace(it.Time, ":", ".", 1)
	}
	leads := schedule.DefaultLeads(it.Freq, it.Time == "")
	if len(it.Leads) > 0 {
		leads = it.Leads
	}
	s := fmt.Sprintf("<b>%s</b>\n%s, %s\nDiingatkan: %s", esc(it.Title), when, schedule.Rule{Freq: it.Freq, Every: it.Every}.Label(), leadLabel(leads, it.Time == ""))
	if it.Notes != "" {
		s += "\n" + esc(it.Notes)
	}
	return s
}

// nextText menjelaskan kapan pengingat ini berikutnya.
func nextText(r store.Reminder, u store.User) string {
	switch {
	case r.Due != nil:
		return dueText(r, *r.Due, u.TZ) + ", " + r.Rule().Label()
	case r.SnoozeUntil != nil:
		return "Ditunda sampai " + fmtDue(r.SnoozeUntil.In(u.Loc()), false)
	}
	return "Sudah selesai"
}

func reminderText(r store.Reminder, u store.User) string {
	s := "<b>" + esc(r.Title) + "</b>\n" + nextText(r, u) + "\nDiingatkan: " + leadLabel(r.Leads, r.AllDay)
	if r.Notes != "" {
		s += "\n" + esc(r.Notes)
	}
	return s
}

// savedText menyebut pengingat pertama yang benar-benar akan dikirim, karena
// sebagian jarak bisa sudah terlewat saat disimpan.
func savedText(r store.Reminder, u store.User, now time.Time) string {
	first := "sekarang"
	if r.Notify.After(now) {
		first = fmtDue(r.Notify.In(u.Loc()), false)
	}
	s := "<b>" + esc(r.Title) + "</b>\n" + nextText(r, u) + "\nPengingat pertama: " + first
	if r.Notes != "" {
		s += "\n" + esc(r.Notes)
	}
	return s
}

func notifyText(r store.Reminder, due, now time.Time, userTZ string) string {
	loc := r.Anchor.Location()
	due, now = due.In(loc), now.In(loc)
	a := time.Date(due.Year(), due.Month(), due.Day(), 0, 0, 0, 0, time.UTC)
	c := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	var when string
	switch days := int(a.Sub(c).Hours() / 24); {
	case days > 1:
		when = fmt.Sprintf("%d hari lagi", days)
	case days == 1:
		when = "Besok"
	case days == 0:
		when = "Hari ini"
	default:
		when = "Terlewat"
	}
	s := fmt.Sprintf("<b>%s: %s</b>\n%s", when, esc(r.Title), dueText(r, due, userTZ))
	if r.Notes != "" {
		s += "\n" + esc(r.Notes)
	}
	return s
}

func vehicleText(v store.Vehicle) string {
	s := fmt.Sprintf("<b>%s</b>\nKM sekarang %s (%s)\nGanti oli terakhir di KM %s (%s)\n", esc(v.Name),
		num(v.CurrentKM), fmtDate(v.CurrentAt), num(v.LastOilKM), fmtDate(v.LastOilDate))
	if left := v.Remaining(); left <= 0 {
		s += fmt.Sprintf("<b>Waktunya ganti oli.</b> Lewat %s km.", num(-left))
	} else {
		s += fmt.Sprintf("Ganti oli %s km lagi, di KM %s.", num(left), num(v.LastOilKM+v.IntervalKM))
		if d, ok := v.Forecast(); ok {
			s += "\nPerkiraan " + fmtDate(d) + " kalau pemakaiannya tetap."
		}
	}
	return s
}

const helpText = `Ketik saja yang perlu diingat:

<i>SIM habis 12 Maret 2027, ingatkan tiap 5 tahun</i>
<i>bayar listrik tiap tanggal 20</i>
<i>besok jam 10 ketemu dokter gigi</i>
<i>Beat ganti oli di KM 12000, tiap 2000 km</i>

Saya selalu minta konfirmasi sebelum menyimpan.

/daftar pengingat yang tersimpan
/kendaraan KM dan jadwal ganti oli
/google salin ke Google Calendar
/email buat pengingat dari email
/ai pasang API key gratis
/zona ubah zona waktu
/hapusakun hapus semua data

Tanpa AI:
<code>/tambah Judul | 20-01-2027 09:00 | bulanan</code>
<code>/oli Beat | 12000 | 2000</code>
<code>/km Beat 13500</code>`
