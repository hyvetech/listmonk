package main

import (
	"bufio"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/brands"
	"github.com/labstack/echo/v5"
)

// GetListMovePlan returns the dry-run plan for moving a list to a brand
// (?to_brand_id=; brand_id selects the request's brand).
func (a *App) GetListMovePlan(c *echo.Context) error {
	var to int
	if _, err := fmt.Sscan(c.QueryParam("to_brand_id"), &to); err != nil || to < 1 {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("globals.messages.invalidFields", "name", "to_brand_id"))
	}
	p, err := a.fork.brands.PlanMove(getID(c), to, false)
	if err != nil {
		return a.moveErr(err)
	}
	return c.JSON(http.StatusOK, okResp{p})
}

// MoveList moves a list to a brand ({"brand_id": n}) if its plan allows.
func (a *App) MoveList(c *echo.Context) error {
	var req struct {
		BrandID int `json:"brand_id"`
	}
	if err := c.Bind(&req); err != nil {
		return err
	}

	p, err := a.fork.brands.MoveList(getID(c), req.BrandID, false)
	if errors.Is(err, brands.ErrMoveBlocked) {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errMoveBlocked"))
	}
	if err != nil {
		return a.moveErr(err)
	}

	for _, cm := range p.Moving {
		a.fork.resolver.Forget(cm.ID)
	}
	a.reloadBrands()
	return c.JSON(http.StatusOK, okResp{p})
}

func (a *App) moveErr(err error) error {
	if errors.Is(err, brands.ErrListNotFound) {
		return echo.NewHTTPError(http.StatusNotFound, a.i18n.Ts("globals.messages.notFound", "name", "{globals.terms.list}"))
	}
	return a.brandErr(err)
}

// runMoveList is the --move-list CLI: it prints the plan, and moves the
// list after confirmation (or with --yes). The DB must be migrated.
// --with-history moves finished campaigns too (splitting an install into
// brands; see brands.MovePlan.WithHistory).
func runMoveList(db *sqlx.DB, listID, toBrandID int, withHistory, yes bool) {
	st, err := brands.NewStore(db)
	if err != nil {
		lo.Fatalf("error initializing brands: %v", err)
	}

	p, err := st.PlanMove(listID, toBrandID, withHistory)
	if err != nil {
		lo.Fatalf("error planning the move: %v", err)
	}
	fmt.Print(p.String())
	if !p.OK {
		lo.Fatalf("the list can't be moved")
	}

	if !yes {
		fmt.Print("move the list? (y/N) ")
		in, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if strings.ToLower(strings.TrimSpace(in)) != "y" {
			fmt.Println("not moved")
			return
		}
	}

	if _, err := st.MoveList(listID, toBrandID, withHistory); err != nil {
		lo.Fatalf("error moving the list: %v", err)
	}
	fmt.Println("moved. Running instances pick up moved campaigns within a minute.")
}
