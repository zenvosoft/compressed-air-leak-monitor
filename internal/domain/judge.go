package domain

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/fault"
	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/store"
)

const (
	maxBatch   = 5000
	needRef    = 3   // closed times before a change can be judged
	steadyPart = 0.1 // of the time may be below the steady flow
	recentDays = 7   // older closed times raise no alert
)

func round(v float64) string { return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) }

func (s *Service) config(tx *store.Tx) Settings {
	if c, ok := s.settings.First(tx, nil); ok {
		return c
	}
	return Settings{Energy: 0.12, Hours: 8760, Before: 30, After: 30, MinMinutes: 60, RefCount: 10, RisePct: 20, RiseMin: 5, KeepDays: 60}
}

// Input is a new reading.
type Input struct {
	Meter string // code
	At    time.Time
	Value float64
}

// Stored tells what became of new readings.
type Stored struct {
	Stored   int      `json:"stored"`
	Repeated int      `json:"repeated"`
	Alerts   []string `json:"alerts"`
}

// AddReadings stores readings and judges the closed times that they belong to.
// One wrong reading stops the whole batch.
func (s *Service) AddReadings(actor string, list []Input) (Stored, error) {
	out := Stored{Alerts: []string{}}
	if len(list) == 0 {
		return out, fault.Invalid("", "There is no reading to store.")
	}
	if len(list) > maxBatch {
		return out, fault.Invalid("", "Send at most %d readings at a time.", maxBatch)
	}
	now := time.Now()
	type work struct {
		m     Meter
		have  map[int64]float64 // value by second
		first time.Time         // earliest new reading
	}
	err := s.db.Update(func(tx *store.Tx) error {
		cfg := s.config(tx)
		meters := map[string]*work{}
		for i, in := range list {
			wrong := func(format string, args ...any) error {
				text := fmt.Sprintf(format, args...)
				if len(list) > 1 {
					text = fmt.Sprintf("Reading %d: %s", i+1, text)
				}
				return fault.Invalid("", "%s", text)
			}
			key := code(in.Meter)
			w := meters[key]
			if w == nil {
				m, ok := s.meters.First(tx, func(m Meter) bool { return m.Code == key })
				if !ok {
					return wrong("there is no meter %q.", in.Meter)
				}
				if !m.Active {
					return wrong("meter %s is not in use.", key)
				}
				w = &work{m: m, have: map[int64]float64{}}
				for _, r := range s.readings.List(tx, func(r Reading) bool { return r.MeterID == m.ID }) {
					w.have[r.At.Unix()] = r.Value
				}
				meters[key] = w
			}
			at := in.At.UTC().Truncate(time.Second)
			switch {
			case math.IsNaN(in.Value) || math.IsInf(in.Value, 0) || in.Value < 0:
				return wrong("%s: %g is not possible.", key, in.Value)
			case at.After(now.Add(5 * time.Minute)):
				return wrong("%s: the time %s is in the future.", key, at.Local().Format("2 Jan 2006 15:04"))
			case at.Before(now.AddDate(0, 0, -int(cfg.KeepDays))):
				return wrong("%s: readings are kept for %d days only, this one is older.", key, cfg.KeepDays)
			}
			if old, ok := w.have[at.Unix()]; ok {
				if old == in.Value {
					out.Repeated++
					continue
				}
				return wrong("%s has another value, %g, at the same time.", key, old)
			}
			w.have[at.Unix()] = in.Value
			if err := s.readings.Insert(tx, &Reading{MeterID: w.m.ID, At: at, Value: in.Value}); err != nil {
				return err
			}
			if w.first.IsZero() || at.Before(w.first) {
				w.first = at
			}
			out.Stored++
		}
		keys := make([]string, 0, len(meters))
		for k, w := range meters {
			if !w.first.IsZero() {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			// The reading before the first new one was valid until now.
			w := meters[k]
			no, err := s.sortMeter(tx, w.m, w.first.Add(-time.Duration(w.m.Gap)*time.Minute))
			if err != nil {
				return err
			}
			if no != "" {
				out.Alerts = append(out.Alerts, no)
			}
		}
		return nil
	})
	return out, err
}

// piece is a time with a constant flow in m³/h.
type piece struct {
	from, to time.Time
	flow     float64
}

// pieces turns readings, ordered by time, into flows.
//
//	Flow meter: a reading is valid until the next one, at most for the gap. The
//	latest reading counts when the next one has arrived.
//	Counter: flow = (total - total before) / time between them. There is no flow
//	when the total became smaller (new counter) or the gap is exceeded.
func pieces(m Meter, list []Reading) []piece {
	gap := time.Duration(m.Gap) * time.Minute
	var out []piece
	for i := 1; i < len(list); i++ {
		a, b := list[i-1], list[i]
		between := b.At.Sub(a.At)
		if between <= 0 {
			continue
		}
		if m.Counter {
			if used := (b.Value - a.Value) * totalUnits[m.Unit]; used >= 0 && between <= gap {
				out = append(out, piece{a.At, b.At, used / between.Hours()})
			}
			continue
		}
		out = append(out, piece{a.At, a.At.Add(min(between, gap)), a.Value * flowUnits[m.Unit]})
	}
	return out
}

// measure adds up what flowed in a working or closed time.
//
//	Volume = sum of flow × hours. Average = volume ÷ hours with data.
//	Steady flow: the lowest flow that is undercut or met for at least 10 % of the
//	time with data. A short zero does not hide a leak.
func measure(x span, list []piece) Period {
	p := Period{From: x.from.UTC(), To: x.to.UTC(), Open: x.open}
	var in []piece
	for _, q := range list {
		a, b := q.from, q.to
		if a.Before(x.from) {
			a = x.from
		}
		if b.After(x.to) {
			b = x.to
		}
		if !b.After(a) {
			continue
		}
		h := b.Sub(a).Hours()
		p.Hours += h
		p.Volume += q.flow * h
		p.Peak = max(p.Peak, q.flow)
		in = append(in, piece{a, b, q.flow})
	}
	if p.Hours == 0 {
		return p
	}
	p.Average = p.Volume / p.Hours
	sort.Slice(in, func(a, b int) bool { return in[a].flow < in[b].flow })
	sum := 0.0
	for _, q := range in {
		p.Steady = q.flow
		if sum += q.to.Sub(q.from).Hours(); sum >= steadyPart*p.Hours {
			break
		}
	}
	return p
}

// compare judges a closed time against the limit and the normal closed times
// before it, the latest last.
func compare(c Settings, m Meter, p *Period, before []Period) {
	p.Judged = !p.Open && p.Hours*60 >= float64(c.MinMinutes)-0.01
	if !p.Judged {
		return
	}
	if n := int(c.RefCount); len(before) > n {
		before = before[len(before)-n:]
	}
	var steady, average []float64
	for _, b := range before {
		steady, average = append(steady, b.Steady), append(average, b.Average)
	}
	p.RefN, p.Ref, p.RefAvg = int64(len(before)), median(steady), median(average)
	allowed := func(ref float64) float64 { return ref + max(ref*c.RisePct/100, c.RiseMin) }
	switch {
	case p.RefN >= needRef && p.Steady > allowed(p.Ref):
		p.Kind = ByRise
		p.Reason = fmt.Sprintf("%s m³/h flowed all the time, normal is %s", round(p.Steady), round(p.Ref))
	case m.Limit > 0 && p.Steady > m.Limit:
		p.Kind = ByLimit
		p.Reason = fmt.Sprintf("%s m³/h flowed all the time, the limit is %s", round(p.Steady), round(m.Limit))
	case p.RefN >= needRef && p.Average > allowed(p.RefAvg):
		p.Kind = ByUse
		p.Reason = fmt.Sprintf("%s m³/h on average, normal is %s, peak %s", round(p.Average), round(p.RefAvg), round(p.Peak))
	}
}

func median(v []float64) float64 {
	n := len(v)
	if n == 0 {
		return 0
	}
	sort.Float64s(v)
	if n%2 == 1 {
		return v[n/2]
	}
	return (v[n/2-1] + v[n/2]) / 2
}

// sortMeter works out again all working and closed times of a meter that end
// after from, and raises an alert if one of the last days was abnormal. It
// returns the number of a new alert.
func (s *Service) sortMeter(tx *store.Tx, m Meter, from time.Time) (string, error) {
	c, err := s.calendars.Get(tx, m.CalendarID)
	if err != nil {
		return "", err
	}
	cfg, now := s.config(tx), time.Now()
	times := spans(c, s.special(tx, c.ID), cfg.Before, cfg.After, from, now)
	if len(times) == 0 {
		return "", nil
	}
	begin := times[0].from
	for _, p := range s.periods.List(tx, func(p Period) bool { return p.MeterID == m.ID && p.To.After(begin) }) {
		if err := s.periods.Delete(tx, p.ID); err != nil {
			return "", err
		}
		// A time that was sorted by an older calendar can begin earlier. Its
		// part before begin is worked out again too.
		if p.From.Before(begin) {
			return s.sortMeter(tx, m, p.From)
		}
	}
	early := begin.Add(-time.Duration(m.Gap) * time.Minute)
	list := s.readings.List(tx, func(r Reading) bool { return r.MeterID == m.ID && !r.At.Before(early) })
	sort.Slice(list, func(a, b int) bool { return list[a].At.Before(list[b].At) })
	flows := pieces(m, list)

	normal := s.periods.List(tx, func(p Period) bool {
		return p.MeterID == m.ID && p.Judged && p.Kind == "" && !p.From.Before(m.RefFrom)
	})
	sort.Slice(normal, func(a, b int) bool { return normal[a].From.Before(normal[b].From) })
	raised := ""
	for _, x := range times {
		p := measure(x, flows)
		if p.Hours == 0 {
			continue
		}
		p.MeterID = m.ID
		compare(cfg, m, &p, normal)
		if err := s.periods.Insert(tx, &p); err != nil {
			return "", err
		}
		if p.Judged && p.Kind == "" && !p.From.Before(m.RefFrom) {
			normal = append(normal, p)
		}
		if p.Kind != "" && m.Active && p.To.After(now.AddDate(0, 0, -recentDays)) {
			no, err := s.raise(tx, m, p)
			if err != nil {
				return "", err
			}
			if no != "" {
				raised = no
			}
		}
	}
	return raised, nil
}

// raise opens an alert, unless the meter has an unresolved one or the closed
// time began before the last one was settled.
func (s *Service) raise(tx *store.Tx, m Meter, p Period) (string, error) {
	if _, known := s.alerts.First(tx, func(a Alert) bool {
		return a.MeterID == m.ID && (a.Status != Resolved || !p.From.After(a.DoneAt))
	}); known {
		return "", nil
	}
	a := Alert{MeterID: m.ID, From: p.From, To: p.To, Kind: p.Kind, Reason: p.Reason, Status: Open}
	switch p.Kind {
	case ByRise:
		a.Above = p.Steady - p.Ref
	case ByLimit:
		a.Above = p.Steady - m.Limit
	default:
		a.Above = p.Average - p.RefAvg
	}
	if err := s.alerts.Insert(tx, &a); err != nil {
		return "", err
	}
	return a.No(), s.audit.Add(tx, "system", "raised", "alert", a.ID, m.Code+": "+p.Reason)
}

// resort works out again the times of all meters that keep accepts, from a day
// on; zero means as far back as there are complete readings.
func (s *Service) resort(tx *store.Tx, keep func(Meter) bool, from time.Time) error {
	now := time.Now()
	edge := now.AddDate(0, 0, -int(s.config(tx).KeepDays)+2) // older days may have lost readings
	for _, m := range s.meters.List(tx, keep) {
		first := time.Time{}
		for _, r := range s.readings.List(tx, func(r Reading) bool { return r.MeterID == m.ID }) {
			if first.IsZero() || r.At.Before(first) {
				first = r.At
			}
		}
		if first.IsZero() {
			continue
		}
		if first.Before(edge) {
			first = edge
		}
		if from.After(first) {
			first = from
		}
		if first.After(now) {
			continue
		}
		if _, err := s.sortMeter(tx, m, first); err != nil {
			return err
		}
	}
	return nil
}

// DropReadings deletes wrong readings of a meter, for example after a fault of
// the meter, and works out its times again.
func (s *Service) DropReadings(actor string, meter int64, from, to time.Time, reason string) (int, error) {
	n := 0
	if to.Before(from) {
		return 0, fault.Invalid("", "The end is before the start.")
	}
	err := s.db.Update(func(tx *store.Tx) error {
		m, err := s.meters.Get(tx, meter)
		if err != nil {
			return err
		}
		for _, r := range s.readings.List(tx, func(r Reading) bool { return r.MeterID == meter && !r.At.Before(from) && !r.At.After(to) }) {
			if err := s.readings.Delete(tx, r.ID); err != nil {
				return err
			}
			n++
		}
		if n == 0 {
			return fault.Invalid("", "There are no readings in this time.")
		}
		if _, err := s.sortMeter(tx, m, from.Add(-time.Duration(m.Gap)*time.Minute)); err != nil {
			return err
		}
		const layout = "2 Jan 2006 15:04"
		return s.audit.Add(tx, actor, "deleted readings", "meter", meter, fmt.Sprintf("%d from %s to %s: %s", n, from.Local().Format(layout), to.Local().Format(layout), reason))
	})
	return n, err
}

// Start runs the housekeeping until ctx ends.
func (s *Service) Start(ctx context.Context) error {
	go func() {
		tick := time.NewTicker(6 * time.Hour)
		defer tick.Stop()
		for {
			_ = s.prune(time.Now()) // tried again at the next tick
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return nil
}

// prune deletes old readings. Working and closed times with their sums stay.
func (s *Service) prune(now time.Time) error {
	return s.db.Update(func(tx *store.Tx) error {
		limit := now.AddDate(0, 0, -int(s.config(tx).KeepDays))
		for _, r := range s.readings.List(tx, func(r Reading) bool { return r.At.Before(limit) }) {
			if err := s.readings.Delete(tx, r.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

// Acknowledge records that somebody looks for the cause.
func (s *Service) Acknowledge(actor string, id int64, plan string) error {
	return s.db.Update(func(tx *store.Tx) error {
		a, err := s.alerts.Get(tx, id)
		if err != nil {
			return err
		}
		if a.Status == Resolved {
			return fault.Invalid("", "%s is already resolved.", a.No())
		}
		if a.Status == Open {
			a.AckBy, a.AckAt = actor, time.Now().UTC()
		}
		a.Status, a.Plan = Acknowledged, plan
		if err := s.alerts.Update(tx, &a); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "acknowledged", "alert", id, plan)
	})
}

// Resolve closes an alert. A closed time that begins after done and is still
// abnormal raises a new one. With fresh, the reference begins anew at done,
// because the higher flow is normal from now on.
func (s *Service) Resolve(actor string, id int64, finding, note string, done time.Time, fresh bool) error {
	if done.After(time.Now().Add(time.Minute)) {
		return fault.Invalid("done_at", "The time is in the future.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		a, err := s.alerts.Get(tx, id)
		if err != nil {
			return err
		}
		if a.Status == Resolved {
			return fault.Invalid("", "%s is already resolved.", a.No())
		}
		if done.Before(a.From) {
			return fault.Invalid("done_at", "The abnormal use began at %s.", a.From.Local().Format("2 Jan 2006 15:04"))
		}
		a.Finding = finding
		if a.FindingName() == "" {
			return fault.Invalid("finding", "Choose what was found.")
		}
		if fresh && finding != "consumer" {
			return fault.Invalid("fresh", "Only a new permanent consumer makes a higher flow normal. Otherwise the leak would become the new normal.")
		}
		if finding == "none" && note == "" {
			return fault.Invalid("note", "Enter where you looked.")
		}
		a.Status, a.Note, a.DoneAt, a.ResolvedBy = Resolved, note, done.UTC(), actor
		if err := s.alerts.Update(tx, &a); err != nil {
			return err
		}
		detail := a.FindingName()
		m, err := s.meters.Get(tx, a.MeterID)
		if err != nil {
			return err
		}
		if fresh {
			detail += ", new reference"
			m.RefFrom = done.UTC()
			if err := s.meters.Update(tx, &m); err != nil {
				return err
			}
		}
		if _, err := s.sortMeter(tx, m, done); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "resolved", "alert", id, strings.TrimSpace(detail+". "+note))
	})
}
