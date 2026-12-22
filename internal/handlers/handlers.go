// Package handlers connects the web pages and the API to the domain.
package handlers

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/compressed-air-leak-monitor/internal/domain"
	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/auth"
	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/fault"
	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/web"
)

type server struct{ svc *domain.Service }

// Register adds every route of the application.
func Register(app *web.App, svc *domain.Service) {
	s := &server{svc: svc}

	app.Page("GET /dashboard", auth.Viewer, s.dashboard)

	app.Page("GET /alerts", auth.Viewer, s.alertList)
	app.Page("GET /alerts/export.csv", auth.Viewer, s.alertExport)
	app.Page("GET /alerts/{id}", auth.Viewer, s.alertView)
	app.Page("POST /alerts/{id}/acknowledge", auth.Operator, s.alertAcknowledge)
	app.Page("POST /alerts/{id}/resolve", auth.Operator, s.alertResolve)

	app.Page("GET /meters", auth.Viewer, s.meterList)
	app.Page("GET /meters/new", auth.Supervisor, s.meterNew)
	app.Page("POST /meters/new", auth.Supervisor, s.meterSave)
	app.Page("GET /meters/{id}", auth.Viewer, s.meterView)
	app.Page("GET /meters/{id}/edit", auth.Supervisor, s.meterEdit)
	app.Page("POST /meters/{id}/edit", auth.Supervisor, s.meterSave)
	app.Page("GET /meters/{id}/times.csv", auth.Viewer, s.meterTimes)
	app.Page("GET /meters/{id}/readings", auth.Viewer, s.readingList)
	app.Page("POST /meters/{id}/readings", auth.Operator, s.readingAdd)
	app.Page("GET /meters/{id}/readings.csv", auth.Viewer, s.readingExport)
	app.Page("POST /meters/{id}/drop", auth.Supervisor, s.readingDrop)
	app.Page("GET /import", auth.Operator, s.importForm)
	app.Page("POST /import", auth.Operator, s.importSave)

	app.Page("GET /leaks", auth.Viewer, s.leakList)
	app.Page("GET /leaks/export.csv", auth.Viewer, s.leakExport)
	app.Page("GET /leaks/new", auth.Operator, s.leakNew)
	app.Page("POST /leaks/new", auth.Operator, s.leakSave)
	app.Page("GET /leaks/{id}", auth.Viewer, s.leakView)
	app.Page("GET /leaks/{id}/edit", auth.Operator, s.leakEdit)
	app.Page("POST /leaks/{id}/edit", auth.Operator, s.leakSave)
	app.Page("POST /leaks/{id}/repair", auth.Operator, s.leakRepair)
	app.Page("POST /leaks/{id}/check", auth.Operator, s.leakCheck)
	app.Page("POST /leaks/{id}/accept", auth.Supervisor, s.leakAccept)
	app.Page("POST /leaks/{id}/reopen", auth.Operator, s.leakReopen)

	app.Page("GET /tests", auth.Viewer, s.testList)
	app.Page("GET /tests/new", auth.Operator, s.testNew)
	app.Page("POST /tests/new", auth.Operator, s.testSave)
	app.Page("POST /tests/{id}/delete", auth.Supervisor, s.testDelete)

	app.Page("GET /calendars", auth.Viewer, s.calendarList)
	app.Page("GET /calendars/new", auth.Supervisor, s.calendarNew)
	app.Page("POST /calendars/new", auth.Supervisor, s.calendarSave)
	app.Page("GET /calendars/{id}/edit", auth.Supervisor, s.calendarEdit)
	app.Page("POST /calendars/{id}/edit", auth.Supervisor, s.calendarSave)
	app.Page("POST /exceptions/new", auth.Supervisor, s.exceptionSave)
	app.Page("POST /exceptions/{id}/delete", auth.Supervisor, s.exceptionDelete)

	app.Page("GET /reports", auth.Viewer, s.reports)
	app.Page("GET /reports/export.csv", auth.Viewer, s.reportExport)
	app.Page("GET /settings", auth.Supervisor, s.settingsForm)
	app.Page("POST /settings", auth.Supervisor, s.settingsSave)

	app.API("POST /api/v1/readings", auth.Operator, s.apiReadings)
	app.API("GET /api/v1/meters", auth.Viewer, s.apiMeters)
	app.API("GET /api/v1/times", auth.Viewer, s.apiTimes)
	app.API("GET /api/v1/alerts", auth.Viewer, s.apiAlerts)
}

// recordForm is the data of an add or edit page.
type recordForm struct {
	F      *web.Form
	Title  string
	Action string
	Back   string
}

