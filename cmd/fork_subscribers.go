package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/jmoiron/sqlx/types"
	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/internal/subimporter"
	"github.com/knadh/listmonk/internal/tags"
	"github.com/knadh/listmonk/models"
	"github.com/labstack/echo/v5"
	"github.com/lib/pq"
)

// Subscriber actions in a brand view (a brand selected in the switcher or
// with X-Listmonk-Brand). Subscribers are shared across brands, so a brand
// view never acts on another brand's data:
//   - delete removes the subscriber from the brand (its subscriptions to the
//     brand's lists), and deletes the record only if no other brand has it;
//   - blocklist unsubscribes from all of the brand's lists and never sets the
//     global blocklisted status;
//   - create adds subscriptions to an existing e-mail instead of failing,
//     leaving the shared name and attributes alone;
//   - name, e-mail, attributes and status of a subscriber who also belongs to
//     another brand can only be changed in "All brands".
// In "All brands", upstream's handlers run unchanged.

// brandDispatch runs fork in a brand view and upstream otherwise.
func brandDispatch(upstream, fork echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		u := auth.GetUser(c)
		if u.BrandScoped() {
			return fork(c)
		}
		return upstream(c)
	}
}

// brandRemoveSubscribers removes subscribers from the selected brand.
func (a *App) brandRemoveSubscribers(c *echo.Context, ids []int) error {
	u := auth.GetUser(c)
	if err := a.hasSubPerm(u, auth.PermTypeManage, ids, true); err != nil {
		return err
	}
	if _, _, err := a.fork.subs.Remove(u.BrandID(), ids); err != nil {
		a.log.Printf("error removing subscribers from brand %d: %v", u.BrandID(), err)
		return echo.NewHTTPError(http.StatusInternalServerError,
			a.i18n.Ts("globals.messages.errorDeleting", "name", "{globals.terms.subscribers}", "error", "database error"))
	}
	return c.JSON(http.StatusOK, okResp{true})
}

// brandUnsubscribeSubscribers is the brand-view blocklist.
func (a *App) brandUnsubscribeSubscribers(c *echo.Context, ids []int) error {
	u := auth.GetUser(c)
	if err := a.hasSubPerm(u, auth.PermTypeManage, ids, true); err != nil {
		return err
	}
	if err := a.fork.subs.Unsubscribe(u.BrandID(), ids); err != nil {
		a.log.Printf("error unsubscribing subscribers from brand %d: %v", u.BrandID(), err)
		return echo.NewHTTPError(http.StatusInternalServerError,
			a.i18n.Ts("globals.messages.errorUpdating", "name", "{globals.terms.subscribers}", "error", "database error"))
	}
	return c.JSON(http.StatusOK, okResp{true})
}

// BrandDeleteSubscriber is DeleteSubscriber in a brand view.
func (a *App) BrandDeleteSubscriber(c *echo.Context) error {
	return a.brandRemoveSubscribers(c, []int{getID(c)})
}

// BrandDeleteSubscribers is DeleteSubscribers (?id=..) in a brand view.
func (a *App) BrandDeleteSubscribers(c *echo.Context) error {
	ids, err := parseStringIDs(c.Request().URL.Query()["id"])
	if err != nil || len(ids) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("globals.messages.errorInvalidIDs", "error", "ids"))
	}
	return a.brandRemoveSubscribers(c, ids)
}

// BrandBlocklistSubscriber is BlocklistSubscriber in a brand view.
func (a *App) BrandBlocklistSubscriber(c *echo.Context) error {
	return a.brandUnsubscribeSubscribers(c, []int{getID(c)})
}

// BrandBlocklistSubscribers is BlocklistSubscribers in a brand view.
func (a *App) BrandBlocklistSubscribers(c *echo.Context) error {
	var req subQueryReq
	if err := c.Bind(&req); err != nil || len(req.SubscriberIDs) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("globals.messages.errorInvalidIDs", "error", "ids"))
	}
	return a.brandUnsubscribeSubscribers(c, req.SubscriberIDs)
}

// BrandDeleteSubscribersByQuery is DeleteSubscribersByQuery in a brand view.
func (a *App) BrandDeleteSubscribersByQuery(c *echo.Context) error {
	ids, err := a.brandQuerySubscriberIDs(c)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return c.JSON(http.StatusOK, okResp{true})
	}
	return a.brandRemoveSubscribers(c, ids)
}

