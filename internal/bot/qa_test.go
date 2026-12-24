package bot_test

// Tes regresi dari sesi QA. TestBug* mengunci bug yang sudah diperbaiki.

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/fardannozami/pengingat/internal/store"
	"github.com/fardannozami/pengingat/internal/telegram"
)

func qa(t *testing.T) *env { t.Parallel(); return setup(t) }

func (e *env) add(line string) string { // mengembalikan teks konfirmasi
	e.Helper()
	e.send(line)
	e.tap(e.last("sendMessage").button(e.T, "Simpan"))
	return e.last("editMessageText").text()
}
func utc(y int, m time.Month, d, h, mi int) time.Time {
	return time.Date(y, m, d, h, mi, 0, 0, time.UTC)
}
func (e *env) not(c call, part string) {
	e.Helper()
	if strings.Contains(c.text(), part) {
		e.Errorf("%q seharusnya tidak memuat %q", c.text(), part)
	}
}
func (e *env) user() store.User {
	u, err := e.b.Store.EnsureUser(context.Background(), 7, "Budi")
	if err != nil {
		e.Fatal(err)
	}
	return u
}

// drain menjalankan Notify sampai habis dan mengembalikan teksnya.
func (e *env) drain() (out []string) {
	e.Helper()
	for i := 0; i < 50 && e.run(e.b.Notify); i++ {
		out = append(out, e.last("sendMessage").text())
	}
	return
}

// walk memajukan jam per langkah dan mengumpulkan notifikasi.
func (e *env) walk(to time.Time, step time.Duration) (out []string) {
	for ; !e.now.After(to); e.now = e.now.Add(step) {
		for _, s := range e.drain() {
			out = append(out, e.now.In(time.FixedZone("WIB", 7*3600)).Format("2006-01-02 15:04 ")+strings.ReplaceAll(s, "\n", " / "))
		}
	}
	return
}
func (e *env) email(id, subj, text string) int {
	u := e.user()
	return e.post(e.b.Cfg.EmailSecret, map[string]string{"to": u.EmailToken + "@in.test", "from": "a@b", "subject": subj, "text": text, "messageId": id})
}

// ---------- pengingat ----------

func TestBugAllDayToday(t *testing.T) {
	e := qa(t) // 25 Des 2026 10.00 WIB
	s := e.add("/tambah Bayar kos | 25-12-2026")
	if strings.Contains(s, "sudah lewat") {
		t.Errorf("acara seharian hari ini ditolak: %q", s)
	}
}

func TestBugOldDoneButtonDropsPending(t *testing.T) {
	e := qa(t)
	e.add("/tambah Listrik | 20-01-2027 | bulanan")
	e.now = utc(2027, 1, 20, 1, 0)
	e.drain()
	jan := e.last("sendMessage").button(t, "Selesai")
	e.now = utc(2027, 2, 17, 1, 0)
	e.drain()
	// Kirim tanggal 20 Feb gagal, dijadwalkan ulang 2 menit; lalu tombol JANUARI ditekan.
	e.now = utc(2027, 2, 20, 1, 0)
	e.tgCode = 500
	e.run(e.b.Notify)
	e.tgCode = 0
	e.now = e.now.Add(time.Minute)
	e.tap(jan)
	e.now = e.now.Add(5 * time.Minute)
	if got := e.drain(); len(got) != 1 {
		t.Errorf("notifikasi jatuh tempo 20 Feb hilang: %q; balasan tombol: %q", got, e.last("editMessageText").text())
	}
}

func TestBugOldDoneButtonAfterDowntime(t *testing.T) {
	e := qa(t)
	e.add("/tambah Listrik | 20-01-2027 | bulanan")
	e.now = utc(2027, 1, 20, 1, 0)
	e.drain()
	jan := e.last("sendMessage").button(t, "Selesai")
	e.now = utc(2027, 2, 21, 1, 0) // server mati 17-21 Feb, ketukan Januari diproses lebih dulu
	e.tap(jan)
	if got := e.drain(); len(got) != 1 {
		t.Errorf("tagihan Feb terlewat tanpa kabar: %q; %q", got, e.last("editMessageText").text())
	}
}

