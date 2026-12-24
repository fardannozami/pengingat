// Package store menyimpan data di PostgreSQL.
package store

import (
	"context"
	_ "embed"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fardannozami/pengingat/internal/ai"
	"github.com/fardannozami/pengingat/internal/schedule"
	"github.com/fardannozami/pengingat/internal/secret"
)

//go:embed schema.sql
var schema string

var (
	ErrNotFound = errors.New("tidak ditemukan")
	ErrLimit    = errors.New("batas tercapai")
	ErrPast     = errors.New("waktunya sudah lewat")
	ErrOddKM    = errors.New("KM tidak wajar")
)

// Batas per pengguna supaya satu akun tidak bisa memenuhi database.
const (
	maxReminders    = 500
	maxVehicles     = 20
	maxDrafts       = 300
	maxConfirms     = 3 // konfirmasi penerusan Gmail per hari
	maxEmailsPerDay = 50
	maxKMJump       = 20_000 // di atas ini kemungkinan besar salah ketik
)

type Store struct{ db *pgxpool.Pool }

func Open(ctx context.Context, url string) (*Store, error) {
	db, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	// Kunci advisory mencegah dua instance menjalankan skema bersamaan.
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(72160925)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, schema)
		return err
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

func (s *Store) Close()                         { s.db.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.db.Ping(ctx) }

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// must memetakan UPDATE yang tidak mengenai baris apa pun menjadi ErrNotFound.
func (s *Store) must(ctx context.Context, q string, args ...any) error {
	t, err := s.db.Exec(ctx, q, args...)
	if err == nil && t.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// ---- Pengguna ----

type User struct {
	ID, TelegramID   int64
	Name, TZ         string
	AIProvider       string
	AIKey            []byte
	EmailToken       string
	GoogleToken      []byte
	GoogleCalendarID string
}

func (u User) Loc() *time.Location { return loadLoc(u.TZ) }

func loadLoc(tz string) *time.Location {
	l, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return l
}

const userCols = `u.id, u.telegram_id, u.name, u.tz, u.ai_provider, u.ai_key, u.email_token, u.google_token, u.google_calendar_id`

func scanUser(r pgx.Row) (u User, err error) {
	err = notFound(r.Scan(&u.ID, &u.TelegramID, &u.Name, &u.TZ, &u.AIProvider, &u.AIKey, &u.EmailToken, &u.GoogleToken, &u.GoogleCalendarID))
	return
}

func (s *Store) EnsureUser(ctx context.Context, telegramID int64, name string) (User, error) {
	return scanUser(s.db.QueryRow(ctx, `INSERT INTO users AS u (telegram_id, name, email_token) VALUES ($1,$2,$3)
		ON CONFLICT (telegram_id) DO UPDATE SET name = excluded.name, blocked = false RETURNING `+userCols, telegramID, name, secret.Token(10)))
}

func (s *Store) User(ctx context.Context, id int64) (User, error) {
	return scanUser(s.db.QueryRow(ctx, `SELECT `+userCols+` FROM users u WHERE id=$1`, id))
}

func (s *Store) UserByEmailToken(ctx context.Context, token string) (User, error) {
	return scanUser(s.db.QueryRow(ctx, `SELECT `+userCols+` FROM users u WHERE email_token=$1 AND NOT blocked`, token))
}

func (s *Store) SetTZ(ctx context.Context, id int64, tz string) error {
	return s.must(ctx, `UPDATE users SET tz=$2 WHERE id=$1`, id, tz)
}

func (s *Store) SetAI(ctx context.Context, id int64, provider string, key []byte) error {
	return s.must(ctx, `UPDATE users SET ai_provider=$2, ai_key=$3 WHERE id=$1`, id, provider, key)
}

func (s *Store) RotateEmail(ctx context.Context, id int64) (string, error) {
	t := secret.Token(10)
	return t, s.must(ctx, `UPDATE users SET email_token=$2 WHERE id=$1`, id, t)
}

func (s *Store) SetBlocked(ctx context.Context, id int64) error {
	return s.must(ctx, `UPDATE users SET blocked=true WHERE id=$1`, id)
}

func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	return s.must(ctx, `DELETE FROM users WHERE id=$1`, id)
}