// BrandBlocklistSubscribersByQuery is BlocklistSubscribersByQuery in a
// brand view.
func (a *App) BrandBlocklistSubscribersByQuery(c *echo.Context) error {
	ids, err := a.brandQuerySubscriberIDs(c)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return c.JSON(http.StatusOK, okResp{true})
	}
	return a.brandUnsubscribeSubscribers(c, ids)
}

// brandQuerySubscriberIDs returns the IDs of the subscribers a by-query
// action targets, with the same validation and permission rules as
// upstream's by-query handlers. The scoped list permissions limit them to
// the brand's subscribers.
func (a *App) brandQuerySubscriberIDs(c *echo.Context) ([]int, error) {
	var req subQueryReq
	if err := c.Bind(&req); err != nil {
		return nil, err
	}
	return a.querySubscriberIDs(c, req)
}

// querySubscriberIDs returns the IDs of the subscribers matching a
// by-query request (search, SQL query, list and tag filters).
func (a *App) querySubscriberIDs(c *echo.Context, req subQueryReq) ([]int, error) {
	u := auth.GetUser(c)

	req.Search = strings.TrimSpace(req.Search)
	req.Query = formatSQLExp(req.Query)
	if !req.All && req.Search == "" && req.Query == "" {
		return nil, echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("globals.messages.invalidFields", "name", "query"))
	}
	if req.Query != "" && !u.HasPerm(auth.PermSubscribersSqlQuery) {
		return nil, echo.NewHTTPError(http.StatusForbidden,
			a.i18n.Ts("globals.messages.permissionDenied", "name", auth.PermSubscribersSqlQuery))
	}
	if err := a.checkBrandSQLQuery(c, req.Query); err != nil {
		return nil, err
	}
	if err := a.applySearchFilter(c, &req.Query, req.forkFilter()); err != nil {
		return nil, err
	}

	listIDs := u.GetPermittedListIDs(auth.PermTypeManage, req.ListIDs)
	next, err := a.core.ExportSubscribers(req.Search, req.Query, nil, listIDs, req.SubscriptionStatus, req.SubscriberStatus, a.cfg.DBBatchSize)
	if err != nil {
		return nil, err
	}

	var ids []int
	for {
		subs, err := next()
		if err != nil {
			return nil, err
		}
		if len(subs) == 0 {
			break
		}
		for _, s := range subs {
			ids = append(ids, s.ID)
		}
	}
	return ids, nil
}

// BrandCreateSubscriber is CreateSubscriber in a brand view. An e-mail that
// already exists (in this or another brand) gets the subscriptions added;
// its shared name and attributes are left alone.
func (a *App) BrandCreateSubscriber(c *echo.Context) error {
	u := auth.GetUser(c)

	var req subimporter.SubReq
	if err := c.Bind(&req); err != nil {
		return err
	}
	if err := a.validateSubscriberStatus(req.Status); err != nil {
		return err
	}
	if req.Status == models.SubscriberStatusBlockListed {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBlocklistInBrand"))
	}
	req, err := a.importer.ValidateFields(req)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}

	listIDs := u.FilterListsByPerm(auth.PermTypeManage, req.Lists)
	if len(listIDs) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errSubscriberNoLists"))
	}

	sub, _, err := a.core.InsertSubscriber(req.Subscriber, listIDs, nil, req.PreconfirmSubs, false)
	if err == nil {
		maskRestrictedSubLists(u, &sub)
		return c.JSON(http.StatusOK, okResp{sub})
	}
	var he *echo.HTTPError
	if !errors.As(err, &he) || he.Code != http.StatusConflict {
		return err
	}

	// Existing e-mail: add the subscriptions.
	sub, err = a.core.GetSubscriber(0, "", req.Email)
	if err != nil {
		return err
	}
	status := models.SubscriptionStatusUnconfirmed
	if req.PreconfirmSubs {
		status = models.SubscriptionStatusConfirmed
	}
	// A globally blocklisted subscriber gets unsubscribed rows and no
	// opt-in, as upstream's upsert does.
	blocklisted := sub.Status == models.SubscriberStatusBlockListed
	if blocklisted {
		status = models.SubscriptionStatusUnsubscribed
	}
	if err := a.core.AddSubscriptions([]int{sub.ID}, listIDs, status); err != nil {
		return err
	}
	if !req.PreconfirmSubs && !blocklisted {
		if _, err := a.fnOptinNotify(sub, listIDs); err != nil {
			a.log.Printf("error sending opt-in to subscriber %d: %v", sub.ID, err)
		}
	}

	out, err := a.core.GetSubscriber(sub.ID, "", "")
	if err != nil {
		return err
	}
	maskRestrictedSubLists(u, &out)
	return c.JSON(http.StatusOK, okResp{out})
}

