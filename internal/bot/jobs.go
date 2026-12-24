package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/fardannozami/pengingat/internal/ai"
	"github.com/fardannozami/pengingat/internal/gcal"
	"github.com/fardannozami/pengingat/internal/store"
	"github.com/fardannozami/pengingat/internal/telegram"
)

// RunJobs menjalankan semua pekerjaan latar sampai ctx selesai.
func (b *Bot) RunJobs(ctx context.Context) {
	go loop(ctx, "notifikasi", 10*time.Second, b.Notify)
	go loop(ctx, "cek KM", time.Minute, b.CheckVehicle)
	for range 4 {
		go loop(ctx, "email", 5*time.Second, b.ProcessEmail)
	}
	go loop(ctx, "bersih-bersih", time.Hour, func(ctx context.Context) (bool, error) { return false, b.Store.Cleanup(ctx) })
	if b.Cal != nil {
		go loop(ctx, "kalender", 10*time.Second, b.SyncCalendar)
	}
}

// loop menghabiskan pekerjaan yang tersedia, lalu menunggu jeda berikutnya.
func loop(ctx context.Context, name string, every time.Duration, step func(context.Context) (bool, error)) {
	run := func() (more bool) {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic di pekerjaan", "job", name, "panic", r)
			}
		}()
		c, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		more, err := step(c)
		if err != nil && ctx.Err() == nil {
			slog.Error("pekerjaan gagal", "job", name, "err", err)
			return false
		}
		return more
	}
	for ctx.Err() == nil {
		if run() {
			sleep(ctx, 50*time.Millisecond) // batas kirim Telegram sekitar 30 pesan per detik
		} else {
			sleep(ctx, every)
		}
	}
}

// delivery mencatat hasil kirim di dalam transaksi. Penandaan blokir ditunda
// sampai transaksinya selesai agar tidak saling mengunci dengan hapus akun.
type delivery struct{ blocked int64 }

func (d *delivery) check(u store.User, err error) error {
	if err != nil {
		slog.Warn("pesan terjadwal gagal dikirim", "user", u.ID, "err", err)
		if telegram.Blocked(err) {
			d.blocked = u.ID
		}
	}
	return err
}

func (d *delivery) finish(ctx context.Context, b *Bot) {
	if d.blocked != 0 {
		if err := b.Store.SetBlocked(ctx, d.blocked); err != nil && !errors.Is(err, store.ErrNotFound) {
			slog.Error("tandai diblokir", "err", err)
		}
	}
}

func (b *Bot) Notify(ctx context.Context) (bool, error) {
	now := b.Now()
	var d delivery
	defer func() { d.finish(ctx, b) }()
	return b.Store.NotifyOne(ctx, now, func(u store.User, r store.Reminder, due time.Time) error {
		ref := fmt.Sprintf("%d:%d", r.ID, due.Unix())
		_, err := b.TG.Send(ctx, u.TelegramID, notifyText(r, due, now, u.TZ), []telegram.Button{
			{Text: "Selesai", Data: "done:" + ref}, {Text: "1 jam lagi", Data: "snz:" + ref + ":0"}, {Text: "Besok", Data: "snz:" + ref + ":1"}})
		return d.check(u, err)
	})
}

func (b *Bot) CheckVehicle(ctx context.Context) (bool, error) {
	var d delivery
	defer func() { d.finish(ctx, b) }()
	return b.Store.CheckOne(ctx, b.Now(), func(u store.User, v store.Vehicle) (int64, error) {
		id, err := b.TG.Ask(ctx, u.TelegramID, fmt.Sprintf("Sekarang <b>%s</b> sudah KM berapa?\nTerakhir ganti oli di KM %s, berikutnya di KM %s.",
			esc(v.Name), num(v.LastOilKM), num(v.LastOilKM+v.IntervalKM)), "KM sekarang, misalnya "+num(v.CurrentKM+500))
		return id, d.check(u, err)
	})
}

func (b *Bot) sendDraft(ctx context.Context) (bool, error) {
	var d delivery
	defer func() { d.finish(ctx, b) }()
	return b.Store.SendDraft(ctx, b.Now(), func(u store.User, id int64, it ai.Item, origin string) error {
		return d.check(u, b.askDraft(ctx, u, id, it, origin))
	})
}