// SetGoogle menyimpan token. Pengingat hanya disinkronkan ulang bila kalendernya baru.
func (s *Store) SetGoogle(ctx context.Context, id int64, token []byte, calendarID string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var old string
		if err := tx.QueryRow(ctx, `SELECT google_calendar_id FROM users WHERE id=$1 FOR UPDATE`, id).Scan(&old); err != nil {
			return notFound(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET google_token=$2, google_calendar_id=$3 WHERE id=$1`, id, token, calendarID); err != nil {
			return err
		}
		if old == calendarID {
			return nil
		}
		_, err := tx.Exec(ctx, `UPDATE reminders SET cal_synced=(status='deleted'), cal_after=now(), cal_tries=0 WHERE user_id=$1`, id)
		return err
	})
}

// ClearGoogle memutus koneksi; id kalender disimpan agar bisa dipakai lagi.
func (s *Store) ClearGoogle(ctx context.Context, id int64) error {
	return s.must(ctx, `UPDATE users SET google_token=NULL WHERE id=$1`, id)
}

func (s *Store) NewState(ctx context.Context, userID int64) (string, error) {
	return s.newState(ctx, userID, nil)
}

// newState mengganti tautan lama milik pengguna, jadi jumlahnya selalu terbatas.
func (s *Store) newState(ctx context.Context, userID int64, token []byte) (string, error) {
	st := secret.Token(24)
	return st, pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM oauth_states WHERE user_id=$1`, userID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO oauth_states VALUES ($1,$2,now()+interval '15 minutes',$3)`, st, userID, token)
		return err
	})
}

// HoldGoogle menahan token sampai pemilik browser membuktikan akun Telegramnya.
func (s *Store) HoldGoogle(ctx context.Context, userID int64, token []byte) (string, error) {
	return s.newState(ctx, userID, token)
}

// TakeGoogle mengambil token yang ditahan. Kode milik akun lain ikut hangus dan
// menghasilkan ErrNotFound.
func (s *Store) TakeGoogle(ctx context.Context, userID int64, code string) (token []byte, err error) {
	var owner int64
	err = notFound(s.db.QueryRow(ctx, `DELETE FROM oauth_states WHERE state=$1 AND token IS NOT NULL AND expires_at>now() RETURNING user_id, token`, code).Scan(&owner, &token))
	if err == nil && owner != userID {
		return nil, ErrNotFound
	}
	return
}

func (s *Store) StateUser(ctx context.Context, state string) (User, error) {
	return scanUser(s.db.QueryRow(ctx, `SELECT `+userCols+` FROM oauth_states o JOIN users u ON u.id=o.user_id WHERE o.state=$1 AND o.token IS NULL AND o.expires_at>now()`, state))
}

// TakeState memakai state tepat satu kali.
func (s *Store) TakeState(ctx context.Context, state string) (User, error) {
	return scanUser(s.db.QueryRow(ctx, `WITH o AS (DELETE FROM oauth_states WHERE state=$1 AND token IS NULL AND expires_at>now() RETURNING user_id)
		SELECT `+userCols+` FROM o JOIN users u ON u.id=o.user_id`, state))
}

// ---- Usulan ----

func (s *Store) AddDraft(ctx context.Context, userID int64, it ai.Item) (id int64, err error) {
	err = s.db.QueryRow(ctx, `INSERT INTO drafts (user_id, item) VALUES ($1,$2) RETURNING id`, userID, it).Scan(&id)
	if err == nil {
		_, err = s.db.Exec(ctx, `DELETE FROM drafts WHERE user_id=$1 AND id<=(SELECT id FROM drafts WHERE user_id=$1 ORDER BY id DESC OFFSET $2 LIMIT 1)`, userID, maxDrafts)
	}
	return
}

// EmailDone menutup email dan menyimpan usulannya sekaligus, jadi usulan tidak
// hilang walau pengiriman ke Telegram gagal.
func (s *Store) EmailDone(ctx context.Context, e Email, userID int64, items []ai.Item, now time.Time) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		t, err := tx.Exec(ctx, `UPDATE emails SET status='done', body='', subject='' WHERE id=$1 AND status='queued'`, e.ID)
		if err != nil || t.RowsAffected() == 0 {
			return err
		}
		for _, it := range items {
			if _, err := tx.Exec(ctx, `INSERT INTO drafts (user_id, item, origin, send_after) VALUES ($1,$2,$3,$4)`, userID, it, e.Subject, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// SendDraft mengirim satu usulan email yang belum sampai ke pengguna.
func (s *Store) SendDraft(ctx context.Context, now time.Time, send func(u User, id int64, it ai.Item, origin string) error) (found bool, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var u User
		var id int64
		var it ai.Item
		var origin string
		e := tx.QueryRow(ctx, `SELECT d.id, d.item, d.origin, u.id, u.telegram_id, u.tz FROM drafts d JOIN users u ON u.id=d.user_id
			WHERE d.send_after<=$1 AND d.status='open' AND NOT u.blocked ORDER BY d.send_after, d.id LIMIT 1 FOR UPDATE OF d SKIP LOCKED`, now).
			Scan(&id, &it, &origin, &u.ID, &u.TelegramID, &u.TZ)
		if errors.Is(e, pgx.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		found = true
		var next *time.Time
		if send(u, id, it, origin) != nil {
			t := now.Add(5 * time.Minute)
			next = &t
		}
		_, e = tx.Exec(ctx, `UPDATE drafts SET send_after=$2 WHERE id=$1`, id, next)
		return e
	})
	return found, err // galat kirim sudah dicatat pengirimnya
}

// takeDraft menutup usulan sekali saja, jadi tombol yang ditekan dua kali aman.
func takeDraft(ctx context.Context, tx pgx.Tx, userID, id int64, status string) (it ai.Item, err error) {
	err = notFound(tx.QueryRow(ctx, `UPDATE drafts SET status=$3 WHERE id=$1 AND user_id=$2 AND status='open' RETURNING item`, id, userID, status).Scan(&it))
	return
}

func (s *Store) RejectDraft(ctx context.Context, userID, id int64) (it ai.Item, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		it, err = takeDraft(ctx, tx, userID, id, "rejected")
		return err
	})
	return
}

// AcceptDraft menyimpan usulan menjadi pengingat atau catatan kendaraan.
func (s *Store) AcceptDraft(ctx context.Context, u User, id int64, now time.Time) (it ai.Item, r Reminder, v Vehicle, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var e error
		// Mengunci baris pengguna membuat pemeriksaan batas di bawah aman dari balapan.
		if _, e = tx.Exec(ctx, `SELECT 1 FROM users WHERE id=$1 FOR UPDATE`, u.ID); e != nil {
			return e
		}
		if it, e = takeDraft(ctx, tx, u.ID, id, "saved"); e != nil {
			return e
		}
		if it.Kind == ai.KindOil {
			v, e = saveOil(ctx, tx, u, it, now)
		} else {
			r, e = saveReminder(ctx, tx, u, it, now)
		}
		return e
	})
	return
}

// ---- Pengingat ----

type Reminder struct {
	ID, UserID   int64
	Title, Notes string
	Anchor       time.Time // di zona TZ
	TZ           string
	AllDay       bool
	Freq         schedule.Freq
	Every        int
	Leads        []int
	Status       string
	DoneThrough  time.Time
	Due, Notify  *time.Time
	SnoozeDue    *time.Time
	SnoozeUntil  *time.Time
}

func (r Reminder) Rule() schedule.Rule {
	return schedule.Rule{Anchor: r.Anchor, Freq: r.Freq, Every: r.Every}
}

const remCols = `r.id, r.user_id, r.title, r.notes, r.anchor, r.tz, r.all_day, r.freq, r.every, r.leads, r.status, r.done_through, r.next_due, r.next_notify, r.snooze_due, r.snooze_until`

func (r *Reminder) dest() []any {
	return []any{&r.ID, &r.UserID, &r.Title, &r.Notes, &r.Anchor, &r.TZ, &r.AllDay, &r.Freq, &r.Every, &r.Leads, &r.Status,
		&r.DoneThrough, &r.Due, &r.Notify, &r.SnoozeDue, &r.SnoozeUntil}
}

func (r *Reminder) localize() {
	a := r.Anchor
	r.Anchor = time.Date(a.Year(), a.Month(), a.Day(), a.Hour(), a.Minute(), 0, 0, loadLoc(r.TZ))
}

func scanReminder(row pgx.Row) (r Reminder, err error) {
	err = notFound(row.Scan(r.dest()...))
	r.localize()
	return
}

// reschedule mengisi jadwal berikutnya setelah `after`.
func (r *Reminder) reschedule(after time.Time) {
	r.Due, r.Notify = nil, nil
	if n, d, ok := r.Rule().Next(r.Leads, r.DoneThrough, after); ok {
		r.Due, r.Notify = &d, &n
	}
}

func saveReminder(ctx context.Context, tx pgx.Tx, u User, it ai.Item, now time.Time) (Reminder, error) {
	r := Reminder{UserID: u.ID, Title: it.Title, Notes: it.Notes, TZ: u.TZ, AllDay: it.Time == "", Freq: it.Freq, Every: it.Every, Status: "active"}
	clock := it.Time
	if r.AllDay {
		clock = "08:00"
	}
	var err error
	if r.Anchor, err = time.ParseInLocation("2006-01-02 15:04", it.Date+" "+clock, u.Loc()); err != nil {
		return r, err
	}
	r.Leads = it.Leads
	if len(r.Leads) == 0 {
		r.Leads = append([]int{}, schedule.DefaultLeads(r.Freq, r.AllDay)...)
	}
	r.reschedule(now)
	// Seharian dan jatuh hari ini, tetapi sudah lewat pukul 08.00: ingatkan sekarang.
	if d, ok := r.Rule().Last(now); ok && r.AllDay && d.Format(time.DateOnly) == now.In(d.Location()).Format(time.DateOnly) {
		r.Due, r.Notify = &d, &now
	}
	if r.Notify == nil {
		return r, ErrPast
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM reminders WHERE user_id=$1 AND status='active'`, u.ID).Scan(&n); err != nil {
		return r, err
	}
	if n >= maxReminders {
		return r, ErrLimit
	}
	wall := time.Date(r.Anchor.Year(), r.Anchor.Month(), r.Anchor.Day(), r.Anchor.Hour(), r.Anchor.Minute(), 0, 0, time.UTC)
	err = tx.QueryRow(ctx, `INSERT INTO reminders (user_id,title,notes,anchor,tz,all_day,freq,every,leads,next_due,next_notify)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING id`,
		u.ID, r.Title, r.Notes, wall, r.TZ, r.AllDay, r.Freq, r.Every, r.Leads, r.Due, r.Notify).Scan(&r.ID)
	return r, err
}

func (s *Store) Reminders(ctx context.Context, userID int64) ([]Reminder, error) {
	rows, err := s.db.Query(ctx, `SELECT `+remCols+` FROM reminders r WHERE user_id=$1 AND status='active'
		ORDER BY coalesce(next_due, snooze_until), id`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Reminder, error) { return scanReminder(row) })
}

