package handlers

import (
	"encoding/csv"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/compressed-air-leak-monitor/internal/domain"
	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/fault"
	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/web"
)

func (s *server) meterList(c *web.Ctx) error {
	list, err := s.svc.Meters()
	if err != nil {
		return err
	}
	f := filled(c, "q")
	var rows []domain.MeterRow
	for _, m := range list {
		if strings.Contains(strings.ToLower(m.Label()+" "+m.Area), strings.ToLower(f.Get("q"))) {
			rows = append(rows, m)
		}
	}
	page, pager := web.Paginate(c, rows, 50)
	return c.Render("meters", "Meters", struct {
		F     *web.Form
		Rows  []domain.MeterRow
		Pager web.Pager
	}{f, page, pager})
}

type meterForm struct {
	recordForm
	New       bool
	Kinds     []web.Option
	Units     []web.Option
	Calendars []web.Option
}

func (s *server) meterData(f *web.Form, id int64) (meterForm, error) {
	d := meterForm{recordForm: recordForm{f, "Add meter", "/meters/new", "/meters"}, New: id == 0, Kinds: []web.Option{{Value: "flow", Label: "Flow, the present value"}, {Value: "total", Label: "Counter, a total that grows"}}}
	if id != 0 {
		d.Title, d.Action, d.Back = "Edit meter", path("/meters/%d/edit", id), path("/meters/%d", id)
	}
	for _, u := range domain.FlowUnits {
		d.Units = append(d.Units, web.Option{Value: u, Label: u + ", flow"})
	}
	for _, u := range domain.TotalUnits {
		d.Units = append(d.Units, web.Option{Value: u, Label: u + ", counter"})
	}
	list, _, err := s.svc.Calendars()
	for _, x := range list {
		if x.Active {
			d.Calendars = append(d.Calendars, web.Option{Value: whole(x.ID), Label: x.Name})
		}
	}
	return d, err
}

func (s *server) meterNew(c *web.Ctx) error {
	d, err := s.meterData(web.NewForm(map[string]string{"kind": "flow", "unit": "m³/h", "gap": "30", "total": "on"}), 0)
	if err != nil {
		return err
	}
	return c.Render("meter_form", d.Title, d)
}

func (s *server) meterEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	m, _, err := s.svc.Readings(id)
	if err != nil {
		return err
	}
	kind := "flow"
	if m.Counter {
		kind = "total"
	}
	d, err := s.meterData(web.NewForm(map[string]string{
		"code": m.Code, "name": m.Name, "area": m.Area, "kind": kind, "unit": m.Unit, "calendar_id": whole(m.CalendarID), "limit": optional(m.Limit), "gap": whole(m.Gap),
		"total": web.Checked(m.Total), "active": web.Checked(m.Active),
	}), id)
	if err != nil {
		return err
	}
	return c.Render("meter_form", d.Title, d)
}