func TestBugOldDoneButtonClearsNewSnooze(t *testing.T) {
	e := qa(t)
	e.add("/tambah Listrik | 20-01-2027 | bulanan")
	e.now = utc(2027, 1, 20, 1, 0)
	e.drain()
	jan := e.last("sendMessage").button(t, "Selesai")
	e.now = utc(2027, 2, 20, 1, 0)
	e.drain()
	e.tap(e.last("sendMessage").button(t, "1 jam lagi"))
	e.tap(jan)
	e.now = e.now.Add(2 * time.Hour)
	if got := e.drain(); len(got) != 1 {
		t.Errorf("tundaan Februari hilang karena tombol Januari: %q", got)
	}
}

func TestBugShowFinishedSaysSnoozed(t *testing.T) {
	e := qa(t)
	e.add("/tambah Dokter | 26-12-2026 10:00")
	e.send("/daftar")
	b := e.last("sendMessage").button(t, "1")
	e.now = utc(2026, 12, 26, 3, 0)
	e.drain()
	e.tap(e.last("sendMessage").button(t, "Selesai"))
	e.tap(b)
	e.not(e.last("sendMessage"), "Ditunda")
}

func TestBugNewlineAfterCommand(t *testing.T) {
	e := qa(t)
	e.send("/tambah\nBayar listrik | 20-01-2027 | bulanan")
	e.has(e.last("sendMessage"), "Simpan ini?")
}

func TestBugOldZoneNotShown(t *testing.T) {
	e := qa(t)
	e.add("/tambah Rapat | 28-12-2026 10:00")
	e.send("/zona WITA")
	e.now = utc(2026, 12, 28, 3, 0) // 10.00 WIB = 11.00 WITA
	s := e.drain()
	if len(s) != 1 || !(strings.Contains(s[0], "11.00") || strings.Contains(s[0], "WIB")) {
		t.Errorf("pengguna WITA melihat jam WIB tanpa keterangan: %q", s)
	}
}

func TestOKSchedules(t *testing.T) {
	e := qa(t)
	e.add("/tambah Akhir | 31-01-2027 | bulanan")
	got := strings.Join(e.walk(utc(2027, 5, 2, 0, 0), time.Hour), "\n")
	for _, w := range []string{"2027-01-28 08:00", "2027-01-31 08:00", "2027-02-25 08:00", "2027-02-28 08:00", "2027-03-31 08:00", "2027-04-30 08:00"} {
		if !strings.Contains(got, w) {
			t.Errorf("%s tidak ada di\n%s", w, got)
		}
	}
	if strings.Count(got, "\n")+1 != 8 {
		t.Errorf("jumlah salah\n%s", got)
	}
}
func TestOKLeapYear(t *testing.T) {
	e := qa(t)
	e.now = utc(2027, 3, 1, 3, 0)
	e.has(call{Body: map[string]any{"text": e.add("/tambah Kabisat | 29-02-2024 | tahunan")}}, "29 Februari 2028")
	e.now = utc(2028, 2, 29, 1, 0)
	e.drain()
	e.tap(e.last("sendMessage").button(t, "Selesai"))
	e.has(e.last("editMessageText"), "28 Februari 2029")
}
func TestOKPartialLeadsAndDowntime(t *testing.T) {
	e := qa(t)
	e.has(call{Body: map[string]any{"text": e.add("/tambah SIM | 02-01-2027 | 5 tahun")}}, "2 Januari 2027")
	got := e.walk(utc(2027, 1, 3, 0, 0), time.Hour)
	if len(got) != 3 { // H-7 (26 Des), H-1, hari H
		t.Errorf("%q", got)
	}
	e.add("/tambah Listrik | 20-01-2027 | bulanan")
	e.now = utc(2027, 1, 23, 0, 0)
	d := e.drain()
	if len(d) != 1 || !strings.Contains(d[0], "Terlewat") {
		t.Errorf("%q", d)
	}
	e.now = utc(2027, 2, 17, 1, 0)
	if d := e.drain(); len(d) != 1 {
		t.Errorf("%q", d)
	}
}
func TestOKSnoozeThenDone(t *testing.T) {
	e := qa(t)
	e.add("/tambah Dokter | 26-12-2026 10:00")
	e.now = utc(2026, 12, 26, 3, 0)
	e.drain()
	n := e.last("sendMessage")
	e.tap(n.button(t, "Besok"))
	e.send("/daftar")
	e.has(e.last("sendMessage"), "Dokter", "Ditunda sampai")
	e.now = utc(2026, 12, 27, 1, 0)
	e.tgCode = 500
	e.run(e.b.Notify)
	e.tgCode = 0
	e.now = e.now.Add(3 * time.Minute)
	if d := e.drain(); len(d) != 1 {
		t.Fatalf("%q", d)
	}
	e.tap(n.button(t, "1 jam lagi"))
	e.tap(n.button(t, "Selesai"))
	e.now = e.now.Add(48 * time.Hour)
	if d := e.drain(); len(d) != 0 {
		t.Errorf("%q", d)
	}
}
func TestOKBlockedUser(t *testing.T) {
	e := qa(t)
	e.add("/tambah Dokter | 26-12-2026 10:00")
	e.now = utc(2026, 12, 25, 3, 0).Add(time.Minute)
	e.now = utc(2026, 12, 26, 2, 0)
	e.tgCode = 403
	e.run(e.b.Notify)
	e.tgCode = 0
	e.now = e.now.Add(time.Hour)
	if d := e.drain(); len(d) != 0 {
		t.Errorf("%q", d)
	}
	e.send("/start")
	if d := e.drain(); len(d) != 1 {
		t.Errorf("setelah buka blokir: %q", d)
	}
}

