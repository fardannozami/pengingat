package schedule

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// expand adalah pengurai RRULE mandiri (RFC 5545) untuk subset yang dihasilkan RRule.
func expand(start time.Time, rule string, n int) (out []time.Time) {
	p := map[string]string{}
	for _, kv := range strings.Split(strings.TrimPrefix(rule, "RRULE:"), ";") {
		k, v, _ := strings.Cut(kv, "=")
		p[k] = v
	}
	var iv int
	fmt.Sscan(p["INTERVAL"], &iv)
	h, m, _ := start.Clock()
	for i := 0; len(out) < n; i++ {
		switch p["FREQ"] {
		case "DAILY":
			out = append(out, start.AddDate(0, 0, i*iv))
		case "WEEKLY":
			out = append(out, start.AddDate(0, 0, 7*i*iv))
		default:
			mo := i * iv
			if p["FREQ"] == "YEARLY" {
				mo *= 12
			}
			first := time.Date(start.Year(), start.Month()+time.Month(mo), 1, h, m, 0, 0, start.Location())
			days := []int{start.Day()}
			if s := p["BYMONTHDAY"]; s != "" {
				days = nil
				for _, x := range strings.Split(s, ",") {
					var d int
					fmt.Sscan(x, &d)
					days = append(days, d)
				}
			}
			var set []time.Time
			for _, d := range days {
				if t := first.AddDate(0, 0, d-1); t.Month() == first.Month() {
					set = append(set, t)
				}
			}
			if p["BYSETPOS"] == "-1" && len(set) > 0 {
				set = set[len(set)-1:]
			}
			for _, t := range set {
				if !t.Before(start) {
					out = append(out, t)
				}
			}
		}
	}
	return out[:n]
}

func TestOKRRuleMatchesAt(t *testing.T) {
	bad := 0
	for _, f := range []Freq{Daily, Weekly, Monthly, Yearly} {
		for _, every := range []int{1, 2, 3, 5, 12} {
			for d := time.Date(2023, 1, 1, 8, 0, 0, 0, jkt); d.Year() < 2025; d = d.AddDate(0, 0, 1) {
				r := Rule{d, f, every}
				for i, g := range expand(d, r.RRule(), 40) {
					if w, _ := r.At(i); !w.Equal(g) {
						if bad++; bad < 10 {
							t.Errorf("%v n=%d bot=%v rrule=%v", r, i, w, g)
						}
					}
				}
			}
		}
	}
}

// Dibandingkan dengan pencarian lugas: notifikasi minimum setelah `after`.
func TestOKNextIsEarliest(t *testing.T) {
	for _, f := range []Freq{Daily, Weekly, Monthly, Yearly} {
		for _, leads := range [][]int{nil, {30 * day, 7 * day, day}, {400 * day}, {60}} {
			r := Rule{at(2024, 1, 31, 8), f, 1}
			for a := at(2027, 1, 1, 9); a.Year() < 2028; a = a.AddDate(0, 0, 5) {
				n, _, ok := r.Next(leads, time.Time{}, a)
				var best time.Time
				for i := 0; i < 2500; i++ {
					d, _ := r.At(i)
					for _, l := range append([]int{0}, leads...) {
						if x := before(d, l); x.After(a) && (best.IsZero() || x.Before(best)) {
							best = x
						}
					}
				}
				if !ok || !n.Equal(best) {
					t.Fatalf("%s %v %v: %v mau %v", f, leads, a, n, best)
				}
			}
		}
	}
}
