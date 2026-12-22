package domain

import (
	"math"
	"path/filepath"
	"testing"
	"time"

	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/audit"
	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/store"
)

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func TestParseHours(t *testing.T) {
	for text, want := range map[string]int{"": 0, "06:00-14:00": 1, "06:00-14:00, 14:00-22:00": 2, "22:00-06:00": 1, "00:00-24:00": 1, "22:00-06:00,06:00-14:00": 2} {
		if list, err := parseHours(text); err != nil || len(list) != want {
			t.Errorf("%q: %v %v", text, list, err)
		}
	}
	for _, text := range []string{"6-14", "06:00", "06:00-25:00", "06:00-14:00,13:00-15:00", "24:00-06:00", "a-b"} {
		if list, err := parseHours(text); err == nil {
			t.Errorf("%q was accepted: %v", text, list)
		}
	}
}

// at is a time in the week that begins on Monday, 2 March 2026.
func at(day, hour, min int) time.Time { return time.Date(2026, 3, 2+day, hour, min, 0, 0, time.Local) }

func TestSpans(t *testing.T) {
	c := Calendar{Week: [7]string{"", "06:00-22:00", "06:00-22:00", "06:00-22:00", "06:00-22:00", "22:00-06:00", ""}}
	list := spans(c, map[string]string{"2026-03-04": ""}, 30, 60, at(0, 12, 0), at(8, 12, 0))
	want := []span{
		{at(0, 5, 30), at(0, 23, 0), true}, {at(0, 23, 0), at(1, 5, 30), false}, {at(1, 5, 30), at(1, 23, 0), true},
		{at(1, 23, 0), at(2, 12, 0), false}, {at(2, 12, 0), at(3, 5, 30), false}, // Wednesday is a holiday
		{at(3, 5, 30), at(3, 23, 0), true}, {at(3, 23, 0), at(4, 12, 0), false}, {at(4, 12, 0), at(4, 21, 30), false},
		{at(4, 21, 30), at(5, 0, 0), true}, {at(5, 0, 0), at(5, 7, 0), true}, // the shift crosses midnight
		{at(5, 7, 0), at(5, 12, 0), false}, {at(5, 12, 0), at(6, 12, 0), false}, {at(6, 12, 0), at(7, 5, 30), false},
		{at(7, 5, 30), at(7, 23, 0), true}, {at(7, 23, 0), at(8, 5, 30), false}, {at(8, 5, 30), at(8, 23, 0), true},
	}
	if len(list) != len(want) {
		t.Fatalf("%d spans: %v", len(list), list)
	}
	for i := range want {
		if !list[i].from.Equal(want[i].from) || !list[i].to.Equal(want[i].to) || list[i].open != want[i].open {
			t.Errorf("%d: %v, want %v", i, list[i], want[i])
		}
	}
	// Any later start must give the same times.
	for _, x := range spans(c, map[string]string{"2026-03-04": ""}, 30, 60, at(4, 3, 0), at(5, 1, 0)) {
		found := false
		for _, y := range want {
			found = found || x.from.Equal(y.from) && x.to.Equal(y.to)
		}
		if !found {
			t.Errorf("another cut: %v", x)
		}
	}
	// Work around the clock has no closed time.
	week := [7]string{}
	for i := range week {
		week[i] = "00:00-24:00"
	}
	for _, x := range spans(Calendar{Week: week}, nil, 0, 0, at(0, 0, 0), at(3, 0, 0)) {
		if !x.open || x.to.Sub(x.from) > 25*time.Hour {
			t.Errorf("around the clock: %v", x)
		}
	}
}