// guardSharedSubscriberEdit wraps UpdateSubscriber and PatchSubscriber. In
// a brand view it refuses changes to the shared fields (name, e-mail,
// attributes, status) of a subscriber who also belongs to another brand,
// and the global blocklisted status always. List changes go through.
func (a *App) guardSharedSubscriberEdit(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		u := auth.GetUser(c)
		if !u.BrandScoped() {
			return next(c)
		}

		// Upstream also binds form bodies; only JSON is checked here, so
		// anything else is refused in a brand view.
		if !strings.HasPrefix(c.Request().Header.Get(echo.HeaderContentType), echo.MIMEApplicationJSON) {
			return echo.NewHTTPError(http.StatusUnsupportedMediaType, a.i18n.T("brands.errJSONOnly"))
		}

		body, err := io.ReadAll(io.LimitReader(c.Request().Body, 10<<20))
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		c.Request().Body = io.NopCloser(bytes.NewReader(body))

		id := getID(c)
		if err := a.hasSubPerm(u, auth.PermTypeManage, []int{id}, false); err != nil {
			return err
		}
		cur, err := a.core.GetSubscriber(id, "", "")
		if err != nil {
			return err
		}

		changed, blocklists, ok := brands.SharedEdit(body, cur)
		if !ok {
			return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errJSONOnly"))
		}
		if blocklists {
			return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBlocklistInBrand"))
		}
		if !changed {
			return next(c)
		}
		other, err := a.fork.subs.InOtherBrand(id, u.BrandID())
		if err != nil {
			return a.brandErr(err)
		}
		if other {
			return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errSharedSubscriber"))
		}
		return next(c)
	}
}

// BrandSubscriberSendOptin is SubscriberSendOptin in a brand view: only the
// brand's lists are confirmed.
func (a *App) BrandSubscriberSendOptin(c *echo.Context) error {
	u := auth.GetUser(c)
	id := getID(c)
	if err := a.hasSubPerm(u, auth.PermTypeManage, []int{id}, false); err != nil {
		return err
	}
	sub, err := a.core.GetSubscriber(id, "", "")
	if err != nil {
		return err
	}

	_, lists := u.GetPermittedLists(auth.PermTypeManage)
	if len(lists) == 0 {
		return c.JSON(http.StatusOK, okResp{true})
	}
	if _, err := a.fnOptinNotify(sub, lists); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, a.i18n.T("subscribers.errorSendingOptin"))
	}
	return c.JSON(http.StatusOK, okResp{true})
}

// hasSubscriberLists is core.HasSubscriberLists for hasSubPerm. In a brand
// view, requireAll covers the brand's lists only: a subscriber shared with
// another brand stays editable in this one (guardSharedSubscriberEdit
// protects the shared fields), but every one of their lists in this brand
// must be permitted.
func (a *App) hasSubscriberLists(u auth.User, subIDs, listIDs []int, requireAll bool) (map[int]bool, error) {
	if !u.BrandScoped() || !requireAll {
		return a.core.HasSubscriberLists(subIDs, listIDs, requireAll)
	}
	out, err := a.fork.subs.HasLists(u.BrandID(), subIDs, listIDs, requireAll)
	if err != nil {
		return nil, a.brandErr(err)
	}
	return out, nil
}

// subscriberActivity is core.GetSubscriberActivity limited, in a brand
// view, to the brand's campaigns. allLists and listIDs are upstream's list
// permission filter.
func (a *App) subscriberActivity(c *echo.Context, id int, allLists bool, listIDs []int) (models.SubscriberActivity, error) {
	out, err := a.core.GetSubscriberActivity(id, allLists, listIDs)
	if err != nil {
		return out, err
	}

	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return out, nil
	}

	var views, clicks []map[string]any
	_ = json.Unmarshal(out.CampaignViews, &views)
	_ = json.Unmarshal(out.LinkClicks, &clicks)

	campID := func(m map[string]any, key string) int {
		f, _ := m[key].(float64)
		return int(f)
	}
	var ids []int
	for _, v := range views {
		ids = append(ids, campID(v, "id"))
	}
	for _, cl := range clicks {
		ids = append(ids, campID(cl, "campaign_id"))
	}
	own, err := a.fork.subs.BrandCampaigns(u.BrandID(), ids)
	if err != nil {
		return out, a.brandErr(err)
	}

	keep := func(rows []map[string]any, key string) json.RawMessage {
		kept := []map[string]any{}
		for _, r := range rows {
			if own[campID(r, key)] {
				kept = append(kept, r)
			}
		}
		b, _ := json.Marshal(kept)
		return b
	}
	out.CampaignViews = keep(views, "id")
	out.LinkClicks = keep(clicks, "campaign_id")
	return out, nil
}

