package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed crontab spec: the minutes it names, in whatever
// location it is asked about.
type Schedule struct {
	spec    string
	minute  uint64   // bit m: minute m, 0-59
	hour    uint64   // bit h: hour h, 0-23
	dom     uint64   // bit d: day of month d, 1-31
	month   uint64   // bit m: month m, 1-12
	dow     uint64   // bit w: weekday w, Sunday 0
	lastDOM bool     // L: the last day of the month
	lastDOW uint64   // bit w: the last weekday w of the month (5L)
	nthDOW  [7]uint8 // bit n of [w]: the nth weekday w of the month (5#2)
	// domStar and dowStar say the field starts with *: then a day must
	// match both day fields, and otherwise either, as in Vixie cron.
	domStar, dowStar bool
}

var macros = map[string]string{
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
	"@monthly":  "0 0 1 * *",
	"@weekly":   "0 0 * * 0",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@hourly":   "0 * * * *",
}

var (
	monthNames = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}
	dayNames   = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
)

// Parse reads a crontab spec: five fields, minute (0-59), hour (0-23), day
// of month (1-31), month (1-12 or JAN-DEC) and day of week (0-7 or SUN-SAT,
// Sunday being 0 and 7). A field is * or a comma-separated list of values,
// ranges (1-5) and steps (*/15, 0-30/10, and 5/20, from 5 to the field's
// last value). When both day fields are restricted a day matching either
// runs, and when either starts with * a day must match both, as in Vixie
// cron.
//
// Beyond the standard, as in Quartz: L in the day of month is its
// last day; in the day of week, 5L is the month's last Friday and 5#2 its
// second. The macros are @yearly (or @annually), @monthly, @weekly, @daily
// (or @midnight) and @hourly; @reboot is not a schedule.
func Parse(spec string) (*Schedule, error) {
	s, err := parse(spec)
	if err != nil {
		return nil, fmt.Errorf("cron: %w", err)
	}
	return s, nil
}

// parse is Parse, with errors that do not say they are cron's.
func parse(spec string) (*Schedule, error) {
	text := strings.TrimSpace(spec)
	if strings.HasPrefix(text, "@") {
		m, ok := macros[strings.ToLower(text)]
		if !ok {
			return nil, fmt.Errorf("%q: unknown macro", spec)
		}
		text = m
	}
	fields := strings.Fields(text)
	if len(fields) != 5 {
		return nil, fmt.Errorf("%q: want 5 fields, minute hour day-of-month month day-of-week, got %d", spec, len(fields))
	}
	s := &Schedule{spec: spec, domStar: fields[2][0] == '*', dowStar: fields[4][0] == '*'}
	for i, field := range [...]struct {
		name string
		mask *uint64
		item func(string) (uint64, error)
	}{
		{"minute", &s.minute, plain(0, 59, nil)},
		{"hour", &s.hour, plain(0, 23, nil)},
		{"day of month", &s.dom, s.parseDOM},
		{"month", &s.month, plain(1, 12, monthNames)},
		{"day of week", &s.dow, s.parseDOW},
	} {
		for item := range strings.SplitSeq(fields[i], ",") {
			mask, err := field.item(item)
			if err != nil {
				return nil, fmt.Errorf("%q: %s: %w", spec, field.name, err)
			}
			*field.mask |= mask
		}
	}
	return s, nil
}

// String is the spec s was parsed from.
func (s *Schedule) String() string { return s.spec }

// plain reads values, ranges and steps.
func plain(lo, hi int, names map[string]int) func(string) (uint64, error) {
	return func(item string) (uint64, error) {
		return parseItem(item, lo, hi, names)
	}
}

// parseDOM also accepts L for the last day of the month.
func (s *Schedule) parseDOM(item string) (uint64, error) {
	if strings.EqualFold(item, "L") {
		s.lastDOM = true
		return 0, nil
	}
	return parseItem(item, 1, 31, nil)
}

// parseDOW also accepts 5L and 5#2, and treats 7 as Sunday.
func (s *Schedule) parseDOW(item string) (uint64, error) {
	if day, ok := strings.CutSuffix(strings.ToUpper(item), "L"); ok {
		w, err := value(day, 0, 7, dayNames)
		if err != nil {
			return 0, err
		}
		s.lastDOW |= 1 << (w % 7)
		return 0, nil
	}
	if day, nth, ok := strings.Cut(item, "#"); ok {
		w, err := value(day, 0, 7, dayNames)
		if err != nil {
			return 0, err
		}
		n, err := value(nth, 1, 5, nil)
		if err != nil {
			return 0, fmt.Errorf("%q: %w", item, err)
		}
		s.nthDOW[w%7] |= 1 << n
		return 0, nil
	}
	mask, err := parseItem(item, 0, 7, dayNames)
	if mask&(1<<7) != 0 {
		mask = mask&^(1<<7) | 1
	}
	return mask, err
}

