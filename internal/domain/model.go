// Package domain finds compressed air that flows while nobody works: it splits
// the readings of flow meters into working and closed times, and compares every
// closed time with the ones before it.
package domain

import (
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/audit"
	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/store"
)

// Units of flow with their factor to m³/h.
var flowUnits = map[string]float64{"m³/h": 1, "m³/min": 60, "l/min": 0.06, "l/s": 3.6, "cfm": 1.69901082}

// Units of a counter with their factor to m³.
var totalUnits = map[string]float64{"m³": 1, "l": 0.001, "ft³": 0.028316846592}

// FlowUnits and TotalUnits are the units in the order of a list.
var (
	FlowUnits  = []string{"m³/h", "m³/min", "l/min", "l/s", "cfm"}
	TotalUnits = []string{"m³", "l", "ft³"}
)

// Settings hold prices and the parameters of the judgement.
type Settings struct {
	store.Meta
	Currency   string  `json:"currency"`
	Price      float64 `json:"price"`       // of one kWh, 0 = show no costs
	Energy     float64 `json:"energy"`      // kWh for 1 m³ of air
	Hours      int64   `json:"hours"`       // a year in which the network is under pressure
	Before     int64   `json:"before"`      // minutes before work that belong to it
	After      int64   `json:"after"`       // minutes after work that belong to it
	MinMinutes int64   `json:"min_minutes"` // data that a closed time needs to be judged
	RefCount   int64   `json:"ref_count"`   // closed times that make the reference
	RisePct    float64 `json:"rise_pct"`
	RiseMin    float64 `json:"rise_min"` // m³/h
	KeepDays   int64   `json:"keep_days"`
}

// KWh is the energy for a volume of air: m³ × kWh/m³.
func (c Settings) KWh(m3 float64) float64 { return m3 * c.Energy }

// Cost is the price of a volume of air: m³ × kWh/m³ × price per kWh.
func (c Settings) Cost(m3 float64) float64 { return c.KWh(m3) * c.Price }

// Yearly is the volume that a steady flow of m³/h makes in a year.
func (c Settings) Yearly(flow float64) float64 { return flow * float64(c.Hours) }

// YearlyCost is what a steady flow costs in a year.
func (c Settings) YearlyCost(flow float64) float64 { return c.Cost(c.Yearly(flow)) }

// Calendar holds the working hours of one part of the plant.
type Calendar struct {
	store.Meta
	Name   string    `json:"name"`
	Week   [7]string `json:"week"` // Sunday first, such as 06:00-14:00, 22:00-06:00
	Active bool      `json:"active"`
}

// Exception replaces the working hours that begin on one day.
type Exception struct {
	store.Meta
	CalendarID int64  `json:"calendar_id"` // 0 = all calendars
	Day        string `json:"day"`         // 2006-01-02
	Hours      string `json:"hours"`       // empty = closed
	Note       string `json:"note"`
}

// Meter measures the air that flows to one part of the plant.
type Meter struct {
	store.Meta
	Code       string    `json:"code"`
	Name       string    `json:"name"`
	Area       string    `json:"area"`
	Counter    bool      `json:"counter"` // sends a total, not a flow
	Unit       string    `json:"unit"`
	CalendarID int64     `json:"calendar_id"`
	Limit      float64   `json:"limit"` // m³/h of steady flow that is allowed when closed, 0 = none
	Gap        int64     `json:"gap"`   // minutes for which a reading is valid at most
	Total      bool      `json:"total"` // counts in the totals, off for a meter behind another one
	RefFrom    time.Time `json:"ref_from"`
	Active     bool      `json:"active"`
}

// Label is the code with the name.
func (m Meter) Label() string { return strings.TrimSpace(m.Code + " " + m.Name) }

// Reading is a value as the meter sent it.
type Reading struct {
	store.Meta
	MeterID int64     `json:"meter_id"`
	At      time.Time `json:"at"`
	Value   float64   `json:"value"`
}

// Kinds of abnormal use.
const (
	ByLimit = "limit" // steady flow above the limit
	ByRise  = "rise"  // steady flow above the reference: a new leak or an open valve
	ByUse   = "use"   // flow for a part of the time: something ran
)

// KindNames are the kinds in words.
var KindNames = map[string]string{ByLimit: "Steady flow above the limit", ByRise: "Steady flow has risen", ByUse: "Air was used for a while"}