// ---------- batas Telegram ----------

func TestOKTelegramLimits(t *testing.T) {
	e := qa(t)
	e.withAI()
	long := strings.Repeat("&<", 80)
	it := map[string]any{"kind": "reminder", "title": long, "notes": strings.Repeat("😀&", 300), "date": "2027-01-20", "freq": "monthly", "every": 1, "lead_days": []int{1, 2, 3, 4, 5, 6, 7}}
	for i := 0; i < 4; i++ {
		b, _ := json.Marshal(map[string]any{"items": []any{it, it, it, it, it, it}})
		e.reply = string(b)
		e.mu.Lock()
		from := len(e.calls)
		e.mu.Unlock()
		e.send("x")
		e.mu.Lock()
		cs := append([]call{}, e.calls[from:]...)
		e.mu.Unlock()
		if len(cs) != 5 {
			t.Fatal(len(cs))
		}
		for _, c := range cs {
			e.tap(c.button(t, "Simpan"))
		}
	}
	e.send("/daftar")
	l := e.last("sendMessage")
	e.has(l, "20 pengingat")
	e.tap(l.button(t, "Berikutnya"))
	e.tap(e.last("sendMessage").button(t, "Berikutnya"))
	l = e.last("sendMessage")
	e.has(l, "\n17. ", "\n20. ")
	e.not(l, "Berikutnya")
	e.tap(l.button(t, "20"))
	e.now = utc(2027, 1, 20, 1, 0)
	e.run(e.b.Notify)
	e.reply = `{"items":[]}`
	for i := 0; i < 20; i++ {
		e.add(fmt.Sprintf("/oli %s%02d | %d | 50000", strings.Repeat("&", 118), i, 4_000_000))
	}
	e.send("4100000")
	e.send("/kendaraan")
	tag := regexp.MustCompile(`</?[a-z]+>`)
	e.mu.Lock()
	defer e.mu.Unlock()
	most := 0
	for _, c := range e.calls {
		n := len(utf16.Encode([]rune(html.UnescapeString(tag.ReplaceAllString(c.text(), "")))))
		most = max(most, n)
		if n > 4096 {
			t.Errorf("%d karakter: %.80s", n, c.text())
		}
		raw, _ := json.Marshal(c.Body)
		for _, m := range regexp.MustCompile(`"callback_data":"([^"]*)"`).FindAllSubmatch(raw, -1) {
			if len(m[1]) > 64 || len(m[1]) == 0 {
				t.Errorf("callback %s", m[1])
			}
		}
	}
	t.Log("pesan terpanjang", most)
}

