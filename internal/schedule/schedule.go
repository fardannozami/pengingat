// Package schedule menghitung kejadian berulang dan waktu notifikasinya.
package schedule

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

type Freq string

const (
	Once    Freq = "once"
	Daily   Freq = "daily"
	Weekly  Freq = "weekly"
	Monthly Freq = "monthly"
	Yearly  Freq = "yearly"
)

func (f Freq) Valid() bool {
	return slices.Contains([]Freq{Once, Daily, Weekly, Monthly, Yearly}, f)
}

// Rule selalu dihitung dari Anchor, bukan dari kejadian sebelumnya, supaya
// tanggal 31 tidak bergeser permanen ke 28 setelah melewati Februari.
type Rule struct {
	Anchor time.Time // dalam zona waktu pengguna
	Freq   Freq
	Every  int
}

// At mengembalikan kejadian ke-n (mulai 0).
func (r Rule) At(n int) (time.Time, bool) {
	switch r.Freq {
	case Once:
		return r.Anchor, n == 0
	case Daily:
		return r.Anchor.AddDate(0, 0, n*r.Every), true
	case Weekly:
		return r.Anchor.AddDate(0, 0, 7*n*r.Every), true
	case Monthly:
		return addMonths(r.Anchor, n*r.Every), true
	case Yearly:
		return addMonths(r.Anchor, 12*n*r.Every), true
	}
	return time.Time{}, false
}

func addMonths(t time.Time, months int) time.Time {
	first := time.Date(t.Year(), t.Month()+time.Month(months), 1, t.Hour(), t.Minute(), 0, 0, t.Location())
	last := first.AddDate(0, 1, -1).Day()
	return first.AddDate(0, 0, min(t.Day(), last)-1)
}

const day = 24 * 60

func before(due time.Time, lead int) time.Time {
	if lead%day == 0 {
		return due.AddDate(0, 0, -lead/day)
	}
	return due.Add(-time.Duration(lead) * time.Minute)
}

// Next mencari notifikasi paling awal setelah `after`, dengan melewati
// kejadian sampai doneThrough. leads dalam menit; saat jatuh tempo selalu ikut.
func (r Rule) Next(leads []int, doneThrough, after time.Time) (notify, due time.Time, ok bool) {
	if r.Every < 1 || !r.Freq.Valid() {
		return
	}
	leads = append([]int{0}, leads...)
	maxLead := slices.Max(leads)
	for n := 0; ; n++ {
		d, exists := r.At(n)
		if !exists || (ok && before(d, maxLead).After(notify)) {
			return
		}
		if !d.After(doneThrough) {
			continue
		}
		for _, l := range leads {
			if t := before(d, l); t.After(after) && (!ok || t.Before(notify)) {
				notify, due, ok = t, d, true
			}
		}
	}
}

// Last mengembalikan kejadian terakhir yang sudah jatuh tempo pada `now`.
func (r Rule) Last(now time.Time) (last time.Time, ok bool) {
	if r.Every < 1 || !r.Freq.Valid() {
		return
	}
	for n := 0; ; n++ {
		d, exists := r.At(n)
		if !exists || d.After(now) {
			return
		}
		last, ok = d, true
	}
}

// FitLeads membuang jarak yang tidak lebih pendek dari periodenya, karena
// waktunya bertabrakan dengan notifikasi kejadian sebelumnya.
func FitLeads(leads []int, f Freq, every int) []int {
	period := map[Freq]int{Daily: 1, Weekly: 7, Monthly: 28, Yearly: 365}[f] * every * day
	out := []int{}
	for _, l := range leads {
		if l >= 0 && l <= 365*day && (period == 0 || l < period) && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

// DefaultLeads memberi jarak pengingat yang wajar bila pengguna tidak menyebutnya.
func DefaultLeads(f Freq, allDay bool) []int {
	switch f {
	case Yearly:
		return []int{30 * day, 7 * day, day}
	case Monthly:
		return []int{3 * day}
	case Once:
		if allDay {
			return []int{day}
		}
		return []int{day, 60}
	}
	if allDay {
		return nil
	}
	return []int{30}
}

// RRule menghasilkan aturan iCalendar yang setara dengan At.
func (r Rule) RRule() string {
	if r.Freq == Once {
		return ""
	}
	s := fmt.Sprintf("RRULE:FREQ=%s;INTERVAL=%d", strings.ToUpper(string(r.Freq)), r.Every)
	d := r.Anchor.Day()
	leap := r.Freq == Yearly && r.Anchor.Month() == time.February && d == 29
	if (r.Freq == Monthly && d > 28) || leap {
		if leap {
			s += ";BYMONTH=2"
		}
		days := "28"
		for i := 29; i <= d; i++ {
			days += fmt.Sprintf(",%d", i)
		}
		s += ";BYMONTHDAY=" + days + ";BYSETPOS=-1"
	}
	return s
}

func (r Rule) Label() string {
	unit := map[Freq]string{Daily: "hari", Weekly: "minggu", Monthly: "bulan", Yearly: "tahun"}[r.Freq]
	if unit == "" {
		return "sekali"
	}
	if r.Every == 1 {
		return "tiap " + unit
	}
	return fmt.Sprintf("tiap %d %s", r.Every, unit)
}
