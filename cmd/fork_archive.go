package main

import (
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/gorilla/feeds"
	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/models"
	"github.com/labstack/echo/v5"
)

// The public archive on brand hosts: only the brand's campaigns, with
// links on the brand's root URL. These mirror upstream's archive handlers
// (cmd/archive.go), which list every campaign. A single archived campaign
// (/archive/:id) stays upstream's handler behind archiveInBrand. A list's
// archive (/archive/list/:listUUID) is the brand's archive limited to the
// list; another brand's list shows an empty archive, as an unknown one does.

// brandCampaignArchives is upstream's getCampaignArchives for one brand.
func (a *App) brandCampaignArchives(b brands.Brand, offset, limit int, renderBody bool, listUUID string) ([]campArchive, int, error) {
	pubCamps, total, err := a.fork.public.ArchivedCampaigns(b.ID, offset, limit, "archive", listUUID)
	if err != nil {
		a.log.Printf("error fetching brand archive: %v", err)
		return []campArchive{}, 0, echo.NewHTTPError(http.StatusInternalServerError, a.i18n.T("public.errorFetchingCampaign"))
	}

	msgs, err := a.compileArchiveCampaigns(pubCamps)
	if err != nil {
		return []campArchive{}, total, err
	}

	archiveURL := a.fork.resolver.BrandURLs(b).ArchiveURL
	out := make([]campArchive, 0, len(msgs))
	for _, m := range msgs {
		camp := m.Campaign

		arc := campArchive{
			UUID:      camp.UUID,
			Subject:   camp.Subject,
			CreatedAt: camp.CreatedAt,
			SendAt:    camp.SendAt,
		}
		if camp.ArchiveSlug.Valid {
			arc.URL, _ = url.JoinPath(archiveURL, camp.ArchiveSlug.String)
		} else {
			arc.URL, _ = url.JoinPath(archiveURL, camp.UUID)
		}

		if renderBody {
			msg, err := a.manager.NewCampaignMessage(camp, m.Subscriber)
			if err != nil {
				return []campArchive{}, total, err
			}
			arc.Content = transformArchiveToTxt(msg)
		}

		out = append(out, arc)
	}

	return out, total, nil
}

// BrandGetCampaignArchives is GetCampaignArchives (JSON) for the brand.
func (a *App) BrandGetCampaignArchives(c *echo.Context) error {
	b, ok := brands.RequestBrand(c)
	if !ok {
		return echo.NewHTTPError(http.StatusNotFound, http.StatusText(http.StatusNotFound))
	}

	pg := a.pg.NewFromURL(c.Request().URL.Query())
	camps, total, err := a.brandCampaignArchives(b, pg.Offset, pg.Limit, false, "")
	if err != nil {
		return err
	}

	return c.JSON(http.StatusOK, okResp{models.PageResults{
		Results: camps,
		PageProps: models.PageProps{
			Total:   total,
			Page:    pg.Page,
			PerPage: pg.PerPage,
		},
	}})
}

// BrandCampaignArchivesFeed is GetCampaignArchivesFeed (RSS) for the brand.
func (a *App) BrandCampaignArchivesFeed(c *echo.Context) error {
	b, ok := brands.RequestBrand(c)
	if !ok {
		return echo.NewHTTPError(http.StatusNotFound, http.StatusText(http.StatusNotFound))
	}

	pg := a.pg.NewFromURL(c.Request().URL.Query())
	camps, _, err := a.brandCampaignArchives(b, pg.Offset, pg.Limit, a.cfg.EnablePublicArchiveRSSContent, strings.TrimSuffix(c.Param("listUUID"), ".xml"))
	if err != nil {
		return err
	}

	items := make([]*feeds.Item, 0, len(camps))
	for _, c := range camps {
		pubDate := c.CreatedAt.Time
		if c.SendAt.Valid {
			pubDate = c.SendAt.Time
		}
		items = append(items, &feeds.Item{
			Title:   c.Subject,
			Link:    &feeds.Link{Href: c.URL},
			Content: c.Content,
			Created: pubDate,
		})
	}

	feed := &feeds.Feed{
		Title:       b.Name,
		Link:        &feeds.Link{Href: b.RootURL},
		Description: a.i18n.T("public.archiveTitle"),
		Items:       items,
	}
	if err := feed.WriteRss(c.Response()); err != nil {
		a.log.Printf("error generating archive RSS feed: %v", err)
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("public.errorProcessingRequest"))
	}
	return nil
}

// BrandCampaignArchivesPage is CampaignArchivesPage for the brand.
func (a *App) BrandCampaignArchivesPage(c *echo.Context) error {
	b, ok := brands.RequestBrand(c)
	if !ok {
		return a.publicNotFound(c)
	}

	pg := a.pg.NewFromURL(c.Request().URL.Query())
	out, total, err := a.brandCampaignArchives(b, pg.Offset, pg.Limit, false, c.Param("listUUID"))
	if err != nil {
		return err
	}
	pg.SetTotal(total)

	title := a.i18n.T("public.archiveTitle")
	return c.Render(http.StatusOK, "archive", struct {
		Title       string
		Description string
		Campaigns   []campArchive
		TotalPages  int
		Pagination  template.HTML
		ListUUID    string
	}{title, title, out, pg.TotalPages, template.HTML(pg.HTML("", nil)), c.Param("listUUID")})
}

// BrandListArchivePage is ListArchivePage for the brand.
func (a *App) BrandListArchivePage(c *echo.Context) error {
	listUUID := c.Param("listUUID")
	if !reUUID.MatchString(strings.TrimSuffix(listUUID, ".xml")) {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("globals.messages.invalidUUID"))
	}

	if strings.HasSuffix(listUUID, ".xml") {
		return a.BrandCampaignArchivesFeed(c)
	}

	return a.BrandCampaignArchivesPage(c)
}

// BrandCampaignArchivePageLatest is CampaignArchivePageLatest for the
// brand.
func (a *App) BrandCampaignArchivePageLatest(c *echo.Context) error {
	b, ok := brands.RequestBrand(c)
	if !ok {
		return a.publicNotFound(c)
	}

	camps, _, err := a.brandCampaignArchives(b, 0, 1, true, "")
	if err != nil {
		return err
	}
	if len(camps) == 0 {
		return a.publicNotFound(c)
	}
	return c.HTML(http.StatusOK, camps[0].Content)
}