// subscriberCharts is core.GetSubscriberCharts limited, in a brand view, to
// the brand's campaigns. allLists and listIDs are upstream's list permission
// filter.
func (a *App) subscriberCharts(c *echo.Context, id int, allLists bool, listIDs []int) (types.JSONText, error) {
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return a.core.GetSubscriberCharts(id, allLists, listIDs)
	}
	out, err := a.fork.subs.Charts(u.BrandID(), id, allLists, listIDs)
	if err != nil {
		return nil, a.brandErr(err)
	}
	return out, nil
}

// subscriberExportProfile is core.GetSubscriberProfileForExport limited, for
// a brand (brandID > 0), to the brand's subscriptions and campaigns.
// allLists and listIDs are upstream's list permission filter.
func (a *App) subscriberExportProfile(brandID, id int, uuid string, allLists bool, listIDs []int) (models.SubscriberExportProfile, error) {
	if brandID == 0 {
		return a.core.GetSubscriberProfileForExport(id, uuid, allLists, listIDs)
	}
	out, err := a.fork.subs.Export(brandID, id, uuid, allLists, listIDs)
	if err != nil {
		return out, a.brandErr(err)
	}
	return out, nil
}

// BrandDeleteSubscriberActivity is DeleteSubscriberActivity in a brand
// view: only views or clicks on the brand's campaigns are deleted.
func (a *App) BrandDeleteSubscriberActivity(c *echo.Context) error {
	u := auth.GetUser(c)
	id := getID(c)
	typ := c.Param("type")
	if typ != "campaign_views" && typ != "link_clicks" {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("globals.messages.invalidFields", "name", "type"))
	}
	if err := a.hasSubPerm(u, auth.PermTypeManage, []int{id}, true); err != nil {
		return err
	}
	if err := a.fork.subs.DeleteActivity(u.BrandID(), id, typ); err != nil {
		return a.brandErr(err)
	}
	return c.JSON(http.StatusOK, okResp{true})
}

// BrandDeleteSubscriberBounces is DeleteSubscriberBounces in a brand view:
// only bounces on the brand's campaigns are deleted. Bounces are global
// (they suppress sends in every brand), so another brand's stay.
func (a *App) BrandDeleteSubscriberBounces(c *echo.Context) error {
	u := auth.GetUser(c)
	id := getID(c)
	if err := a.hasSubPerm(u, auth.PermTypeManage, []int{id}, true); err != nil {
		return err
	}
	if err := a.fork.subs.DeleteBounces(u.BrandID(), id); err != nil {
		return a.brandErr(err)
	}
	return c.JSON(http.StatusOK, okResp{true})
}

// hideOtherBrandLists removes, in a brand view, the subscriber's lists that
// belong to other brands. Upstream masks lists the user can't see as
// "*Unknown"; another brand's lists aren't shown at all.
func hideOtherBrandLists(u auth.User, sub *models.Subscriber) {
	if !u.BrandScoped() {
		return
	}
	var lists []map[string]any
	if err := json.Unmarshal(sub.Lists, &lists); err != nil {
		return
	}
	kept := []map[string]any{}
	for _, l := range lists {
		id, _ := l["id"].(float64)
		if u.BrandHasList(int(id)) {
			kept = append(kept, l)
		}
	}
	if b, err := json.Marshal(kept); err == nil {
		sub.Lists = b
	}
}

