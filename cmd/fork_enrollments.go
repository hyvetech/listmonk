package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/automation"
	"github.com/labstack/echo/v5"
)

// Enrollments: the owner enrolls subscribers in a sequence and stops,
// restarts or moves their enrollments (the API now; the subscriber page in
// Phase 11). Same permissions as changing the sequence.

// maxEnroll is the most subscribers one request enrolls.
const maxEnroll = 1000

// maxStaggerHours caps how long enrolling existing subscribers is spread
// over (30 days).
const maxStaggerHours = 720

// enrollVia is how a request's enrollments are recorded: by an API user,
// or by someone in the admin.
func enrollVia(c *echo.Context) string {
	if auth.GetUser(c).Type == auth.UserTypeAPI {
		return "api"
	}
	return "manual"
}

// enrollErr maps enrollment errors to HTTP errors.
func (a *App) enrollErr(err error) error {
	switch {
	case errors.Is(err, automation.ErrNoSequence):
		return echo.NewHTTPError(http.StatusConflict, a.i18n.T("sequences.errNotRunning"))
	case errors.Is(err, automation.ErrNoEnrollment):
		return echo.NewHTTPError(http.StatusNotFound, a.i18n.Ts("globals.messages.notFound", "name", "{sequences.enrollment}"))
	case errors.Is(err, automation.ErrCannotEnroll):
		return echo.NewHTTPError(http.StatusConflict, a.i18n.T("sequences.errCannotEnroll"))
	case errors.Is(err, automation.ErrStepSent):
		return echo.NewHTTPError(http.StatusConflict, a.i18n.T("sequences.errStepSent"))
	case errors.Is(err, automation.ErrNoStep):
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("globals.messages.notFound", "name", "{sequences.step}"))
	}
	a.log.Printf("sequences: %v", err)
	return echo.NewHTTPError(http.StatusInternalServerError, a.i18n.Ts("globals.messages.errorFetching", "name", "{sequences.enrollments}", "error", err.Error()))
}

// GetEnrollments lists a sequence's enrollments (?status=,
// ?subscriber_id=, ?position= of the last step sent, ?page=, ?per_page=),
// newest first. They carry
// subscribers' e-mails and names, so this also needs a subscribers read
// permission, as upstream's subscriber list does.
func (a *App) GetEnrollments(c *echo.Context) error {
	u := auth.GetUser(c)
	if !forkHasPerm(u, auth.PermSubscribersGetAll) && !forkHasPerm(u, auth.PermSubscribersGet) {
		return echo.NewHTTPError(http.StatusForbidden, a.i18n.Ts("globals.messages.permissionDenied", "name", auth.PermSubscribersGet))
	}
	seq, err := a.seqInScope(c, auth.PermTypeGet)
	if err != nil {
		return err
	}
	subID, _ := strconv.Atoi(c.QueryParam("subscriber_id"))
	pos := -1
	if v, err := strconv.Atoi(c.QueryParam("position")); err == nil && v >= 0 {
		pos = v
	}
	pg := a.pg.NewFromURL(c.Request().URL.Query())
	out, total, err := automation.ListEnrollments(c.Request().Context(), a.db, seq.ID, c.QueryParam("status"), subID, pos, pg.Offset, pg.Limit)
	if err != nil {
		return a.enrollErr(err)
	}
	return c.JSON(http.StatusOK, okResp{map[string]any{"results": out, "total": total, "page": pg.Page, "per_page": pg.PerPage}})
}

