package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/tags"
	"github.com/labstack/echo/v5"
)

// Brand-scoped subscriber tags. Permissions are the subscriber ones:
// subscribers:get(_all) to see tags, subscribers:manage to change them. In
// a brand view only the brand's tags exist; "All brands" sees every tag,
// and acts on each tag in its own brand.

const (
	// tagBatchSize is how many subscribers a bulk tag change handles per
	// query.
	tagBatchSize = 10000

	// maxTagFilter is the most tags a subscriber search filters by.
	maxTagFilter = 20
)

// tagErr maps tag store errors to HTTP errors.
func (a *App) tagErr(err error) error {
	var fe *tags.FieldError
	switch {
	case errors.As(err, &fe):
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("tags.invalidField", "name", fe.Field, "error", fe.Reason))
	case errors.Is(err, tags.ErrNotFound):
		return echo.NewHTTPError(http.StatusNotFound, a.i18n.Ts("globals.messages.notFound", "name", "{tags.tag}"))
	case errors.Is(err, tags.ErrExists):
		return echo.NewHTTPError(http.StatusConflict, a.i18n.T("tags.errExists"))
	case errors.Is(err, tags.ErrMixedBrands):
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("tags.errMixedBrands"))
	}
	a.log.Printf("tags: %v", err)
	return echo.NewHTTPError(http.StatusInternalServerError, a.i18n.Ts("globals.messages.errorFetching", "name", "{tags.tags}", "error", err.Error()))
}

// currentBrandID is the selected brand (0 for "All brands").
func currentBrandID(c *echo.Context) int {
	u := auth.GetUser(c)
	return u.BrandID()
}

// tagBrand is the brand tags are scoped to: the selected brand, or 0 (every
// brand's tags) in "All brands" for users who may see every list. A user
// limited to some lists must select a brand to use tags.
func (a *App) tagBrand(c *echo.Context) (int, error) {
	u := auth.GetUser(c)
	if u.BrandScoped() {
		return u.BrandID(), nil
	}
	if all, _ := u.GetPermittedLists(auth.PermTypeGet | auth.PermTypeManage); !all {
		return 0, echo.NewHTTPError(http.StatusForbidden, a.i18n.T("brands.errBrandRequired"))
	}
	return 0, nil
}

// tagSource is the source recorded for a tag change by the request's user:
// "api" for API users, "manual" for people in the admin.
func tagSource(c *echo.Context) string {
	if auth.GetUser(c).Type == auth.UserTypeAPI {
		return tags.SourceAPI
	}
	return tags.SourceManual
}

// tagInScope returns tag :id if the brand view may use it (any tag in "All
// brands"). Another brand's tag is "not found".
func (a *App) tagInScope(c *echo.Context) (tags.Tag, error) {
	brandID, err := a.tagBrand(c)
	if err != nil {
		return tags.Tag{}, err
	}
	t, err := a.fork.tags.Get(getID(c))
	if err != nil {
		return t, a.tagErr(err)
	}
	if brandID > 0 && t.BrandID != brandID {
		return t, a.tagErr(tags.ErrNotFound)
	}
	return t, nil
}