func TestPieces(t *testing.T) {
	r := func(min int, v float64) Reading { return Reading{At: at(0, 0, min), Value: v} }
	flow := pieces(Meter{Unit: "l/min", Gap: 30}, []Reading{r(0, 1000), r(20, 500), r(120, 0)})
	if len(flow) != 2 || !near(flow[0].flow, 60) || !flow[0].to.Equal(at(0, 0, 20)) || !flow[1].to.Equal(at(0, 0, 50)) {
		t.Errorf("flow: %v", flow)
	}
	total := pieces(Meter{Counter: true, Unit: "m³", Gap: 60}, []Reading{r(0, 100), r(30, 110), r(60, 5), r(90, 10), r(240, 90)})
	if len(total) != 2 || !near(total[0].flow, 20) || !near(total[1].flow, 10) {
		t.Errorf("counter: %v", total)
	}
}

func TestMeasure(t *testing.T) {
	night := span{at(0, 22, 0), at(1, 6, 0), false}
	p := measure(night, []piece{
		{at(0, 21, 0), at(0, 23, 0), 40}, {at(0, 23, 0), at(0, 23, 15), 0}, {at(0, 23, 15), at(1, 5, 0), 30}, {at(1, 5, 0), at(1, 7, 0), 100},
	})
	// 40×1 + 0×0.25 + 30×5.75 + 100×1 = 312.5 m³ in 8 h. The zero lasts 3 % only.
	if !near(p.Hours, 8) || !near(p.Volume, 312.5) || !near(p.Average, 39.0625) || p.Steady != 30 || p.Peak != 100 || !near(p.Extra(), 72.5) {
		t.Errorf("%+v", p)
	}
	if p := measure(night, nil); p.Hours != 0 || p.Average != 0 {
		t.Errorf("nothing: %+v", p)
	}
}

func TestCompare(t *testing.T) {
	c := Settings{MinMinutes: 60, RefCount: 5, RisePct: 20, RiseMin: 5}
	before := []Period{{Steady: 90, Average: 90}, {Steady: 20, Average: 24}, {Steady: 22, Average: 25}, {Steady: 18, Average: 24}, {Steady: 20, Average: 26}, {Steady: 21, Average: 23}}
	for name, x := range map[string]struct {
		p      Period
		m      Meter
		before []Period
		kind   string
	}{
		"normal":         {Period{Hours: 8, Steady: 24, Average: 28}, Meter{}, before, ""},
		"rise":           {Period{Hours: 8, Steady: 26, Average: 28}, Meter{}, before, ByRise}, // 20 + max(4, 5)
		"use":            {Period{Hours: 8, Steady: 21, Average: 40}, Meter{}, before, ByUse},
		"limit":          {Period{Hours: 8, Steady: 24, Average: 24}, Meter{Limit: 23}, before, ByLimit},
		"no reference":   {Period{Hours: 8, Steady: 99, Average: 99}, Meter{}, before[:2], ""},
		"too short":      {Period{Hours: 0.5, Steady: 99, Average: 99}, Meter{Limit: 1}, before, ""},
		"working time":   {Period{Hours: 8, Steady: 99, Average: 99, Open: true}, Meter{Limit: 1}, before, ""},
		"less than ever": {Period{Hours: 8, Steady: 2, Average: 2}, Meter{Limit: 23}, before, ""},
	} {
		compare(c, x.m, &x.p, x.before)
		if x.p.Kind != x.kind {
			t.Errorf("%s: %q, %s", name, x.p.Kind, x.p.Reason)
		}
	}
}

func service(t *testing.T) *Service {
	db, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, audit.New(db))
	if err := db.Load(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return s
}

func TestFormulas(t *testing.T) {
	if f := HoleFlow(1, 7); math.Abs(f-48.76) > 0.1 {
		t.Errorf("1 mm at 7 bar: %v l/min", f)
	}
	if !near(HoleFlow(3, 7), 9*HoleFlow(1, 7)) {
		t.Error("the flow does not grow with the area")
	}
	s := service(t)
	x, err := s.AddTest("a", Test{At: time.Now(), Method: "cycle", Capacity: 10, Load: 60, Idle: 240})
	if err != nil || !near(x.Leak, 120) || !near(x.Share(), 20) {
		t.Errorf("cycle: %+v %v", x, err)
	}
	// 5 m³ from 8.01 to 7.01 bar absolute in 10 minutes.
	x, err = s.AddTest("a", Test{At: time.Now(), Method: "drop", Volume: 5, Start: 7, End: 6, Minutes: 10})
	if want := 5 * math.Log(8.01325/7.01325) * 6 * 8.01325; err != nil || !near(x.Leak, want) {
		t.Errorf("drop: %+v %v, want %v", x, err, want)
	}
}

