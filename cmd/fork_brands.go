package main

import (
	"errors"
	"net"
	"net/http"
	"net/url"

	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/models"
	"github.com/labstack/echo/v5"
)

// brandsView is the Settings → Brands index page.
type brandsView struct {
	adminView

	Brands []brands.Brand

	// SingleHost is true while app.admin_url isn't set and the admin is
	// still served on brand hosts' sibling hosts.
	SingleHost bool
}

// brandView is the brand create/edit page.
type brandView struct {
	adminView

	IsNew     bool
	Brand     brands.Brand
	Templates []models.Template

	// Routes previews which SMTP server each of the brand's From addresses
	// goes to on the default e-mail messenger.
	Routes []brands.SMTPRoute

	// DNSTarget is what the brand's host must point to: a host name (CNAME
	// record) or, when this server is addressed by IP, an IP (A/AAAA record).
	DNSTarget     string
	DNSRecordType string
}

// ViewBrands renders the brands index.
func (a *App) ViewBrands(c *echo.Context) error {
	all, err := a.fork.brands.All()
	if err != nil {
		return a.brandErr(err)
	}

	return c.Render(http.StatusOK, "admin-brands", brandsView{
		adminView:  newAdminView(c, a.i18n.T("brands.title"), "", "settings.brands"),
		Brands:     all,
		SingleHost: a.fork.hosts.SingleHost,
	})
}

// ViewBrand renders the brand create/edit form.
func (a *App) ViewBrand(c *echo.Context) error {
	data := brandView{IsNew: c.Get("id") == nil}

	title := a.i18n.T("brands.new")
	if !data.IsNew {
		b, err := a.fork.brands.Get(getID(c))
		if err != nil {
			return a.brandErr(err)
		}
		data.Brand = b
		title = b.Name

		for _, f := range b.FromAddresses {
			data.Routes = append(data.Routes, brands.RouteSMTP(a.smtpServers(), f))
		}
	}
	data.adminView = newAdminView(c, title+" / "+a.i18n.T("brands.title"), "", "settings.brands")

	tpls, err := a.core.GetTemplates("", "", true, "", "")
	if err != nil {
		return err
	}
	for _, t := range tpls {
		// Campaign templates that are shared or this brand's own.
		own := !t.BrandID.Valid || (!data.IsNew && t.BrandID.Int == data.Brand.ID)
		if own && (t.Type == models.TemplateTypeCampaign || t.Type == models.TemplateTypeCampaignVisual) {
			data.Templates = append(data.Templates, t)
		}
	}

	// Brand hosts point at this server, i.e. the admin host.
	if u, err := url.Parse(a.urlCfg.AdminURL); err == nil {
		data.DNSTarget = u.Hostname()
		data.DNSRecordType = "CNAME"
		if ip := net.ParseIP(data.DNSTarget); ip != nil {
			data.DNSRecordType = "A"
			if ip.To4() == nil {
				data.DNSRecordType = "AAAA"
			}
		}
	}

	return c.Render(http.StatusOK, "admin-brand", data)
}

// GetBrands returns all brands.
func (a *App) GetBrands(c *echo.Context) error {
	out, err := a.fork.brands.All()
	if err != nil {
		return a.brandErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// GetBrand returns a brand.
func (a *App) GetBrand(c *echo.Context) error {
	out, err := a.fork.brands.Get(getID(c))
	if err != nil {
		return a.brandErr(err)
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// CreateBrand creates a brand.
func (a *App) CreateBrand(c *echo.Context) error {
	var b brands.Brand
	if err := c.Bind(&b); err != nil {
		return err
	}

	if err := a.checkBrandHost(b.RootURL); err != nil {
		return err
	}

	out, err := a.fork.brands.Create(b)
	if err != nil {
		return a.brandErr(err)
	}
	a.reloadBrands()
	return c.JSON(http.StatusOK, okResp{out})
}

// UpdateBrand updates a brand.
func (a *App) UpdateBrand(c *echo.Context) error {
	var b brands.Brand
	if err := c.Bind(&b); err != nil {
		return err
	}

	if err := a.checkBrandHost(b.RootURL); err != nil {
		return err
	}

	out, err := a.fork.brands.Update(getID(c), b)
	if err != nil {
		return a.brandErr(err)
	}
	a.reloadBrands()
	return c.JSON(http.StatusOK, okResp{out})
}

// DeleteBrand deletes a brand that has no lists and isn't the last one.
func (a *App) DeleteBrand(c *echo.Context) error {
	if err := a.fork.brands.Delete(getID(c)); err != nil {
		return a.brandErr(err)
	}
	a.reloadBrands()
	return c.JSON(http.StatusOK, okResp{true})
}

// reloadBrands refreshes the brand cache after a change, so hosts and
// e-mail URLs follow at once. The periodic reload retries on failure.
func (a *App) reloadBrands() {
	if err := a.fork.cache.Reload(); err != nil {
		a.log.Printf("error reloading brands: %v", err)
	}
}

// resolveListBrand returns the brand a new list goes into: the one in the
// request, else the brand selected in the switcher. Within a selected brand,
// another brand is refused. With neither, it's accepted only when there is
// exactly one brand.
func (a *App) resolveListBrand(c *echo.Context, id int) (int, error) {
	u := auth.GetUser(c)
	sel := u.BrandID()
	if id == 0 {
		id = sel
	}
	if sel != 0 && id != sel {
		return 0, echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandMismatch"))
	}

	out, err := a.fork.brands.ResolveForCreate(id)
	if err != nil {
		return 0, a.brandErr(err)
	}
	return out, nil
}

// brandErr maps brand errors to HTTP errors.
func (a *App) brandErr(err error) error {
	var fe *brands.FieldError

	switch {
	case errors.As(err, &fe):
		return echo.NewHTTPError(http.StatusBadRequest,
			a.i18n.Ts("brands.invalidField", "name", fe.Field, "error", fe.Reason))
	case errors.Is(err, brands.ErrNotFound):
		return echo.NewHTTPError(http.StatusNotFound, a.i18n.Ts("globals.messages.notFound", "name", "{brands.brand}"))
	case errors.Is(err, brands.ErrLastBrand):
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errLastBrand"))
	case errors.Is(err, brands.ErrInUse):
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errInUse"))
	case errors.Is(err, brands.ErrBrandRequired):
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandRequired"))
	}

	a.log.Printf("brand error: %v", err)
	return echo.NewHTTPError(http.StatusInternalServerError,
		a.i18n.T("globals.messages.internalError"))
}

// smtpServers returns the running SMTP configuration for routing previews.
func (a *App) smtpServers() []brands.SMTPServer {
	var out []brands.SMTPServer
	for _, item := range ko.Slices("smtp") {
		out = append(out, brands.SMTPServer{
			Name:               item.String("name"),
			Host:               item.String("host"),
			Enabled:            item.Bool("enabled"),
			ExcludeFromDefault: item.Bool("exclude_from_default"),
			FromAddresses:      item.Strings("from_addresses"),
		})
	}
	return out
}