func (s *Store) Reminder(ctx context.Context, userID, id int64) (Reminder, error) {
	return scanReminder(s.db.QueryRow(ctx, `SELECT `+remCols+` FROM reminders r WHERE id=$1 AND user_id=$2 AND status<>'deleted'`, id, userID))
}

func (s *Store) DeleteReminder(ctx context.Context, userID, id int64) error {
	return s.must(ctx, `UPDATE reminders SET status='deleted', title='', notes='', cal_synced=false, cal_after=now(), cal_tries=0, snooze_until=NULL, snooze_due=NULL
		WHERE id=$1 AND user_id=$2 AND status<>'deleted'`, id, userID)
}

func (s *Store) Snooze(ctx context.Context, userID, id int64, due, until time.Time) error {
	return s.must(ctx, `UPDATE reminders SET snooze_due=$3, snooze_until=$4, status='active' WHERE id=$1 AND user_id=$2 AND status<>'deleted'`, id, userID, due, until)
}

// Complete menandai kejadian `due` selesai dan melompat ke kejadian berikutnya.
func (s *Store) Complete(ctx context.Context, userID, id int64, due, now time.Time) (r Reminder, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var e error
		r, e = scanReminder(tx.QueryRow(ctx, `SELECT `+remCols+` FROM reminders r WHERE id=$1 AND user_id=$2 AND status<>'deleted' FOR UPDATE`, id, userID))
		if e != nil {
			return e
		}
		if due.After(r.DoneThrough) {
			r.DoneThrough = due
		}
		// Tombol dari pesan lama tidak boleh menghapus tundaan atau notifikasi kejadian yang lebih baru.
		if r.SnoozeDue != nil && !r.SnoozeDue.After(due) {
			r.SnoozeDue, r.SnoozeUntil = nil, nil
		}
		if r.Due != nil && !r.Due.After(r.DoneThrough) {
			r.reschedule(now)
		}
		return saveSchedule(ctx, tx, &r)
	})
	return
}