func TestLifeOfAnAlert(t *testing.T) {
	s := service(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	c, err := s.Config()
	must(err)
	c.Before, c.After = 0, 0
	must(s.SaveConfig("a", c))
	week := [7]string{}
	for i := range week {
		week[i] = "06:00-22:00"
	}
	must(s.SaveCalendar("a", 0, Calendar{Name: "Day", Week: week}))
	id, err := s.SaveMeter("a", 0, Meter{Code: "M1", Unit: "m³/h", CalendarID: 1, Gap: 120, Total: true})
	must(err)
	y, m, d := time.Now().Date()
	night := func(ago int, flow float64) Stored {
		t.Helper()
		var list []Input
		for h := 22; h <= 30; h++ {
			list = append(list, Input{"m1", time.Date(y, m, d-ago, h, 0, 0, 0, time.Local), flow})
		}
		out, err := s.AddReadings("a", list)
		must(err)
		return out
	}
	for ago := 7; ago > 4; ago-- {
		if out := night(ago, 20); len(out.Alerts) != 0 {
			t.Fatalf("alert in a normal night: %+v", out)
		}
	}
	if out := night(4, 40); len(out.Alerts) != 1 {
		t.Fatal("the leak was not found")
	}
	if out := night(4, 40); out.Repeated != 9 || out.Stored != 0 {
		t.Errorf("repeated: %+v", out)
	}
	if out := night(3, 41); len(out.Alerts) != 0 {
		t.Error("a second alert for the same leak")
	}
	r, _, err := s.AlertByID(1)
	must(err)
	if r.Kind != ByRise || !near(r.Above, 20) || len(r.Abnormal) != 1 {
		t.Errorf("alert: %+v", r)
	}
	// Repaired between two nights. The abnormal nights are not the reference.
	noon := time.Date(y, m, d-2, 12, 0, 0, 0, time.Local)
	if err := s.Resolve("a", 1, "leak", "", noon, true); err == nil {
		t.Error("a leak became the new normal")
	}
	must(s.Resolve("a", 1, "leak", "Coupling", noon, false))
	if out := night(2, 45); len(out.Alerts) != 1 {
		t.Error("the leak that is still there was not reported again")
	}
	v, err := s.MeterPage(id, noon, time.Now())
	must(err)
	if v.Last.Ref != 20 || !near(v.Last.Volume, 360) {
		t.Errorf("last night: %+v", v.Last)
	}
	// The plant had worked that night: with other hours it is no closed time.
	must(s.Resolve("a", 2, "work", "", time.Now(), false))
	must(s.AddException("a", Exception{Hours: "06:00-06:00"}, time.Date(y, m, d-2, 0, 0, 0, 0, time.Local)))
	v, err = s.MeterPage(id, noon, time.Now())
	must(err)
	if v.Last.Steady != 41 {
		t.Errorf("after the exception: %+v", v.Last)
	}
	must(s.DeleteException("a", 1))
	if v, err = s.MeterPage(id, noon, time.Now()); err != nil || v.Last.Steady != 45 {
		t.Errorf("without the exception: %+v %v", v.Last, err)
	}
	// Wrong readings can be taken out.
	if n, err := s.DropReadings("a", id, noon, time.Now(), "meter fault"); err != nil || n != 9 {
		t.Errorf("deleted %d: %v", n, err)
	}
	rep, err := s.Report(time.Now().AddDate(0, 0, -10), time.Now())
	must(err)
	if len(rep.Rows) != 1 || rep.Rows[0].Closed != 5 || rep.Rows[0].Abnormal != 2 || !near(rep.Volume, 3*160+320+328) || !near(rep.Steady, 28.2) {
		t.Errorf("report: %+v", rep)
	}
}