func (s *server) meterSave(c *web.Ctx) error {
	id, err := optionalID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	d, err := s.meterData(f, id)
	if err != nil {
		return err
	}
	m := domain.Meter{
		Code: f.Text("code", "Code", 30, true), Name: f.Text("name", "Name", 100, true), Area: f.Text("area", "Area", 60, false), Counter: f.Choice("kind", "Kind", d.Kinds, true) == "total", Unit: f.Choice("unit", "Unit", d.Units, true),
		CalendarID: f.ID("calendar_id", "Working hours", true), Limit: f.Float("limit", "Limit", 0, 1000000, false), Gap: f.Int("gap", "Minutes", 1, 1440, true), Total: f.Bool("total"), Active: f.Bool("active"),
	}
	if f.OK() {
		saved, err := s.svc.SaveMeter(c.Actor(), id, m)
		if err == nil {
			return c.Redirect(path("/meters/%d", saved), "ok", "Meter saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("meter_form", d.Title, d)
}

var ranges = []web.Option{{Value: "1", Label: "1 day"}, {Value: "3", Label: "3 days"}, {Value: "7", Label: "7 days"}, {Value: "14", Label: "14 days"}, {Value: "30", Label: "30 days"}}

type meterPage struct {
	domain.MeterPage
	F      *web.Form
	Ranges []web.Option
	Rows   []domain.Period
	Pager  web.Pager
	Set    domain.Settings
	Chart  chart
	Nights []web.Point
}

func (s *server) meterView(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := filled(c, "days")
	days := 7
	for _, o := range ranges {
		if o.Value == f.Get("days") {
			days, _ = strconv.Atoi(o.Value) // the options are numbers
		}
	}
	f.Values.Set("days", strconv.Itoa(days))
	now := time.Now()
	v, err := s.svc.MeterPage(id, now.AddDate(0, 0, -days), now)
	if err != nil {
		return err
	}
	d := meterPage{MeterPage: v, F: f, Ranges: ranges, Chart: draw(v)}
	if d.Set, err = s.svc.Config(); err != nil {
		return err
	}
	var closed []domain.Period
	for _, p := range v.Periods {
		if !p.Open {
			closed = append(closed, p)
		}
	}
	d.Rows, d.Pager = web.Paginate(c, closed, 30)
	for i := min(len(closed), 14) - 1; i >= 0; i-- {
		if p := closed[i]; p.Judged {
			d.Nights = append(d.Nights, web.Point{Label: p.From.Local().Format("Mon 2 Jan 15:04"), Value: math.Round(p.Steady*10) / 10})
		}
	}
	return c.Render("meter", v.Code, d)
}

// chart is an SVG drawing in a box of 1000 by 220.
type chart struct {
	Line   string
	Closed []block
	Limit  float64 // height of the limit
	Top    float64 // m³/h
	Show   bool    // the limit
}

type block struct{ X, W float64 }

func draw(v domain.MeterPage) chart {
	var c chart
	for _, p := range v.Flows {
		c.Top = max(c.Top, p.Value)
	}
	if len(v.Flows) == 0 {
		return c
	}
	if v.Limit > 0 && v.Limit < 4*c.Top {
		c.Top, c.Show = max(c.Top, v.Limit), true
	}
	c.Top *= 1.05
	if c.Top == 0 {
		c.Top = 1
	}
	width := v.To.Sub(v.From).Seconds()
	x := func(t time.Time) float64 {
		return math.Round(min(max(t.Sub(v.From).Seconds()/width, 0), 1)*10000) / 10
	}
	y := func(f float64) float64 { return math.Round((1-f/c.Top)*2200) / 10 }
	c.Limit = y(v.Limit)
	for _, p := range v.Closed {
		if w := x(p.To) - x(p.From); w > 0 {
			c.Closed = append(c.Closed, block{x(p.From), math.Round(w*10) / 10})
		}
	}
	// More steps than the drawing has places are joined to their highest value,
	// so that a short use at night stays visible.
	var b strings.Builder
	end := time.Time{}
	for i := 0; i < len(v.Flows); {
		p := v.Flows[i]
		from := x(p.From)
		for i++; i < len(v.Flows) && v.Flows[i].From.Equal(p.To) && x(v.Flows[i].To)-from < 0.7; i++ {
			p.To, p.Value = v.Flows[i].To, max(p.Value, v.Flows[i].Value)
		}
		pen := "L"
		if !p.From.Equal(end) {
			pen = "M"
		}
		fmt.Fprintf(&b, "%s%.1f %.1fH%.1f", pen, from, y(p.Value), x(p.To))
		end = p.To
	}
	c.Line = b.String()
	return c
}

func (s *server) meterTimes(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := s.svc.MeterPage(id, time.Now(), time.Now())
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(v.Periods))
	for _, p := range v.Periods {
		rows = append(rows, timeRow(v.Code, p))
	}
	return c.CSV(v.Code+"-times.csv", []string{"meter", "from", "to", "time", "hours_with_data", "m3", "average_m3h", "steady_m3h", "peak_m3h", "normal_steady_m3h", "judgement", "reason"}, rows)
}

func kindOf(p domain.Period) (when, judgement string) {
	switch {
	case p.Open:
		return "working", ""
	case !p.Judged:
		return "closed", "too few data"
	case p.Kind == "":
		return "closed", "normal"
	}
	return "closed", p.Kind
}

func timeRow(code string, p domain.Period) []string {
	when, judgement := kindOf(p)
	ref := ""
	if p.RefN > 0 {
		ref = rounded(p.Ref)
	}
	return []string{code, stamp(p.From), stamp(p.To), when, rounded(p.Hours), rounded(p.Volume), rounded(p.Average), rounded(p.Steady), rounded(p.Peak), ref, judgement, p.Reason}
}

type readingPage struct {
	Meter domain.Meter
	Rows  []domain.Reading
	Pager web.Pager
	F     *web.Form
	Drop  *web.Form
}

func (s *server) readingList(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	m, list, err := s.svc.Readings(id)
	if err != nil {
		return err
	}
	rows, pager := web.Paginate(c, list, 100)
	return c.Render("readings", "Readings of "+m.Code, readingPage{m, rows, pager, web.NewForm(map[string]string{"at": web.FormatDateTime(time.Now())}), web.NewForm(nil)})
}

func (s *server) readingAdd(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	m, _, err := s.svc.Readings(id)
	if err != nil {
		return err
	}
	f := c.Form()
	in := domain.Input{Meter: m.Code, At: f.DateTime("at", "Time", true), Value: f.Float("value", "Value", 0, 1e12, true)}
	if err := formFault(f); err != nil {
		return err
	}
	out, err := s.svc.AddReadings(c.Actor(), []domain.Input{in})
	if err != nil {
		return err
	}
	return c.Redirect(path("/meters/%d/readings", id), "ok", storedText(out))
}

func (s *server) readingDrop(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	from, to, reason := f.DateTime("from", "From", true), f.DateTime("to", "To", true), f.Text("reason", "Reason", 200, true)
	if err := formFault(f); err != nil {
		return err
	}
	n, err := s.svc.DropReadings(c.Actor(), id, from, to, reason)
	if err != nil {
		return err
	}
	return c.Redirect(path("/meters/%d/readings", id), "ok", fmt.Sprintf("%d readings deleted.", n))
}

func (s *server) readingExport(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	m, list, err := s.svc.Readings(id)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, r := range list {
		rows = append(rows, []string{m.Code, stamp(r.At), web.FormatFloat(r.Value), m.Unit})
	}
	return c.CSV(m.Code+"-readings.csv", []string{"meter", "at", "value", "unit"}, rows)
}

func storedText(out domain.Stored) string {
	text := fmt.Sprintf("%d readings stored.", out.Stored)
	if out.Stored == 1 {
		text = "1 reading stored."
	}
	if out.Repeated > 0 {
		text += fmt.Sprintf(" %d were there already.", out.Repeated)
	}
	if len(out.Alerts) > 0 {
		text += " New alerts: " + strings.Join(out.Alerts, ", ") + "."
	}
	return text
}

func (s *server) importForm(c *web.Ctx) error {
	return c.Render("import", "Import readings", web.NewForm(nil))
}

func (s *server) importSave(c *web.Ctx) error {
	f := c.Form()
	text := f.Values.Get("list")
	if raw, err := c.Upload("file"); err == nil && len(raw) > 0 {
		text = strings.TrimPrefix(string(raw), "\ufeff")
	}
	if strings.TrimSpace(text) == "" {
		f.Fail("list", "Choose a file or paste a list.")
	}
	if f.OK() {
		list, err := parseReadings(text)
		var out domain.Stored
		if err == nil {
			out, err = s.svc.AddReadings(c.Actor(), list)
		}
		if err == nil {
			return c.Redirect("/import", "ok", storedText(out))
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("import", "Import readings", f)
}

// parseReadings reads meter, time and value. The separator is a tab, semicolon
// or comma. With tabs and semicolons, numbers may have a decimal comma.
func parseReadings(text string) ([]domain.Input, error) {
	r := csv.NewReader(strings.NewReader(text))
	first, _, _ := strings.Cut(text, "\n")
	for _, x := range "\t;" {
		if strings.ContainsRune(first, x) {
			r.Comma = x
			break
		}
	}
	r.FieldsPerRecord, r.TrimLeadingSpace = -1, r.Comma != '\t'
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fault.Invalid("list", "The list could not be read: %v", err)
	}
	var out []domain.Input
	for i, row := range rows {
		for len(row) < 3 {
			row = append(row, "")
		}
		name, when, value := strings.TrimSpace(row[0]), strings.TrimSpace(row[1]), strings.TrimSpace(row[2])
		if i == 0 && strings.EqualFold(name, "meter") || strings.TrimSpace(strings.Join(row, "")) == "" {
			continue // heading or empty line
		}
		if r.Comma != ',' {
			value = strings.Replace(value, ",", ".", 1)
		}
		at, err := parseTime(when)
		if err != nil {
			return nil, fault.Invalid("list", "Line %d: write the time as 2026-12-22 06:30 or 2026-12-22T06:30:00Z.", i+1)
		}
		n, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return nil, fault.Invalid("list", "Line %d: %q is not a number.", i+1, value)
		}
		out = append(out, domain.Input{Meter: name, At: at, Value: n})
	}
	if len(out) == 0 {
		return nil, fault.Invalid("list", "There is no reading in the list.")
	}
	return out, nil
}

// parseTime reads a time with a zone, or a local time of this server.
func parseTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	s = strings.Replace(s, "T", " ", 1)
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.Local); err == nil {
		return t, nil
	}
	return time.ParseInLocation("2006-01-02 15:04", s, time.Local)
}