func saveSchedule(ctx context.Context, tx pgx.Tx, r *Reminder) error {
	r.Status = "active"
	if r.Notify == nil && r.SnoozeUntil == nil {
		r.Status = "done"
	}
	_, err := tx.Exec(ctx, `UPDATE reminders SET done_through=$2, next_due=$3, next_notify=$4, snooze_due=$5, snooze_until=$6, status=$7 WHERE id=$1`,
		r.ID, r.DoneThrough, r.Due, r.Notify, r.SnoozeDue, r.SnoozeUntil, r.Status)
	return err
}

// NotifyOne mengambil satu pengingat yang waktunya tiba, menjalankan send, lalu
// memajukan jadwal. Baris terkunci selama pengiriman, jadi aman untuk banyak instance.
// Bila send gagal, dicoba lagi 2 menit kemudian.
func (s *Store) NotifyOne(ctx context.Context, now time.Time, send func(User, Reminder, time.Time) error) (found bool, err error) {
	var id int64
	defer func() {
		// Satu baris bermasalah tidak boleh menahan antrean pengguna lain.
		if err != nil && id != 0 {
			_, e := s.db.Exec(context.WithoutCancel(ctx), `UPDATE reminders SET
				next_notify=CASE WHEN next_notify<=$2 THEN $3 ELSE next_notify END,
				snooze_until=CASE WHEN snooze_until<=$2 THEN $3 ELSE snooze_until END WHERE id=$1`, id, now, now.Add(time.Hour))
			err = errors.Join(err, e)
		}
	}()
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var r Reminder
		var u User
		e := tx.QueryRow(ctx, `SELECT r.id FROM reminders r JOIN users u ON u.id=r.user_id
			WHERE r.status='active' AND NOT u.blocked AND (r.next_notify<=$1 OR r.snooze_until<=$1)
			ORDER BY least(r.next_notify, r.snooze_until) LIMIT 1 FOR UPDATE OF r SKIP LOCKED`, now).Scan(&id)
		if errors.Is(e, pgx.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		found = true
		if e = tx.QueryRow(ctx, `SELECT `+remCols+`, u.id, u.telegram_id, u.tz FROM reminders r JOIN users u ON u.id=r.user_id WHERE r.id=$1`, id).
			Scan(append(r.dest(), &u.ID, &u.TelegramID, &u.TZ)...); e != nil {
			return e
		}
		r.localize()
		snoozed := r.SnoozeUntil != nil && !r.SnoozeUntil.After(now)
		due := r.Due
		if snoozed {
			due = r.SnoozeDue
		} else if d, ok := r.Rule().Last(now); ok && d.After(*due) {
			due = &d // server sempat mati: kabarkan kejadian yang terbaru saja
		}
		if e := send(u, r, *due); e != nil {
			col := "next_notify"
			if snoozed {
				col = "snooze_until"
			}
			_, e = tx.Exec(ctx, `UPDATE reminders SET `+col+`=$2 WHERE id=$1`, r.ID, now.Add(2*time.Minute))
			return e
		}
		if snoozed {
			r.SnoozeDue, r.SnoozeUntil = nil, nil
		} else {
			r.reschedule(now)
		}
		return saveSchedule(ctx, tx, &r)
	})
	return
}

