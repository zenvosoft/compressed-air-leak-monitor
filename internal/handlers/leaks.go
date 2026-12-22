package handlers

import (
	"fmt"
	"math"
	"time"

	"zenvosoft.com/compressed-air-leak-monitor/internal/domain"
	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/web"
)

var leakStatuses = []web.Option{{Value: domain.Found, Label: "To repair"}, {Value: domain.Repaired, Label: "To check"}, {Value: domain.Tight, Label: "Tight"}, {Value: domain.Accepted, Label: "Accepted"}, {Value: "all", Label: "All"}}

type leakListPage struct {
	F        *web.Form
	Statuses []web.Option
	Rows     []domain.LeakRow
	Pager    web.Pager
	Set      domain.Settings
	Flow     float64 // l/min, of all rows
	Export   string
}

func (s *server) leakList(c *web.Ctx) error {
	d := leakListPage{F: filled(c, "status", "q"), Statuses: leakStatuses, Export: exportLink(c, "/leaks/export.csv")}
	rows, err := s.svc.Leaks(c.Query("status"), c.Query("q"))
	if err != nil {
		return err
	}
	for _, r := range rows {
		d.Flow += r.Flow
	}
	if d.Set, err = s.svc.Config(); err != nil {
		return err
	}
	d.Rows, d.Pager = web.Paginate(c, rows, 50)
	return c.Render("leaks", "Leaks", d)
}

func (s *server) leakExport(c *web.Ctx) error {
	list, err := s.svc.Leaks(c.Query("status"), c.Query("q"))
	if err != nil {
		return err
	}
	set, err := s.svc.Config()
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, r := range list {
		rows = append(rows, []string{r.No(), r.Status, r.Place, r.Part, r.Meter.Code, rounded(r.Flow), r.How, rounded(set.YearlyCost(r.PerHour())), stamp(r.FoundAt), r.By, r.Repair, optional(r.Spent), stamp(r.FixedAt), stamp(r.CheckAt), r.Reason, r.Note})
	}
	return c.CSV("leaks.csv", []string{"leak", "status", "place", "part", "meter", "flow_l_min", "how", "cost_per_year", "found_at", "found_by", "repair", "spent", "repaired_at", "checked_at", "accepted_because", "note"}, rows)
}

type leakForm struct {
	recordForm
	Hows   []web.Option
	Meters []web.Option
}

func (s *server) leakData(f *web.Form, id int64) (leakForm, error) {
	d := leakForm{recordForm: recordForm{f, "Add leak", "/leaks/new", "/leaks"}, Hows: []web.Option{{Value: "guess", Label: "Estimated"}, {Value: "measured", Label: "Measured, for example with an ultrasonic device"}, {Value: "hole", Label: "Calculated from the hole"}}}
	if id != 0 {
		d.Title, d.Action, d.Back = "Edit leak", path("/leaks/%d/edit", id), path("/leaks/%d", id)
	}
	list, err := s.svc.Meters()
	for _, m := range list {
		if m.Active {
			d.Meters = append(d.Meters, web.Option{Value: whole(m.ID), Label: m.Label()})
		}
	}
	return d, err
}

func (s *server) leakNew(c *web.Ctx) error {
	d, err := s.leakData(web.NewForm(map[string]string{"how": "guess", "meter_id": c.Query("meter")}), 0)
	if err != nil {
		return err
	}
	return c.Render("leak_form", d.Title, d)
}

func (s *server) leakEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	l, _, err := s.svc.LeakByID(id)
	if err != nil {
		return err
	}
	meter := ""
	if l.MeterID != 0 {
		meter = whole(l.MeterID)
	}
	d, err := s.leakData(web.NewForm(map[string]string{"place": l.Place, "part": l.Part, "meter_id": meter, "how": l.How, "flow": optional(math.Round(l.Flow*10) / 10), "hole": optional(l.Hole), "pressure": optional(l.Pressure), "note": l.Note}), id)
	if err != nil {
		return err
	}
	return c.Render("leak_form", d.Title, d)
}

