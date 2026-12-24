package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	go loop(ctx, "email", 5*time.Second, b.ProcessEmail)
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

func (b *Bot) checkBlocked(ctx context.Context, u store.User, err error) error {
	if telegram.Blocked(err) {
		if e := b.Store.SetBlocked(ctx, u.ID); e != nil {
			slog.Error("tandai diblokir", "err", e)
		}
	}
	return err
}

func (b *Bot) Notify(ctx context.Context) (bool, error) {
	now := b.Now()
	return b.Store.NotifyOne(ctx, now, func(u store.User, r store.Reminder, due time.Time) error {
		ref := fmt.Sprintf("%d:%d", r.ID, due.Unix())
		_, err := b.TG.Send(ctx, u.TelegramID, notifyText(r, due, now), []telegram.Button{
			{Text: "Selesai", Data: "done:" + ref}, {Text: "1 jam lagi", Data: "snz:" + ref + ":0"}, {Text: "Besok", Data: "snz:" + ref + ":1"}})
		return b.checkBlocked(ctx, u, err)
	})
}

func (b *Bot) CheckVehicle(ctx context.Context) (bool, error) {
	return b.Store.CheckOne(ctx, b.Now(), func(u store.User, v store.Vehicle) (int64, error) {
		id, err := b.TG.Ask(ctx, u.TelegramID, fmt.Sprintf("Sekarang <b>%s</b> sudah KM berapa?\nTerakhir ganti oli di KM %s, berikutnya di KM %s.",
			esc(v.Name), num(v.LastOilKM), num(v.LastOilKM+v.IntervalKM)), "KM sekarang, misalnya "+num(v.CurrentKM+500))
		return id, b.checkBlocked(ctx, u, err)
	})
}

func (b *Bot) ProcessEmail(ctx context.Context) (bool, error) {
	e, u, err := b.Store.LeaseEmail(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	key, ok := b.aiKey(u)
	if !ok {
		return true, b.Store.FinishEmail(ctx, e.ID, "failed")
	}
	res, err := b.AI.Extract(ctx, u.AIProvider, key, "Subjek: "+e.Subject+"\n\n"+e.Body, b.Now().In(u.Loc()), true)
	switch {
	case errors.Is(err, ai.ErrKey) || (err != nil && e.Attempts >= 5):
		b.say(ctx, u.TelegramID, "Email <i>"+esc(e.Subject)+"</i> gagal dibaca. "+aiError(err))
		return true, b.Store.FinishEmail(ctx, e.ID, "failed")
	case errors.Is(err, ai.ErrQuota):
		return true, b.Store.RetryEmail(ctx, e.ID, time.Hour)
	case err != nil:
		slog.Warn("baca email", "err", err)
		return true, b.Store.RetryEmail(ctx, e.ID, time.Duration(e.Attempts)*time.Minute)
	}
	// Ditandai selesai lebih dulu agar kegagalan kirim tidak menggandakan usulan.
	if err := b.Store.FinishEmail(ctx, e.ID, "done"); err != nil {
		return true, err
	}
	for _, it := range res.Items {
		if it.Kind != ai.KindReminder {
			continue
		}
		if err := b.propose(ctx, u, it, e.Subject); err != nil {
			return true, b.checkBlocked(ctx, u, err)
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
		return true, err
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
		return true, b.ConnectGoogle(ctx, u, tok)
	case err != nil:
		return true, err // dicoba lagi 10 menit kemudian
	}
	return true, b.Store.MarkSynced(ctx, r)
}

// ConnectGoogle memastikan kalender tersedia lalu menyimpan token terenkripsi.
func (b *Bot) ConnectGoogle(ctx context.Context, u store.User, refresh string) error {
	cal, err := b.Cal.EnsureCalendar(ctx, refresh, u.GoogleCalendarID, u.TZ)
	if err != nil {
		return err
	}
	return b.Store.SetGoogle(ctx, u.ID, b.Box.Seal(refresh, label("google", u.ID)), cal)
}