// ---- Kendaraan ----

type Vehicle struct {
	ID, UserID  int64
	Name        string
	LastOilKM   int
	LastOilDate time.Time
	IntervalKM  int
	CurrentKM   int
	CurrentAt   time.Time
}

func (v Vehicle) Remaining() int { return v.LastOilKM + v.IntervalKM - v.CurrentKM }

// Forecast memperkirakan tanggal ganti oli dari rata-rata pemakaian.
func (v Vehicle) Forecast() (time.Time, bool) {
	days, km := int(v.CurrentAt.Sub(v.LastOilDate).Hours()/24), v.CurrentKM-v.LastOilKM
	if days < 7 || km <= 0 || v.Remaining() <= 0 {
		return time.Time{}, false
	}
	left := v.Remaining() * days / km
	return v.CurrentAt.AddDate(0, 0, left), left < 3650
}

const vehCols = `v.id, v.user_id, v.name, v.last_oil_km, v.last_oil_date, v.interval_km, v.current_km, v.current_km_at`

func (v *Vehicle) dest() []any {
	return []any{&v.ID, &v.UserID, &v.Name, &v.LastOilKM, &v.LastOilDate, &v.IntervalKM, &v.CurrentKM, &v.CurrentAt}
}

func scanVehicle(r pgx.Row) (v Vehicle, err error) { err = notFound(r.Scan(v.dest()...)); return }