// GetSubscribersBrands returns the brands the given subscribers (?id=)
// belong to, for the "All brands" delete warning. In a brand view it
// returns nothing: a brand view only removes from its own brand.
func (a *App) GetSubscribersBrands(c *echo.Context) error {
	u := auth.GetUser(c)
	ids, err := parseStringIDs(c.Request().URL.Query()["id"])
	if err != nil || len(ids) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("globals.messages.errorInvalidIDs", "error", "ids"))
	}
	if u.BrandScoped() {
		return c.JSON(http.StatusOK, okResp{[]any{}})
	}
	if err := a.hasSubPerm(u, auth.PermTypeGet|auth.PermTypeManage, ids, false); err != nil {
		return err
	}
	out, err := a.fork.subs.Brands(ids)
	if err != nil {
		return a.brandErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// checkBrandSQLQuery refuses advanced (SQL) subscriber queries in a brand
// view. upstream inlines the expression into its queries next to the list
// filter, so an expression can close its parenthesis and escape the brand's
// lists, or call functions (query_to_xml(), …) that read any table. A
// table check can't make that safe, so advanced queries are only available
// in "All brands", where upstream's behaviour is unchanged.
func (a *App) checkBrandSQLQuery(c *echo.Context, query string) error {
	u := auth.GetUser(c)
	if query == "" || !u.BrandScoped() {
		return nil
	}
	return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errQueryInBrand"))
}

// bounceSortFields mirrors core's bounceQuerySortFields.
var bounceSortFields = []string{"email", "campaign_name", "source", models.FieldCreatedAt, "type"}

// queryBounces is core.QueryBounces limited, in a brand view, to bounces
// on the brand's campaigns.
func (a *App) queryBounces(c *echo.Context, campID, subID int, source, typ, orderBy, order string, offset, limit int, allLists bool, listIDs []int) ([]models.Bounce, int, error) {
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return a.core.QueryBounces(campID, subID, source, typ, orderBy, order, offset, limit, allLists, listIDs)
	}

	if !slices.Contains(bounceSortFields, orderBy) {
		orderBy = models.FieldCreatedAt
	}
	if order != models.OrderAsc && order != models.OrderDesc {
		order = models.OrderDesc
	}
	q, err := brands.ScopeBounceQuery(a.queries.QueryBounces)
	if err != nil {
		return nil, 0, a.brandErr(err)
	}
	if orderBy == "campaign_name" {
		orderBy = "campaigns.name"
	}
	q = strings.ReplaceAll(q, "%order%", orderBy+" "+order+", bounces.id "+order)

	out := []models.Bounce{}
	if err := a.db.Select(&out, q, 0, campID, subID, source, typ, offset, limit, allLists, pq.Array(listIDs), u.BrandID()); err != nil {
		return nil, 0, a.brandErr(err)
	}
	total := 0
	if len(out) > 0 {
		total = out[0].Total
	}
	return out, total, nil
}

// exportTags returns the CSV "tags" column of a batch of exported
// subscribers: the selected brand's tags, or every brand's ("brand:tag")
// in "All brands".
func (a *App) exportTags(c *echo.Context, subs []models.SubscriberExport) (map[int]string, error) {
	ids := make([]int, len(subs))
	for i, s := range subs {
		ids[i] = s.ID
	}
	u := auth.GetUser(c)
	byID, err := a.fork.tags.ExportTags(u.BrandID(), ids, "")
	if err != nil {
		a.log.Printf("error reading tags for export: %v", err)
		return nil, echo.NewHTTPError(http.StatusInternalServerError,
			a.i18n.Ts("globals.messages.errorFetching", "name", "tags", "error", err.Error()))
	}
	out := make(map[int]string, len(byID))
	for id, t := range byID {
		out[id] = tags.CSVTags(t)
	}
	return out, nil
}

// exportProfileWithTags is a subscriber data export with the subscriber's
// tags.
type exportProfileWithTags struct {
	models.SubscriberExportProfile
	Tags []tags.ExportTag `json:"tags"`
}

// withExportTags adds the subscriber's tags (the brand's, or every brand's
// for brandID 0) to a data export, with the profile: they're left out when
// the profile isn't exportable.
func (a *App) withExportTags(brandID, id int, subUUID string, data models.SubscriberExportProfile, exportables map[string]bool) (any, error) {
	if _, ok := exportables["profile"]; !ok {
		return data, nil
	}
	var ids []int
	if id > 0 {
		ids = []int{id}
	}
	byID, err := a.fork.tags.ExportTags(brandID, ids, subUUID)
	if err != nil {
		a.log.Printf("error reading tags for subscriber export: %v", err)
		return nil, err
	}
	out := exportProfileWithTags{SubscriberExportProfile: data, Tags: []tags.ExportTag{}}
	for _, t := range byID {
		out.Tags = append(out.Tags, t...)
	}
	return out, nil
}