// EnrollSubscribers enrolls subscribers ({"subscriber_ids": [...]}) now:
// those who receive the sequence's list and match its entry conditions, as
// its re-entry setting allows. It returns the IDs enrolled.
//
// With {"existing": true, "stagger_hours": N}, it enrolls everyone who
// receives the list (their first e-mails spread over N hours), in the
// background: a list can be large. Running it again only enrolls those not
// enrolled yet.
func (a *App) EnrollSubscribers(c *echo.Context) error {
	seq, err := a.seqInScope(c, auth.PermTypeManage)
	if err != nil {
		return err
	}
	var req struct {
		SubscriberIDs []int `json:"subscriber_ids"`
		Existing      bool  `json:"existing"`
		StaggerHours  int   `json:"stagger_hours"`
	}
	if err := c.Bind(&req); err != nil {
		return err
	}
	if req.Existing {
		if seq.Status != "active" && seq.Status != "paused" {
			return a.enrollErr(automation.ErrNoSequence)
		}
		if req.StaggerHours < 0 || req.StaggerHours > maxStaggerHours {
			return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("sequences.invalidField", "name", "stagger_hours", "error", "0 to "+strconv.Itoa(maxStaggerHours)))
		}
		via, brandID, seqID := enrollVia(c), seq.BrandID, seq.ID
		go func() {
			n, err := automation.EnrollExisting(context.Background(), a.db, brandID, seqID,
				time.Duration(req.StaggerHours)*time.Hour, via, "existing")
			if err != nil {
				a.log.Printf("sequence %d: error enrolling existing subscribers (%d enrolled): %v", seqID, n, err)
				return
			}
			a.log.Printf("sequence %d: %d existing subscriber(s) enrolled", seqID, n)
		}()
		return c.JSON(http.StatusAccepted, okResp{map[string]bool{"started": true}})
	}
	if len(req.SubscriberIDs) == 0 || len(req.SubscriberIDs) > maxEnroll {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("sequences.invalidField", "name", "subscriber_ids", "error", "1 to "+strconv.Itoa(maxEnroll)))
	}
	out, err := automation.EnrollSubscribers(c.Request().Context(), a.db, seq.BrandID, seq.ID, req.SubscriberIDs, enrollVia(c), "")
	if err != nil {
		return a.enrollErr(err)
	}
	if out == nil {
		out = []int{}
	}
	return c.JSON(http.StatusOK, okResp{map[string]any{"enrolled": out}})
}

// UpdateEnrollment stops, restarts or moves an enrollment
// ({"action": "stop" | "restart" | "move", "step_id": N for move}).
func (a *App) UpdateEnrollment(c *echo.Context) error {
	seq, err := a.seqInScope(c, auth.PermTypeManage)
	if err != nil {
		return err
	}
	id, err := strconv.ParseInt(c.Param("enrollment"), 10, 64)
	if err != nil || id < 1 {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid ID")
	}
	var req struct {
		Action string `json:"action"`
		StepID int    `json:"step_id"`
	}
	if err := c.Bind(&req); err != nil {
		return err
	}

	ctx := c.Request().Context()
	switch req.Action {
	case "stop":
		err = automation.StopEnrollment(ctx, a.db, seq.BrandID, seq.ID, id)
	case "restart":
		var ok bool
		ok, err = automation.RestartEnrollment(ctx, a.db, seq.BrandID, seq.ID, id, enrollVia(c), "restart")
		if err == nil {
			return c.JSON(http.StatusOK, okResp{map[string]bool{"enrolled": ok}})
		}
	case "move":
		err = automation.MoveEnrollment(ctx, a.db, seq.BrandID, seq.ID, id, req.StepID)
	default:
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("globals.messages.invalidFields", "name", "action"))
	}
	if err != nil {
		return a.enrollErr(err)
	}
	return c.JSON(http.StatusOK, okResp{true})
}

// Automation alerts are install-wide (SMTP accounts, the worker): the
// routes are for unrestricted users (not limited to brands) with the
// automations permissions.

// GetAlerts returns the open automation alerts.
func (a *App) GetAlerts(c *echo.Context) error {
	out, err := automation.OpenAlerts(c.Request().Context(), a.db)
	if err != nil {
		a.log.Printf("alerts: %v", err)
		return echo.NewHTTPError(http.StatusInternalServerError, a.i18n.T("public.errorProcessingRequest"))
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// DismissAlert closes an alert.
func (a *App) DismissAlert(c *echo.Context) error {
	if err := automation.DismissAlert(c.Request().Context(), a.db, getID(c)); err != nil {
		if errors.Is(err, automation.ErrNoAlert) {
			return echo.NewHTTPError(http.StatusNotFound, a.i18n.Ts("globals.messages.notFound", "name", "alert"))
		}
		a.log.Printf("alerts: %v", err)
		return echo.NewHTTPError(http.StatusInternalServerError, a.i18n.T("public.errorProcessingRequest"))
	}
	return c.JSON(http.StatusOK, okResp{true})
}
