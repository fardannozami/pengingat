package schedule

import (
	"testing"
	"time"
)

var jkt = time.FixedZone("WIB", 7*3600)

func at(y int, m time.Month, d, h int) time.Time { return time.Date(y, m, d, h, 0, 0, 0, jkt) }

func TestMonthEndDoesNotDrift(t *testing.T) {
	r := Rule{at(2027, 1, 31, 8), Monthly, 1}
	for n, want := range []time.Time{at(2027, 1, 31, 8), at(2027, 2, 28, 8), at(2027, 3, 31, 8), at(2027, 4, 30, 8)} {
		if got, _ := r.At(n); !got.Equal(want) {
			t.Errorf("n=%d: %v, mau %v", n, got, want)
		}
	}
}

func TestFiveYearly(t *testing.T) {
	r := Rule{at(2027, 3, 12, 8), Yearly, 5}
	leads := []int{30 * day, 7 * day}
	n, due, ok := r.Next(leads, time.Time{}, at(2026, 12, 25, 8))
	if !ok || !n.Equal(at(2027, 2, 10, 8)) || !due.Equal(at(2027, 3, 12, 8)) {
		t.Fatal(n, due, ok)
	}
	// Ditandai selesai lebih awal: langsung ke 2032.
	n, due, ok = r.Next(leads, due, n)
	if !ok || !n.Equal(at(2032, 2, 11, 8)) || !due.Equal(at(2032, 3, 12, 8)) {
		t.Fatal(n, due, ok)
	}
}

func TestOnce(t *testing.T) {
	r := Rule{at(2027, 1, 5, 10), Once, 1}
	// Kurang dari satu jam lagi: semua lead lewat, tetapi saat acara tetap diingatkan.
	n, _, ok := r.Next([]int{day, 60}, time.Time{}, at(2027, 1, 5, 9).Add(30*time.Minute))
	if !ok || !n.Equal(r.Anchor) {
		t.Fatal(n, ok)
	}
	if _, _, ok = r.Next(nil, time.Time{}, r.Anchor); ok {
		t.Fatal("acara yang sudah lewat tidak boleh dijadwalkan")
	}
}

func TestLeadLongerThanPeriod(t *testing.T) {
	r := Rule{at(2027, 1, 4, 8), Weekly, 1}
	n, due, _ := r.Next([]int{10 * day}, time.Time{}, at(2027, 1, 4, 8))
	if !n.Equal(at(2027, 1, 8, 8)) || !due.Equal(at(2027, 1, 18, 8)) {
		t.Fatal(n, due)
	}
}

func TestRRule(t *testing.T) {
	for _, c := range []struct {
		r    Rule
		want string
	}{
		{Rule{at(2027, 1, 20, 8), Monthly, 1}, "RRULE:FREQ=MONTHLY;INTERVAL=1"},
		{Rule{at(2027, 1, 31, 8), Monthly, 1}, "RRULE:FREQ=MONTHLY;INTERVAL=1;BYMONTHDAY=28,29,30,31;BYSETPOS=-1"},
		{Rule{at(2028, 2, 29, 8), Yearly, 1}, "RRULE:FREQ=YEARLY;INTERVAL=1;BYMONTH=2;BYMONTHDAY=28,29;BYSETPOS=-1"},
		{Rule{at(2028, 2, 29, 8), Once, 1}, ""},
	} {
		if got := c.r.RRule(); got != c.want {
			t.Errorf("%s, mau %s", got, c.want)
		}
	}
}
