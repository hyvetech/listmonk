package main

import (
	"database/sql"
	"net/http"

	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/subimporter"
	"github.com/labstack/echo/v5"
)

// The importer is global: one import at a time. Its brand (0 for "All
// brands") is recorded when it starts, and a brand view sees the status
// and logs (which hold e-mail addresses) only of its own brand's import.

// brandImportOpt adapts import options to a brand view. Blocklist mode
// becomes "unsubscribe from the brand's lists": the chosen lists, or all of
// the brand's lists the user manages. It never sets the global blocklisted
// status. Name and attributes of subscribers in other brands are never
// overwritten (in any view; see upsert-subscriber).
func (a *App) brandImportOpt(c *echo.Context, opt subimporter.SessionOpt) subimporter.SessionOpt {
	u := auth.GetUser(c)
	if opt.Mode == subimporter.ModeSubscribe {
		opt.TagFn = a.importTagFn(opt.ListIDs)
	}
	if !u.BrandScoped() || opt.Mode != subimporter.ModeBlocklist {
		return opt
	}

	opt.Mode = subimporter.ModeSubscribe
	opt.SubStatus = "unsubscribed"
	opt.OverwriteSubStatus = true
	opt.OverwriteUserInfo = false
	if len(opt.ListIDs) == 0 {
		_, opt.ListIDs = u.GetPermittedLists(auth.PermTypeManage)
	}
	return opt
}

// importTagFn returns the importer's tagging function for the brand of
// the imported lists: names in the CSV's "tags" column are tags of that
// brand, created if missing. Lists of several brands (possible in "All
// brands") or none leave the column unused.
func (a *App) importTagFn(listIDs []int) func(*sql.Tx, int, []string) error {
	if len(listIDs) == 0 {
		return nil
	}
	brandID, err := a.fork.brands.ListsBrand(listIDs)
	if err != nil || brandID == 0 {
		return nil
	}
	return a.fork.tags.Importer(brandID)
}

// startedImport records the brand of an import that just started.
func (a *App) startedImport(c *echo.Context) {
	u := auth.GetUser(c)
	a.fork.importBrand.Store(int64(u.BrandID()))
}

// importVisible reports whether the current import's status and logs are
// visible: always in "All brands", and in a brand view for its own import.
func (a *App) importVisible(c *echo.Context) bool {
	u := auth.GetUser(c)
	return !u.BrandScoped() || a.fork.importBrand.Load() == int64(u.BrandID())
}

// importStats is importer.GetStats, or an idle status for another brand's
// import.
func (a *App) importStats(c *echo.Context) subimporter.Status {
	if !a.importVisible(c) {
		return subimporter.Status{Status: subimporter.StatusNone}
	}
	return a.importer.GetStats()
}

// importLogs is importer.GetLogs, or nothing for another brand's import.
func (a *App) importLogs(c *echo.Context) []byte {
	if !a.importVisible(c) {
		return []byte{}
	}
	return a.importer.GetLogs()
}

// importInScope refuses to stop or clear another brand's import.
func (a *App) importInScope(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		if !a.importVisible(c) {
			return echo.NewHTTPError(http.StatusForbidden, a.i18n.Ts("globals.messages.permissionDenied", "name", "import"))
		}
		return next(c)
	}
}
