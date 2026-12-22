package domain

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/fault"
	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/store"
)

const dayFormat = "2006-01-02"

// shift is a working time in minutes from the midnight of the day on which it
// begins. The end is above 1440 when it lies on the next day.
type shift struct{ from, to int }

// parseHours reads working hours such as "06:00-14:00, 22:00-06:00". An end that
// is not after the start is on the next day. Empty means closed.
func parseHours(text string) ([]shift, error) {
	var out []shift
	for _, part := range strings.Split(text, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		a, b, ok := strings.Cut(part, "-")
		from, err1 := minute(a)
		to, err2 := minute(b)
		if !ok || err1 != nil || err2 != nil || from == 1440 {
			return nil, fmt.Errorf("write %q like 06:00-14:00", part)
		}
		if to <= from {
			to += 1440
		}
		out = append(out, shift{from, to})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].from < out[j].from })
	for i := 1; i < len(out); i++ {
		if out[i].from < out[i-1].to {
			return nil, fmt.Errorf("the times overlap")
		}
	}
	return out, nil
}

func minute(s string) (int, error) {
	if s = strings.TrimSpace(s); s == "24:00" {
		return 1440, nil
	}
	t, err := time.Parse("15:04", s)
	return t.Hour()*60 + t.Minute(), err
}

// span is a working or closed time.
type span struct {
	from, to time.Time
	open     bool
}

// spans splits the time around [from, to] into working and closed times. Working
// times are longer than the shifts by the minutes before and after them. Closed
// times are cut at noon and working times at midnight, so none is longer than a
// day and a long weekend gives a result every day.
func spans(c Calendar, exceptions map[string]string, before, after int64, from, to time.Time) []span {
	from, to = from.Local(), to.Local()
	at := func(day, minutes int) time.Time { // as the clock on the wall shows it, also when it changes
		return time.Date(from.Year(), from.Month(), from.Day()+day, 0, minutes, 0, 0, time.Local)
	}
	last := int(to.Sub(from).Hours()/24) + 3
	var work []span
	for d := -3; d <= last; d++ {
		day := at(d, 0)
		hours, special := exceptions[day.Format(dayFormat)]
		if !special {
			hours = c.Week[day.Weekday()]
		}
		list, err := parseHours(hours)
		if err != nil {
			continue // cannot happen: hours are checked before they are saved
		}
		for _, x := range list {
			a, b := at(d, x.from).Add(-time.Duration(before)*time.Minute), at(d, x.to).Add(time.Duration(after)*time.Minute)
			if n := len(work); n > 0 && !a.After(work[n-1].to) {
				if b.After(work[n-1].to) {
					work[n-1].to = b
				}
				continue
			}
			work = append(work, span{a, b, true})
		}
	}
	var out []span
	add := func(a, b time.Time, open bool) {
		for d := -4; d <= last+1; d++ {
			cut := at(d, 0)
			if !open {
				cut = at(d, 720)
			}
			if cut.After(a) && cut.Before(b) {
				out = append(out, span{a, cut, open})
				a = cut
			}
		}
		if b.After(a) {
			out = append(out, span{a, b, open})
		}
	}
	begin := at(-3, 0)
	for _, w := range work {
		add(begin, w.from, false)
		add(w.from, w.to, true)
		begin = w.to
	}
	add(begin, at(last+1, 0), false)
	keep := out[:0]
	for _, x := range out {
		if x.to.After(from) && x.from.Before(to) {
			keep = append(keep, x)
		}
	}
	return keep
}

// special returns the exceptions of a calendar by day. One for the calendar
// itself goes before one for all.
func (s *Service) special(tx *store.Tx, calendar int64) map[string]string {
	out := map[string]string{}
	for _, own := range []bool{false, true} {
		for _, x := range s.exceptions.List(tx, func(x Exception) bool {
			return !own && x.CalendarID == 0 || own && x.CalendarID == calendar
		}) {
			out[x.Day] = x.Hours
		}
	}
	return out
}

// CalendarRow is a calendar with the number of its meters.
type CalendarRow struct {
	Calendar
	Meters int
	Hours  float64 // of work in a normal week
}

// ExceptionRow is an exception with the name of its calendar.
type ExceptionRow struct {
	Exception
	Calendar string
}

// Date is the day of the exception.
func (x Exception) Date() time.Time {
	t, _ := time.ParseInLocation(dayFormat, x.Day, time.Local) // was checked when it was saved
	return t
}

