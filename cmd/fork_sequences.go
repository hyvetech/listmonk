package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/knadh/listmonk/internal/actions"
	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/conditions"
	"github.com/knadh/listmonk/internal/sequences"
	"github.com/labstack/echo/v5"
	"gopkg.in/volatiletech/null.v6"
)

// Sequences (Automations). automations:get to see them, automations:manage
// to change them, both limited to the lists the user may see (get) or
// manage (change). In a brand view only the brand's sequences exist; "All
// brands" lists every brand's, and creating needs a brand.

// seqLookup is what sequence validation reads.
type seqLookup struct {
	*conditions.DB
	*sequences.Store
}

func (a *App) seqLookup() seqLookup {
	return seqLookup{a.fork.conds, a.fork.seqs}
}

// brandFrom reports whether from is one of the brand's From addresses.
func (a *App) brandFrom(brandID int, from string) bool {
	b, ok := a.fork.cache.ByID(brandID)
	return ok && b.AllowsFrom(from)
}

// seqErr maps sequence store errors to HTTP errors.
func (a *App) seqErr(err error) error {
	var fe *sequences.FieldError
	switch {
	case errors.As(err, &fe):
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("sequences.invalidField", "name", fe.Field, "error", fe.Reason))
	case errors.Is(err, sequences.ErrNotFound):
		return echo.NewHTTPError(http.StatusNotFound, a.i18n.Ts("globals.messages.notFound", "name", "{sequences.sequence}"))
	case errors.Is(err, sequences.ErrHasEnrollments):
		return echo.NewHTTPError(http.StatusConflict, a.i18n.T("sequences.errHasEnrollments"))
	case errors.Is(err, sequences.ErrChanged):
		return echo.NewHTTPError(http.StatusConflict, a.i18n.T("sequences.errChanged"))
	case errors.Is(err, sequences.ErrLastActiveStep):
		return echo.NewHTTPError(http.StatusConflict, a.i18n.T("sequences.errLastActiveStep"))
	case errors.Is(err, sequences.ErrStatus):
		return echo.NewHTTPError(http.StatusConflict, a.i18n.T("sequences.errStatus"))
	case errors.Is(err, sequences.ErrTooManySteps):
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("sequences.errTooManySteps", "num", strconv.Itoa(sequences.MaxSteps)))
	}
	a.log.Printf("sequences: %v", err)
	return echo.NewHTTPError(http.StatusInternalServerError, a.i18n.Ts("globals.messages.errorFetching", "name", "{sequences.sequences}", "error", err.Error()))
}

// seqFilter is the sequences the user may see: the selected brand's (every
// brand's in "All brands", for users who may see every list), on lists
// they may see.
func (a *App) seqFilter(c *echo.Context) (sequences.Filter, error) {
	u := auth.GetUser(c)
	all, ids := u.GetPermittedLists(auth.PermTypeGet | auth.PermTypeManage)
	if !u.BrandScoped() && !all {
		return sequences.Filter{}, echo.NewHTTPError(http.StatusForbidden, a.i18n.T("brands.errBrandRequired"))
	}
	return sequences.Filter{BrandID: u.BrandID(), AllLists: all, ListIDs: ids}, nil
}

// seqInScope returns sequence :id if the user may see it (types Get) or
// change it (types Manage). Sequences the user can't see are "not found".
func (a *App) seqInScope(c *echo.Context, types auth.PermType) (sequences.Sequence, error) {
	u := auth.GetUser(c)
	seq, err := a.fork.seqs.Get(getID(c))
	if err != nil {
		return seq, a.seqErr(err)
	}
	if (u.BrandScoped() && seq.BrandID != u.BrandID()) ||
		u.HasListPerm(auth.PermTypeGet|auth.PermTypeManage, seq.ListID) != nil {
		return seq, a.seqErr(sequences.ErrNotFound)
	}
	if !u.BrandScoped() {
		if all, _ := u.GetPermittedLists(auth.PermTypeGet | auth.PermTypeManage); !all {
			return seq, a.seqErr(sequences.ErrNotFound)
		}
	}
	if types&auth.PermTypeManage != 0 {
		if err := u.HasListPerm(auth.PermTypeManage, seq.ListID); err != nil {
			return seq, err
		}
	}
	return seq, nil
}