type posted struct {
	Readings []struct {
		Meter string   `json:"meter"`
		At    string   `json:"at"`
		Value *float64 `json:"value"`
	} `json:"readings"`
}

// apiReadings takes readings of meters and data collectors.
func (s *server) apiReadings(c *web.Ctx) error {
	var in posted
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	list := make([]domain.Input, 0, len(in.Readings))
	for i, r := range in.Readings {
		if r.Value == nil {
			return fault.Invalid("", "Reading %d has no value.", i+1)
		}
		at := time.Now()
		if r.At != "" {
			var err error
			if at, err = parseTime(r.At); err != nil {
				return fault.Invalid("", "Reading %d: write the time as 2026-12-22T06:30:00Z.", i+1)
			}
		}
		list = append(list, domain.Input{Meter: r.Meter, At: at, Value: *r.Value})
	}
	out, err := s.svc.AddReadings(c.Actor(), list)
	if err != nil {
		return err
	}
	return c.JSON(200, out)
}

// apiMeters returns the present state of all meters that are in use.
func (s *server) apiMeters(c *web.Ctx) error {
	list, err := s.svc.Meters()
	if err != nil {
		return err
	}
	out := []map[string]any{}
	for _, m := range list {
		if !m.Active {
			continue
		}
		x := map[string]any{"meter": m.Code, "name": m.Name, "area": m.Area, "state": m.State(), "working_time": m.Working, "silent": m.Silent}
		if m.HasFlow {
			x["flow_m3h"], x["at"] = m.Flow, stamp(m.LastAt)
		}
		if m.Last.ID != 0 {
			x["last_closed_time"] = periodJSON(m.Code, m.Last)
		}
		out = append(out, x)
	}
	return c.JSON(200, map[string]any{"meters": out})
}