// ---------- kendaraan ----------

func TestBugKMForUnknownVehicle(t *testing.T) {
	e := qa(t)
	e.add("/oli Beat | 12000 | 2000")
	e.send("/km Avanza 80000")
	e.not(e.last("sendMessage"), "KM sekarang 80.000")
	e.send("/km Beat 13000")
	e.has(e.last("sendMessage"), "KM sekarang 13.000")
}
func TestBugAIKMForUnknownVehicle(t *testing.T) {
	e := qa(t)
	e.withAI()
	e.add("/oli Beat | 12000 | 2000")
	e.reply = `{"items":[{"kind":"km","title":"Avanza","km":80000}]}`
	e.send("Avanza sekarang km 80000")
	e.not(e.last("sendMessage"), "KM sekarang 80.000")
}
func TestBugReplyToDeletedVehiclePrompt(t *testing.T) {
	e := qa(t)
	e.add("/oli Beat | 12000 | 2000")
	e.add("/oli Vario | 5000 | 2000")
	e.now = utc(2027, 1, 25, 2, 0)
	e.run(e.b.CheckVehicle)
	e.has(e.last("sendMessage"), "Beat")
	ask := e.lastID()
	e.send("/kendaraan")
	e.mu.Lock()
	beat := e.calls[len(e.calls)-2]
	e.mu.Unlock()
	e.has(beat, "Beat")
	e.tap(beat.button(t, "Hapus"))
	e.from(7, "13000", ask)
	e.not(e.last("sendMessage"), "Vario</b>\nKM sekarang 13.000")
}
func TestBugTypoKMCorrection(t *testing.T) {
	e := qa(t)
	e.add("/oli Beat | 12000 | 2000")
	e.send("130000")
	s := e.add("/oli Beat | 12500 | 2000") // koreksi yang wajar
	if strings.Contains(s, "130.000") || strings.Contains(s, "Lewat") {
		t.Errorf("salah ketik KM bertahan setelah /oli: %q", s)
	}
}
func TestBugMonthlyCheckDrift(t *testing.T) {
	e := qa(t)
	e.now = utc(2027, 1, 31, 3, 0)
	e.add("/oli Beat | 12000 | 2000")
	var days []int
	for ; e.now.Before(utc(2027, 6, 5, 0, 0)); e.now = e.now.Add(time.Hour) {
		if e.run(e.b.CheckVehicle) {
			days = append(days, e.now.Day())
		}
	}
	if fmt.Sprint(days) != "[28 31 30 31]" {
		t.Errorf("tanggal tanya KM: %v", days)
	}
}
func TestBugZeroKM(t *testing.T) {
	e := qa(t)
	e.send("/oli Motor Baru | 0 | 1000")
	e.has(e.last("sendMessage"), "Simpan ini?")
}
func TestBugOilWithoutKM(t *testing.T) {
	e := qa(t)
	e.withAI()
	e.reply = `{"items":[{"kind":"oil","title":"Beat"}]}`
	e.send("ingatkan ganti oli Beat")
	e.not(e.last("sendMessage"), "Terakhir di KM 0")
}
func TestBugStaleOilButton(t *testing.T) {
	e := qa(t)
	e.add("/oli Beat | 12000 | 2000")
	e.send("13000")
	old := e.last("sendMessage").button(t, "Sudah ganti oli")
	e.send("14100")
	e.tap(e.last("sendMessage").button(t, "Sudah ganti oli"))
	e.send("15000")
	e.tap(old) // tombol dari pesan bulan lalu, tertekan saat menggulir
	e.not(e.last("editMessageText"), "Ganti oli terakhir di KM 15.000")
}
func TestOKVehicles(t *testing.T) {
	e := qa(t)
	name := `Beat <b>&"Merah"</b> ` + strings.Repeat("x", 90)
	e.add("/oli " + name + " | 12000 | 2000")
	e.add("/oli Vario | 5000 | 2000")
	e.send("13000")
	e.has(e.last("sendMessage"), "untuk kendaraan yang mana?")
	e.send("/km " + strings.ToUpper(name) + " 13.000")
	e.has(e.last("sendMessage"), "KM sekarang 13.000")
	e.now = utc(2027, 1, 25, 2, 0)
	n := 0
	for e.run(e.b.CheckVehicle) {
		n++
	}
	if n != 2 {
		t.Error(n)
	}
	e.from(7, "6000", e.lastID())
	e.has(e.last("sendMessage"), "Vario", "KM sekarang 6.000")
	e.now = utc(2027, 2, 25, 2, 0)
	e.tgCode = 500
	e.run(e.b.CheckVehicle)
	e.run(e.b.CheckVehicle)
	e.tgCode = 0
	e.now = e.now.Add(3 * time.Minute)
	for n = 0; e.run(e.b.CheckVehicle); n++ {
	}
	if n != 2 {
		t.Error("coba ulang", n)
	}
}

