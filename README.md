# Compressed Air Leak Monitor

Finds compressed air that flows while nobody works. It splits the readings of flow meters by your working hours,
compares every night and weekend with the ones before, and follows each leak until the repair has been checked.

**Status:** compiled with Go 1.27.5 and checked on Windows on 22 December 2026 by unit tests and by an
automated run through its pages, forms and API with test data. It has not been used with real meters or in
production: try it with your own data first.

## Features

- **Working hours** by weekday with several shifts, also across midnight, plus holidays and special days. Different
  parts of the plant can have different calendars.
- **Closed times** with volume, average, peak and steady flow. Weekends give a result every day.
- **Three kinds of abnormal use:** the steady flow has risen (a leak or an open valve), it is above a limit, or air
  was used for a while (a machine left on). Abnormal nights never become the new normal by themselves.
- **Alerts** with one open alert for each meter, a plan, a finding, and a new alert if the next night is not better.
- **Leaks** with a tag number, place, flow and cost per year. A repaired leak stays open until it was checked.
- **Leak tests without a meter:** by compressor cycles or by pressure drop.
- **Reports** by meter and week, with energy, cost and what the repairs have brought.
- Meters that send a flow or a counter, in m³/h, m³/min, l/min, l/s, cfm, m³, l or ft³. API, CSV import and export.

<!-- included -->
## Included in the application

- Setup page that creates the first administrator with a one-time code from the console
- Users with four roles, password change and an administrator page to manage them
- API tokens with their own role, which can be revoked at any time
- Audit trail of changes, with who, when and what
- Download of a backup of all records from the browser
- Pages that adapt to phones, tablets and wide screens, and a print layout
- One program file with all pages inside: no database server, no Node.js, no Docker, no third-party packages
<!-- /included -->

## Run

Needs Go 1.24 or later. There are no other dependencies.

    go run .

Open http://127.0.0.1:8030. On the first start, the console prints a setup code for creating the
administrator.

| Variable | Default | Purpose |
| --- | --- | --- |
| `ADDR` | `127.0.0.1:8030` | Address to listen on. Use `0.0.0.0:8030` to reach it from phones and meters |
| `DATA_DIR` | `data` | Folder for the database. Back it up, or use "Download backup" |
| `TLS_CERT`, `TLS_KEY` | empty | Certificate files for HTTPS |
| `COOKIE_SECURE` | empty | Set to `true` behind an HTTPS proxy |

## Set up

1. Enter the energy for 1 m³ of air and the price of electricity under Settings. The 0.12 kWh/m³ that is set at first
   is only a starting value: take yours from the data sheet of the compressor. Without a price, no costs are shown.
2. Enter the working hours and the holidays. The computer's clock and time zone must be right.
3. Add the meters. A reading every 5 to 15 minutes is enough. For a meter behind another one, switch off "Count in the
   totals".
4. After three normal closed times, the system can compare. Set a limit too, so that leaks that were there from the
   start are not taken for normal.

## Rules and formulas

- Flow meter: a reading is valid until the next one, but only for the minutes that are set for the meter. Counter:
  flow = difference of the totals ÷ time between them. Gaps are not filled in.
- Working time = your hours plus the minutes before and after them. The rest is closed time, cut at noon.
- Volume = sum of flow × time. Average = volume ÷ hours with data.
- Steady flow = the lowest flow that is met or undercut for at least 10 % of the time with data.
- Reference = median of the last normal closed times (10 by default).
- Abnormal: steady flow or average > reference + the larger of 20 % and 5 m³/h, or steady flow > limit of the meter.
  The percentage and the smallest rise can be set.
- Energy = volume × kWh/m³. Cost = energy × price. Cost a year = steady flow × hours under pressure × kWh/m³ × price.
- Flow through a hole = 0.65 × 0.0404 × absolute pressure × area ÷ √temperature, as free air at 1 bar and 20 °C.
- Test by cycles: leaks = capacity × time under load ÷ (time under load + time without load).
- Test by pressure drop: leaks = volume × ln(p1 ÷ p2) ÷ time × p1 ÷ 1 bar, with absolute pressures.

<!-- pages -->
## Pages

| Page | Address | Lowest role |
|---|---|---|
| Dashboard | `/dashboard` | Viewer |
| Alerts | `/alerts` | Viewer |
| Leaks | `/leaks` | Viewer |
| Meters | `/meters` | Viewer |
| Leak tests | `/tests` | Viewer |
| Working hours | `/calendars` | Viewer |
| Import | `/import` | Technician |
| Reports | `/reports` | Viewer |
| Settings | `/settings` | Energy manager |
| Users | `/admin/users` | Administrator |
| API tokens | `/admin/tokens` | Administrator |
| Audit trail | `/admin/audit` | Administrator |
| Download backup | `/admin/backup` | Administrator |
| Public start page | `/` | none |
| Health check | `/healthz` | none |
<!-- /pages -->

