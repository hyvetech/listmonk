package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/knadh/listmonk/internal/actions"
	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/conditions"
	"github.com/knadh/listmonk/internal/rules"
	"github.com/labstack/echo/v5"
)

// Rules (Automations). automations:get to see them, automations:manage to
// change them. In a brand view only the brand's rules exist; "All brands"
// lists every brand's (for users who may see every list), and creating
// needs a brand. A rule referring to lists the user can't see is "not
// found" to them; changing one needs the lists' permissions, as for
// sequences (checkRefLists).

// ruleLookup is what rule validation reads.
type ruleLookup struct {
	*conditions.DB
	*rules.Store
}

func (a *App) ruleLookup() ruleLookup {
	return ruleLookup{a.fork.conds, a.fork.rules}
}

// ruleReq is a rule as created or changed, with the confirmation that
// saving it despite a cycle is intended.
type ruleReq struct {
	rules.Rule
	ConfirmCycle bool `json:"confirm_cycle"`
}

// ruleErr maps rule store errors to HTTP errors.
func (a *App) ruleErr(err error) error {
	var fe *rules.FieldError
	switch {
	case errors.As(err, &fe):
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("rules.invalidField", "name", fe.Field, "error", fe.Reason))
	case errors.Is(err, rules.ErrNotFound):
		return echo.NewHTTPError(http.StatusNotFound, a.i18n.Ts("globals.messages.notFound", "name", "{rules.rule}"))
	case errors.Is(err, rules.ErrChanged):
		return echo.NewHTTPError(http.StatusConflict, a.i18n.T("rules.errChanged"))
	}
	a.log.Printf("rules: %v", err)
	return echo.NewHTTPError(http.StatusInternalServerError, a.i18n.Ts("globals.messages.errorFetching", "name", "{rules.rules}", "error", err.Error()))
}

// ruleBrand is the brand whose rules the user sees: the selected brand, or
// 0 (every brand) in "All brands" for users who may see every list.
func (a *App) ruleBrand(c *echo.Context) (int, error) {
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		if all, _ := u.GetPermittedLists(auth.PermTypeGet | auth.PermTypeManage); !all {
			return 0, echo.NewHTTPError(http.StatusForbidden, a.i18n.T("brands.errBrandRequired"))
		}
	}
	return u.BrandID(), nil
}

// ruleVisible reports whether the user may see every list the rule refers
// to.
func ruleVisible(u auth.User, r rules.Rule) bool {
	if len(r.ListIDs) == 0 {
		return true
	}
	ids := make([]int, len(r.ListIDs))
	for i, id := range r.ListIDs {
		ids[i] = int(id)
	}
	return u.HasListPerm(auth.PermTypeGet|auth.PermTypeManage, ids...) == nil
}

// ruleInScope returns rule :id if the user may see it (types Get) or
// change it (types Manage). Rules the user can't see are "not found".
func (a *App) ruleInScope(c *echo.Context, types auth.PermType) (rules.Rule, error) {
	u := auth.GetUser(c)
	brandID, err := a.ruleBrand(c)
	if err != nil {
		return rules.Rule{}, a.ruleErr(rules.ErrNotFound)
	}
	r, err := a.fork.rules.Get(getID(c))
	if err != nil {
		return r, a.ruleErr(err)
	}
	if (brandID != 0 && r.BrandID != brandID) || !ruleVisible(u, r) {
		return r, a.ruleErr(rules.ErrNotFound)
	}
	if types&auth.PermTypeManage != 0 {
		if err := a.checkRuleRefs(c, r); err != nil {
			return r, err
		}
	}
	return r, nil
}

// checkRuleRefs checks the user's permissions on the lists a rule depends
// on (including those of the sequences and campaigns it names): it may
// only test lists the user may see and change lists they may manage.
// Other brands' objects are left to validation, which reports them as
// unknown.
func (a *App) checkRuleRefs(c *echo.Context, r rules.Rule) error {
	read, act, err := a.fork.rules.RefLists(r)
	if err != nil {
		return a.ruleErr(err)
	}
	u := auth.GetUser(c)
	if len(read) > 0 {
		if err := u.HasListPerm(auth.PermTypeGet|auth.PermTypeManage, read...); err != nil {
			return err
		}
	}
	if len(act) > 0 {
		if err := u.HasListPerm(auth.PermTypeManage, act...); err != nil {
			return err
		}
	}
	return nil
}