// ---------- AI ----------

func TestBugAIReplies(t *testing.T) {
	for name, reply := range map[string]string{
		"km_float":        `{"items":[{"kind":"oil","title":"Beat","km":12000.0,"interval_km":2000}]}`,
		"every_string":    `{"items":[{"kind":"reminder","title":"Listrik","date":"2027-01-20","freq":"monthly","every":"1"}]}`,
		"satu_rusak":      `{"items":[{"kind":"reminder","title":"Listrik","date":"2027-01-20"},{"kind":"km","km":{}}]}`,
		"array_telanjang": `[{"kind":"reminder","title":"Listrik","date":"2027-01-20"}]`,
		"jam_titik":       `{"items":[{"kind":"reminder","title":"Listrik","date":"2027-01-20","time":"09.00"}]}`,
		"jam_detik":       `{"items":[{"kind":"reminder","title":"Listrik","date":"2027-01-20","time":"09:00:00"}]}`,
		"jam_kosong":      `{"items":[{"kind":"reminder","title":"Listrik","date":"2027-01-20","time":"kosong"}]}`,
		"freq_kapital":    `{"items":[{"kind":"reminder","title":"Listrik","date":"2027-01-20","freq":"Monthly"}]}`,
		"pikiran_kurung":  "Pikiran {tanggal 20}.\n" + `{"items":[{"kind":"reminder","title":"Listrik","date":"2027-01-20"}]}`,
		"nul":             `{"items":[{"kind":"reminder","title":"Listrik\u0000","date":"2027-01-20"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := qa(t)
			e.withAI()
			e.reply = reply
			e.send("x")
			e.has(e.last("sendMessage"), "Simpan ini?")
		})
	}
}
func TestBugInvalidItemSilentlyDropped(t *testing.T) {
	e := qa(t)
	e.withAI()
	e.reply = `{"items":[{"kind":"reminder","title":"Listrik","date":"2027-01-20"},{"kind":"reminder","title":"Pajak motor","date":""}],"question":"Pajak motor jatuh tempo tanggal berapa?"}`
	before := e.count("sendMessage")
	e.send("listrik tanggal 20 sama pajak motor")
	e.mu.Lock()
	defer e.mu.Unlock()
	s := ""
	for _, c := range e.calls {
		if c.Method == "sendMessage" {
			s += c.text() + "\n"
		}
	}
	_ = before
	if !strings.Contains(strings.ToLower(s), "pajak motor") {
		t.Errorf("pertanyaan AI dibuang diam-diam")
	}
}
func TestOKAIFailures(t *testing.T) {
	e := qa(t)
	e.withAI()
	for code, want := range map[int]string{429: "Kuota gratis", 401: "ditolak", 500: "gagal membaca"} {
		e.aiCode = code
		e.send("besok rapat")
		e.has(e.last("sendMessage"), want)
	}
	e.aiCode = 200
	for _, r := range []string{"", "maaf", "{}", "null", `{"items":null}`, `{"items":[{"kind":"reminder","title":"x","date":"2027-02-30"}]}`, `{"items":[],"question":"<b>kapan?"}`} {
		e.reply = r
		n := e.count("sendMessage")
		e.send("besok rapat")
		if e.count("sendMessage") != n+1 {
			t.Errorf("%q: tidak tepat satu balasan", r)
		}
	}
	e.has(e.last("sendMessage"), "&lt;b&gt;kapan?")
}

// ---------- email ----------

func TestBugEmailProposalLostOnSendFailure(t *testing.T) {
	e := qa(t)
	e.withAI()
	e.email("m1", "Tagihan", "jatuh tempo")
	e.reply = `{"items":[{"kind":"reminder","title":"Tagihan PLN","date":"2027-01-20"}]}`
	e.tgCode = 500
	e.b.ProcessEmail(context.Background())
	e.tgCode = 0
	e.now = e.now.Add(10 * time.Minute) // jeda sebelum usulan dikirim ulang
	n := e.count("sendMessage")
	e.b.ProcessEmail(context.Background())
	if e.count("sendMessage") == n {
		t.Error("usulan dari email hilang tanpa jejak setelah satu kegagalan kirim")
	}
}
func TestBugEmailWithoutKeySilent(t *testing.T) {
	e := qa(t)
	e.email("m1", "Tagihan PLN", "jatuh tempo 20 Jan")
	e.b.ProcessEmail(context.Background())
	if e.count("sendMessage") == 0 {
		t.Error("email dibuang tanpa kabar karena belum ada API key")
	}
}
func TestBugEmailQuotaGivesUpSameDay(t *testing.T) {
	e := qa(t)
	e.withAI()
	e.email("m1", "Tagihan", "jatuh tempo")
	e.aiCode = 429
	for i := 0; i < 5; i++ { // tiap percobaan berjarak 1 jam
		e.b.ProcessEmail(context.Background())
		e.b.Store.RetryEmail(context.Background(), 1, -time.Hour)
	}
	e.aiCode = 200
	e.reply = `{"items":[{"kind":"reminder","title":"Tagihan PLN","date":"2027-01-20"}]}`
	e.b.ProcessEmail(context.Background())
	if !strings.Contains(e.last("sendMessage").text(), "Tagihan PLN") {
		t.Errorf("email dibuang setelah sekitar 4 jam kuota habis: %q", e.last("sendMessage").text())
	}
}
func TestOKEmailQuotaRetriesOnce(t *testing.T) {
	e := qa(t)
	e.withAI()
	e.email("m1", "Tagihan", "jatuh tempo")
	e.aiCode = 429
	n := e.count("sendMessage")
	e.run(e.b.ProcessEmail)
	if e.run(e.b.ProcessEmail) || e.count("sendMessage") != n {
		t.Error("harus menunggu diam-diam")
	}
	e.aiCode = 200
	e.reply = `{"items":[{"kind":"reminder","title":"Tagihan PLN","date":"2027-01-20"}]}`
	e.b.Store.RetryEmail(context.Background(), 1, -time.Hour)
	e.run(e.b.ProcessEmail)
	e.has(e.last("sendMessage"), "Tagihan PLN")
}
func TestOKEmailDailyLimit(t *testing.T) {
	e := qa(t)
	for i := 0; i < 50; i++ {
		if c := e.email(fmt.Sprint(i), "s", "t"); c != 202 {
			t.Fatal(i, c)
		}
	}
	if c := e.email("51", "s", "t"); c != 429 {
		t.Error(c)
	}
}

// ---------- Google ----------

// google memasang server Google tiruan yang bisa diatur per tes.
func (e *env) google(h func(w http.ResponseWriter, r *http.Request) bool) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !h(w, r) {
			e.fake(w, r)
		}
	}))
	e.Cleanup(s.Close)
	e.b.Cal.API, e.b.Cal.OAuth.Endpoint.TokenURL = s.URL+"/gcal", s.URL+"/token"
	if err := e.b.ConnectGoogle(context.Background(), e.user(), "r"); err != nil {
		e.Fatal(err)
	}
}
func TestOKCalendarDeletedByUser(t *testing.T) {
	e := qa(t)
	gone, posts := false, 0
	e.google(func(w http.ResponseWriter, r *http.Request) bool {
		p := r.Method + " " + r.URL.Path
		if gone && strings.Contains(p, "cal1") {
			w.WriteHeader(404)
			fmt.Fprint(w, `{}`)
			return true
		}
		if gone && p == "POST /gcal/calendars" {
			fmt.Fprint(w, `{"id":"cal2"}`)
			return true
		}
		if p == "POST /gcal/calendars/cal2/events" {
			posts++
		}
		return false
	})
	e.add("/tambah A | 20-01-2027 | bulanan")
	e.run(e.b.SyncCalendar)
	gone = true
	e.add("/tambah B | 21-01-2027 | bulanan")
	for i := 0; i < 10 && e.run(e.b.SyncCalendar); i++ {
	}
	if posts != 2 {
		t.Errorf("%d acara di kalender baru, mau 2", posts)
	}
}
func TestOKGoogleRevoked(t *testing.T) {
	e := qa(t)
	rev := false
	e.google(func(w http.ResponseWriter, r *http.Request) bool {
		if rev && r.URL.Path == "/token" {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
			return true
		}
		return false
	})
	rev = true
	e.add("/tambah A | 20-01-2027 | bulanan")
	e.run(e.b.SyncCalendar)
	e.has(e.last("sendMessage"), "terputus")
	if e.run(e.b.SyncCalendar) {
		t.Error("harus berhenti")
	}
	e.send("/google")
	e.last("sendMessage").button(t, "Hubungkan Google Calendar")
}
func TestOKDeleteWhileDisconnected(t *testing.T) {
	e := qa(t)
	var dels int
	e.google(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "DELETE" {
			dels++
		}
		return false
	})
	e.add("/tambah A | 20-01-2027 | bulanan")
	e.run(e.b.SyncCalendar)
	e.tap("goff")
	e.tap("del:1")
	if err := e.b.ConnectGoogle(context.Background(), e.user(), "r"); err != nil {
		t.Fatal(err)
	}
	e.run(e.b.SyncCalendar)
	if dels != 1 {
		t.Error("acara yang dihapus saat terputus tetap ada di kalender")
	}
}

func TestOKZoneAndDrafts(t *testing.T) {
	e := qa(t)
	e.send("/zona WITA")
	e.add("/tambah Rapat | 28-12-2026 10:00")
	e.now = utc(2026, 12, 28, 2, 0)
	d := e.drain()
	if len(d) != 1 || !strings.Contains(d[0], "10.00") {
		t.Errorf("%q", d)
	}
	_ = telegram.Button{}
}

// ---------- putaran kedua ----------

func TestBugFailedEmailCannotBeResent(t *testing.T) {
	e := qa(t)
	e.email("m1", "Tagihan PLN", "jatuh tempo 20 Jan")
	e.b.ProcessEmail(context.Background()) // gagal: belum ada key
	e.withAI()
	e.reply = `{"items":[{"kind":"reminder","title":"Tagihan PLN","date":"2027-01-20"}]}`
	e.email("m1", "Tagihan PLN", "jatuh tempo 20 Jan")
	if !e.run(e.b.ProcessEmail) {
		t.Error("email yang gagal dianggap ganda saat dikirim ulang")
	}
}
func TestBugDeletedCalendarNotNoticed(t *testing.T) {
	e := qa(t)
	gone, made := false, false
	e.google(func(w http.ResponseWriter, r *http.Request) bool {
		if gone && strings.Contains(r.URL.Path, "cal1") {
			w.WriteHeader(404)
			fmt.Fprint(w, `{}`)
			return true
		}
		made = made || gone && r.URL.Path == "/gcal/calendars"
		return false
	})
	e.add("/tambah A | 20-01-2027 | bulanan")
	e.run(e.b.SyncCalendar)
	gone = true
	e.run(e.b.SyncCalendar)
	e.send("/google")
	if !made {
		t.Errorf("kalender hilang, bot menjawab: %q", e.last("sendMessage").text())
	}
}
func TestBugSnoozeTomorrowAfterEvent(t *testing.T) {
	e := qa(t)
	e.add("/tambah Flight | 26-12-2026 06:00")
	e.now = utc(2026, 12, 25, 22, 0) // 05.00 WIB, satu jam sebelumnya
	e.now = utc(2026, 12, 25, 12, 0)
	e.b.Now = func() time.Time { return e.now }
	e.tap(fmt.Sprintf("snz:1:%d:1", utc(2026, 12, 25, 23, 0).Unix()))
	e.not(call{Body: map[string]any{"text": fmt.Sprint(e.last("answerCallbackQuery").Body["text"])}}, "besok pukul 08.00")
}
func TestBugKMWithUnit(t *testing.T) {
	e := qa(t)
	e.add("/oli Beat | 12000 | 2000")
	e.send("/km Beat 13.500 km")
	e.has(e.last("sendMessage"), "KM sekarang 13.500")
}
func TestBugZoneLowercase(t *testing.T) {
	e := qa(t)
	e.send("/zona asia/makassar")
	e.has(e.last("sendMessage"), "diubah")
}
func TestBugConfirmListsPassedLeads(t *testing.T) {
	e := qa(t)
	s := e.add("/tambah Pajak | 02-01-2027 | tahunan")
	if strings.Contains(s, "H-30") {
		t.Errorf("8 hari sebelum jatuh tempo masih menjanjikan H-30: %q", s)
	}
}
func TestBugTwoMissedOccurrences(t *testing.T) {
	e := qa(t)
	e.withAI()
	e.reply = `{"items":[{"kind":"reminder","title":"Obat","date":"2026-12-26","freq":"weekly","every":1}]}`
	e.send("x")
	e.tap(e.last("sendMessage").button(t, "Simpan"))
	e.now = utc(2027, 1, 2, 12, 0) // mati sejak 25 Des; 26 Des dan 2 Jan (hari ini) terlewat
	d := strings.Join(e.drain(), "|")
	if !strings.Contains(d, "2 Januari") {
		t.Errorf("kejadian hari ini tidak dikirim setelah server hidup: %q", d)
	}
}
func TestOKTypoFixByDelete(t *testing.T) {
	e := qa(t)
	e.add("/oli Beat | 12000 | 2000")
	e.send("130000")
	e.send("/kendaraan")
	e.tap(e.last("sendMessage").button(t, "Hapus"))
	if s := e.add("/oli Beat | 12500 | 2000"); !strings.Contains(s, "KM sekarang 12.500") {
		t.Error(s)
	}
}

func TestBugLeadNotShorterThanPeriod(t *testing.T) {
	e := qa(t)
	e.withAI()
	e.reply = `{"items":[{"kind":"reminder","title":"Arisan","date":"2027-01-04","time":"09:00","freq":"weekly","every":1,"lead_days":[1,7,10]}]}`
	e.send("x")
	p := e.last("sendMessage")
	e.has(p, "H-1, saat waktunya")
	e.not(p, "H-7") // bertabrakan dengan pekan sebelumnya, jadi tidak dijanjikan
	e.tap(p.button(t, "Simpan"))
	if got := e.walk(utc(2027, 1, 13, 0, 0), time.Hour); len(got) != 4 {
		t.Errorf("harus dua kali per pekan: %q", got)
	}
}
func TestLeadMinutes(t *testing.T) {
	e := qa(t)
	e.withAI()
	e.reply = `{"items":[{"kind":"reminder","title":"Kereta","date":"2027-01-04","time":"9:00","lead_minutes":[120]}]}`
	e.send("x")
	e.has(e.last("sendMessage"), "2 jam sebelumnya", "pukul 09.00")
}
func TestOddKMConfirm(t *testing.T) {
	e := qa(t)
	e.add("/oli Beat | 12000 | 2000")
	e.send("130000")
	c := e.last("sendMessage")
	e.has(c, "sepertinya keliru")
	e.tapAs(99, c.button(t, "Memang 130.000"))
	e.send("/kendaraan")
	e.has(e.last("sendMessage"), "KM sekarang 12.000")
	e.tap(c.button(t, "Memang 130.000"))
	e.has(e.last("sendMessage"), "KM sekarang 130.000")
}