## Roles

| Role | Can do |
| --- | --- |
| Viewer | Read everything |
| Technician | Also enter and import readings, handle alerts, record leaks, repairs and tests |
| Energy manager | Also manage meters, working hours and settings, accept leaks, delete wrong readings and tests |
| Administrator | Also manage users, API tokens, the audit trail and backups |

## API

An administrator creates tokens under "API tokens". A program that sends readings needs a technician token.

    curl -X POST http://127.0.0.1:8030/api/v1/readings -H "Authorization: Bearer TOKEN" \
      -d '{"readings":[{"meter":"HALL-1","at":"2026-12-22T22:00:00Z","value":34.5}]}'

    curl -H "Authorization: Bearer TOKEN" "http://127.0.0.1:8030/api/v1/meters"
    curl -H "Authorization: Bearer TOKEN" "http://127.0.0.1:8030/api/v1/times?meter=HALL-1"
    curl -H "Authorization: Bearer TOKEN" "http://127.0.0.1:8030/api/v1/alerts?status=all"

Up to 5,000 readings in one call, all stored or none, in the unit of the meter. Without `at`, the time of arrival is
used. A time without a zone is the local time of the server. Sending the same reading again does no harm.

<!-- endpoints -->
### All API endpoints

| Method | Address | Lowest role |
|---|---|---|
| POST | `/api/v1/readings` | Technician |
| GET | `/api/v1/meters` | Viewer |
| GET | `/api/v1/times` | Viewer |
| GET | `/api/v1/alerts` | Viewer |
<!-- /endpoints -->

## Limits

- The application does not talk to meters itself. A gateway or data logger must send their values.
- It shows that air is lost and how much, not where. Finding the place needs a walk, best with an ultrasonic device.
- It sends no messages. Look at the dashboard every morning, or let another system read the alerts through the API.
- Air that dryers, instruments or blow-offs need in closed times is part of the steady flow. Allow for it in the limit.
- Flows are used as the meter sends them. Meters must refer to the same standard conditions to be compared.
- The cost is that of the air. What you save depends on how the compressors are controlled.
- The test by cycles is not valid for compressors with speed control. The pressure drop assumes a constant temperature.
- It switches nothing and is not a safety function. Release the pressure before you repair.
- One server process per data folder. The database, with all readings, is held in memory: for many meters, send a
  reading every few minutes, not every second.

<!-- zenvosoft -->
## Data and security

- Data is stored in the data folder. Every change is written to disk before it is confirmed, and replayed after a crash.
- Passwords are stored as salted PBKDF2-SHA256 hashes with 600,000 rounds. API tokens are stored as hashes only.
- Sign-in is blocked for a few minutes after repeated wrong passwords, and sessions end after 12 hours.
- Forms are protected against cross-site requests, and pages are sent with a content security policy.
- The server listens on this computer only until you change `ADDR`. Turn on HTTPS before you use it over a network.
- To restore the records, save the backup as `snapshot.json` in an empty data folder and start the application. Files that the application keeps outside its records, where it has any, must be copied separately.

## Project layout

    main.go                 settings and start
    internal/domain/        records, business rules and calculations
    internal/handlers/      pages, forms, CSV exports and JSON API
    internal/platform/      storage, sign-in, audit trail and web server
    ui/templates/           HTML pages
    ui/static/              styles

Build one program file with `go build -trimpath -o bin/ .`

## About Zenvosoft

[Zenvosoft](https://www.zenvosoft.com) provides engineering and technology services for small and medium
businesses, with 20+ years of experience in software, automation and IT projects. We start with the work
your team does today, agree on a measurable result, and hand over code and documentation your team can maintain.

**What we do**

- [AI engineering](https://www.zenvosoft.com/services/ai-solutions)
- [Factory automation](https://www.zenvosoft.com/services/factory-automation)
- [Custom software](https://www.zenvosoft.com/services/custom-software-development)
- [Business automation](https://www.zenvosoft.com/services/business-process-automation)
- [Cloud and DevOps](https://www.zenvosoft.com/services/cloud-devops)
- [Data and analytics](https://www.zenvosoft.com/services/data-engineering-analytics)
- [Managed IT and security](https://www.zenvosoft.com/services/managed-it-cybersecurity)
- [Digital platforms](https://www.zenvosoft.com/services/commerce-digital-platforms)
- [SEO, technical SEO and AEO](https://www.zenvosoft.com/services/seo-technical-seo-aeo)

## Contact

Do you want this application adapted to your site, connected to your machines or ERP, or installed for you?

- Contact page: https://www.zenvosoft.com/contact
- Email: [hello@zenvosoft.com](mailto:hello@zenvosoft.com)
- Website: https://www.zenvosoft.com

## Contributors

Designed, written and maintained by **Zenvosoft**.

Copyright 2026 Zenvosoft.
<!-- /zenvosoft -->