func periodJSON(code string, p domain.Period) map[string]any {
	when, judgement := kindOf(p)
	x := map[string]any{"meter": code, "from": stamp(p.From), "to": stamp(p.To), "time": when, "hours_with_data": p.Hours, "m3": p.Volume, "average_m3h": p.Average, "steady_m3h": p.Steady, "peak_m3h": p.Peak}
	if judgement != "" {
		x["judgement"] = judgement
	}
	if p.Reason != "" {
		x["reason"] = p.Reason
	}
	return x
}

// apiTimes returns the working and closed times of a meter, the latest first.
func (s *server) apiTimes(c *web.Ctx) error {
	list, err := s.svc.Meters()
	if err != nil {
		return err
	}
	for _, m := range list {
		if !strings.EqualFold(m.Code, c.Query("meter")) {
			continue
		}
		v, err := s.svc.MeterPage(m.ID, time.Now(), time.Now())
		if err != nil {
			return err
		}
		out := []map[string]any{}
		for _, p := range v.Periods[:min(len(v.Periods), 400)] {
			out = append(out, periodJSON(m.Code, p))
		}
		return c.JSON(200, map[string]any{"times": out})
	}
	return fault.Invalid("meter", "There is no meter %q.", c.Query("meter"))
}

// apiAlerts returns unresolved alerts, or those with a status.
func (s *server) apiAlerts(c *web.Ctx) error {
	list, err := s.svc.Alerts(c.Query("status"), "")
	if err != nil {
		return err
	}
	out := []map[string]any{}
	for _, r := range list {
		out = append(out, map[string]any{
			"alert": r.No(), "meter": r.Meter.Code, "area": r.Meter.Area, "from": stamp(r.From), "to": stamp(r.To), "kind": r.Kind, "reason": r.Reason,
			"above_normal_m3h": r.Above, "status": r.Status, "finding": r.Finding,
		})
	}
	return c.JSON(200, map[string]any{"alerts": out})
}