// monthlyCheck mengembalikan tanggal `day` bulan depan pukul 09.00.
func monthlyCheck(now time.Time, day int) time.Time {
	first := time.Date(now.Year(), now.Month()+1, 1, 9, 0, 0, 0, now.Location())
	return first.AddDate(0, 0, min(day, first.AddDate(0, 1, -1).Day())-1)
}

func saveOil(ctx context.Context, tx pgx.Tx, u User, it ai.Item, now time.Time) (Vehicle, error) {
	now = now.In(u.Loc())
	today, date := now.Format(time.DateOnly), it.Date
	if date == "" || date > today {
		date = today
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM vehicles WHERE user_id=$1 AND lower(name)<>lower($2)`, u.ID, it.Title).Scan(&n); err != nil {
		return Vehicle{}, err
	}
	if n >= maxVehicles {
		return Vehicle{}, ErrLimit
	}
	return scanVehicle(tx.QueryRow(ctx, `INSERT INTO vehicles AS v (user_id,name,last_oil_km,last_oil_date,interval_km,current_km,current_km_at,next_check,check_day)
		VALUES ($1,$2,$3,$4::text::date,$5,$3,$4::text::date,$6,$8)
		ON CONFLICT (user_id, lower(name)) DO UPDATE SET last_oil_km=excluded.last_oil_km, last_oil_date=excluded.last_oil_date,
			interval_km=excluded.interval_km, next_check=excluded.next_check, check_day=excluded.check_day,
			-- Ganti oli hari ini berarti KM-nya juga KM sekarang, termasuk untuk membetulkan salah ketik.
			current_km_at=CASE WHEN $4<>$7 AND v.current_km>excluded.current_km THEN v.current_km_at ELSE excluded.current_km_at END,
			current_km=CASE WHEN $4<>$7 THEN greatest(v.current_km, excluded.current_km) ELSE excluded.current_km END
		RETURNING `+vehCols, u.ID, it.Title, it.KM, date, it.IntervalKM, monthlyCheck(now, now.Day()), today, now.Day()))
}

func (s *Store) Vehicles(ctx context.Context, userID int64) ([]Vehicle, error) {
	rows, err := s.db.Query(ctx, `SELECT `+vehCols+` FROM vehicles v WHERE user_id=$1 ORDER BY lower(name)`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Vehicle, error) { return scanVehicle(r) })
}

// SetKM mencatat KM saat ini. KM yang mundur atau melonjak jauh ditolak dengan
// ErrOddKM kecuali force, yaitu setelah pengguna menegaskannya.
func (s *Store) SetKM(ctx context.Context, u User, vehicleID int64, km int, force bool, now time.Time) (Vehicle, error) {
	v, err := scanVehicle(s.db.QueryRow(ctx, `UPDATE vehicles v SET current_km=$3, current_km_at=$4::text::date
		WHERE id=$1 AND user_id=$2 AND ($5 OR $3 BETWEEN current_km AND current_km+$6) RETURNING `+vehCols,
		vehicleID, u.ID, km, now.In(u.Loc()).Format(time.DateOnly), force, maxKMJump))
	if !errors.Is(err, ErrNotFound) {
		return v, err
	}
	v, err = scanVehicle(s.db.QueryRow(ctx, `SELECT `+vehCols+` FROM vehicles v WHERE id=$1 AND user_id=$2`, vehicleID, u.ID))
	if err == nil {
		err = ErrOddKM
	}
	return v, err
}

// OilChanged mencatat ganti oli pada KM terakhir yang dilaporkan. lastOil adalah
// KM ganti oli saat tombolnya dibuat, supaya tombol di pesan lama tidak berlaku.
func (s *Store) OilChanged(ctx context.Context, u User, vehicleID int64, lastOil int, now time.Time) (Vehicle, error) {
	now = now.In(u.Loc())
	return scanVehicle(s.db.QueryRow(ctx, `UPDATE vehicles v SET last_oil_km=current_km, last_oil_date=$3::text::date, current_km_at=$3::text::date, next_check=$4, check_day=$5
		WHERE id=$1 AND user_id=$2 AND last_oil_km=$6 RETURNING `+vehCols, vehicleID, u.ID, now.Format(time.DateOnly), monthlyCheck(now, now.Day()), now.Day(), lastOil))
}

func (s *Store) DeleteVehicle(ctx context.Context, userID, id int64) error {
	return s.must(ctx, `DELETE FROM vehicles WHERE id=$1 AND user_id=$2`, id, userID)
}

func (s *Store) AddPrompt(ctx context.Context, userID, messageID, vehicleID int64) error {
	_, err := s.db.Exec(ctx, `INSERT INTO prompts VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, userID, messageID, vehicleID)
	return err
}

