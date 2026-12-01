package main

import (
	"errors"
	"net/http"

	"github.com/knadh/listmonk/internal/brands"
	"github.com/labstack/echo/v5"
)

// GetUserBrands returns the brands a user is restricted to ([] = all).
func (a *App) GetUserBrands(c *echo.Context) error {
	ids := a.fork.cache.UserBrands(getID(c))
	if ids == nil {
		ids = []int{}
	}
	return c.JSON(http.StatusOK, okResp{ids})
}

// UpdateUserBrands restricts a user to brands; an empty list lifts the
// restriction. Only users who aren't restricted themselves can do it.
func (a *App) UpdateUserBrands(c *echo.Context) error {
	var req struct {
		BrandIDs []int `json:"brand_ids"`
	}
	if err := c.Bind(&req); err != nil {
		return err
	}

	if err := a.fork.brands.SetUserBrands(getID(c), req.BrandIDs); err != nil {
		if errors.Is(err, brands.ErrUserNotFound) {
			return echo.NewHTTPError(http.StatusNotFound, a.i18n.Ts("globals.messages.notFound", "name", "{globals.terms.user}"))
		}
		return a.brandErr(err)
	}
	a.reloadBrands()

	return a.GetUserBrands(c)
}
