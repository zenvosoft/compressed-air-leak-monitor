package domain

import (
	"sort"
	"strings"
	"time"

	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/audit"
	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/store"
)

// MeterRow is a meter with its latest results.
type MeterRow struct {
	Meter
	Calendar string
	LastAt   time.Time
	Flow     float64 // latest, m³/h
	HasFlow  bool
	Working  bool   // now, by the calendar
	Last     Period // latest judged closed time
	AlertID  int64
	Silent   bool
}

// State is the state of the meter in words.
func (r MeterRow) State() string {
	switch {
	case !r.Active:
		return "Not in use"
	case r.Silent:
		return "No data"
	case r.Last.ID == 0:
		return "Not judged yet"
	case r.Last.Kind != "":
		return KindNames[r.Last.Kind]
	}
	return "Normal"
}

// Kind is the badge colour.
func (r MeterRow) Kind() string {
	switch {
	case !r.Active, r.Last.ID == 0 && !r.Silent:
		return "muted"
	case r.Silent:
		return "warn"
	case r.Last.Kind != "":
		return "bad"
	}
	return "good"
}

func (s *Service) meterRows(tx *store.Tx, keep func(Meter) bool) []MeterRow {
	now := time.Now()
	cfg := s.config(tx)
	latest := map[int64]Period{}
	for _, p := range s.periods.List(tx, func(p Period) bool { return p.Judged }) {
		if old := latest[p.MeterID]; old.ID == 0 || p.From.After(old.From) {
			latest[p.MeterID] = p
		}
	}
	alerts := map[int64]int64{}
	for _, a := range s.alerts.List(tx, func(a Alert) bool { return a.Status != Resolved }) {
		alerts[a.MeterID] = a.ID
	}
	// The two latest readings of each meter: a counter needs both.
	two := map[int64][2]Reading{}
	for _, r := range s.readings.List(tx, nil) {
		x := two[r.MeterID]
		switch {
		case r.At.After(x[1].At):
			x[0], x[1] = x[1], r
		case r.At.After(x[0].At):
			x[0] = r
		}
		two[r.MeterID] = x
	}
	var out []MeterRow
	for _, m := range s.meters.List(tx, keep) {
		r := MeterRow{Meter: m, Last: latest[m.ID], AlertID: alerts[m.ID]}
		x := two[m.ID]
		r.LastAt = x[1].At
		r.Silent = m.Active && now.Sub(r.LastAt) > time.Duration(m.Gap)*time.Minute
		if !r.LastAt.IsZero() && !m.Counter {
			r.Flow, r.HasFlow = x[1].Value*flowUnits[m.Unit], true
		} else if m.Counter && x[0].ID != 0 {
			if list := pieces(m, x[:]); len(list) == 1 {
				r.Flow, r.HasFlow = list[0].flow, true
			}
		}
		if c, err := s.calendars.Get(tx, m.CalendarID); err == nil {
			r.Calendar = c.Name
			for _, t := range spans(c, s.special(tx, c.ID), cfg.Before, cfg.After, now, now.Add(time.Second)) {
				if !t.from.After(now) && t.to.After(now) {
					r.Working = t.open
				}
			}
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Active != out[b].Active {
			return out[a].Active
		}
		return out[a].Code < out[b].Code
	})
	return out
}

// Meters lists all meters by code, those in use first.
func (s *Service) Meters() ([]MeterRow, error) {
	var out []MeterRow
	err := s.db.View(func(tx *store.Tx) error { out = s.meterRows(tx, nil); return nil })
	return out, err
}

// Flow is one step of a flow curve.
type Flow struct {
	From, To time.Time
	Value    float64
}

// MeterPage is everything on the page of a meter.
type MeterPage struct {
	MeterRow
	From, To time.Time
	Flows    []Flow
	Closed   []Flow   // closed times, without a value
	Periods  []Period // latest first
	Alerts   []AlertRow
	Leaks    []LeakRow
	History  []audit.Entry
}