func (s *Store) PromptVehicle(ctx context.Context, userID, messageID int64) (id int64, err error) {
	err = notFound(s.db.QueryRow(ctx, `SELECT vehicle_id FROM prompts WHERE user_id=$1 AND message_id=$2`, userID, messageID).Scan(&id))
	return
}

// CheckOne menanyakan KM satu kendaraan yang jadwal bulanannya tiba.
func (s *Store) CheckOne(ctx context.Context, now time.Time, ask func(User, Vehicle) (int64, error)) (found bool, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var v Vehicle
		var u User
		var day int
		e := tx.QueryRow(ctx, `SELECT `+vehCols+`, v.check_day, u.id, u.telegram_id, u.tz FROM vehicles v JOIN users u ON u.id=v.user_id
			WHERE v.next_check<=$1 AND NOT u.blocked ORDER BY v.next_check LIMIT 1 FOR UPDATE OF v SKIP LOCKED`, now).
			Scan(append(v.dest(), &day, &u.ID, &u.TelegramID, &u.TZ)...)
		if errors.Is(e, pgx.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		found = true
		next := monthlyCheck(now.In(u.Loc()), day)
		if msg, e := ask(u, v); e != nil {
			next = now.Add(2 * time.Minute)
		} else if _, e := tx.Exec(ctx, `INSERT INTO prompts VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, u.ID, msg, v.ID); e != nil {
			return e
		}
		_, e = tx.Exec(ctx, `UPDATE vehicles SET next_check=$2 WHERE id=$1`, v.ID, next)
		return e
	})
	return
}

// ---- Email ----

type Email struct {
	ID            int64
	Subject, Body string
	Attempts      int
	CreatedAt     time.Time
}

// QueueEmail mengabaikan email ganda, kecuali yang dulu gagal, dan menolak bila
// melewati batas harian.
// full bernilai true untuk email terakhir yang masih muat hari itu.
func (s *Store) QueueEmail(ctx context.Context, userID int64, messageID, subject, body string) (full bool, err error) {
	err = s.withQuota(ctx, userID, "status<>'confirm'", maxEmailsPerDay, func(tx pgx.Tx, n int) error {
		t, err := tx.Exec(ctx, `INSERT INTO emails (user_id,message_id,subject,body) VALUES ($1,$2,$3,$4)
		ON CONFLICT (user_id,message_id) DO UPDATE SET subject=excluded.subject, body=excluded.body, status='queued', attempts=0, run_after=now(), leased_until=NULL, created_at=now()
		WHERE emails.status='failed'`, userID, messageID, subject, body)
		full = t.RowsAffected() > 0 && n+1 == maxEmailsPerDay
		return err
	})
	return
}

// AllowConfirm membatasi dan menyaring ganda email konfirmasi penerusan Gmail.
func (s *Store) AllowConfirm(ctx context.Context, userID int64, messageID string) (ok bool, err error) {
	err = s.withQuota(ctx, userID, "status='confirm'", maxConfirms, func(tx pgx.Tx, _ int) error {
		t, err := tx.Exec(ctx, `INSERT INTO emails (user_id,message_id,subject,body,status) VALUES ($1,$2,'','','confirm') ON CONFLICT DO NOTHING`, userID, "gmail:"+messageID)
		ok = t.RowsAffected() > 0
		return err
	})
	return
}

// withQuota menghitung dan menyisipkan sambil mengunci baris pengguna, jadi
// kiriman paralel tidak bisa menembus batas.
func (s *Store) withQuota(ctx context.Context, userID int64, where string, limit int, insert func(pgx.Tx, int) error) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM users WHERE id=$1 FOR UPDATE`, userID); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM emails WHERE user_id=$1 AND created_at>now()-interval '1 day' AND `+where, userID).Scan(&n); err != nil {
			return err
		}
		if n >= limit {
			return ErrLimit
		}
		return insert(tx, n)
	})
}

// LeaseEmail menyewa satu email selama 5 menit; bila proses mati, email kembali ke
// antrean. Tiap pengguna hanya diproses satu email pada satu waktu.
func (s *Store) LeaseEmail(ctx context.Context) (e Email, u User, err error) {
	var uid int64
	err = notFound(s.db.QueryRow(ctx, `UPDATE emails SET attempts=attempts+1, run_after=now()+interval '5 minutes', leased_until=now()+interval '5 minutes' WHERE id=(
		SELECT e.id FROM emails e WHERE status='queued' AND run_after<=now()
			AND NOT EXISTS (SELECT 1 FROM emails b WHERE b.user_id=e.user_id AND b.status='queued' AND b.leased_until>now())
		ORDER BY run_after LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING id, user_id, subject, body, attempts, created_at`).Scan(&e.ID, &uid, &e.Subject, &e.Body, &e.Attempts, &e.CreatedAt))
	if err == nil {
		u, err = s.User(ctx, uid)
	}
	return
}

func (s *Store) FinishEmail(ctx context.Context, id int64, status string) error {
	return s.must(ctx, `UPDATE emails SET status=$2, body='', subject='' WHERE id=$1`, id, status)
}

func (s *Store) RetryEmail(ctx context.Context, id int64, wait time.Duration) error {
	return s.must(ctx, `UPDATE emails SET run_after=$2, leased_until=NULL WHERE id=$1`, id, time.Now().Add(wait))
}

// DeferEmail menunggu kuota AI pulih tanpa menghitungnya sebagai percobaan gagal.
func (s *Store) DeferEmail(ctx context.Context, id int64) error {
	return s.must(ctx, `UPDATE emails SET run_after=now()+interval '1 hour', attempts=attempts-1, leased_until=NULL WHERE id=$1`, id)
}

// ---- Sinkronisasi kalender ----

// LeaseSync menyewa satu pengingat yang belum sama dengan Google Calendar.
func (s *Store) LeaseSync(ctx context.Context) (r Reminder, u User, err error) {
	r, err = scanReminder(s.db.QueryRow(ctx, `UPDATE reminders r SET cal_after=now()+interval '10 minutes' WHERE id=(
		SELECT x.id FROM reminders x JOIN users u ON u.id=x.user_id
		WHERE NOT x.cal_synced AND x.cal_after<=now() AND u.google_token IS NOT NULL
		ORDER BY x.cal_after LIMIT 1 FOR UPDATE OF x SKIP LOCKED) RETURNING `+remCols))
	if err == nil {
		u, err = s.User(ctx, r.UserID)
	}
	return
}

// MarkSynced hanya berlaku bila status tidak berubah selama sinkronisasi berjalan.
func (s *Store) MarkSynced(ctx context.Context, r Reminder) error {
	_, err := s.db.Exec(ctx, `UPDATE reminders SET cal_synced=true, cal_tries=0 WHERE id=$1 AND (status='deleted')=$2`, r.ID, r.Status == "deleted")
	return err
}

// SyncFailed menunda semua sinkronisasi pengguna itu dengan jeda yang terus
// berlipat, supaya akun bermasalah tidak menyita giliran pengguna lain.
func (s *Store) SyncFailed(ctx context.Context, r Reminder) error {
	_, err := s.db.Exec(ctx, `WITH t AS (UPDATE reminders SET cal_tries=least(cal_tries+1, 8) WHERE id=$1 RETURNING cal_tries)
		UPDATE reminders r SET cal_after=greatest(r.cal_after, now()+interval '5 minutes'*power(2, t.cal_tries)) FROM t
		WHERE r.user_id=$2 AND NOT r.cal_synced AND r.id<>$1`, r.ID, r.UserID)
	if err == nil {
		_, err = s.db.Exec(ctx, `UPDATE reminders SET cal_after=now()+interval '5 minutes'*power(2, cal_tries) WHERE id=$1`, r.ID)
	}
	return err
}

// Cleanup menghapus data sementara yang tidak dibutuhkan lagi.
func (s *Store) Cleanup(ctx context.Context) error {
	for _, q := range []string{
		`DELETE FROM oauth_states WHERE expires_at<now()`,
		`DELETE FROM drafts WHERE created_at<now()-interval '30 days'`,
		`DELETE FROM emails WHERE created_at<now()-interval '30 days'`,
		`DELETE FROM reminders WHERE status='done' AND freq='once' AND anchor<now()-interval '90 days'`,
		`DELETE FROM prompts WHERE created_at<now()-interval '90 days'`,
		`DELETE FROM reminders r USING users u WHERE u.id=r.user_id AND r.status='deleted' AND (r.cal_synced OR u.google_token IS NULL) AND r.created_at<now()-interval '1 day'`,
	} {
		if _, err := s.db.Exec(ctx, q); err != nil {
			return err
		}
	}
	return nil
}