// GetTags returns the brand's tags (every tag in "All brands").
func (a *App) GetTags(c *echo.Context) error {
	brandID, err := a.tagBrand(c)
	if err != nil {
		return err
	}
	out, err := a.fork.tags.List(brandID)
	if err != nil {
		return a.tagErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// CreateTag creates a tag in the selected brand.
func (a *App) CreateTag(c *echo.Context) error {
	brandID := currentBrandID(c)
	if brandID == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandRequired"))
	}

	var t tags.Tag
	if err := c.Bind(&t); err != nil {
		return err
	}
	t.BrandID = brandID

	out, err := a.fork.tags.Create(t)
	if err != nil {
		return a.tagErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// UpdateTag renames a tag or changes its colour, description or public
// flag.
func (a *App) UpdateTag(c *echo.Context) error {
	cur, err := a.tagInScope(c)
	if err != nil {
		return err
	}

	var t tags.Tag
	if err := c.Bind(&t); err != nil {
		return err
	}
	out, err := a.fork.tags.Update(cur.ID, t)
	if err != nil {
		return a.tagErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// DeleteTag deletes a tag from every subscriber.
func (a *App) DeleteTag(c *echo.Context) error {
	t, err := a.tagInScope(c)
	if err != nil {
		return err
	}
	if err := a.tagNotATrigger(c, t.ID); err != nil {
		return err
	}
	if err := a.fork.tags.Delete(t.ID); err != nil {
		return a.tagErr(err)
	}
	return c.JSON(http.StatusOK, okResp{true})
}

// MergeTag merges tag :id into into_id (of the same brand): its holders get
// into_id and :id is deleted.
func (a *App) MergeTag(c *echo.Context) error {
	t, err := a.tagInScope(c)
	if err != nil {
		return err
	}
	if err := a.tagNotATrigger(c, t.ID); err != nil {
		return err
	}

	var req struct {
		IntoID int `json:"into_id"`
	}
	if err := c.Bind(&req); err != nil {
		return err
	}
	// Another brand's tag is "not found", like a missing one.
	if _, err := a.tagsByBrand(c, []int{req.IntoID}); err != nil {
		return err
	}
	if err := a.fork.tags.Merge(t.ID, req.IntoID); err != nil {
		return a.tagErr(err)
	}
	return c.JSON(http.StatusOK, okResp{true})
}

// GetSubscriberTags returns a subscriber's tags in the brand (every
// brand's in "All brands").
func (a *App) GetSubscriberTags(c *echo.Context) error {
	u := auth.GetUser(c)
	id := getID(c)
	if err := a.hasSubPerm(u, auth.PermTypeGet|auth.PermTypeManage, []int{id}, false); err != nil {
		return err
	}

	brandID, err := a.tagBrand(c)
	if err != nil {
		return err
	}
	out, err := a.fork.tags.SubscriberTags(brandID, id)
	if err != nil {
		return a.tagErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// ManageSubscriberTags adds or removes tags (target_tag_ids) on the given
// subscribers (ids).
func (a *App) ManageSubscriberTags(c *echo.Context) error {
	var req subQueryReq
	if err := c.Bind(&req); err != nil {
		return err
	}
	if len(req.SubscriberIDs) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("globals.messages.invalidID"))
	}
	if err := a.hasSubPerm(auth.GetUser(c), auth.PermTypeManage, req.SubscriberIDs, false); err != nil {
		return err
	}

	out, err := a.changeTags(c, req.SubscriberIDs, req.Action, req.TargetTagIDs)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// ManageSubscriberTagsByQuery adds or removes tags on the subscribers
// matching a search (as the other by-query actions).
func (a *App) ManageSubscriberTagsByQuery(c *echo.Context) error {
	var req subQueryReq
	if err := c.Bind(&req); err != nil {
		return err
	}
	if err := a.checkTagAction(req.Action, req.TargetTagIDs); err != nil {
		return err
	}

	ids, err := a.querySubscriberIDs(c, req)
	if err != nil {
		return err
	}

	out, err := a.changeTags(c, ids, req.Action, req.TargetTagIDs)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, okResp{out})
}

func (a *App) checkTagAction(action string, tagIDs []int) error {
	if action != "add" && action != "remove" {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("globals.messages.invalidAction"))
	}
	if len(tagIDs) == 0 || len(tagIDs) > tags.MaxNames {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("tags.errNoTags"))
	}
	return nil
}

// changeTags adds or removes tags on subscribers. In a brand view the tags
// must be the brand's; in "All brands" each tag is applied in its own
// brand. Only subscribers who belong to a tag's brand get it; the others
// are counted as skipped.
func (a *App) changeTags(c *echo.Context, subIDs []int, action string, tagIDs []int) (tags.Change, error) {
	if err := a.checkTagAction(action, tagIDs); err != nil {
		return tags.Change{}, err
	}

	byBrand, err := a.tagsByBrand(c, tagIDs)
	if err != nil {
		return tags.Change{}, err
	}

	var (
		out tags.Change
		src = tagSource(c)
	)
	for brandID, ids := range byBrand {
		skipped := 0
		for i := 0; i < len(subIDs); i += tagBatchSize {
			batch := subIDs[i:min(i+tagBatchSize, len(subIDs))]

			var ch tags.Change
			if action == "add" {
				ch, err = a.fork.tags.Add(brandID, batch, ids, src, "")
			} else {
				ch, err = a.fork.tags.Remove(brandID, batch, ids, src, "")
			}
			if err != nil {
				return out, a.tagErr(err)
			}
			out.Changed += ch.Changed
			skipped += ch.Skipped
		}
		// A subscriber outside one tag's brand may be in another's; report
		// the most skipped by any brand.
		out.Skipped = max(out.Skipped, skipped)
	}
	return out, nil
}

// tagsByBrand groups tag IDs by brand. In a brand view every tag must be
// the brand's; an unknown tag (or another brand's) is "not found".
func (a *App) tagsByBrand(c *echo.Context, tagIDs []int) (map[int][]int, error) {
	brandID, err := a.tagBrand(c)
	if err != nil {
		return nil, err
	}
	brands, err := a.fork.tags.Brands(tagIDs)
	if err != nil {
		return nil, a.tagErr(err)
	}

	out := map[int][]int{}
	for _, id := range tagIDs {
		b, ok := brands[id]
		if !ok || (brandID > 0 && b != brandID) {
			return nil, a.tagErr(tags.ErrNotFound)
		}
		out[b] = append(out[b], id)
	}
	return out, nil
}

// tagFilter narrows a subscriber search to subscribers holding every given
// tag, by adding a condition to the (already checked) SQL expression. The
// condition is built from integer IDs only. In a brand view the tags must
// be the brand's.
func (a *App) tagFilter(c *echo.Context, query *string, tagIDs []int) error {
	if len(tagIDs) == 0 {
		return nil
	}
	if len(tagIDs) > maxTagFilter {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("globals.messages.invalidFields", "name", "tag_id"))
	}
	if _, err := a.tagsByBrand(c, tagIDs); err != nil {
		return err
	}
	*query = tags.FilterSQL(*query, tagIDs)
	return nil
}

// tagFilterParams reads the tag filter (tag_id, repeatable) from query or
// form parameters.
func (a *App) tagFilterParams(qp url.Values) ([]int, error) {
	ids, err := getQueryInts("tag_id", qp)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("globals.messages.invalidFields", "name", "tag_id"))
	}
	return ids, nil
}

