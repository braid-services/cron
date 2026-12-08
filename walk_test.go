package cron_test

import (
	"strconv"
	"strings"
	"time"
)

// reading is a spec as Parse's doc reads it, written apart from Parse: each
// field the set of values it names, and the day rules. FuzzNext checks
// Parse and Next against it.
type reading struct {
	minute, hour, dom, month, dow [60]bool
	lastDOM                       bool
	lastDOW                       [7]bool
	nthDOW                        [7][6]bool
	// a day field that starts with * makes a day match both, not either
	domStar, dowStar bool
}

var readMacros = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *",
	"@weekly": "0 0 * * 0", "@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
}

var (
	readMonths = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}
	readDays   = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
)

// read reads spec, or reports that the doc names no schedule by it.
func read(spec string) (*reading, bool) {
	text := strings.TrimSpace(spec)
	if strings.HasPrefix(text, "@") {
		m, ok := readMacros[strings.ToLower(text)]
		if !ok {
			return nil, false
		}
		text = m
	}
	f := strings.Fields(text)
	if len(f) != 5 {
		return nil, false
	}
	r := &reading{domStar: strings.HasPrefix(f[2], "*"), dowStar: strings.HasPrefix(f[4], "*")}
	ok := readField(f[0], 0, 59, nil, nil, &r.minute) &&
		readField(f[1], 0, 23, nil, nil, &r.hour) &&
		readField(f[2], 1, 31, nil, r.readDOM, &r.dom) &&
		readField(f[3], 1, 12, readMonths, nil, &r.month) &&
		readField(f[4], 0, 7, readDays, r.readDOW, &r.dow)
	if r.dow[7] {
		r.dow[0] = true
	}
	return r, ok
}

// readDOM takes L, the month's last day.
func (r *reading) readDOM(item string) (handled, ok bool) {
	if strings.EqualFold(item, "L") {
		r.lastDOM = true
		return true, true
	}
	return false, true
}

// readDOW takes 5L, the month's last Friday, and 5#2, its second.
func (r *reading) readDOW(item string) (handled, ok bool) {
	if day, isLast := strings.CutSuffix(strings.ToLower(item), "l"); isLast {
		w, ok := readValue(day, 0, 7, readDays)
		if ok {
			r.lastDOW[w%7] = true
		}
		return true, ok
	}
	if day, nth, isNth := strings.Cut(item, "#"); isNth {
		w, ok := readValue(day, 0, 7, readDays)
		n, okN := readValue(nth, 1, 5, nil)
		if ok && okN {
			r.nthDOW[w%7][n] = true
		}
		return true, ok && okN
	}
	return false, true
}

// readField sets in set each value field names: *, values, ranges, either
// with a step; special takes the items of its own field first.
func readField(field string, lo, hi int, names map[string]int, special func(string) (bool, bool), set *[60]bool) bool {
	for item := range strings.SplitSeq(field, ",") {
		if special != nil {
			if handled, ok := special(item); handled {
				if !ok {
					return false
				}
				continue
			}
		}
		base, stepText, stepped := strings.Cut(item, "/")
		step := 1
		if stepped {
			n, err := strconv.Atoi(stepText)
			if err != nil || n < 1 {
				return false
			}
			step = n
		}
		var a, b int
		switch from, to, isRange := strings.Cut(base, "-"); {
		case base == "*":
			a, b = lo, hi
		case isRange:
			var okA, okB bool
			a, okA = readValue(from, lo, hi, names)
			b, okB = readValue(to, lo, hi, names)
			if !okA || !okB || a > b {
				return false
			}
		default:
			var ok bool
			if a, ok = readValue(base, lo, hi, names); !ok {
				return false
			}
			b = a
			if stepped {
				b = hi
			}
		}
		for v := a; v <= b; v++ {
			if (v-a)%step == 0 {
				set[v] = true
			}
		}
	}
	return true
}

func readValue(text string, lo, hi int, names map[string]int) (int, bool) {
	if v, ok := names[strings.ToLower(text)]; ok {
		return v, true
	}
	v, err := strconv.Atoi(text)
	return v, err == nil && lo <= v && v <= hi
}

// names reports whether r names w's wall minute.
func (r *reading) names(w time.Time) bool {
	if !r.minute[w.Minute()] || !r.hour[w.Hour()] || !r.month[int(w.Month())] {
		return false
	}
	d, wd := w.Day(), int(w.Weekday())
	last := time.Date(w.Year(), w.Month()+1, 0, 12, 0, 0, 0, time.UTC).Day()
	dom := r.dom[d] || r.lastDOM && d == last
	dow := r.dow[wd] || r.lastDOW[wd] && d > last-7 || r.nthDOW[wd][(d+6)/7]
	if r.domStar || r.dowStar {
		return dom && dow
	}
	return dom || dow
}

// walk is the first minute after from, in from's location, that r names,
// looked for one wall minute at a time until limit; zero if none. A minute
// clocks repeat when they go back is named the first time only.
func (r *reading) walk(from, limit time.Time) time.Time {
	loc := from.Location()
	m := from.Add(time.Minute - time.Duration(from.Second())*time.Second - time.Duration(from.Nanosecond()))
	for m.Before(limit) {
		w := m.In(loc)
		if s, ns := w.Second(), w.Nanosecond(); s != 0 || ns != 0 {
			// The offset changed by a part of a minute: on to the next wall
			// minute.
			m = m.Add(time.Minute - time.Duration(s)*time.Second - time.Duration(ns))
			continue
		}
		if r.names(w) && !seenBefore(w) {
			return w
		}
		m = m.Add(time.Minute)
	}
	return time.Time{}
}

// seenBefore reports whether w's wall minute came at an earlier instant
// too: one that clocks went back over, within the six hours before.
func seenBefore(w time.Time) bool {
	_, off := w.Zone()
	if _, before := w.Add(-6 * time.Hour).Zone(); before == off {
		return false
	}
	for back := 15 * time.Minute; back <= 6*time.Hour; back += 15 * time.Minute {
		_, o := w.Add(-back).Zone()
		if o <= off {
			continue
		}
		e := w.Add(-time.Duration(o-off) * time.Second)
		if _, eo := e.Zone(); eo == o && e.Format("2006-01-02 15:04") == w.Format("2006-01-02 15:04") {
			return true
		}
	}
	return false
}