func (s *server) leakSave(c *web.Ctx) error {
	id, err := optionalID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	d, err := s.leakData(f, id)
	if err != nil {
		return err
	}
	l := domain.Leak{
		Place: f.Text("place", "Place", 200, true), Part: f.Text("part", "Part", 60, false), MeterID: f.ID("meter_id", "Meter", false), How: f.Choice("how", "How", d.Hows, true),
		Flow: f.Float("flow", "Flow", 0, 100000, false), Hole: f.Float("hole", "Hole", 0, 50, false), Pressure: f.Float("pressure", "Pressure", 0, 50, false), Note: f.Text("note", "Note", 1000, false),
	}
	if f.OK() {
		saved, err := s.svc.SaveLeak(c.Actor(), id, l)
		if err == nil {
			return c.Redirect(path("/leaks/%d", saved), "ok", fmt.Sprintf("Leak saved. Write L-%d on the tag.", saved))
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("leak_form", d.Title, d)
}

func (s *server) leakView(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	l, h, err := s.svc.LeakByID(id)
	if err != nil {
		return err
	}
	set, err := s.svc.Config()
	if err != nil {
		return err
	}
	return c.Render("leak", l.No(), struct {
		domain.LeakRow
		Set     domain.Settings
		History any
		F       *web.Form
	}{l, set, h, web.NewForm(nil)})
}

// leakStep runs a change of a leak and returns to its page.
func (s *server) leakStep(c *web.Ctx, text string, do func(f *web.Form, id int64) error) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := do(c.Form(), id); err != nil {
		return err
	}
	return c.Redirect(path("/leaks/%d", id), "ok", text)
}

func (s *server) leakRepair(c *web.Ctx) error {
	return s.leakStep(c, "Repair recorded. Check it under pressure.", func(f *web.Form, id int64) error {
		what, spent := f.Text("repair", "Repair", 300, true), f.Float("spent", "Cost", 0, 1e9, false)
		if err := formFault(f); err != nil {
			return err
		}
		return s.svc.RepairLeak(c.Actor(), id, what, spent)
	})
}

func (s *server) leakCheck(c *web.Ctx) error {
	return s.leakStep(c, "Check recorded.", func(f *web.Form, id int64) error {
		result := f.Choice("result", "Result", []web.Option{{Value: "tight"}, {Value: "leaks"}}, true)
		if err := formFault(f); err != nil {
			return err
		}
		return s.svc.CheckLeak(c.Actor(), id, result == "tight")
	})
}

func (s *server) leakAccept(c *web.Ctx) error {
	return s.leakStep(c, "Accepted without a repair.", func(f *web.Form, id int64) error {
		reason := f.Text("reason", "Reason", 300, true)
		if err := formFault(f); err != nil {
			return err
		}
		return s.svc.AcceptLeak(c.Actor(), id, reason)
	})
}

func (s *server) leakReopen(c *web.Ctx) error {
	return s.leakStep(c, "Open again.", func(_ *web.Form, id int64) error { return s.svc.ReopenLeak(c.Actor(), id) })
}

func (s *server) testList(c *web.Ctx) error {
	list, err := s.svc.Tests()
	if err != nil {
		return err
	}
	set, err := s.svc.Config()
	if err != nil {
		return err
	}
	rows, pager := web.Paginate(c, list, 50)
	return c.Render("tests", "Leak tests", struct {
		Rows  []domain.Test
		Pager web.Pager
		Set   domain.Settings
	}{rows, pager, set})
}

var testMethods = []web.Option{{Value: "cycle", Label: "Compressor cycles"}, {Value: "drop", Label: "Pressure drop"}}

type testForm struct {
	recordForm
	Methods []web.Option
}

func (s *server) testNew(c *web.Ctx) error {
	d := testForm{recordForm{web.NewForm(map[string]string{"at": web.FormatDateTime(time.Now()), "method": "cycle"}), "Record a leak test", "/tests/new", "/tests"}, testMethods}
	return c.Render("test_form", d.Title, d)
}

func (s *server) testSave(c *web.Ctx) error {
	f := c.Form()
	t := domain.Test{
		At: f.DateTime("at", "Time", true), Network: f.Text("network", "Network", 100, true), Method: f.Choice("method", "Method", testMethods, true), Capacity: f.Float("capacity", "Capacity", 0, 10000, false),
		Load: f.Float("load", "Time under load", 0, 1e6, false), Idle: f.Float("idle", "Time without load", 0, 1e6, false), Volume: f.Float("volume", "Volume", 0, 100000, false),
		Start: f.Float("start", "First pressure", 0, 50, false), End: f.Float("end", "Second pressure", 0, 50, false), Minutes: f.Float("minutes", "Minutes", 0, 10000, false), Note: f.Text("note", "Note", 500, false),
	}
	if f.OK() {
		t, err := s.svc.AddTest(c.Actor(), t)
		if err == nil {
			return c.Redirect("/tests", "ok", fmt.Sprintf("Stored. The leaks lose %s m³/h.", web.FormatFloat(math.Round(t.Leak*10)/10)))
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d := testForm{recordForm{f, "Record a leak test", "/tests/new", "/tests"}, testMethods}
	return c.RenderInvalid("test_form", d.Title, d)
}

func (s *server) testDelete(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := s.svc.DeleteTest(c.Actor(), id); err != nil {
		return err
	}
	return c.Redirect("/tests", "ok", "Deleted.")
}