// Calendars lists calendars by name, and exceptions with the latest first.
func (s *Service) Calendars() ([]CalendarRow, []ExceptionRow, error) {
	var out []CalendarRow
	var days []ExceptionRow
	err := s.db.View(func(tx *store.Tx) error {
		names := map[int64]string{0: "all"}
		for _, c := range s.calendars.List(tx, nil) {
			names[c.ID] = c.Name
			r := CalendarRow{Calendar: c, Meters: s.meters.Count(tx, func(m Meter) bool { return m.CalendarID == c.ID && m.Active })}
			for _, h := range c.Week {
				list, _ := parseHours(h) // was checked when it was saved
				for _, x := range list {
					r.Hours += float64(x.to-x.from) / 60
				}
			}
			out = append(out, r)
		}
		for _, x := range s.exceptions.List(tx, nil) {
			days = append(days, ExceptionRow{x, names[x.CalendarID]})
		}
		return nil
	})
	sort.SliceStable(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	sort.SliceStable(days, func(a, b int) bool { return days[a].Day > days[b].Day })
	return out, days, err
}

// CalendarByID returns one calendar.
func (s *Service) CalendarByID(id int64) (Calendar, error) {
	var c Calendar
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		c, err = s.calendars.Get(tx, id)
		return err
	})
	return c, err
}

// SaveCalendar adds a calendar (id 0) or changes one, and sorts the readings of
// its meters again.
func (s *Service) SaveCalendar(actor string, id int64, in Calendar) error {
	for d := range in.Week {
		list, err := parseHours(in.Week[d])
		if err != nil {
			return fault.Invalid(fmt.Sprintf("d%d", d), "%s: %v.", time.Weekday(d), err)
		}
		tomorrow, err := parseHours(in.Week[(d+1)%7])
		if err == nil && len(list) > 0 && len(tomorrow) > 0 && list[len(list)-1].to-1440 > tomorrow[0].from {
			return fault.Invalid(fmt.Sprintf("d%d", d), "%s runs into the first shift of the next day.", time.Weekday(d))
		}
	}
	return s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.calendars.First(tx, func(c Calendar) bool { return strings.EqualFold(c.Name, in.Name) && c.ID != id }); dup {
			return fault.Invalid("name", "There is a calendar with this name already.")
		}
		if id == 0 {
			in.Active = true
			if err := s.calendars.Insert(tx, &in); err != nil {
				return err
			}
			return s.audit.Add(tx, actor, "created", "calendar", in.ID, in.Name)
		}
		old, err := s.calendars.Get(tx, id)
		if err != nil {
			return err
		}
		if n := s.meters.Count(tx, func(m Meter) bool { return m.CalendarID == id && m.Active }); n > 0 && !in.Active {
			return fault.Invalid("active", "%d meters still use this calendar.", n)
		}
		in.Meta = old.Meta
		if err := s.calendars.Update(tx, &in); err != nil {
			return err
		}
		if err := s.resort(tx, func(m Meter) bool { return m.CalendarID == id }, time.Time{}); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "changed", "calendar", id, in.Name+": "+strings.Join(in.Week[:], " | "))
	})
}

// AddException sets other hours for one day.
func (s *Service) AddException(actor string, in Exception, day time.Time) error {
	if _, err := parseHours(in.Hours); err != nil {
		return fault.Invalid("hours", "%v.", err)
	}
	in.Day = day.Format(dayFormat)
	return s.db.Update(func(tx *store.Tx) error {
		if in.CalendarID != 0 {
			if _, err := s.calendars.Get(tx, in.CalendarID); err != nil {
				return fault.Invalid("calendar_id", "Choose a calendar.")
			}
		}
		if _, dup := s.exceptions.First(tx, func(x Exception) bool { return x.Day == in.Day && x.CalendarID == in.CalendarID }); dup {
			return fault.Invalid("day", "There is an exception for this day already. Delete it first.")
		}
		if err := s.exceptions.Insert(tx, &in); err != nil {
			return err
		}
		return s.exceptionChanged(tx, actor, "added", in)
	})
}

// DeleteException returns a day to its normal hours.
func (s *Service) DeleteException(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		x, err := s.exceptions.Get(tx, id)
		if err != nil {
			return err
		}
		if err := s.exceptions.Delete(tx, id); err != nil {
			return err
		}
		return s.exceptionChanged(tx, actor, "deleted", x)
	})
}

func (s *Service) exceptionChanged(tx *store.Tx, actor, action string, x Exception) error {
	if err := s.resort(tx, func(m Meter) bool { return x.CalendarID == 0 || m.CalendarID == x.CalendarID }, x.Date().AddDate(0, 0, -1)); err != nil {
		return err
	}
	hours := x.Hours
	if hours == "" {
		hours = "closed"
	}
	return s.audit.Add(tx, actor, action, "exception", x.ID, strings.TrimSpace(x.Day+" "+hours+" "+x.Note))
}
