// Command compressed-air-leak-monitor finds compressed air that flows while
// nobody works.
package main

import (
	"log"

	"zenvosoft.com/compressed-air-leak-monitor/internal/domain"
	"zenvosoft.com/compressed-air-leak-monitor/internal/handlers"
	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/auth"
	"zenvosoft.com/compressed-air-leak-monitor/internal/platform/web"
	"zenvosoft.com/compressed-air-leak-monitor/ui"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	app, err := web.New(web.Config{
		Name:      "Compressed Air Leak Monitor",
		Tagline:   "Air that flows while nobody works is lost money. See it the next morning, find the leak, and check that the repair holds.",
		Accent:    "#0369a1",
		Port:      8030,
		RoleNames: map[string]string{auth.Operator: "Technician", auth.Supervisor: "Energy manager"},
		Nav: []web.NavItem{
			{Label: "Dashboard", Path: "/dashboard", Role: auth.Viewer},
			{Label: "Alerts", Path: "/alerts", Role: auth.Viewer},
			{Label: "Leaks", Path: "/leaks", Role: auth.Viewer},
			{Label: "Meters", Path: "/meters", Role: auth.Viewer},
			{Label: "Leak tests", Path: "/tests", Role: auth.Viewer},
			{Label: "Working hours", Path: "/calendars", Role: auth.Viewer},
			{Label: "Import", Path: "/import", Role: auth.Operator},
			{Label: "Reports", Path: "/reports", Role: auth.Viewer},
			{Label: "Settings", Path: "/settings", Role: auth.Supervisor},
		},
		Templates: ui.Templates,
		Static:    ui.Static,
	})
	if err != nil {
		return err
	}
	svc := domain.New(app.DB, app.Audit)
	handlers.Register(app, svc)
	app.OnStart(svc.Start)
	return app.Run()
}