// cyclePath is a cycle as the user may see it: rules and sequences on
// lists they can't see are shown without their name.
func cyclePath(u auth.User, path []rules.Actor) []rules.Actor {
	out := make([]rules.Actor, len(path))
	for i, a := range path {
		if len(a.Lists) > 0 && u.HasListPerm(auth.PermTypeGet|auth.PermTypeManage, a.Lists...) != nil {
			a.ID, a.Name = 0, ""
		}
		out[i] = a
	}
	return out
}

// cycleResp answers 409 with the cycle a rule would close, unless the
// rule is disabled or the cycle was confirmed. It returns whether it
// answered.
func (a *App) cycleResp(c *echo.Context, r rules.Rule, confirmed bool) (bool, error) {
	if !r.Enabled || confirmed {
		return false, nil
	}
	path, err := a.fork.rules.CycleThrough(r)
	if err != nil {
		return true, a.ruleErr(err)
	}
	if len(path) == 0 {
		return false, nil
	}
	return true, c.JSON(http.StatusConflict, map[string]any{
		"message": a.i18n.T("rules.errCycle"),
		"data":    map[string]any{"cycle": cyclePath(auth.GetUser(c), path)},
	})
}

// subscriberLists are the lists whose subscribers the user may see: nil
// for every subscriber (subscribers:get_all, or every list).
func subscriberLists(u auth.User) []int {
	if forkHasPerm(u, auth.PermSubscribersGetAll) {
		return nil
	}
	all, ids := u.GetPermittedLists(auth.PermTypeGet | auth.PermTypeManage)
	if all {
		return nil
	}
	if ids == nil {
		ids = []int{}
	}
	return ids
}

// GetRules returns the rules the user may see.
func (a *App) GetRules(c *echo.Context) error {
	brandID, err := a.ruleBrand(c)
	if err != nil {
		return err
	}
	all, err := a.fork.rules.List(brandID)
	if err != nil {
		return a.ruleErr(err)
	}
	return c.JSON(http.StatusOK, okResp{visibleRules(auth.GetUser(c), all)})
}

// visibleRules filters rules to those the user may see.
func visibleRules(u auth.User, all []rules.Rule) []rules.Rule {
	out := make([]rules.Rule, 0, len(all))
	for _, r := range all {
		if ruleVisible(u, r) {
			out = append(out, r)
		}
	}
	return out
}

// GetRule returns a rule.
func (a *App) GetRule(c *echo.Context) error {
	r, err := a.ruleInScope(c, auth.PermTypeGet)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, okResp{r})
}

// CreateRule creates a rule in the selected brand. If enabling it closes
// a cycle with other rules and sequences, it answers 409 with the cycle
// unless confirm_cycle is set.
func (a *App) CreateRule(c *echo.Context) error {
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandRequired"))
	}
	req := ruleReq{Rule: rules.Rule{MaxRuns: 1}}
	if err := c.Bind(&req); err != nil {
		return err
	}
	r := req.Rule
	r.ID, r.BrandID, r.Origin = 0, u.BrandID(), rules.OriginManual
	return a.saveRule(c, r, req.ConfirmCycle, 0)
}

// UpdateRule changes a rule (fields not in the request keep their values).
func (a *App) UpdateRule(c *echo.Context) error {
	cur, err := a.ruleInScope(c, auth.PermTypeManage)
	if err != nil {
		return err
	}
	req := ruleReq{Rule: cur}
	if err := c.Bind(&req); err != nil {
		return err
	}
	r := req.Rule
	r.ID, r.BrandID, r.Origin = cur.ID, cur.BrandID, cur.Origin
	if cur.Origin == rules.OriginLink {
		// A link action stays on its link (it goes with its campaign).
		r.TriggerType, r.TriggerCampaignID, r.TriggerURL = cur.TriggerType, cur.TriggerCampaignID, cur.TriggerURL
	}
	return a.saveRule(c, r, req.ConfirmCycle, cur.ID)
}