// formFault turns form errors into a message for forms that have no page of
// their own.
func formFault(f *web.Form) error {
	if f.OK() {
		return nil
	}
	msgs := make([]string, 0, len(f.Errors))
	for _, m := range f.Errors {
		msgs = append(msgs, m)
	}
	sort.Strings(msgs)
	return fault.Invalid("", "%s", strings.Join(msgs, " "))
}

func path(format string, id int64) string { return fmt.Sprintf(format, id) }

// optionalID reads the ID of an edit page; pages that add a record have none.
func optionalID(c *web.Ctx) (int64, error) {
	if c.R.PathValue("id") == "" {
		return 0, nil
	}
	return c.PathID()
}

func exportLink(c *web.Ctx, path string) string {
	if c.R.URL.RawQuery == "" {
		return path
	}
	return path + "?" + c.R.URL.RawQuery
}

func whole(n int64) string { return strconv.FormatInt(n, 10) }

func optional(v float64) string {
	if v == 0 {
		return ""
	}
	return web.FormatFloat(v)
}

func rounded(v float64) string { return web.FormatFloat(math.Round(v*1000) / 1000) }

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func filled(c *web.Ctx, names ...string) *web.Form {
	v := map[string]string{}
	for _, n := range names {
		v[n] = c.Query(n)
	}
	return web.NewForm(v)
}

type dashboardPage struct {
	Meters []domain.MeterRow
	Alerts []domain.AlertRow
	Leaks  []domain.LeakRow
	Set    domain.Settings
	Steady float64 // sum of the latest steady flows
	Known  int     // meters in that sum
	Silent int
	Open   int
	Found  int
}

func (s *server) dashboard(c *web.Ctx) error {
	var d dashboardPage
	list, err := s.svc.Meters()
	if err != nil {
		return err
	}
	for _, m := range list {
		if !m.Active {
			continue
		}
		d.Meters = append(d.Meters, m)
		if m.Silent {
			d.Silent++
		}
		if m.Total && m.Last.ID != 0 {
			d.Steady += m.Last.Steady
			d.Known++
		}
	}
	if d.Alerts, err = s.svc.Alerts("", ""); err != nil {
		return err
	}
	for _, a := range d.Alerts {
		if a.Status == domain.Open {
			d.Open++
		}
	}
	if d.Leaks, err = s.svc.Leaks(domain.Found, ""); err != nil {
		return err
	}
	d.Found = len(d.Leaks)
	d.Leaks = d.Leaks[:min(5, len(d.Leaks))]
	if d.Set, err = s.svc.Config(); err != nil {
		return err
	}
	return c.Render("dashboard", "Dashboard", d)
}

var alertStatuses = []web.Option{{Value: domain.Open, Label: "Open"}, {Value: domain.Acknowledged, Label: "Acknowledged"}, {Value: domain.Resolved, Label: "Resolved"}, {Value: "all", Label: "All"}}

type alertListPage struct {
	F        *web.Form
	Statuses []web.Option
	Rows     []domain.AlertRow
	Pager    web.Pager
	Export   string
}

func (s *server) alertList(c *web.Ctx) error {
	d := alertListPage{F: filled(c, "status", "q"), Statuses: alertStatuses, Export: exportLink(c, "/alerts/export.csv")}
	rows, err := s.svc.Alerts(c.Query("status"), c.Query("q"))
	if err != nil {
		return err
	}
	d.Rows, d.Pager = web.Paginate(c, rows, 50)
	return c.Render("alerts", "Alerts", d)
}

func (s *server) alertExport(c *web.Ctx) error {
	list, err := s.svc.Alerts(c.Query("status"), c.Query("q"))
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, r := range list {
		rows = append(rows, []string{r.No(), r.Meter.Code, r.Meter.Area, stamp(r.From), stamp(r.To), r.Kind, r.Reason, rounded(r.Above), r.Status, r.AckBy, r.Plan, r.FindingName(), r.Note, stamp(r.DoneAt)})
	}
	return c.CSV("alerts.csv", []string{"alert", "meter", "area", "from", "to", "kind", "reason", "above_normal_m3h", "status", "acknowledged_by", "plan", "finding", "note", "done_at"}, rows)
}

type alertPage struct {
	domain.AlertRow
	Set      domain.Settings
	History  any
	Ack      *web.Form
	Done     *web.Form
	Findings []web.Option
}