// parseItem reads *, a value, a range, or either of those with a step.
func parseItem(item string, lo, hi int, names map[string]int) (uint64, error) {
	rng, stepText, stepped := strings.Cut(item, "/")
	step := 1
	if stepped {
		n, err := strconv.Atoi(stepText)
		if err != nil || n < 1 {
			return 0, fmt.Errorf("%q: the step must be a positive number", item)
		}
		step = n
	}
	first, last := lo, hi
	switch from, to, isRange := strings.Cut(rng, "-"); {
	case rng == "*":
	case isRange:
		var err error
		if first, err = value(from, lo, hi, names); err != nil {
			return 0, err
		}
		if last, err = value(to, lo, hi, names); err != nil {
			return 0, err
		}
		if first > last {
			return 0, fmt.Errorf("%q: the range runs backwards", item)
		}
	default:
		var err error
		if first, err = value(rng, lo, hi, names); err != nil {
			return 0, err
		}
		if !stepped {
			last = first
		}
	}
	// The room left is checked before a step is taken: v += step could wrap
	// around for a step near the largest int (1/9223372036854775807) and
	// shift by a negative amount.
	var mask uint64
	for v := first; ; v += step {
		mask |= 1 << v
		if last-v < step {
			break
		}
	}
	return mask, nil
}

// value reads a number between lo and hi, or a name.
func value(text string, lo, hi int, names map[string]int) (int, error) {
	if v, ok := names[strings.ToLower(text)]; ok {
		return v, nil
	}
	v, err := strconv.Atoi(text)
	if err != nil {
		return 0, fmt.Errorf("%q is not a number", text)
	}
	if v < lo || v > hi {
		return 0, fmt.Errorf("%d is out of range %d-%d", v, lo, hi)
	}
	return v, nil
}

// maxYears bounds Next's search: the longest wait between two matches of a
// spec some date meets is 40 years, for February 29 on a given weekday
// across a year like 2100, as "0 0 * 2 SUN#5" waits from 2088 to 2128.
const maxYears = 41

// Next is the first minute after t that s names, in t's location, or the
// zero time if no date meets s (as for "0 0 30 2 *"). A minute that clocks
// skip never matches; one they repeat matches the first time only.
func (s *Schedule) Next(t time.Time) time.Time {
	// Offsets need not be whole minutes, so Truncate may miss a wall minute.
	m := advance(t.Round(0), 1)
	end := m.AddDate(maxYears, 0, 0)
	for m.Before(end) {
		hour, minute, sec := m.Clock()
		dayMinute := hour*60 + minute
		step := 1
		switch {
		case sec != 0: // a change of offset left m between wall minutes
		case s.month&(1<<int(m.Month())) == 0:
			step = (daysIn(m)-m.Day()+1)*24*60 - dayMinute
		case !s.dayMatches(m):
			step = 24*60 - dayMinute
		case s.hour&(1<<hour) == 0:
			step = 60 - minute
		case s.minute&(1<<minute) == 0, repeated(m):
		default:
			return m
		}
		m = advance(m, step)
	}
	return time.Time{}
}

// advance moves n wall minutes, stopping at a zone change to check it first.
func advance(t time.Time, n int) time.Time {
	elapsed := time.Duration(t.Second())*time.Second + time.Duration(t.Nanosecond())
	next := t.Add(time.Duration(n)*time.Minute - elapsed)
	if _, change := t.ZoneBounds(); !change.IsZero() && change.After(t) && change.Before(next) {
		return change
	}
	return next
}

// dayMatches reports whether s names the day of w.
func (s *Schedule) dayMatches(w time.Time) bool {
	d, last := w.Day(), daysIn(w)
	dom := s.dom&(1<<d) != 0 || s.lastDOM && d == last
	wd := w.Weekday()
	dow := s.dow&(1<<wd) != 0 ||
		s.lastDOW&(1<<wd) != 0 && d+7 > last ||
		s.nthDOW[wd]&(1<<((d-1)/7+1)) != 0
	if s.domStar || s.dowStar {
		return dom && dow
	}
	return dom || dow
}

// daysIn is the number of days in t's month.
func daysIn(t time.Time) int {
	return time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// repeated reports whether t falls in the second pass after a clock rollback.
func repeated(t time.Time) bool {
	start, _ := t.ZoneBounds()
	if start.IsZero() {
		return false
	}
	_, before := start.Add(-time.Second).Zone()
	_, now := t.Zone()
	return t.Sub(start) < time.Duration(before-now)*time.Second
}
