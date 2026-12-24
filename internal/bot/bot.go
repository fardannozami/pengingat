// Package bot menangani percakapan Telegram dan pekerjaan terjadwal.
package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/fardannozami/pengingat/internal/ai"
	"github.com/fardannozami/pengingat/internal/config"
	"github.com/fardannozami/pengingat/internal/gcal"
	"github.com/fardannozami/pengingat/internal/secret"
	"github.com/fardannozami/pengingat/internal/store"
	"github.com/fardannozami/pengingat/internal/telegram"
)

type Bot struct {
	TG    *telegram.Client
	Store *store.Store
	AI    *ai.Client
	Cal   *gcal.Client // nil bila tidak dikonfigurasi
	Box   *secret.Box
	Cfg   config.Config
	Now   func() time.Time
}

var Commands = [][2]string{
	{"daftar", "Lihat dan hapus pengingat"},
	{"kendaraan", "KM dan jadwal ganti oli"},
	{"tambah", "Tambah pengingat tanpa AI"},
	{"oli", "Catat ganti oli"},
	{"km", "Laporkan KM saat ini"},
	{"google", "Hubungkan Google Calendar"},
	{"email", "Pengingat dari email"},
	{"ai", "Pasang API key Gemini atau Groq"},
	{"zona", "Ubah zona waktu"},
	{"bantuan", "Cara pakai"},
	{"hapusakun", "Hapus semua data"},
}

const shards = 32

// Run membaca pembaruan Telegram. Pesan satu chat diproses berurutan, sedangkan
// chat lain tidak ikut menunggu panggilan AI yang lambat.
func (b *Bot) Run(ctx context.Context) {
	var queues [shards]chan telegram.Update
	for i := range queues {
		queues[i] = make(chan telegram.Update, 64)
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case u := <-queues[i]:
					b.safeHandle(ctx, u)
				}
			}
		}()
	}
	var offset int64
	for ctx.Err() == nil {
		ups, err := b.TG.Updates(ctx, offset)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("ambil pembaruan", "err", err)
				sleep(ctx, 3*time.Second)
			}
			continue
		}
		for _, u := range ups {
			offset = u.ID + 1
			var from int64
			if u.Message != nil && u.Message.From != nil {
				from = u.Message.From.ID
			} else if u.Callback != nil {
				from = u.Callback.From.ID
			}
			select {
			case queues[uint64(from)%shards] <- u:
			case <-ctx.Done():
			}
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (b *Bot) safeHandle(ctx context.Context, u telegram.Update) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("panic saat menangani pembaruan", "update", u.ID, "panic", r)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	b.Handle(ctx, u)
}

func (b *Bot) Handle(ctx context.Context, up telegram.Update) {
	switch {
	case up.Callback != nil:
		b.onCallback(ctx, up.Callback)
	case up.Message != nil && up.Message.From != nil && up.Message.Chat.Type == "private":
		m := up.Message
		if m.Text == "" {
			m.Text = m.Caption
		}
		u, err := b.Store.EnsureUser(ctx, m.From.ID, m.From.FirstName)
		if err == nil {
			err = b.onMessage(ctx, u, m)
		}
		if err != nil {
			slog.Error("menangani pesan", "err", err)
			b.say(ctx, m.Chat.ID, "Ada gangguan di server, pesan ini belum diproses. Coba kirim lagi sebentar lagi.")
		}
	}
}

func (b *Bot) say(ctx context.Context, chat int64, html string, rows ...[]telegram.Button) {
	if _, err := b.TG.Send(ctx, chat, html, rows...); err != nil {
		slog.Error("kirim pesan", "err", err)
	}
}

