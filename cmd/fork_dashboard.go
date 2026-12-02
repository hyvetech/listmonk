package main

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jmoiron/sqlx/types"
	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/automation"
	"github.com/knadh/listmonk/internal/i18n"
	"github.com/knadh/listmonk/internal/reports"
	"github.com/labstack/echo/v5"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

// dashboardCounts returns the dashboard counts: the install's (upstream's
// materialised view) in "All brands", the selected brand's otherwise.
func (a *App) dashboardCounts(c *echo.Context) (types.JSONText, error) {
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return a.core.GetDashboardCounts()
	}
	out, err := a.fork.subs.DashboardCounts(u.BrandID())
	if err != nil {
		return nil, a.brandErr(err)
	}
	return out, nil
}

// dashboardCharts is dashboardCounts for the dashboard charts.
func (a *App) dashboardCharts(c *echo.Context) (types.JSONText, error) {
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return a.core.GetDashboardCharts()
	}
	out, err := a.fork.subs.DashboardCharts(u.BrandID())
	if err != nil {
		return nil, a.brandErr(err)
	}
	return out, nil
}

// dashRangeCookie and autoRangeCookie remember the dashboard's and the
// Automations overview's ranges; tzCookie is the browser's time zone (IANA
// name), set by views/dashboard.js and views/automations.js.
const (
	dashRangeCookie = "lm_dash_range"
	autoRangeCookie = "lm_auto_range"
	tzCookie        = "lm_tz"
)

// Server load levels for the health panel: memory used (percent of the
// host's) and the 1-minute load (percent of the CPU cores).
const (
	serverMemWarn, serverMemBad   = 85, 95
	serverLoadWarn, serverLoadBad = 80, 100
)

// forkDashboard is the dashboard (static/admin/partials/dashboard-fork.html).
type forkDashboard struct {
	reports.Dashboard

	// Ranges are the range picker's options.
	Ranges []string
	// AllBrands is the "All brands" view (sequences show their brand).
	AllBrands bool

	// The automation worker (as the Automations page shows it).
	AutomationOn  bool
	WorkerRunning bool
	WorkerStale   bool

	// Server is ok, warn or bad (memory or load; see the server card).
	Server string
	// Issues are what needs attention (i18n keys), for the health status.
	Issues []string
	// Tiles are the headline numbers.
	Tiles []dashTile
}

// forkDashboard returns the dashboard for the request's range and time
// zone in the selected brand (all brands in "All brands").
func (a *App) forkDashboard(c *echo.Context, sys systemStats) (forkDashboard, error) {
	ctx := c.Request().Context()
	brandID := 0
	u := auth.GetUser(c)
	if u.BrandScoped() {
		brandID = u.BrandID()
	}

	// Count the opens and clicks recorded since the last view.
	if err := reports.RollUp(ctx, a.db, reports.RollUpLag); err != nil {
		a.log.Printf("error counting dashboard opens and clicks: %v", err)
	}

	first, err := reports.FirstSent(ctx, a.db, brandID)
	if err != nil {
		return forkDashboard{}, a.dashErr(err)
	}
	r := reports.ParseDashRange(a.dashRangeParams(c, dashRangeCookie, first))
	// The tables show only what the Sequences and Campaigns pages would.
	var sc reports.DashScope
	sc.AllLists, sc.ListIDs = u.GetPermittedLists(auth.PermTypeGet | auth.PermTypeManage)
	sc.AllCampaigns, sc.CampaignListIDs = u.CampaignLists(auth.PermCampaignsGetAll, auth.PermTypeGet|auth.PermTypeManage)
	d, err := reports.DashboardData(ctx, a.db, brandID, r, sc)
	if err != nil {
		return forkDashboard{}, a.dashErr(err)
	}

	w := a.fork.worker
	stale := false
	if w != nil {
		last, err := automation.LastRun(a.db)
		if err != nil {
			a.log.Printf("error reading automation status: %v", err)
		}
		stale = !last.IsZero() && time.Since(last) > staleAfter*w.Interval()
	}
	out := forkDashboard{
		Dashboard:     d,
		Ranges:        reports.DashRanges,
		AllBrands:     brandID == 0,
		AutomationOn:  a.fork.automationOn,
		WorkerRunning: w != nil,
		WorkerStale:   stale,
		Server:        serverLevel(sys),
	}

	h := d.Health
	for _, is := range []struct {
		on  bool
		key string
	}{
		{!out.AutomationOn, "dashboard.issue.automationOff"},
		{out.AutomationOn && !out.WorkerRunning, "dashboard.issue.workerDown"},
		{out.WorkerStale, "dashboard.issue.workerStale"},
		{h.Overdue > 0, "dashboard.issue.overdue"},
		{h.Failed24h > 0, "dashboard.issue.failed"},
		{h.Paused > 0, "dashboard.issue.paused"},
		{out.Server != "ok", "dashboard.issue.server"},
	} {
		if is.on {
			out.Issues = append(out.Issues, is.key)
		}
	}
	out.Tiles = dashTiles(out, a.i18n)
	return out, nil
}