// MeterPage collects the page of a meter with the flow between two times.
func (s *Service) MeterPage(id int64, from, to time.Time) (MeterPage, error) {
	v := MeterPage{From: from, To: to}
	err := s.db.View(func(tx *store.Tx) error {
		m, err := s.meters.Get(tx, id)
		if err != nil {
			return err
		}
		v.MeterRow = s.meterRows(tx, func(m Meter) bool { return m.ID == id })[0]
		early := from.Add(-time.Duration(m.Gap) * time.Minute)
		list := s.readings.List(tx, func(r Reading) bool { return r.MeterID == id && !r.At.Before(early) && !r.At.After(to) })
		sort.Slice(list, func(a, b int) bool { return list[a].At.Before(list[b].At) })
		for _, p := range pieces(m, list) {
			if p.to.After(from) {
				v.Flows = append(v.Flows, Flow{p.from, p.to, p.flow})
			}
		}
		if c, err := s.calendars.Get(tx, m.CalendarID); err == nil {
			cfg := s.config(tx)
			for _, x := range spans(c, s.special(tx, c.ID), cfg.Before, cfg.After, from, to) {
				if !x.open {
					v.Closed = append(v.Closed, Flow{From: x.from, To: x.to})
				}
			}
		}
		v.Periods = s.periods.List(tx, func(p Period) bool { return p.MeterID == id })
		sort.Slice(v.Periods, func(a, b int) bool { return v.Periods[a].From.After(v.Periods[b].From) })
		v.Alerts = s.alertRows(tx, func(a Alert) bool { return a.MeterID == id })
		v.Leaks = s.leakRows(tx, func(l Leak) bool { return l.MeterID == id && (l.Status == Found || l.Status == Repaired) })
		v.History = s.audit.For(tx, "meter", id)
		return nil
	})
	return v, err
}

// Readings returns the raw readings of a meter, the latest first.
func (s *Service) Readings(id int64) (Meter, []Reading, error) {
	var m Meter
	var out []Reading
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		m, err = s.meters.Get(tx, id)
		out = s.readings.List(tx, func(r Reading) bool { return r.MeterID == id })
		return err
	})
	sort.Slice(out, func(a, b int) bool { return out[a].At.After(out[b].At) })
	return m, out, err
}

// AlertRow is an alert with its meter and what happened since.
type AlertRow struct {
	Alert
	Meter    Meter
	Abnormal []Period // closed times since the alert, without the first
	Last     Period   // latest judged closed time
}

// Calm reports that the latest closed time was normal again.
func (r AlertRow) Calm() bool {
	return r.Status != Resolved && r.Last.Kind == "" && r.Last.From.After(r.From)
}

func (s *Service) alertRows(tx *store.Tx, keep func(Alert) bool) []AlertRow {
	var out []AlertRow
	for _, a := range s.alerts.List(tx, keep) {
		r := AlertRow{Alert: a}
		r.Meter, _ = s.meters.Get(tx, a.MeterID)
		for _, p := range s.periods.List(tx, func(p Period) bool { return p.MeterID == a.MeterID && p.Judged }) {
			if p.From.After(r.Last.From) {
				r.Last = p
			}
			if p.Kind != "" && p.From.After(a.From) && (a.Status != Resolved || p.From.Before(a.DoneAt)) {
				r.Abnormal = append(r.Abnormal, p)
			}
		}
		out = append(out, r)
	}
	rank := map[string]int{Open: 0, Acknowledged: 1, Resolved: 2}
	sort.SliceStable(out, func(a, b int) bool {
		x, y := out[a], out[b]
		switch {
		case rank[x.Status] != rank[y.Status]:
			return rank[x.Status] < rank[y.Status]
		case x.Status != Resolved && x.Above != y.Above:
			return x.Above > y.Above
		}
		return x.ID > y.ID
	})
	return out
}

