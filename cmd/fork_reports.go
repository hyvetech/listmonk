package main

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/reports"
	"github.com/knadh/listmonk/internal/sequences"
	"github.com/labstack/echo/v5"
)

// Reports: a sequence's report, a subscriber's automation history, funnel
// reports and the funnel map.

// reportRange is the report's date range [from, to) (?from=, ?to=;
// default the last 30 days) and interval (?interval=).
func reportRange(c *echo.Context) (time.Time, time.Time, string) {
	to := time.Now()
	from := to.AddDate(0, 0, -30)
	if t, ok := parseDateTime(c.QueryParam("from")); ok {
		from = t
	}
	if v := c.QueryParam("to"); v != "" {
		if t, ok := parseDateTime(v); ok {
			to = t
			// A date alone includes that whole day.
			if len(v) == 10 {
				to = to.AddDate(0, 0, 1)
			}
		}
	}
	return from, to, reports.ValidInterval(c.QueryParam("interval"))
}

// GetSequenceReport returns a sequence's report.
func (a *App) GetSequenceReport(c *echo.Context) error {
	seq, err := a.seqInScope(c, auth.PermTypeGet)
	if err != nil {
		return err
	}
	from, to, interval := reportRange(c)
	out, err := reports.Sequence(c.Request().Context(), a.db, seq.ID, from, to, interval)
	if err != nil {
		return a.seqErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// sequenceReportView is the sequence report page.
type sequenceReportView struct {
	adminView
	Sequence  sequences.Sequence
	Report    reports.SequenceReport
	FromInput string
	ToInput   string
	Interval  string
	Unique    bool
}

// ViewSequenceReport renders a sequence's report (?from=, ?to=,
// ?interval=).
func (a *App) ViewSequenceReport(c *echo.Context) error {
	seq, err := a.seqInScope(c, auth.PermTypeGet)
	if err != nil {
		return err
	}
	from, to, interval := reportRange(c)
	rep, err := reports.Sequence(c.Request().Context(), a.db, seq.ID, from, to, interval)
	if err != nil {
		return a.seqErr(err)
	}
	return c.Render(http.StatusOK, "admin-sequence-report", sequenceReportView{
		adminView: newAdminView(c, seq.Name, "", "automations.sequences"),
		Sequence:  seq,
		Report:    rep,
		FromInput: from.Format("2006-01-02T15:04"),
		ToInput:   to.Format("2006-01-02T15:04"),
		Interval:  interval,
		Unique:    a.cfg.Privacy.IndividualTracking,
	})
}

// GetSubscriberAutomations returns subscriber :id's sequences (with each
// step sent) and rule runs in the selected brand: only those on lists the
// user may see.
func (a *App) GetSubscriberAutomations(c *echo.Context) error {
	if err := a.canReadSubscribers(c); err != nil {
		return err
	}
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandRequired"))
	}
	id := getID(c)
	if err := a.hasSubPerm(u, auth.PermTypeGet|auth.PermTypeManage, []int{id}); err != nil {
		return err
	}
	out, err := reports.Subscriber(c.Request().Context(), a.db, u.BrandID(), id)
	if err != nil {
		return a.seqErr(err)
	}

	enr := out.Enrollments[:0]
	for _, e := range out.Enrollments {
		if u.HasListPerm(auth.PermTypeGet|auth.PermTypeManage, e.ListID) == nil {
			enr = append(enr, e)
		}
	}
	out.Enrollments = enr
	runs := out.RuleRuns[:0]
	for _, r := range out.RuleRuns {
		ids := make([]int, len(r.ListIDs))
		for i, l := range r.ListIDs {
			ids[i] = int(l)
		}
		if len(ids) == 0 || u.HasListPerm(auth.PermTypeGet|auth.PermTypeManage, ids...) == nil {
			runs = append(runs, r)
		}
	}
	out.RuleRuns = runs
	return c.JSON(http.StatusOK, okResp{out})
}

// GetSubscriberEvents returns a subscriber's events in the selected brand,
// newest first: ?before=<event ID> pages back, ?per_page up to 100.
func (a *App) GetSubscriberEvents(c *echo.Context) error {
	if err := a.canReadSubscribers(c); err != nil {
		return err
	}
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandRequired"))
	}
	id := getID(c)
	if err := a.hasSubPerm(u, auth.PermTypeGet|auth.PermTypeManage, []int{id}); err != nil {
		return err
	}
	before, _ := strconv.ParseInt(c.QueryParam("before"), 10, 64)
	perPage, _ := strconv.Atoi(c.QueryParam("per_page"))
	out, err := reports.SubscriberEvents(c.Request().Context(), a.db, u.BrandID(), id, before, perPage)
	if err != nil {
		return a.seqErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// funnelStages reads and checks a funnel path (?stages=type:id,...) for
// the user's brand: every object must be the brand's (another brand's is
// "unknown", like a missing one) and on lists the user may see.
func (a *App) funnelStages(c *echo.Context, brandID int) ([]reports.Stage, error) {
	stages, err := reports.ParseStages(c.QueryParam("stages"))
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("funnel.errStages", "num", strconv.Itoa(reports.MaxStages)))
	}
	byType := map[string][]int{}
	for _, s := range stages {
		k := s.Type
		if k == reports.StageEntered || k == reports.StageCompleted || k == reports.StageConverted {
			k = "sequence"
		}
		byType[k] = append(byType[k], s.ID)
	}
	lk := a.fork.conds
	for k, get := range map[string]func([]int) (map[int]int, error){
		reports.StageList: lk.ListBrands, reports.StageTag: lk.TagBrands,
		"sequence": lk.SequenceBrands, reports.StageClicked: lk.CampaignBrands,
	} {
		ids := byType[k]
		if len(ids) == 0 {
			continue
		}
		got, err := get(ids)
		if err != nil {
			return nil, a.seqErr(err)
		}
		for _, id := range ids {
			if got[id] != brandID {
				return nil, echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("funnel.errUnknown", "id", strconv.Itoa(id)))
			}
		}
	}
	lists, err := reports.StageLists(c.Request().Context(), a.db, brandID, stages)
	if err != nil {
		return nil, a.seqErr(err)
	}
	if len(lists) > 0 {
		u := auth.GetUser(c)
		if err := u.HasListPerm(auth.PermTypeGet|auth.PermTypeManage, lists...); err != nil {
			return nil, err
		}
	}
	return stages, nil
}