// dashRangeParams returns ParseDashRange's arguments: the range from the
// query (remembered in cookie) or the cookie, and the browser's time zone
// (UTC until a page has set it).
func (a *App) dashRangeParams(c *echo.Context, cookie string, first time.Time) (string, string, string, *time.Location, time.Time, time.Time) {
	key, from, to := c.QueryParam("range"), c.QueryParam("from"), c.QueryParam("to")
	if key != "" {
		c.SetCookie(&http.Cookie{Name: cookie, Value: strings.Join([]string{key, from, to}, "|"),
			Path: "/", MaxAge: 365 * 24 * 3600, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	} else if ck, err := c.Cookie(cookie); err == nil {
		parts := strings.SplitN(ck.Value, "|", 3)
		for len(parts) < 3 {
			parts = append(parts, "")
		}
		key, from, to = parts[0], parts[1], parts[2]
	}

	loc := time.UTC
	if ck, err := c.Cookie(tzCookie); err == nil {
		if name, err := url.QueryUnescape(ck.Value); err == nil && name != "" && name != "Local" {
			// Postgres buckets in it too, and its time zone names can differ
			// from Go's: an unknown one would fail every load.
			if l, err := time.LoadLocation(name); err == nil {
				if _, err := a.db.Exec(`SELECT NOW() AT TIME ZONE $1`, name); err == nil {
					loc = l
				}
			}
		}
	}
	return key, from, to, loc, time.Now(), first
}

func (a *App) dashErr(err error) error {
	a.log.Printf("error reading the dashboard: %v", err)
	return echo.NewHTTPError(http.StatusInternalServerError,
		a.i18n.Ts("globals.messages.errorFetching", "name", "{globals.terms.dashboard}", "error", err.Error()))
}

// serverLevel rates the host's memory and load: ok, warn or bad.
func serverLevel(s systemStats) string {
	switch {
	case (s.HasHostMem && s.MemPct >= serverMemBad) || (s.HasLoad && s.LoadPct >= serverLoadBad):
		return "bad"
	case (s.HasHostMem && s.MemPct >= serverMemWarn) || (s.HasLoad && s.LoadPct >= serverLoadWarn):
		return "warn"
	}
	return "ok"
}

// Bounce and complaint rate levels (percent of e-mails sent): AWS reviews
// an SES account at 5% bounces or 0.1% complaints; warn well before.
const (
	bounceWarn, bounceBad       = 2.0, 5.0
	complaintWarn, complaintBad = 0.05, 0.1
)

// dashTile is a headline number: its value, a line under it, the change
// against the previous period (Delta, with Trend good or bad) and a level
// (warn, bad) for rates with limits.
type dashTile struct {
	ID    string
	Label string
	Value string
	Sub   string
	Delta string
	Trend string
	Level string
	Hint  string
}

// dashTiles returns the headline numbers of d.
func dashTiles(d forkDashboard, i *i18n.I18n) []dashTile {
	t, p, prev := d.Totals, d.Prev, d.Range.HasPrev()
	num := func(n int) string { return message.NewPrinter(language.English).Sprintf("%d", n) }
	rate := func(v float64) string {
		if v > 0 && v < 1 {
			return fmt.Sprintf("%.2f%%", v)
		}
		return fmt.Sprintf("%.1f%%", v)
	}

	// countDelta is the change in percent; rateDelta in percentage points.
	// higherIsGood picks the trend's colour.
	countDelta := func(cur, old int, higherIsGood bool) (string, string) {
		if !prev || old == 0 || cur == old {
			return "", ""
		}
		ch := float64(cur-old) * 100 / float64(old)
		return arrow(ch) + fmt.Sprintf(" %.0f%%", math.Abs(ch)), trend(ch, higherIsGood)
	}
	rateDelta := func(cur, old float64, sentOld int, higherIsGood bool) (string, string) {
		ch := cur - old
		if !prev || sentOld == 0 || math.Abs(ch) < 0.05 {
			return "", ""
		}
		return arrow(ch) + " " + i.Ts("dashboard.points", "num", fmt.Sprintf("%.1f", math.Abs(ch))), trend(ch, higherIsGood)
	}

	sent := dashTile{ID: "sent", Label: i.T("dashboard.sent"), Value: num(t.Sent()),
		Sub: i.Ts("dashboard.sentSplit", "broadcasts", num(t.Broadcast), "sequence", num(t.Sequence))}
	sent.Delta, sent.Trend = countDelta(t.Sent(), p.Sent(), true)

	deliv := dashTile{ID: "delivered", Label: i.T("dashboard.delivered"), Value: rate(t.DeliveredRate()),
		Sub: i.Ts("dashboard.deliveredCount", "num", num(t.Delivered())), Hint: i.T("dashboard.deliveredHint")}
	if t.Sent() == 0 {
		deliv.Value = "—"
	}
	deliv.Delta, deliv.Trend = rateDelta(t.DeliveredRate(), p.DeliveredRate(), p.Sent(), true)

	bounce := dashTile{ID: "bounces", Label: i.T("dashboard.bounceRate"), Value: rate(t.BounceRate()),
		Sub: i.Ts("dashboard.complaintRate", "rate", rate(t.ComplaintRate())), Hint: i.T("dashboard.bounceHint")}
	switch br, cr := t.BounceRate(), t.ComplaintRate(); {
	case br >= bounceBad || cr >= complaintBad:
		bounce.Level = "bad"
	case br >= bounceWarn || cr >= complaintWarn:
		bounce.Level = "warn"
	}
	bounce.Delta, bounce.Trend = rateDelta(t.BounceRate(), p.BounceRate(), p.Sent(), false)

	opens := dashTile{ID: "opens", Label: i.T("dashboard.openRate"), Value: rate(t.OpenRate()),
		Sub: i.T("dashboard.opensUnique"), Hint: i.T("dashboard.opensHint")}
	if t.Sent() == 0 {
		opens.Value = "—"
	}
	opens.Delta, opens.Trend = rateDelta(t.OpenRate(), p.OpenRate(), p.Sent(), true)

	growth := dashTile{ID: "growth", Label: i.T("dashboard.netGrowth"), Value: fmt.Sprintf("%+d", t.NetGrowth()),
		Sub: i.Ts("dashboard.growthSplit", "new", num(t.Subscribed), "unsub", num(t.Unsubscribed))}
	if t.NetGrowth() == 0 {
		growth.Value = "0"
	}
	if prev && t.NetGrowth() != p.NetGrowth() {
		ch := float64(t.NetGrowth() - p.NetGrowth())
		growth.Delta, growth.Trend = arrow(ch)+fmt.Sprintf(" %d", int(math.Abs(ch))), trend(ch, true)
	}

	return []dashTile{sent, deliv, bounce, opens, growth}
}

func arrow(ch float64) string {
	if ch > 0 {
		return "▲"
	}
	return "▼"
}

func trend(ch float64, higherIsGood bool) string {
	if (ch > 0) == higherIsGood {
		return "good"
	}
	return "bad"
}