// Period is a working or closed time of a meter with what flowed in it.
type Period struct {
	store.Meta
	MeterID int64     `json:"meter_id"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Open    bool      `json:"open"`
	Hours   float64   `json:"hours"`  // with data
	Volume  float64   `json:"volume"` // m³ in those hours
	Average float64   `json:"average"`
	Steady  float64   `json:"steady"` // flow that is not undercut for more than 10 % of the time
	Peak    float64   `json:"peak"`
	Judged  bool      `json:"judged"`  // closed, with enough data
	RefN    int64     `json:"ref_n"`   // closed times in the reference
	Ref     float64   `json:"ref"`     // steady flow before
	RefAvg  float64   `json:"ref_avg"` // average flow before
	Kind    string    `json:"kind"`    // empty = normal
	Reason  string    `json:"reason"`
}

// Extra is the volume above the steady flow.
func (p Period) Extra() float64 { return p.Volume - p.Steady*p.Hours }

// Status of an alert.
const (
	Open         = "open"
	Acknowledged = "acknowledged"
	Resolved     = "resolved"
)

// Finding is what was behind an alert.
type Finding struct{ Key, Name string }

// Findings to choose from.
var Findings = []Finding{
	{"leak", "Leak"}, {"valve", "Valve or blow gun left open"}, {"machine", "Machine left on"}, {"drain", "Condensate drain stuck open"},
	{"work", "Work outside the calendar"}, {"consumer", "New permanent consumer"}, {"meter", "Meter fault"}, {"none", "Nothing found"},
}

// Alert asks somebody to look for the cause of abnormal use.
type Alert struct {
	store.Meta
	MeterID    int64     `json:"meter_id"`
	From       time.Time `json:"from"` // closed time that raised it
	To         time.Time `json:"to"`
	Kind       string    `json:"kind"`
	Reason     string    `json:"reason"`
	Above      float64   `json:"above"` // m³/h more than normal
	Status     string    `json:"status"`
	AckBy      string    `json:"ack_by"`
	AckAt      time.Time `json:"ack_at"`
	Plan       string    `json:"plan"`
	Finding    string    `json:"finding"`
	Note       string    `json:"note"`
	DoneAt     time.Time `json:"done_at"`
	ResolvedBy string    `json:"resolved_by"`
}

// No is the number shown to people.
func (a Alert) No() string { return "A-" + strconv.FormatInt(a.ID, 10) }

// FindingName is the finding in words.
func (a Alert) FindingName() string {
	for _, f := range Findings {
		if f.Key == a.Finding {
			return f.Name
		}
	}
	return ""
}

// States of a leak.
const (
	Found    = "found"
	Repaired = "repaired" // to be checked
	Tight    = "tight"    // checked, closed
	Accepted = "accepted" // not worth a repair
)

// Leak is a place where air escapes, marked with a tag.
type Leak struct {
	store.Meta
	Place    string    `json:"place"`
	Part     string    `json:"part"` // coupling, hose, valve ...
	MeterID  int64     `json:"meter_id"`
	Flow     float64   `json:"flow"` // l/min
	How      string    `json:"how"`  // measured, hole or guess
	Hole     float64   `json:"hole"` // mm
	Pressure float64   `json:"pressure"`
	Note     string    `json:"note"`
	By       string    `json:"by"`
	FoundAt  time.Time `json:"found_at"`
	Status   string    `json:"status"`
	Repair   string    `json:"repair"`
	Spent    float64   `json:"spent"`
	FixedBy  string    `json:"fixed_by"`
	FixedAt  time.Time `json:"fixed_at"`
	CheckBy  string    `json:"check_by"`
	CheckAt  time.Time `json:"check_at"`
	Reason   string    `json:"reason"` // why it was accepted
}

// No is the number on the tag.
func (l Leak) No() string { return "L-" + strconv.FormatInt(l.ID, 10) }

// PerHour is the flow in m³/h.
func (l Leak) PerHour() float64 { return l.Flow * 0.06 }

// Test is a leak test of the whole network without a flow meter.
type Test struct {
	store.Meta
	At       time.Time `json:"at"`
	Network  string    `json:"network"`
	Method   string    `json:"method"` // cycle or drop
	Capacity float64   `json:"capacity"`
	Load     float64   `json:"load"` // seconds
	Idle     float64   `json:"idle"`
	Volume   float64   `json:"volume"` // m³ of tanks and pipes
	Start    float64   `json:"start"`  // bar above ambient
	End      float64   `json:"end"`
	Minutes  float64   `json:"minutes"`
	Leak     float64   `json:"leak"` // m³/h
	By       string    `json:"by"`
	Note     string    `json:"note"`
}

// Share is the part of the compressor capacity that leaks away, in percent.
func (t Test) Share() float64 {
	if t.Capacity <= 0 {
		return 0
	}
	return t.Leak / (t.Capacity * 60) * 100
}

// Service holds the rules of the application.
type Service struct {
	db         *store.DB
	audit      *audit.Log
	settings   *store.Table[Settings, *Settings]
	calendars  *store.Table[Calendar, *Calendar]
	exceptions *store.Table[Exception, *Exception]
	meters     *store.Table[Meter, *Meter]
	readings   *store.Table[Reading, *Reading]
	periods    *store.Table[Period, *Period]
	alerts     *store.Table[Alert, *Alert]
	leaks      *store.Table[Leak, *Leak]
	tests      *store.Table[Test, *Test]
}

// New registers the tables.
func New(db *store.DB, log *audit.Log) *Service {
	return &Service{
		db:         db,
		audit:      log,
		settings:   store.NewTable[Settings](db, "settings"),
		calendars:  store.NewTable[Calendar](db, "calendars"),
		exceptions: store.NewTable[Exception](db, "exceptions"),
		meters:     store.NewTable[Meter](db, "meters"),
		readings:   store.NewTable[Reading](db, "readings"),
		periods:    store.NewTable[Period](db, "periods"),
		alerts:     store.NewTable[Alert](db, "alerts"),
		leaks:      store.NewTable[Leak](db, "leaks"),
		tests:      store.NewTable[Test](db, "tests"),
	}
}