func (b *Bot) onMessage(ctx context.Context, u store.User, m *telegram.Message) error {
	text := strings.TrimSpace(m.Text)
	if text == "" {
		b.say(ctx, u.TelegramID, "Baru bisa membaca teks. Ketik pengingatnya, misalnya: <i>bayar listrik tiap tanggal 20</i>.")
		return nil
	}
	if p := keyProvider(text); p != "" {
		return b.saveKey(ctx, u, m.ID, p, text)
	}
	if strings.HasPrefix(text, "/") {
		cmd, arg := text, ""
		if i := strings.IndexFunc(text, unicode.IsSpace); i > 0 {
			cmd, arg = text[:i], text[i:]
		}
		cmd, _, _ = strings.Cut(cmd[1:], "@")
		return b.onCommand(ctx, u, m, strings.ToLower(cmd), strings.TrimSpace(arg))
	}
	if m.ReplyTo != nil {
		id, err := b.Store.PromptVehicle(ctx, u.ID, m.ReplyTo.ID)
		if err == nil {
			km, ok := parseKM(text)
			if !ok {
				b.say(ctx, u.TelegramID, "Balas dengan angka KM saja, misalnya <code>15300</code>.")
				return nil
			}
			return b.recordKM(ctx, u, id, km, false)
		}
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	if km, ok := parseKM(text); ok {
		if m.ReplyTo != nil { // membalas pertanyaan yang kendaraannya sudah dihapus
			return b.askVehicle(ctx, u, km)
		}
		return b.kmFor(ctx, u, "", km)
	}
	return b.freeText(ctx, u, text)
}

func (b *Bot) freeText(ctx context.Context, u store.User, text string) error {
	key, ok := b.aiKey(u)
	if !ok {
		b.say(ctx, u.TelegramID, "Untuk memahami kalimat bebas, pasang dulu API key gratis lewat /ai.\n\nTanpa AI, pakai format ini:\n<code>/tambah Bayar listrik | 20-01-2027 | bulanan</code>")
		return nil
	}
	res, err := b.AI.Extract(ctx, u.AIProvider, key, text, b.Now().In(u.Loc()), false)
	if err != nil {
		b.say(ctx, u.TelegramID, aiError(err))
		return nil
	}
	if len(res.Items) == 0 && res.Question == "" {
		b.say(ctx, u.TelegramID, "Belum ketemu yang perlu diingatkan. Sebutkan apa dan kapan, misalnya: <i>servis AC 3 Maret jam 9</i>.")
		return nil
	}
	for _, it := range res.Items {
		if it.Kind == ai.KindKM {
			err = b.kmFor(ctx, u, it.Title, it.KM)
		} else {
			err = b.propose(ctx, u, it)
		}
		if err != nil {
			return err
		}
	}
	if res.Question != "" {
		b.say(ctx, u.TelegramID, esc(res.Question)+"\n\nJawab dengan kalimat lengkap, misalnya: <i>pajak motor 5 Mei tiap tahun</i>.")
	}
	return nil
}

func (b *Bot) aiKey(u store.User) (string, bool) {
	if len(u.AIKey) == 0 {
		return "", false
	}
	k, err := b.Box.Open(u.AIKey, label("ai", u.ID))
	if err != nil {
		slog.Error("buka API key", "user", u.ID, "err", err)
	}
	return k, err == nil
}

func label(kind string, id int64) string { return kind + ":" + strconv.FormatInt(id, 10) }

func aiError(err error) string {
	switch {
	case errors.Is(err, ai.ErrKey):
		return "API key Anda ditolak. Pasang yang baru lewat /ai."
	case errors.Is(err, ai.ErrQuota):
		return "Kuota gratis AI Anda sedang habis. Coba lagi nanti, pasang penyedia lain lewat /ai, atau pakai /tambah."
	}
	slog.Warn("panggilan AI", "err", err)
	return "AI gagal membaca pesan ini. Coba lagi, atau pakai /tambah."
}

// propose menyimpan usulan dan meminta konfirmasi.
func (b *Bot) propose(ctx context.Context, u store.User, it ai.Item) error {
	id, err := b.Store.AddDraft(ctx, u.ID, it)
	if err != nil {
		return err
	}
	return b.askDraft(ctx, u, id, it, "")
}

func (b *Bot) askDraft(ctx context.Context, u store.User, id int64, it ai.Item, origin string) error {
	head := "Simpan ini?"
	if origin != "" {
		head = "Dari email <i>" + esc(origin) + "</i>. Simpan sebagai pengingat?"
	}
	_, err := b.TG.Send(ctx, u.TelegramID, head+"\n\n"+describe(it), []telegram.Button{
		{Text: "Simpan", Data: fmt.Sprintf("ok:%d", id)}, {Text: "Jangan simpan", Data: fmt.Sprintf("no:%d", id)}})
	return err
}

func (b *Bot) kmFor(ctx context.Context, u store.User, name string, km int) error {
	vs, err := b.Store.Vehicles(ctx, u.ID)
	if err != nil {
		return err
	}
	name = strings.ToLower(name)
	var hit []store.Vehicle
	for _, v := range vs {
		n := strings.ToLower(v.Name)
		if n == name {
			return b.recordKM(ctx, u, v.ID, km, false)
		}
		// "motor Beat" tetap mengenai "Beat". Nama asing tidak pernah ditebak.
		if name == "" || strings.Contains(name, n) || strings.Contains(n, name) {
			hit = append(hit, v)
		}
	}
	if len(hit) != 1 {
		return b.askVehicle(ctx, u, km)
	}
	return b.recordKM(ctx, u, hit[0].ID, km, false)
}

func (b *Bot) askVehicle(ctx context.Context, u store.User, km int) error {
	vs, err := b.Store.Vehicles(ctx, u.ID)
	if err != nil {
		return err
	}
	if len(vs) == 0 {
		b.say(ctx, u.TelegramID, "Belum ada kendaraan. Catat ganti oli terakhir dulu:\n<code>/oli Beat | 12000 | 2000</code>\n(nama, KM saat ganti oli, jarak ganti oli)")
		return nil
	}
	rows := [][]telegram.Button{}
	for _, v := range vs {
		rows = append(rows, []telegram.Button{{Text: v.Name, Data: fmt.Sprintf("km:%d:%d", v.ID, km)}})
	}
	b.say(ctx, u.TelegramID, "KM "+num(km)+" untuk kendaraan yang mana?\nKalau belum ada di sini, catat dulu dengan <code>/oli Nama | KM ganti oli | jarak</code>.", rows...)
	return nil
}

func (b *Bot) recordKM(ctx context.Context, u store.User, vehicleID int64, km int, force bool) error {
	v, err := b.Store.SetKM(ctx, u, vehicleID, km, force, b.Now())
	switch {
	case errors.Is(err, store.ErrNotFound):
		b.say(ctx, u.TelegramID, "Kendaraan itu sudah dihapus.")
		return nil
	case errors.Is(err, store.ErrOddKM):
		b.say(ctx, u.TelegramID, fmt.Sprintf("KM %s terakhir tercatat %s, jadi %s sepertinya keliru. Kirim angka yang benar, atau tegaskan kalau memang segitu.", esc(v.Name), num(v.CurrentKM), num(km)),
			[]telegram.Button{{Text: "Memang " + num(km), Data: fmt.Sprintf("kmf:%d:%d", v.ID, km)}})
		return nil
	case err != nil:
		return err
	}
	b.say(ctx, u.TelegramID, vehicleText(v), vehicleButtons(v)...)
	return nil
}

func vehicleButtons(v store.Vehicle) [][]telegram.Button {
	return [][]telegram.Button{{{Text: "Sudah ganti oli", Data: fmt.Sprintf("oil:%d:%d", v.ID, v.LastOilKM)}}}
}
