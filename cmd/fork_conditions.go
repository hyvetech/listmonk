package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/conditions"
	"github.com/labstack/echo/v5"
)

// Conditions (internal/conditions) in the admin: validation and preview
// for the condition builder, and the subscriber search filter.

// maxCondLen is the largest condition JSON accepted.
const maxCondLen = 16 << 10

// conditionBrand is the brand a condition is for: conditions reference a
// brand's tags, lists and campaigns, so a brand must be selected.
func (a *App) conditionBrand(c *echo.Context) (int, error) {
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return 0, echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandRequired"))
	}
	return u.BrandID(), nil
}

// parseCondition parses and validates a condition for the selected brand.
func (a *App) parseCondition(c *echo.Context, raw json.RawMessage) (conditions.Node, int, error) {
	brandID, err := a.conditionBrand(c)
	if err != nil {
		return conditions.Node{}, 0, err
	}
	if len(raw) > maxCondLen {
		return conditions.Node{}, 0, echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("conditions.errTooLarge"))
	}

	n, err := conditions.Parse(raw)
	if err == nil {
		err = conditions.Validate(n, brandID, a.fork.conds)
	}
	if err != nil {
		if errors.Is(err, conditions.ErrInvalid) {
			return n, 0, echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		a.log.Printf("error validating condition: %v", err)
		return n, 0, echo.NewHTTPError(http.StatusInternalServerError, a.i18n.T("public.errorProcessingRequest"))
	}
	return n, brandID, nil
}

// PreviewCondition validates a condition and returns how many of the
// brand's subscribers match it, and the first few.
func (a *App) PreviewCondition(c *echo.Context) error {
	var req struct {
		Condition json.RawMessage `json:"condition"`
	}
	if err := c.Bind(&req); err != nil {
		return err
	}
	n, brandID, err := a.parseCondition(c, req.Condition)
	if err != nil {
		return err
	}

	// Only subscribers on lists the user may see.
	u := auth.GetUser(c)
	var listIDs []int
	if all, ids := u.GetPermittedLists(auth.PermTypeGet | auth.PermTypeManage); !all {
		listIDs = append([]int{}, ids...)
	}

	total, subs, err := a.fork.conds.Preview(brandID, n, 10, listIDs)
	if err != nil {
		a.log.Printf("error previewing condition: %v", err)
		return echo.NewHTTPError(http.StatusInternalServerError, a.i18n.T("public.errorProcessingRequest"))
	}
	return c.JSON(http.StatusOK, okResp{struct {
		Total   int                `json:"total"`
		Results []conditions.Match `json:"results"`
	}{total, subs}})
}

// searchFilter is the fork's part of a subscriber search: subscribers
// holding every tag in TagIDs and matching the condition Cond.
type searchFilter struct {
	TagIDs []int
	Cond   json.RawMessage
}

// forkFilter is the fork's filter in a by-query request body.
func (r subQueryReq) forkFilter() searchFilter {
	return searchFilter{TagIDs: r.TagIDs, Cond: r.Cond}
}

// searchFilterParams reads the fork's filter from query or form
// parameters: tag_id (repeatable) and cond (condition JSON).
func (a *App) searchFilterParams(qp url.Values) (searchFilter, error) {
	ids, err := a.tagFilterParams(qp)
	if err != nil {
		return searchFilter{}, err
	}
	f := searchFilter{TagIDs: ids}
	if s := qp.Get("cond"); s != "" {
		f.Cond = json.RawMessage(s)
	}
	return f, nil
}

// applySearchFilter adds the fork's filter to a subscriber search's
// (already checked) SQL expression. The condition is compiled from the
// validated tree with its values written in as quoted literals (upstream's
// search takes no parameters).
func (a *App) applySearchFilter(c *echo.Context, query *string, f searchFilter) error {
	if err := a.tagFilter(c, query, f.TagIDs); err != nil {
		return err
	}
	if len(f.Cond) == 0 || string(f.Cond) == "null" {
		return nil
	}

	n, brandID, err := a.parseCondition(c, f.Cond)
	if err != nil {
		return err
	}
	comp, err := conditions.Compile(n, brandID, 1)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	sql, err := comp.Inline()
	if err != nil {
		a.log.Printf("error inlining condition: %v", err)
		return echo.NewHTTPError(http.StatusInternalServerError, a.i18n.T("public.errorProcessingRequest"))
	}

	if *query != "" {
		*query = "(" + *query + "\n) AND " + sql
	} else {
		*query = sql
	}
	return nil
}