// Alerts lists alerts, those with the largest flow first. status "" means all
// unresolved, "all" means all.
func (s *Service) Alerts(status, q string) ([]AlertRow, error) {
	var out []AlertRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, r := range s.alertRows(tx, func(a Alert) bool {
			return status == "" && a.Status != Resolved || status == "all" || a.Status == status
		}) {
			if strings.Contains(strings.ToLower(r.No()+" "+r.Meter.Label()+" "+r.Meter.Area+" "+r.Plan+" "+r.Note), strings.ToLower(q)) {
				out = append(out, r)
			}
		}
		return nil
	})
	return out, err
}

// AlertByID returns an alert and its history.
func (s *Service) AlertByID(id int64) (AlertRow, []audit.Entry, error) {
	var r AlertRow
	var h []audit.Entry
	err := s.db.View(func(tx *store.Tx) error {
		if _, err := s.alerts.Get(tx, id); err != nil {
			return err
		}
		r = s.alertRows(tx, func(a Alert) bool { return a.ID == id })[0]
		h = s.audit.For(tx, "alert", id)
		return nil
	})
	return r, h, err
}

// LeakRow is a leak with its meter.
type LeakRow struct {
	Leak
	Meter Meter
}

func (s *Service) leakRows(tx *store.Tx, keep func(Leak) bool) []LeakRow {
	var out []LeakRow
	for _, l := range s.leaks.List(tx, keep) {
		r := LeakRow{Leak: l}
		if l.MeterID != 0 {
			r.Meter, _ = s.meters.Get(tx, l.MeterID)
		}
		out = append(out, r)
	}
	rank := map[string]int{Found: 0, Repaired: 1, Accepted: 2, Tight: 3}
	sort.SliceStable(out, func(a, b int) bool {
		if rank[out[a].Status] != rank[out[b].Status] {
			return rank[out[a].Status] < rank[out[b].Status]
		}
		return out[a].Flow > out[b].Flow
	})
	return out
}

// Leaks lists leaks, open ones first and the largest first. status "" means
// those that are not closed.
func (s *Service) Leaks(status, q string) ([]LeakRow, error) {
	var out []LeakRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, r := range s.leakRows(tx, func(l Leak) bool {
			return status == "" && (l.Status == Found || l.Status == Repaired) || status == "all" || l.Status == status
		}) {
			if strings.Contains(strings.ToLower(r.No()+" "+r.Place+" "+r.Part+" "+r.Meter.Label()+" "+r.Note), strings.ToLower(q)) {
				out = append(out, r)
			}
		}
		return nil
	})
	return out, err
}

// LeakByID returns a leak and its history.
func (s *Service) LeakByID(id int64) (LeakRow, []audit.Entry, error) {
	var r LeakRow
	var h []audit.Entry
	err := s.db.View(func(tx *store.Tx) error {
		if _, err := s.leaks.Get(tx, id); err != nil {
			return err
		}
		r = s.leakRows(tx, func(l Leak) bool { return l.ID == id })[0]
		h = s.audit.For(tx, "leak", id)
		return nil
	})
	return r, h, err
}

// Tests lists leak tests, the latest first.
func (s *Service) Tests() ([]Test, error) {
	var out []Test
	err := s.db.View(func(tx *store.Tx) error { out = s.tests.List(tx, nil); return nil })
	sort.SliceStable(out, func(a, b int) bool { return out[a].At.After(out[b].At) })
	return out, err
}

// Sum is what flowed in the working and closed times of a period.
type Sum struct {
	Meter        Meter
	OpenHours    float64 // with data
	OpenVolume   float64
	ClosedHours  float64
	ClosedVolume float64
	SteadyVolume float64 // steady flow × hours of the judged closed times
	SteadyHours  float64
	Closed       int // judged closed times
	Abnormal     int
}