// saveRule checks and saves a new (id 0) or changed rule.
func (a *App) saveRule(c *echo.Context, r rules.Rule, confirmed bool, id int) error {
	if err := a.checkRuleRefs(c, r); err != nil {
		return err
	}
	lk := a.ruleLookup()
	if err := a.fork.rules.Check(r, lk); err != nil {
		return a.ruleErr(err)
	}
	// A run never takes more than the hourly cap, or it could never run.
	if n := len(r.ParsedActions()); n > a.fork.ruleHourCap {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("rules.errTooManyActions", "num", strconv.Itoa(a.fork.ruleHourCap)))
	}
	if done, err := a.cycleResp(c, r, confirmed); done {
		return err
	}
	var (
		out rules.Rule
		err error
	)
	if id == 0 {
		out, err = a.fork.rules.Create(r, lk)
	} else {
		out, err = a.fork.rules.Update(id, r, lk)
	}
	if err != nil {
		return a.ruleErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// UpdateRuleEnabled enables or disables a rule ({"enabled": bool,
// "confirm_cycle": bool}). An enabled rule fires on events from then on.
func (a *App) UpdateRuleEnabled(c *echo.Context) error {
	r, err := a.ruleInScope(c, auth.PermTypeManage)
	if err != nil {
		return err
	}
	var req struct {
		Enabled      bool `json:"enabled"`
		ConfirmCycle bool `json:"confirm_cycle"`
	}
	if err := c.Bind(&req); err != nil {
		return err
	}
	if req.Enabled && !r.Enabled {
		// What it refers to may have changed since it was saved.
		if err := a.fork.rules.Check(r, a.ruleLookup()); err != nil {
			return a.ruleErr(err)
		}
		r.Enabled = true
		if done, err := a.cycleResp(c, r, req.ConfirmCycle); done {
			return err
		}
	}
	out, err := a.fork.rules.SetEnabled(r.ID, req.Enabled)
	if err != nil {
		return a.ruleErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// DeleteRule deletes a rule and its runs.
func (a *App) DeleteRule(c *echo.Context) error {
	r, err := a.ruleInScope(c, auth.PermTypeManage)
	if err != nil {
		return err
	}
	if err := a.fork.rules.Delete(r.ID); err != nil {
		return a.ruleErr(err)
	}
	return c.JSON(http.StatusOK, okResp{true})
}

// canReadSubscribers is upstream's subscriber read permission: rule runs
// and tests show subscribers' e-mails.
func (a *App) canReadSubscribers(c *echo.Context) error {
	u := auth.GetUser(c)
	if !forkHasPerm(u, auth.PermSubscribersGetAll) && !forkHasPerm(u, auth.PermSubscribersGet) {
		return echo.NewHTTPError(http.StatusForbidden, a.i18n.Ts("globals.messages.permissionDenied", "name", auth.PermSubscribersGet))
	}
	return nil
}

// GetRuleRuns lists a rule's runs (?page=, ?per_page=), newest first.
func (a *App) GetRuleRuns(c *echo.Context) error {
	if err := a.canReadSubscribers(c); err != nil {
		return err
	}
	r, err := a.ruleInScope(c, auth.PermTypeGet)
	if err != nil {
		return err
	}
	pg := a.pg.NewFromURL(c.Request().URL.Query())
	out, total, err := a.fork.rules.Runs(r.ID, pg.Offset, pg.Limit, subscriberLists(auth.GetUser(c)))
	if err != nil {
		return a.ruleErr(err)
	}
	return c.JSON(http.StatusOK, okResp{map[string]any{"results": out, "total": total, "page": pg.Page, "per_page": pg.PerPage}})
}

// TestRule explains whether a rule would fire for a subscriber
// ({"email": "..."}) on a new matching event now, and why. It changes
// nothing. An address not in the rule's brand is "not found", whether or
// not it exists elsewhere.
func (a *App) TestRule(c *echo.Context) error {
	if err := a.canReadSubscribers(c); err != nil {
		return err
	}
	r, err := a.ruleInScope(c, auth.PermTypeGet)
	if err != nil {
		return err
	}
	var req struct {
		Email string `json:"email"`
	}
	if err := c.Bind(&req); err != nil {
		return err
	}
	email := strings.TrimSpace(req.Email)
	if email == "" || len(email) > 1000 {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("globals.messages.invalidFields", "name", "email"))
	}
	out, err := a.fork.rules.Explain(r, email, a.fork.ruleHourCap, subscriberLists(auth.GetUser(c)), a.fork.conds)
	if err != nil {
		return a.ruleErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// Link actions (the campaign editor): a campaign's tracked URLs and its
// link rules, and making one.

// linkCampaign returns campaign :id's brand and tracked URLs, after
// upstream's check that the user may see (types Get) or change (Manage)
// the campaign. A campaign of another brand than the selected one is "not
// found".
func (a *App) linkCampaign(c *echo.Context, types auth.PermType) (int, []string, error) {
	if err := a.checkCampaignPerm(types, getID(c), c); err != nil {
		return 0, nil, err
	}
	brandID, urls, err := a.fork.rules.CampaignLinks(getID(c))
	if err != nil {
		return 0, nil, a.ruleErr(err)
	}
	if u := auth.GetUser(c); u.BrandScoped() && u.BrandID() != brandID {
		return 0, nil, echo.NewHTTPError(http.StatusNotFound, a.i18n.Ts("globals.messages.notFound", "name", "{globals.terms.campaign}"))
	}
	return brandID, urls, nil
}

// GetLinkActions returns a campaign's tracked URLs and link rules.
func (a *App) GetLinkActions(c *echo.Context) error {
	if _, err := a.ruleBrand(c); err != nil {
		return err
	}
	_, urls, err := a.linkCampaign(c, auth.PermTypeGet)
	if err != nil {
		return err
	}
	list, err := a.fork.rules.LinkRules(getID(c))
	if err != nil {
		return a.ruleErr(err)
	}
	return c.JSON(http.StatusOK, okResp{map[string]any{"urls": urls, "rules": visibleRules(auth.GetUser(c), list)}})
}

// CreateLinkAction makes a link rule on campaign :id: clicking the URL
// runs one action ({"url": "...", "action": {"type": "add_tag", "tag_id": 3}}),
// once per subscriber. Only add_tag and enroll_in_sequence.
func (a *App) CreateLinkAction(c *echo.Context) error {
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandRequired"))
	}
	brandID, urls, err := a.linkCampaign(c, auth.PermTypeManage)
	if err != nil {
		return err
	}
	var req struct {
		URL    string         `json:"url"`
		Action actions.Action `json:"action"`
	}
	if err := c.Bind(&req); err != nil {
		return err
	}
	if req.Action.Type != actions.AddTag && req.Action.Type != actions.EnrollInSequence {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("rules.invalidField", "name", "action", "error", "add_tag or enroll_in_sequence"))
	}
	acts, err := json.Marshal([]actions.Action{req.Action})
	if err != nil {
		return err
	}
	// Only a tracked link of the e-mail (an empty URL would match every
	// click in it).
	url := strings.TrimSpace(req.URL)
	if !slices.Contains(urls, url) {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("rules.errNotTracked"))
	}
	// The same action on the same link twice is one rule.
	existing, err := a.fork.rules.LinkRules(getID(c))
	if err != nil {
		return a.ruleErr(err)
	}
	for _, x := range existing {
		if xa := x.ParsedActions(); x.TriggerURL == url && len(xa) == 1 && xa[0] == req.Action {
			return c.JSON(http.StatusOK, okResp{x})
		}
	}
	r := rules.Rule{
		BrandID: brandID, Name: linkRuleName(url), Enabled: true, Origin: rules.OriginLink,
		TriggerType: rules.EvLinkClicked, TriggerCampaignID: getID(c), TriggerURL: url,
		Actions: acts, MaxRuns: 1,
	}
	// Clicks are people's doing, so a link rule closes no cycle.
	return a.saveRule(c, r, true, 0)
}

// linkRuleName names a link rule after its URL (shortened).
func linkRuleName(url string) string {
	const max = 120
	if utf8.RuneCountInString(url) > max {
		url = string([]rune(url)[:max]) + "…"
	}
	return "Link: " + url
}

// CheckRuleCycle returns the cycle a rule (as it would be saved, enabled)
// closes with the selected brand's enabled rules and sequences: the form
// asks for confirmation before saving. {"cycle": [] } for none.
func (a *App) CheckRuleCycle(c *echo.Context) error {
	u := auth.GetUser(c)
	var r rules.Rule
	if err := c.Bind(&r); err != nil {
		return err
	}
	// The selected brand's, or (in "All brands") an existing rule's.
	switch {
	case u.BrandScoped():
		r.BrandID = u.BrandID()
	case r.ID > 0:
		c.Set("id", r.ID)
		cur, err := a.ruleInScope(c, auth.PermTypeManage)
		if err != nil {
			return err
		}
		r.BrandID = cur.BrandID
	default:
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandRequired"))
	}
	// Only the brand's rules and sequences are in the graph, so another
	// brand's rule ID matches nothing.
	r.Enabled = true
	path, err := a.fork.rules.CycleThrough(r)
	if err != nil {
		return a.ruleErr(err)
	}
	return c.JSON(http.StatusOK, okResp{map[string]any{"cycle": cyclePath(u, path)}})
}

// ruleRow is a rule on the Rules index, described.
type ruleRow struct {
	rules.Rule
	Trigger string
	Actions []string
}

// rulesView is the Rules index page.
type rulesView struct {
	adminView
	Rules  []ruleRow
	Brands map[int]string
}

// describeTrigger is a rule's trigger as text, e.g. "Tag added: VIP".
func (a *App) describeTrigger(r rules.Rule, n rules.Names) string {
	name := func(m map[int]string, id int) string {
		if s, ok := m[id]; ok {
			return s
		}
		return "#" + strconv.Itoa(id)
	}
	var parts []string
	if r.TriggerListID != 0 {
		parts = append(parts, name(n.Lists, r.TriggerListID))
	}
	if r.TriggerTagID != 0 {
		parts = append(parts, name(n.Tags, r.TriggerTagID))
	}
	if r.TriggerSequenceID != 0 {
		parts = append(parts, name(n.Sequences, r.TriggerSequenceID))
	}
	if r.TriggerStepID != 0 {
		parts = append(parts, name(n.Steps, r.TriggerStepID))
	}
	if r.TriggerCampaignID != 0 {
		parts = append(parts, name(n.Campaigns, r.TriggerCampaignID))
	}
	if r.TriggerURL != "" {
		parts = append(parts, r.TriggerURL)
	}
	out := a.i18n.T("rules.event." + r.TriggerType)
	if len(parts) == 0 {
		return out
	}
	return out + ": " + strings.Join(parts, " · ")
}

// describeActions is a rule's actions as text, e.g. "Add tag: VIP".
func (a *App) describeActions(r rules.Rule, n rules.Names) []string {
	var out []string
	for _, act := range r.ParsedActions() {
		m, id := n.Tags, act.TagID
		switch {
		case act.ListID != 0:
			m, id = n.Lists, act.ListID
		case act.SequenceID != 0:
			m, id = n.Sequences, act.SequenceID
		}
		label, ok := m[id]
		if !ok {
			label = "#" + strconv.Itoa(id)
		}
		out = append(out, a.i18n.T("sequences.action."+act.Type)+": "+label)
	}
	return out
}

// ViewRules renders the Rules index.
func (a *App) ViewRules(c *echo.Context) error {
	brandID, err := a.ruleBrand(c)
	if err != nil {
		return err
	}
	all, err := a.fork.rules.List(brandID)
	if err != nil {
		return a.ruleErr(err)
	}
	names, err := a.fork.rules.Names(brandID)
	if err != nil {
		return a.ruleErr(err)
	}
	rows := []ruleRow{}
	for _, r := range visibleRules(auth.GetUser(c), all) {
		rows = append(rows, ruleRow{Rule: r, Trigger: a.describeTrigger(r, names), Actions: a.describeActions(r, names)})
	}
	brandNames := map[int]string{}
	if bs, err := a.fork.brands.All(); err == nil {
		for _, b := range bs {
			brandNames[b.ID] = b.Name
		}
	}
	return c.Render(http.StatusOK, "admin-rules", rulesView{
		adminView: newAdminView(c, a.i18n.T("rules.rules"), "", "automations.rules"),
		Rules:     rows,
		Brands:    brandNames,
	})
}

// ruleView is the rule form page.
type ruleView struct {
	adminView
	Rule    rules.Rule
	Types   []string
	HourCap int
}

// ViewRule renders the form for rule :id, or a new rule (no :id; needs a
// brand).
func (a *App) ViewRule(c *echo.Context) error {
	r := rules.Rule{Enabled: true, TriggerType: rules.EvTagAdded, MaxRuns: 1, Origin: rules.OriginManual}
	title := a.i18n.T("rules.new")
	if c.Param("id") != "" {
		var err error
		if r, err = a.ruleInScope(c, auth.PermTypeGet); err != nil {
			return err
		}
		title = r.Name
	} else if u := auth.GetUser(c); !u.BrandScoped() {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandRequired"))
	}
	return c.Render(http.StatusOK, "admin-rule", ruleView{
		adminView: newAdminView(c, title, "", "automations.rules"),
		Rule:      r,
		Types:     rules.Types,
		HourCap:   a.fork.ruleHourCap,
	})
}