func (s *server) alertData(id int64) (alertPage, error) {
	r, h, err := s.svc.AlertByID(id)
	if err != nil {
		return alertPage{}, err
	}
	d := alertPage{AlertRow: r, History: h}
	if d.Set, err = s.svc.Config(); err != nil {
		return d, err
	}
	d.Ack = web.NewForm(map[string]string{"plan": r.Plan})
	d.Done = web.NewForm(map[string]string{"done_at": web.FormatDateTime(time.Now())})
	for _, f := range domain.Findings {
		d.Findings = append(d.Findings, web.Option{Value: f.Key, Label: f.Name})
	}
	return d, nil
}

func (s *server) alertView(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	d, err := s.alertData(id)
	if err != nil {
		return err
	}
	return c.Render("alert", d.No(), d)
}

func (s *server) alertAcknowledge(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	plan := f.Text("plan", "Plan", 300, true)
	if err := formFault(f); err != nil {
		return err
	}
	if err := s.svc.Acknowledge(c.Actor(), id, plan); err != nil {
		return err
	}
	return c.Redirect(path("/alerts/%d", id), "ok", "Acknowledged.")
}

func (s *server) alertResolve(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	finding, note, done, fresh := f.Text("finding", "Finding", 20, true), f.Text("note", "Note", 1000, false), f.DateTime("done_at", "Done", true), f.Bool("fresh")
	if f.OK() {
		err := s.svc.Resolve(c.Actor(), id, finding, note, done, fresh)
		if err == nil {
			return c.Redirect(path("/alerts/%d", id), "ok", "Resolved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d, err := s.alertData(id)
	if err != nil {
		return err
	}
	d.Done = f
	return c.RenderInvalid("alert", d.No(), d)
}

func (s *server) calendarList(c *web.Ctx) error {
	list, days, err := s.svc.Calendars()
	if err != nil {
		return err
	}
	rows, pager := web.Paginate(c, days, 50)
	options := []web.Option{{Value: "0", Label: "All calendars"}}
	for _, x := range list {
		options = append(options, web.Option{Value: whole(x.ID), Label: x.Name})
	}
	return c.Render("calendars", "Working hours", struct {
		Rows    []domain.CalendarRow
		Days    []domain.ExceptionRow
		Pager   web.Pager
		F       *web.Form
		Options []web.Option
	}{list, rows, pager, web.NewForm(map[string]string{"calendar_id": "0"}), options})
}

type calendarPage struct {
	recordForm
	New  bool
	Days []web.Option
}

func calendarData(f *web.Form, id int64) calendarPage {
	d := calendarPage{recordForm: recordForm{f, "Add calendar", "/calendars/new", "/calendars"}, New: id == 0}
	if id != 0 {
		d.Title, d.Action = "Edit calendar", path("/calendars/%d/edit", id)
	}
	for i := 1; i <= 7; i++ {
		d.Days = append(d.Days, web.Option{Value: fmt.Sprintf("d%d", i%7), Label: time.Weekday(i % 7).String()})
	}
	return d
}

func (s *server) calendarNew(c *web.Ctx) error {
	d := calendarData(web.NewForm(nil), 0)
	return c.Render("calendar_form", d.Title, d)
}

func (s *server) calendarEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	x, err := s.svc.CalendarByID(id)
	if err != nil {
		return err
	}
	v := map[string]string{"name": x.Name, "active": web.Checked(x.Active)}
	for i, h := range x.Week {
		v[fmt.Sprintf("d%d", i)] = h
	}
	d := calendarData(web.NewForm(v), id)
	return c.Render("calendar_form", d.Title, d)
}

func (s *server) calendarSave(c *web.Ctx) error {
	id, err := optionalID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	x := domain.Calendar{Name: f.Text("name", "Name", 60, true), Active: f.Bool("active")}
	for i := range x.Week {
		x.Week[i] = f.Text(fmt.Sprintf("d%d", i), time.Weekday(i).String(), 100, false)
	}
	if f.OK() {
		err := s.svc.SaveCalendar(c.Actor(), id, x)
		if err == nil {
			return c.Redirect("/calendars", "ok", "Calendar saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d := calendarData(f, id)
	return c.RenderInvalid("calendar_form", d.Title, d)
}

func (s *server) exceptionSave(c *web.Ctx) error {
	f := c.Form()
	day := f.Date("day", "Day", true)
	x := domain.Exception{CalendarID: f.Int("calendar_id", "Calendar", 0, 1<<40, false), Hours: f.Text("hours", "Working hours", 100, false), Note: f.Text("note", "Note", 100, false)}
	if err := formFault(f); err != nil {
		return err
	}
	if err := s.svc.AddException(c.Actor(), x, day); err != nil {
		return err
	}
	return c.Redirect("/calendars", "ok", "Saved. Readings of this day were sorted again.")
}

func (s *server) exceptionDelete(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := s.svc.DeleteException(c.Actor(), id); err != nil {
		return err
	}
	return c.Redirect("/calendars", "ok", "Deleted. The day has its normal hours again.")
}

type reportPage struct {
	domain.Report
	F      *web.Form
	Set    domain.Settings
	Chart  []web.Point
	Export string
}

func (s *server) reportData(c *web.Ctx) (reportPage, error) {
	d := reportPage{F: filled(c, "from", "to"), Export: exportLink(c, "/reports/export.csv")}
	from, to := d.F.Date("from", "From", false), d.F.Date("to", "To", false)
	if to.IsZero() {
		y, m, day := time.Now().Date()
		to = time.Date(y, m, day, 0, 0, 0, 0, time.Local)
	}
	if from.IsZero() {
		from = to.AddDate(0, 0, -90)
	}
	if to.Before(from) {
		d.F.Fail("to", "The end date is before the start date.")
	}
	d.F.Values.Set("from", web.FormatDate(from))
	d.F.Values.Set("to", web.FormatDate(to))
	var err error
	if d.Report, err = s.svc.Report(from, to.AddDate(0, 0, 1)); err != nil {
		return d, err
	}
	for _, w := range d.Weeks {
		d.Chart = append(d.Chart, web.Point{Label: w.Begin.Format("2 Jan"), Value: math.Round(w.Flow*10) / 10})
	}
	d.Set, err = s.svc.Config()
	return d, err
}

func (s *server) reports(c *web.Ctx) error {
	d, err := s.reportData(c)
	if err != nil {
		return err
	}
	return c.Render("reports", "Reports", d)
}

func (s *server) reportExport(c *web.Ctx) error {
	d, err := s.reportData(c)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(d.Rows))
	for _, x := range d.Rows {
		rows = append(rows, []string{x.Meter.Code, x.Meter.Area, strconv.FormatBool(x.Meter.Total), rounded(x.OpenHours), rounded(x.OpenVolume), rounded(x.ClosedHours), rounded(x.ClosedVolume), rounded(x.Steady()), rounded(x.Share()),
			strconv.Itoa(x.Closed), strconv.Itoa(x.Abnormal), rounded(d.Set.KWh(x.ClosedVolume)), rounded(d.Set.Cost(x.ClosedVolume)), rounded(d.Set.YearlyCost(x.Steady()))})
	}
	return c.CSV("closed-time-use.csv", []string{"meter", "area", "in_totals", "working_hours", "working_m3", "closed_hours", "closed_m3", "steady_flow_m3h", "steady_percent_of_working", "closed_times", "abnormal", "closed_kwh", "closed_cost", "steady_cost_per_year"}, rows)
}

func (s *server) settingsForm(c *web.Ctx) error {
	x, err := s.svc.Config()
	if err != nil {
		return err
	}
	return c.Render("settings", "Settings", web.NewForm(map[string]string{
		"currency": x.Currency, "price": optional(x.Price), "energy": web.FormatFloat(x.Energy), "hours": whole(x.Hours), "before": whole(x.Before), "after": whole(x.After),
		"min_minutes": whole(x.MinMinutes), "ref_count": whole(x.RefCount), "rise_pct": web.FormatFloat(x.RisePct), "rise_min": web.FormatFloat(x.RiseMin), "keep_days": whole(x.KeepDays),
	}))
}

func (s *server) settingsSave(c *web.Ctx) error {
	f := c.Form()
	x := domain.Settings{
		Currency: f.Text("currency", "Currency", 5, false), Price: f.Float("price", "Price", 0, 1000000, false), Energy: f.Float("energy", "Energy", 0.01, 1, true), Hours: f.Int("hours", "Hours", 1, 8784, true),
		Before: f.Int("before", "Minutes before work", 0, 240, false), After: f.Int("after", "Minutes after work", 0, 240, false), MinMinutes: f.Int("min_minutes", "Minutes with data", 10, 720, true),
		RefCount: f.Int("ref_count", "Closed times", 3, 60, true), RisePct: f.Float("rise_pct", "Rise", 1, 1000, true), RiseMin: f.Float("rise_min", "Smallest rise", 0, 100000, true), KeepDays: f.Int("keep_days", "Days to keep", 14, 400, true),
	}
	if f.OK() {
		err := s.svc.SaveConfig(c.Actor(), x)
		if err == nil {
			return c.Redirect("/settings", "ok", "Settings saved. Closed times were judged again.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("settings", "Settings", f)
}
