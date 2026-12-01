package main

import (
	"net/http"
	"time"

	"github.com/knadh/listmonk/internal/automation"
	"github.com/labstack/echo/v5"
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
}

// ViewAutomations renders the Automations page.
func (a *App) ViewAutomations(c *echo.Context) error {
	last, err := automation.LastRun(a.db)
	if err != nil {
		a.log.Printf("error reading automation status: %v", err)
	}
	w := a.fork.worker
	return c.Render(http.StatusOK, "admin-automations", automationsView{
		adminView:   newAdminView(c, a.i18n.T("automation.title"), "", "automations.overview"),
		Enabled:     a.fork.automationOn,
		Running:     w != nil,
		Stale:       w != nil && !last.IsZero() && time.Since(last) > staleAfter*w.Interval(),
		TrackingOff: !a.cfg.Privacy.IndividualTracking,
		LastRun:     last,
	})
}