// Steady is the average steady flow of the closed times, weighted by their hours.
func (x Sum) Steady() float64 { return divide(x.SteadyVolume, x.SteadyHours) }

// OpenFlow is the average flow in working times.
func (x Sum) OpenFlow() float64 { return divide(x.OpenVolume, x.OpenHours) }

// Share is steady flow ÷ average flow in working times × 100.
func (x Sum) Share() float64 { return divide(x.Steady(), x.OpenFlow()) * 100 }

func (x *Sum) add(p Period) {
	if p.Open {
		x.OpenHours += p.Hours
		x.OpenVolume += p.Volume
		return
	}
	x.ClosedHours += p.Hours
	x.ClosedVolume += p.Volume
	if p.Judged {
		x.Closed++
		x.SteadyVolume += p.Steady * p.Hours
		x.SteadyHours += p.Hours
		if p.Kind != "" {
			x.Abnormal++
		}
	}
}

func divide(a, b float64) float64 {
	if b == 0 {
		return 0
	}
	return a / b
}

// Week is the steady flow of all counted meters in a week.
type Week struct {
	Begin time.Time // Monday
	Flow  float64   // m³/h, sum over the meters
}

// Report compares meters and shows what the work on leaks has brought.
type Report struct {
	Rows     []Sum
	Volume   float64 // in closed times, meters that count in the totals
	Steady   float64 // sum of their steady flows
	Weeks    []Week
	Repaired int     // leaks closed as tight in the period
	Saved    float64 // their flow in m³/h
	Spent    float64
	Open     int // leaks open now
	OpenFlow float64
}

// Report looks at the working and closed times that begin in [from, to).
func (s *Service) Report(from, to time.Time) (Report, error) {
	var r Report
	err := s.db.View(func(tx *store.Tx) error {
		index := map[int64]int{}
		for _, m := range s.meters.List(tx, nil) {
			index[m.ID] = len(r.Rows)
			r.Rows = append(r.Rows, Sum{Meter: m})
		}
		weeks := map[time.Time]map[int64]*Sum{}
		for _, p := range s.periods.List(tx, func(p Period) bool { return !p.From.Before(from) && p.From.Before(to) }) {
			x := &r.Rows[index[p.MeterID]]
			x.add(p)
			if !x.Meter.Total || !p.Judged {
				continue
			}
			day := p.From.Local()
			monday := time.Date(day.Year(), day.Month(), day.Day()-(int(day.Weekday())+6)%7, 0, 0, 0, 0, time.Local)
			if weeks[monday] == nil {
				weeks[monday] = map[int64]*Sum{}
			}
			if weeks[monday][p.MeterID] == nil {
				weeks[monday][p.MeterID] = &Sum{}
			}
			weeks[monday][p.MeterID].add(p)
		}
		used := r.Rows[:0]
		for _, x := range r.Rows {
			if x.OpenHours+x.ClosedHours == 0 {
				continue
			}
			used = append(used, x)
			if x.Meter.Total {
				r.Volume += x.ClosedVolume
				r.Steady += x.Steady()
			}
		}
		r.Rows = used
		sort.SliceStable(r.Rows, func(a, b int) bool { return r.Rows[a].Steady() > r.Rows[b].Steady() })
		for monday, list := range weeks {
			w := Week{Begin: monday}
			for _, x := range list {
				w.Flow += x.Steady()
			}
			r.Weeks = append(r.Weeks, w)
		}
		sort.Slice(r.Weeks, func(a, b int) bool { return r.Weeks[a].Begin.Before(r.Weeks[b].Begin) })
		for _, l := range s.leaks.List(tx, nil) {
			switch {
			case l.Status == Tight && !l.CheckAt.Before(from) && l.CheckAt.Before(to):
				r.Repaired++
				r.Saved += l.PerHour()
				r.Spent += l.Spent
			case l.Status == Found:
				r.Open++
				r.OpenFlow += l.PerHour()
			}
		}
		return nil
	})
	return r, err
}
