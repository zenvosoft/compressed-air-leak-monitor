package domain

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/fault"
	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/store"
)

var codePattern = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_.-]*$`)

func code(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }

// Config returns the settings.
func (s *Service) Config() (Settings, error) {
	var c Settings
	err := s.db.View(func(tx *store.Tx) error { c = s.config(tx); return nil })
	return c, err
}

// SaveConfig changes the settings and judges all closed times again for which
// there are still readings.
func (s *Service) SaveConfig(actor string, in Settings) error {
	if in.RefCount < needRef {
		return fault.Invalid("ref_count", "At least %d closed times are needed.", needRef)
	}
	if in.Price > 0 && in.Currency == "" {
		return fault.Invalid("currency", "Enter the currency of the price.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		c, ok := s.settings.First(tx, nil)
		in.Meta = c.Meta
		var err error
		if ok {
			err = s.settings.Update(tx, &in)
		} else {
			err = s.settings.Insert(tx, &in)
		}
		if err != nil {
			return err
		}
		if err := s.resort(tx, nil, time.Time{}); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "changed", "settings", in.ID, fmt.Sprintf("price %g %s, %g kWh/m³, %d h a year, margin %d and %d min, data %d min, reference %d, rise %g %% and %g m³/h, keep %d days",
			in.Price, in.Currency, in.Energy, in.Hours, in.Before, in.After, in.MinMinutes, in.RefCount, in.RisePct, in.RiseMin, in.KeepDays))
	})
}

// SaveMeter adds a meter (id 0) or changes one.
func (s *Service) SaveMeter(actor string, id int64, in Meter) (int64, error) {
	in.Code = code(in.Code)
	if !codePattern.MatchString(in.Code) {
		return 0, fault.Invalid("code", "Use letters, digits, dots, hyphens and underscores only.")
	}
	units := FlowUnits
	if in.Counter {
		units = TotalUnits
	}
	if !slices.Contains(units, in.Unit) {
		return 0, fault.Invalid("unit", "Choose one of %s for this kind of meter.", strings.Join(units, ", "))
	}
	err := s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.meters.First(tx, func(m Meter) bool { return m.Code == in.Code && m.ID != id }); dup {
			return fault.Invalid("code", "Code %s is already used.", in.Code)
		}
		if c, err := s.calendars.Get(tx, in.CalendarID); err != nil || !c.Active {
			return fault.Invalid("calendar_id", "Choose a calendar that is in use.")
		}
		if id == 0 {
			in.Active = true
			if err := s.meters.Insert(tx, &in); err != nil {
				return err
			}
			id = in.ID
			return s.audit.Add(tx, actor, "created", "meter", id, in.Label())
		}
		old, err := s.meters.Get(tx, id)
		if err != nil {
			return err
		}
		if (in.Counter != old.Counter || in.Unit != old.Unit) && s.periods.Count(tx, func(p Period) bool { return p.MeterID == id }) > 0 {
			return fault.Invalid("unit", "There are readings in %s already. Add a new meter for another kind or unit.", old.Unit)
		}
		if a, open := s.alerts.First(tx, func(a Alert) bool { return a.MeterID == id && a.Status != Resolved }); open && !in.Active {
			return fault.Invalid("active", "Resolve %s first.", a.No())
		}
		in.Meta, in.RefFrom = old.Meta, old.RefFrom
		if err := s.meters.Update(tx, &in); err != nil {
			return err
		}
		if err := s.resort(tx, func(m Meter) bool { return m.ID == id }, time.Time{}); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "changed", "meter", id, fmt.Sprintf("%s, limit %g m³/h, gap %d min, in totals %t, active %t", in.Label(), in.Limit, in.Gap, in.Total, in.Active))
	})
	return id, err
}

// Bar is the pressure of the reference condition, Ambient that of the air
// around us, both in bar absolute.
const (
	reference = 1.0
	ambient   = 1.01325
)

// HoleFlow is the free air in l/min that escapes through a hole of mm at a
// pressure of bar above ambient. From about 0.9 bar on, the air in the hole has
// the speed of sound, and the flow depends only on the pressure before it:
//
//	mass flow = 0.65 × 0.0404 × p(abs, Pa) × area(m²) ÷ √T(K)
//
// at 20 °C, converted to volume at 1 bar and 20 °C. 0.65 is for a sharp edge.
func HoleFlow(mm, bar float64) float64 {
	const temperature, gas, discharge, critical = 293.15, 287.05, 0.65, 0.040418
	area := math.Pi / 4 * mm * mm * 1e-6
	mass := discharge * critical * (bar + ambient) * 1e5 * area / math.Sqrt(temperature)
	density := reference * 1e5 / (gas * temperature)
	return mass / density * 60000
}

// SaveLeak adds a leak (id 0) or changes one that is not repaired yet.
func (s *Service) SaveLeak(actor string, id int64, in Leak) (int64, error) {
	if in.How == "hole" {
		if in.Hole <= 0 || in.Pressure < 1 {
			return 0, fault.Invalid("hole", "Enter the size of the hole and a pressure of at least 1 bar.")
		}
		in.Flow = HoleFlow(in.Hole, in.Pressure)
	} else {
		in.Hole, in.Pressure = 0, 0
		if in.Flow <= 0 {
			return 0, fault.Invalid("flow", "Enter the flow.")
		}
	}
	err := s.db.Update(func(tx *store.Tx) error {
		if in.MeterID != 0 {
			if _, err := s.meters.Get(tx, in.MeterID); err != nil {
				return fault.Invalid("meter_id", "Choose a meter.")
			}
		}
		detail := fmt.Sprintf("%s, %s l/min", in.Place, round(in.Flow))
		if id == 0 {
			in.Status, in.By, in.FoundAt = Found, actor, time.Now().UTC()
			if err := s.leaks.Insert(tx, &in); err != nil {
				return err
			}
			id = in.ID
			return s.audit.Add(tx, actor, "found", "leak", id, detail)
		}
		l, err := s.leaks.Get(tx, id)
		if err != nil {
			return err
		}
		if l.Status != Found {
			return fault.Invalid("", "%s is no longer open.", l.No())
		}
		l.Place, l.Part, l.MeterID, l.Flow, l.How, l.Hole, l.Pressure, l.Note = in.Place, in.Part, in.MeterID, in.Flow, in.How, in.Hole, in.Pressure, in.Note
		if err := s.leaks.Update(tx, &l); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "changed", "leak", id, detail)
	})
	return id, err
}

// step changes the state of a leak.
func (s *Service) step(actor string, id int64, from []string, action, detail string, fn func(*Leak)) error {
	return s.db.Update(func(tx *store.Tx) error {
		l, err := s.leaks.Get(tx, id)
		if err != nil {
			return err
		}
		if !slices.Contains(from, l.Status) {
			return fault.Invalid("", "This is not possible for a leak that is %s.", l.Status)
		}
		fn(&l)
		if err := s.leaks.Update(tx, &l); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, action, "leak", id, detail)
	})
}

// RepairLeak records a repair. It must be checked afterwards under pressure.
func (s *Service) RepairLeak(actor string, id int64, what string, spent float64) error {
	return s.step(actor, id, []string{Found}, "repaired", what, func(l *Leak) {
		l.Status, l.Repair, l.Spent, l.FixedBy, l.FixedAt = Repaired, what, l.Spent+spent, actor, time.Now().UTC()
	})
}

// CheckLeak closes a repaired leak, or opens it again when it still leaks.
func (s *Service) CheckLeak(actor string, id int64, tight bool) error {
	state, action := Tight, "checked: tight"
	if !tight {
		state, action = Found, "checked: still leaks"
	}
	return s.step(actor, id, []string{Repaired}, action, "", func(l *Leak) {
		l.Status, l.CheckBy, l.CheckAt = state, actor, time.Now().UTC()
	})
}

// AcceptLeak closes a leak without a repair.
func (s *Service) AcceptLeak(actor string, id int64, reason string) error {
	return s.step(actor, id, []string{Found}, "accepted", reason, func(l *Leak) { l.Status, l.Reason = Accepted, reason })
}

// ReopenLeak opens a leak that was closed.
func (s *Service) ReopenLeak(actor string, id int64) error {
	return s.step(actor, id, []string{Tight, Accepted}, "opened again", "", func(l *Leak) { l.Status, l.Reason = Found, "" })
}

// AddTest calculates and stores a leak test.
//
//	Cycle: with all consumers off, the compressor only feeds the leaks.
//	leak = capacity × time under load ÷ (time under load + time without load).
//	Drop: compressor off, pressure falls from p1 to p2. Leaks lose air in
//	proportion to the absolute pressure, so it falls as p1 × e^(-kt) with
//	k = ln(p1 ÷ p2) ÷ t, and leak at p1 = volume × k × p1 ÷ 1 bar.
func (s *Service) AddTest(actor string, t Test) (Test, error) {
	if t.At.After(time.Now().Add(time.Minute)) {
		return t, fault.Invalid("at", "The time is in the future.")
	}
	switch t.Method {
	case "cycle":
		if t.Capacity <= 0 || t.Load <= 0 {
			return t, fault.Invalid("capacity", "Enter the capacity and the times under load and without load.")
		}
		t.Volume, t.Start, t.End, t.Minutes = 0, 0, 0, 0
		t.Leak = t.Capacity * 60 * t.Load / (t.Load + t.Idle)
	case "drop":
		if t.Volume <= 0 || t.Minutes <= 0 || t.End >= t.Start || t.End < 1 {
			return t, fault.Invalid("volume", "Enter the volume, the minutes, and two pressures, of which the second is lower but at least 1 bar.")
		}
		t.Load, t.Idle = 0, 0
		p1, p2 := t.Start+ambient, t.End+ambient
		t.Leak = t.Volume * math.Log(p1/p2) / (t.Minutes / 60) * p1 / reference
	default:
		return t, fault.Invalid("method", "Choose a method.")
	}
	t.By, t.At = actor, t.At.UTC()
	err := s.db.Update(func(tx *store.Tx) error {
		if err := s.tests.Insert(tx, &t); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "recorded", "test", t.ID, fmt.Sprintf("%s: %s m³/h", t.Network, round(t.Leak)))
	})
	return t, err
}

// DeleteTest removes a test that was entered wrongly.
func (s *Service) DeleteTest(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		t, err := s.tests.Get(tx, id)
		if err != nil {
			return err
		}
		if err := s.tests.Delete(tx, id); err != nil {
			return err
		}
		return s.audit.Add(tx, actor, "deleted", "test", id, fmt.Sprintf("%s: %s m³/h", t.Network, round(t.Leak)))
	})
}