// tagsView is the data for the Tags page.
type tagsView struct {
	adminView
	Tags   []tags.Tag
	Brands map[int]string
}

// ViewTags renders the Tags page: the brand's tags (every tag, with its
// brand, in "All brands").
func (a *App) ViewTags(c *echo.Context) error {
	brandID, err := a.tagBrand(c)
	if err != nil {
		return err
	}
	list, err := a.fork.tags.List(brandID)
	if err != nil {
		return a.tagErr(err)
	}

	names := map[int]string{}
	if all, err := a.fork.brands.All(); err == nil {
		for _, b := range all {
			names[b.ID] = b.Name
		}
	}

	return c.Render(http.StatusOK, "admin-tags", tagsView{
		adminView: newAdminView(c, a.i18n.T("tags.tags"), "", "subscribers.tags"),
		Tags:      list,
		Brands:    names,
	})
}

// withSubscriberTags wraps the subscriber create and update API to accept
// an optional "tags" field: tag names in the selected brand, created if
// missing (as the importer does). On create the tags are added; on update
// the subscriber's tags in the brand become exactly these. Tags need a
// selected brand and a subscriber who belongs to it (or lists in the same
// request). They're checked before the upstream handler runs and applied
// after it succeeds.
func (a *App) withSubscriberTags(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		if !strings.HasPrefix(c.Request().Header.Get(echo.HeaderContentType), echo.MIMEApplicationJSON) {
			return next(c)
		}
		body, err := io.ReadAll(io.LimitReader(c.Request().Body, 10<<20))
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		c.Request().Body = io.NopCloser(bytes.NewReader(body))

		var req struct {
			Tags  *[]string       `json:"tags"`
			Email string          `json:"email"`
			Lists json.RawMessage `json:"lists"`
		}
		if json.Unmarshal(body, &req) != nil || req.Tags == nil {
			return next(c)
		}

		u := auth.GetUser(c)
		brandID := u.BrandID()
		if brandID == 0 {
			return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandRequired"))
		}

		// The subscriber must end up in the brand: through lists in this
		// request, or (update) already.
		id := 0
		if c.Param("id") != "" {
			id = getID(c)
		}
		hasLists := len(req.Lists) > 0 && string(req.Lists) != "null" && string(req.Lists) != "[]"
		if !hasLists {
			in := false
			if id > 0 {
				if in, err = a.fork.subs.InBrand(id, brandID); err != nil {
					return a.brandErr(err)
				}
			}
			if !in {
				return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("tags.errNotInBrand"))
			}
		}

		if len(*req.Tags) > tags.MaxNames {
			return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("globals.messages.invalidFields", "name", "tags"))
		}
		names := tags.CleanNames(*req.Tags)

		if err := next(c); err != nil {
			return err
		}

		// The subscriber is saved and the response written: missing tags are
		// created and the tags set only now, so a refused request leaves no
		// new tags behind. A failure here can only be a database error,
		// which is logged.
		create := id == 0
		if create {
			em, err := a.importer.SanitizeEmail(req.Email)
			if err != nil {
				return nil
			}
			sub, err := a.core.GetSubscriber(0, "", em)
			if err != nil {
				a.log.Printf("error tagging new subscriber %s: %v", em, err)
				return nil
			}
			id = sub.ID
		}

		// Create adds (the address may already exist, with tags of its own);
		// update sets the brand's tags exactly.
		tagIDs, err := a.fork.tags.Resolve(brandID, names, true, false)
		if err == nil && create {
			_, err = a.fork.tags.Add(brandID, []int{id}, tagIDs, tagSource(c), "")
		} else if err == nil {
			err = a.fork.tags.Set(brandID, id, tagIDs, tagSource(c))
		}
		if err != nil {
			a.log.Printf("error tagging subscriber %d: %v", id, err)
		}
		return nil
	}
}

// tagNotATrigger refuses to delete (or merge away) a tag that triggers
// sequences or rules, naming them; the database refuses it too.
func (a *App) tagNotATrigger(c *echo.Context, id int) error {
	names, err := a.fork.seqs.TriggeredBy(id)
	if err != nil {
		return a.seqErr(err)
	}
	if len(names) > 0 {
		return a.inUse(c, "sequences.errTagInUse", names)
	}
	if names, err = a.fork.rules.TriggeredByTag(id); err != nil {
		return a.ruleErr(err)
	}
	if len(names) > 0 {
		return a.inUse(c, "rules.errTagInUse", names)
	}
	return nil
}

// inUse refuses a deletion because automations (named by the message key)
// use the object. Only users who may see automations get their names.
func (a *App) inUse(c *echo.Context, key string, names []string) error {
	if !forkHasPerm(auth.GetUser(c), auth.PermAutomationsGet) {
		return echo.NewHTTPError(http.StatusConflict, a.i18n.Ts("automation.errInUse", "num", strconv.Itoa(len(names))))
	}
	return echo.NewHTTPError(http.StatusConflict, a.i18n.Ts(key, "names", strings.Join(names, ", ")))
}