// GetSequences returns the sequences the user may see, optionally with a
// status (?status=).
func (a *App) GetSequences(c *echo.Context) error {
	f, err := a.seqFilter(c)
	if err != nil {
		return err
	}
	f.Status = c.QueryParam("status")
	out, err := a.fork.seqs.List(f)
	if err != nil {
		return a.seqErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// GetSequence returns a sequence with its steps.
func (a *App) GetSequence(c *echo.Context) error {
	seq, err := a.seqInScope(c, auth.PermTypeGet)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, okResp{seq})
}

// CreateSequence creates a draft sequence in the selected brand, on a list
// the user may manage.
func (a *App) CreateSequence(c *echo.Context) error {
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandRequired"))
	}
	q := sequences.Sequence{StopOnGoal: true}
	if err := c.Bind(&q); err != nil {
		return err
	}
	if err := u.HasListPerm(auth.PermTypeManage, q.ListID); err != nil {
		return err
	}
	if err := a.checkRefLists(c, u.BrandID(), []json.RawMessage{q.EntryConditions, q.ExitConditions, q.Goal}, nil); err != nil {
		return err
	}
	q.BrandID = u.BrandID()
	out, err := a.fork.seqs.Create(q, a.seqLookup())
	if err != nil {
		return a.seqErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// UpdateSequence changes a sequence's settings (not its status).
func (a *App) UpdateSequence(c *echo.Context) error {
	seq, err := a.seqInScope(c, auth.PermTypeManage)
	if err != nil {
		return err
	}
	q := seq
	q.Steps = nil
	if err := c.Bind(&q); err != nil {
		return err
	}
	if q.ListID != seq.ListID {
		u := auth.GetUser(c)
		if err := u.HasListPerm(auth.PermTypeManage, q.ListID); err != nil {
			return err
		}
	}
	if err := a.checkRefLists(c, seq.BrandID, []json.RawMessage{q.EntryConditions, q.ExitConditions, q.Goal}, nil); err != nil {
		return err
	}
	out, err := a.fork.seqs.Update(seq.ID, q, a.seqLookup())
	if err != nil {
		return a.seqErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// DeleteSequence deletes a sequence that has never had enrollments (others
// are archived instead).
func (a *App) DeleteSequence(c *echo.Context) error {
	seq, err := a.seqInScope(c, auth.PermTypeManage)
	if err != nil {
		return err
	}
	names, err := a.fork.rules.TriggeredBySequence(seq.ID)
	if err != nil {
		return a.ruleErr(err)
	}
	if len(names) > 0 {
		return echo.NewHTTPError(http.StatusConflict, a.i18n.Ts("rules.errSequenceInUse", "names", strings.Join(names, ", ")))
	}
	if err := a.fork.seqs.Delete(seq.ID); err != nil {
		return a.seqErr(err)
	}
	return c.JSON(http.StatusOK, okResp{true})
}

// UpdateSequenceStatus activates, pauses, archives or restores a sequence.
// A failed activation returns 400 with the problems found.
func (a *App) UpdateSequenceStatus(c *echo.Context) error {
	seq, err := a.seqInScope(c, auth.PermTypeManage)
	if err != nil {
		return err
	}
	var req struct {
		Status string `json:"status"`
		// Resuming: shift waiting e-mails by the pause (else overdue ones
		// go out now).
		Shift bool `json:"shift"`
	}
	if err := c.Bind(&req); err != nil {
		return err
	}
	problems, err := a.fork.seqs.SetStatusWith(seq.ID, req.Status, sequences.StatusOpts{Shift: req.Shift}, a.seqLookup(), a.brandFrom)
	if errors.Is(err, sequences.ErrNotReady) {
		return c.JSON(http.StatusBadRequest, map[string]any{
			"message": a.i18n.T("sequences.errNotReady"),
			"data":    map[string]any{"problems": problems},
		})
	}
	if err != nil {
		return a.seqErr(err)
	}

	out, err := a.fork.seqs.Get(seq.ID)
	if err != nil {
		return a.seqErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// GetSequenceProblems returns what stops a sequence from being activated.
func (a *App) GetSequenceProblems(c *echo.Context) error {
	seq, err := a.seqInScope(c, auth.PermTypeGet)
	if err != nil {
		return err
	}
	out, err := a.fork.seqs.Problems(seq.ID, a.seqLookup(), a.brandFrom)
	if err != nil {
		return a.seqErr(err)
	}
	if out == nil {
		out = []sequences.Problem{}
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// checkRefLists checks the user's permissions on the lists conditions and
// actions refer to: conditions may only test lists the user may see, and
// actions may only change lists the user may manage. Malformed JSON is left
// to validation.
func (a *App) checkRefLists(c *echo.Context, brandID int, conds []json.RawMessage, acts json.RawMessage) error {
	u := auth.GetUser(c)
	// Only the brand's lists: others fail validation as unknown, exactly
	// like missing ones.
	own := func(ids []int) ([]int, error) {
		got, err := a.fork.conds.ListBrands(ids)
		if err != nil {
			return nil, a.seqErr(err)
		}
		var out []int
		for _, id := range ids {
			if got[id] == brandID {
				out = append(out, id)
			}
		}
		return out, nil
	}
	for _, raw := range conds {
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		n, err := conditions.Parse(raw)
		if err != nil {
			continue
		}
		ids, err := own(conditions.ListIDs(n))
		if err != nil {
			return err
		}
		if len(ids) > 0 {
			if err := u.HasListPerm(auth.PermTypeGet|auth.PermTypeManage, ids...); err != nil {
				return err
			}
		}
	}
	if list, err := actions.Parse(acts); err == nil {
		ids, err := own(actions.ListIDs(list))
		if err != nil {
			return err
		}
		if len(ids) > 0 {
			if err := u.HasListPerm(auth.PermTypeManage, ids...); err != nil {
				return err
			}
		}
	}
	return nil
}

// stepID is the :step route parameter.
func stepID(c *echo.Context) (int, error) {
	id, _ := strconv.Atoi(c.Param("step"))
	if id < 1 {
		return 0, echo.NewHTTPError(http.StatusBadRequest, "invalid ID")
	}
	return id, nil
}

// AddSequenceStep adds a step (and its e-mail, edited in the campaign
// editor). The From address defaults to the brand's first.
func (a *App) AddSequenceStep(c *echo.Context) error {
	seq, err := a.seqInScope(c, auth.PermTypeManage)
	if err != nil {
		return err
	}
	var ns sequences.NewStep
	if err := c.Bind(&ns); err != nil {
		return err
	}
	if ns.FromEmail == "" {
		if b, ok := a.fork.cache.ByID(seq.BrandID); ok && len(b.FromAddresses) > 0 {
			ns.FromEmail = b.FromAddresses[0]
		} else {
			ns.FromEmail = a.cfg.FromEmail
		}
	}
	if err := a.checkRefLists(c, seq.BrandID, []json.RawMessage{ns.SendConditions}, ns.OnSendActions); err != nil {
		return err
	}
	if !a.brandFrom(seq.BrandID, ns.FromEmail) {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errFromNotBrand"))
	}
	out, err := a.fork.seqs.AddStep(seq.ID, ns, a.seqLookup())
	if err != nil {
		return a.seqErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// UpdateSequenceStep changes a step's delay, status, conditions and actions.
func (a *App) UpdateSequenceStep(c *echo.Context) error {
	seq, err := a.seqInScope(c, auth.PermTypeManage)
	if err != nil {
		return err
	}
	id, err := stepID(c)
	if err != nil {
		return err
	}
	// Fields not in the request keep their values.
	var st sequences.Step
	found := false
	for _, x := range seq.Steps {
		if x.ID == id {
			st, found = x, true
		}
	}
	if !found {
		return a.seqErr(sequences.ErrNotFound)
	}
	if err := c.Bind(&st); err != nil {
		return err
	}
	if err := a.checkRefLists(c, seq.BrandID, []json.RawMessage{st.SendConditions}, st.OnSendActions); err != nil {
		return err
	}
	out, err := a.fork.seqs.UpdateStep(seq.ID, id, st, a.seqLookup())
	if err != nil {
		return a.seqErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// DeleteSequenceStep deletes a step, or archives it if it has sends.
func (a *App) DeleteSequenceStep(c *echo.Context) error {
	seq, err := a.seqInScope(c, auth.PermTypeManage)
	if err != nil {
		return err
	}
	id, err := stepID(c)
	if err != nil {
		return err
	}
	archived, err := a.fork.seqs.DeleteStep(seq.ID, id)
	if err != nil {
		return a.seqErr(err)
	}
	return c.JSON(http.StatusOK, okResp{map[string]bool{"archived": archived}})
}

// ReorderSequenceSteps puts the steps in the order given ({"ids": [...]}).
func (a *App) ReorderSequenceSteps(c *echo.Context) error {
	seq, err := a.seqInScope(c, auth.PermTypeManage)
	if err != nil {
		return err
	}
	var req struct {
		IDs []int `json:"ids"`
	}
	if err := c.Bind(&req); err != nil {
		return err
	}
	if err := a.fork.seqs.Reorder(seq.ID, req.IDs); err != nil {
		return a.seqErr(err)
	}
	out, err := a.fork.seqs.Get(seq.ID)
	if err != nil {
		return a.seqErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// Guards on upstream's campaign API for sequence step campaigns, which
// are only sent by the automation worker and belong to their step.

// stepOf returns what campaign :id is to sequences, after upstream's
// check that the user may manage the campaign (so nothing is revealed
// about campaigns they can't see).
func (a *App) stepOf(c *echo.Context) (sequences.CampaignStep, error) {
	if err := a.checkCampaignPerm(auth.PermTypeManage, getID(c), c); err != nil {
		return sequences.CampaignStep{}, err
	}
	cs, err := a.fork.seqs.StepOfCampaign(getID(c))
	if err != nil {
		return cs, a.seqErr(err)
	}
	return cs, nil
}

// notForSteps refuses the wrapped campaign action (status changes, the
// archive, deletion) for a sequence step's campaign.
func (a *App) notForSteps(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		cs, err := a.stepOf(c)
		if err != nil {
			return err
		}
		if cs.IsStep {
			return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("sequences.errStepCampaign"))
		}
		return next(c)
	}
}

// stepCampaignFields keeps a step campaign's fixed fields when upstream's
// UpdateCampaign saves it (called after the request is bound, so however
// the request spells them, these win): its list is its sequence's, it's
// never in the public archive, and it's never scheduled.
func (a *App) stepCampaignFields(id int, o *campReq) error {
	cs, err := a.fork.seqs.StepOfCampaign(id)
	if err != nil {
		return a.seqErr(err)
	}
	if !cs.IsStep {
		return nil
	}
	o.ListIDs = []int{cs.ListID}
	o.Archive = false
	o.SendAt = null.Time{}
	return nil
}

// listsWithoutSequences refuses to delete lists (by :id, or ?id= on the
// bulk route) that sequences use or that trigger rules, naming them. Such
// a list can't be deleted (the database refuses it too, which is what a
// bulk delete by query runs into).
func (a *App) listsWithoutSequences(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		var ids []int
		if id, err := strconv.Atoi(c.Param("id")); err == nil {
			ids = append(ids, id)
		}
		if q := c.QueryParams()["id"]; len(q) > 0 {
			got, err := parseStringIDs(q)
			if err != nil {
				return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("globals.messages.errorInvalidIDs", "error", err.Error()))
			}
			ids = append(ids, got...)
		}
		if len(ids) > 0 {
			// Only after the user's own permission check (upstream's), so
			// other lists' sequences aren't revealed.
			u := auth.GetUser(c)
			if err := u.HasListPerm(auth.PermTypeManage, ids...); err != nil {
				return err
			}
			names, err := a.fork.seqs.OnLists(ids)
			if err != nil {
				return a.seqErr(err)
			}
			if len(names) > 0 {
				return a.inUse(c, "sequences.errListInUse", names)
			}
			if names, err = a.fork.rules.TriggeredByLists(ids); err != nil {
				return a.ruleErr(err)
			}
			if len(names) > 0 {
				return a.inUse(c, "rules.errListInUse", names)
			}
		}
		return next(c)
	}
}

// sequencesView is the Sequences index page.
type sequencesView struct {
	adminView
	Sequences []sequences.Sequence
	Status    string
	Brands    map[int]string
}

// ViewSequences renders the Sequences index (?status= filters).
func (a *App) ViewSequences(c *echo.Context) error {
	f, err := a.seqFilter(c)
	if err != nil {
		return err
	}
	f.Status = c.QueryParam("status")
	list, err := a.fork.seqs.List(f)
	if err != nil {
		return a.seqErr(err)
	}
	names := map[int]string{}
	if all, err := a.fork.brands.All(); err == nil {
		for _, b := range all {
			names[b.ID] = b.Name
		}
	}
	return c.Render(http.StatusOK, "admin-sequences", sequencesView{
		adminView: newAdminView(c, a.i18n.T("sequences.sequences"), "", "automations.sequences"),
		Sequences: list,
		Status:    f.Status,
		Brands:    names,
	})
}

// sequenceView is the sequence builder page.
type sequenceView struct {
	adminView
	Sequence sequences.Sequence
}

// ViewSequence renders the sequence builder.
func (a *App) ViewSequence(c *echo.Context) error {
	seq, err := a.seqInScope(c, auth.PermTypeGet)
	if err != nil {
		return err
	}
	return c.Render(http.StatusOK, "admin-sequence", sequenceView{
		adminView: newAdminView(c, seq.Name, "", "automations.sequences"),
		Sequence:  seq,
	})
}

// SequenceOfCampaign redirects from a step campaign (the campaign editor's
// "Back to sequence") to its sequence.
func (a *App) SequenceOfCampaign(c *echo.Context) error {
	if err := a.checkCampaignPerm(auth.PermTypeGet, getID(c), c); err != nil {
		return a.seqErr(sequences.ErrNotFound)
	}
	cs, err := a.fork.seqs.StepOfCampaign(getID(c))
	if err != nil {
		return a.seqErr(err)
	}
	if cs.SequenceID == 0 {
		return a.seqErr(sequences.ErrNotFound)
	}
	c.Set("id", cs.SequenceID)
	if _, err := a.seqInScope(c, auth.PermTypeGet); err != nil {
		return err
	}
	return c.Redirect(http.StatusFound, path.Join(uriAdmin, "/automations/sequences", strconv.Itoa(cs.SequenceID)))
}
