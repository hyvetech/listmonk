package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/automation"
	"github.com/knadh/listmonk/internal/i18n"
	"github.com/knadh/listmonk/internal/reports"
	"github.com/knadh/listmonk/internal/rules"
	"github.com/labstack/echo/v5"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

// Automations (sequences, rules and the funnel map in later phases).

// staleAfter: collection is reported as stalled after this many intervals
// without a finished pass.
const staleAfter = 3

type automationsView struct {
	adminView

	// Enabled is the automation.enabled setting; Running is whether the
	// worker started (it can fail to, see the log).
	Enabled bool
	Running bool
	// Stale: the worker runs but collection hasn't finished a pass for
	// several intervals (failing; see the log).
	Stale bool
	// TrackingOff is privacy.individual_tracking off: clicks and opens
	// aren't tied to subscribers, so they can't be events.
	TrackingOff bool
	// LastRun is when event collection last ran (zero: never).
	LastRun time.Time

	// The overview for the picked range (static/admin/views/automations.html).
	Auto      reports.Automations
	Ranges    []string
	Tiles     []dashTile
	Rules     []autoRule
	AllBrands bool
}

// autoRule is a rule's row on the overview.
type autoRule struct {
	rules.Rule
	Trigger string
	Stats   reports.RuleStats
}

// ViewAutomations renders the Automations overview: the worker's status,
// the sequences and rules in the selected brand (those on the user's
// lists) with their numbers for the picked range, what's due to send, and
// recent activity.
func (a *App) ViewAutomations(c *echo.Context) error {
	ctx := c.Request().Context()
	last, err := automation.LastRun(a.db)
	if err != nil {
		a.log.Printf("error reading automation status: %v", err)
	}
	w := a.fork.worker
	v := automationsView{
		adminView:   newAdminView(c, a.i18n.T("automation.title"), "", "automations.overview"),
		Enabled:     a.fork.automationOn,
		Running:     w != nil,
		Stale:       w != nil && !last.IsZero() && time.Since(last) > staleAfter*w.Interval(),
		TrackingOff: !a.cfg.Privacy.IndividualTracking,
		LastRun:     last,
		Ranges:      reports.DashRanges,
	}

	f, err := a.seqFilter(c)
	if err != nil {
		return err
	}
	v.AllBrands = f.BrandID == 0
	scope := reports.AutoScope{BrandID: f.BrandID, AllLists: f.AllLists, ListIDs: f.ListIDs}

	all, err := a.fork.rules.List(f.BrandID)
	if err != nil {
		return a.ruleErr(err)
	}
	names, err := a.fork.rules.Names(f.BrandID)
	if err != nil {
		return a.ruleErr(err)
	}
	for _, r := range visibleRules(auth.GetUser(c), all) {
		scope.RuleIDs = append(scope.RuleIDs, r.ID)
		v.Rules = append(v.Rules, autoRule{Rule: r, Trigger: a.describeTrigger(r, names)})
	}

	first, err := reports.FirstSent(ctx, a.db, f.BrandID)
	if err != nil {
		return a.dashErr(err)
	}
	r := reports.ParseDashRange(a.dashRangeParams(c, autoRangeCookie, first))
	if v.Auto, err = reports.AutomationsData(ctx, a.db, scope, r); err != nil {
		return a.dashErr(err)
	}
	for i := range v.Rules {
		v.Rules[i].Stats = v.Auto.Rules[v.Rules[i].ID]
	}
	v.Tiles = autoTiles(v.Auto, a.i18n)

	return c.Render(http.StatusOK, "admin-automations", v)
}

// autoTiles returns the overview's headline numbers.
func autoTiles(d reports.Automations, i *i18n.I18n) []dashTile {
	t, p, prev := d.Totals, d.Prev, d.Range.HasPrev()
	num := func(n int) string { return message.NewPrinter(language.English).Sprintf("%d", n) }
	delta := func(cur, old int) (string, string) {
		if !prev || old == 0 || cur == old {
			return "", ""
		}
		ch := float64(cur-old) * 100 / float64(old)
		return arrow(ch) + fmt.Sprintf(" %.0f%%", math.Abs(ch)), trend(ch, true)
	}

	in := dashTile{ID: "in-sequence", Label: i.T("automation.tile.inSequence"), Value: num(t.InSequence),
		Sub: i.Ts("automation.tile.dueToday", "num", num(d.Upcoming.Day))}
	entered := dashTile{ID: "entered", Label: i.T("automation.tile.entered"), Value: num(t.Entered),
		Sub: i.Ts("automation.tile.completed", "num", num(t.Completed))}
	entered.Delta, entered.Trend = delta(t.Entered, p.Entered)
	sent := dashTile{ID: "sent", Label: i.T("automation.tile.sent"), Value: num(t.Sent),
		Sub: i.Ts("automation.tile.exited", "num", num(t.Exited))}
	sent.Delta, sent.Trend = delta(t.Sent, p.Sent)
	conv := dashTile{ID: "converted", Label: i.T("automation.tile.converted"), Value: num(t.Converted),
		Sub: i.Ts("automation.tile.conversionRate", "rate", fmt.Sprintf("%.1f%%", t.ConversionRate()))}
	conv.Delta, conv.Trend = delta(t.Converted, p.Converted)
	runs := dashTile{ID: "rules", Label: i.T("automation.tile.ruleRuns"), Value: num(t.RuleRuns),
		Sub: i.Ts("automation.tile.ruleFailed", "num", num(t.RuleFailed))}
	if t.RuleFailed > 0 {
		runs.Level = "warn"
	}
	return []dashTile{in, entered, sent, conv, runs}
}

// updateForkSetting validates and saves one of the automation.* settings
// for PUT /api/settings/:key. They are rows the fork adds, which
// models.Settings (and so upstream's single-key update) doesn't know. ok
// is false for any other key.
func (a *App) updateForkSetting(key string, b json.RawMessage) (ok bool, err error) {
	val, err := forkSettingValue(key, b)
	if val == nil && err == nil {
		return false, nil
	}
	if err != nil {
		return true, echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	return true, a.core.UpdateSettingsByKey(key, val)
}

// forkSettingValue returns the normalized value of an automation.* setting,
// or nil (and no error) for any other key.
func forkSettingValue(key string, b json.RawMessage) (json.RawMessage, error) {
	var v any
	switch key {
	case "automation.enabled":
		var on bool
		if err := json.Unmarshal(b, &on); err != nil {
			return nil, fmt.Errorf("%s must be true or false", key)
		}
		v = on
	case "automation.interval":
		var s string
		bad := json.Unmarshal(b, &s) != nil
		if !bad {
			d, err := settingsDuration(s)
			bad = err != nil || d < time.Second
		}
		if bad {
			return nil, fmt.Errorf("%s must be a duration of at least 1s, such as \"30s\"", key)
		}
		v = s
	case "automation.batch_size", "automation.max_rule_actions_per_hour":
		var n int
		if err := json.Unmarshal(b, &n); err != nil || n < 1 {
			return nil, fmt.Errorf("%s must be a whole number of at least 1", key)
		}
		v = n
	default:
		return nil, nil
	}
	return json.Marshal(v)
}
