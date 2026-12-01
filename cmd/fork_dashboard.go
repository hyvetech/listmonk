package main

import (
	"github.com/jmoiron/sqlx/types"
	"github.com/knadh/listmonk/internal/auth"
	"github.com/labstack/echo/v5"
)

// dashboardCounts returns the dashboard counts: the install's (upstream's
// materialised view) in "All brands", the selected brand's otherwise.
func (a *App) dashboardCounts(c *echo.Context) (types.JSONText, error) {
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return a.core.GetDashboardCounts()
	}
	out, err := a.fork.subs.DashboardCounts(u.BrandID())
	if err != nil {
		return nil, a.brandErr(err)
	}
	return out, nil
}

// dashboardCharts is dashboardCounts for the dashboard charts.
func (a *App) dashboardCharts(c *echo.Context) (types.JSONText, error) {
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return a.core.GetDashboardCharts()
	}
	out, err := a.fork.subs.DashboardCharts(u.BrandID())
	if err != nil {
		return nil, a.brandErr(err)
	}
	return out, nil
}