// GetFunnel returns a funnel report (?stages=, ?from=, ?to=) in the
// selected brand.
func (a *App) GetFunnel(c *echo.Context) error {
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandRequired"))
	}
	stages, err := a.funnelStages(c, u.BrandID())
	if err != nil {
		return err
	}
	from, to, _ := reportRange(c)
	out, err := reports.Funnel(c.Request().Context(), a.db, u.BrandID(), stages, from, to, listScope(u))
	if err != nil {
		return a.seqErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// funnelView is the funnel report page.
type funnelView struct {
	adminView
	Stages     string
	Results    []reports.StageResult
	Error      string
	FromInput  string
	ToInput    string
	StageTypes []string
}

// ViewFunnel renders the funnel report: the path builder and, for a path
// (?stages=), its results.
func (a *App) ViewFunnel(c *echo.Context) error {
	from, to, _ := reportRange(c)
	v := funnelView{
		adminView:  newAdminView(c, a.i18n.T("funnel.report"), "", "automations.funnel"),
		Stages:     c.QueryParam("stages"),
		FromInput:  from.Format("2006-01-02T15:04"),
		ToInput:    to.Format("2006-01-02T15:04"),
		StageTypes: reports.StageTypes,
	}
	if u := auth.GetUser(c); u.BrandScoped() && v.Stages != "" {
		stages, err := a.funnelStages(c, u.BrandID())
		if err == nil {
			v.Results, err = reports.Funnel(c.Request().Context(), a.db, u.BrandID(), stages, from, to, listScope(u))
		}
		if err != nil {
			var he *echo.HTTPError
			if errors.As(err, &he) {
				v.Error = fmt.Sprint(he.Message)
			} else {
				a.log.Printf("funnel: %v", err)
				v.Error = a.i18n.T("funnel.errFailed")
			}
		}
	}
	return c.Render(http.StatusOK, "admin-funnel", v)
}

// funnelMap returns the selected brand's map as the user may see it:
// sequences and rules on lists they can't see, and lists they can't see,
// are left out.
func (a *App) funnelMap(c *echo.Context) (reports.Map, error) {
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return reports.Map{}, echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandRequired"))
	}
	d, err := reports.LoadMap(c.Request().Context(), a.db, u.BrandID())
	if err != nil {
		return reports.Map{}, a.seqErr(err)
	}
	visible := func(id int) bool { return u.HasListPerm(auth.PermTypeGet|auth.PermTypeManage, id) == nil }
	lists := d.Lists[:0]
	for _, l := range d.Lists {
		if visible(l.ID) {
			lists = append(lists, l)
		}
	}
	d.Lists = lists
	seqs := d.Sequences[:0]
	for _, s := range d.Sequences {
		if visible(s.ListID) {
			seqs = append(seqs, s)
		}
	}
	d.Sequences = seqs
	d.Rules = visibleRules(u, d.Rules)
	m := reports.BuildMap(d)
	if err := reports.MapCounts(c.Request().Context(), a.db, &m, listScope(u)); err != nil {
		return m, a.seqErr(err)
	}
	return m, nil
}

// listScope is the lists whose subscribers a user's counts include: nil
// for every list.
func listScope(u auth.User) []int {
	all, ids := u.GetPermittedLists(auth.PermTypeGet | auth.PermTypeManage)
	if all {
		return nil
	}
	if ids == nil {
		ids = []int{}
	}
	return ids
}

// GetFunnelMap returns the selected brand's funnel map.
func (a *App) GetFunnelMap(c *echo.Context) error {
	m, err := a.funnelMap(c)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, okResp{m})
}

// funnelMapView is the funnel map page.
type funnelMapView struct {
	adminView
	Map *reports.Map
}

// ViewFunnelMap renders the funnel map (a brand must be selected).
func (a *App) ViewFunnelMap(c *echo.Context) error {
	v := funnelMapView{adminView: newAdminView(c, a.i18n.T("funnel.map"), "", "automations.map")}
	if u := auth.GetUser(c); u.BrandScoped() {
		m, err := a.funnelMap(c)
		if err != nil {
			return err
		}
		v.Map = &m
	}
	return c.Render(http.StatusOK, "admin-funnel-map", v)
}