func (b *Bot) ProcessEmail(ctx context.Context) (bool, error) {
	if sent, err := b.sendDraft(ctx); sent || err != nil {
		return sent, err
	}
	e, u, err := b.Store.LeaseEmail(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	key, ok := b.aiKey(u)
	if !ok {
		b.say(ctx, u.TelegramID, "Email <i>"+esc(e.Subject)+"</i> belum bisa dibaca karena API key belum terpasang. Pasang lewat /ai, lalu teruskan lagi emailnya.")
		return true, b.Store.FinishEmail(ctx, e.ID, "failed")
	}
	res, err := b.AI.Extract(ctx, u.AIProvider, key, "Subjek: "+e.Subject+"\n\n"+e.Body, b.Now().In(u.Loc()), true)
	switch {
	case errors.Is(err, ai.ErrQuota) && time.Since(e.CreatedAt) < 48*time.Hour:
		return true, b.Store.DeferEmail(ctx, e.ID)
	case errors.Is(err, ai.ErrKey), errors.Is(err, ai.ErrQuota), err != nil && e.Attempts >= 5:
		why := "Penyedia AI sedang bermasalah."
		if errors.Is(err, ai.ErrKey) {
			why = "API key Anda ditolak, pasang yang baru lewat /ai."
		} else if errors.Is(err, ai.ErrQuota) {
			why = "Kuota gratis AI Anda habis selama dua hari."
		}
		b.say(ctx, u.TelegramID, "Email <i>"+esc(e.Subject)+"</i> tidak terbaca. "+why+" Setelah itu, teruskan lagi emailnya.")
		return true, b.Store.FinishEmail(ctx, e.ID, "failed")
	case err != nil:
		slog.Warn("baca email", "err", err)
		return true, b.Store.RetryEmail(ctx, e.ID, time.Duration(e.Attempts)*time.Minute)
	}
	items := slices.DeleteFunc(res.Items, func(it ai.Item) bool { return it.Kind != ai.KindReminder })
	for i := range items {
		items[i].FromEmail()
	}
	if err := b.Store.EmailDone(ctx, e, u.ID, items, b.Now()); err != nil {
		return true, err
	}
	for sent := true; sent; {
		if sent, err = b.sendDraft(ctx); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (b *Bot) SyncCalendar(ctx context.Context) (bool, error) {
	r, u, err := b.Store.LeaseSync(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	tok, err := b.Box.Open(u.GoogleToken, label("google", u.ID))
	if err != nil {
		return true, b.syncFailed(ctx, r, err)
	}
	if r.Status == "deleted" {
		err = b.Cal.Delete(ctx, tok, u.GoogleCalendarID, r.ID)
	} else {
		err = b.Cal.Insert(ctx, tok, u.GoogleCalendarID, gcal.Event{ID: r.ID, Title: r.Title, Notes: r.Notes, Rule: r.Rule(), TZ: r.TZ, AllDay: r.AllDay})
	}
	switch {
	case errors.Is(err, gcal.ErrRevoked):
		b.say(ctx, u.TelegramID, "Google Calendar terputus karena aksesnya dicabut. Hubungkan lagi lewat /google. Pengingat di Telegram tetap jalan.")
		return true, b.Store.ClearGoogle(ctx, u.ID)
	case errors.Is(err, gcal.ErrNoCalendar): // kalendernya dihapus pengguna: buat ulang
		if err := b.ConnectGoogle(ctx, u, tok); err != nil {
			return true, b.syncFailed(ctx, r, err)
		}
		return true, nil
	case err != nil:
		return true, b.syncFailed(ctx, r, err)
	}
	return true, b.Store.MarkSynced(ctx, r)
}

func (b *Bot) syncFailed(ctx context.Context, r store.Reminder, err error) error {
	slog.Warn("sinkronisasi kalender", "user", r.UserID, "err", err)
	return b.Store.SyncFailed(ctx, r)
}

// HoldGoogle menyimpan token sementara sampai dikonfirmasi lewat /start.
func (b *Bot) HoldGoogle(ctx context.Context, u store.User, refresh string) (string, error) {
	return b.Store.HoldGoogle(ctx, u.ID, b.Box.Seal(refresh, label("google", u.ID)))
}

// ConnectGoogle memastikan kalender tersedia lalu menyimpan token terenkripsi.
func (b *Bot) ConnectGoogle(ctx context.Context, u store.User, refresh string) error {
	cal, err := b.Cal.EnsureCalendar(ctx, refresh, u.GoogleCalendarID, u.TZ)
	if err != nil {
		return err
	}
	return b.Store.SetGoogle(ctx, u.ID, b.Box.Seal(refresh, label("google", u.ID)), cal)
}
