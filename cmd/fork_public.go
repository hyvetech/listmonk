package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/internal/manager"
	"github.com/knadh/listmonk/internal/notifs"
	"github.com/knadh/listmonk/internal/tags"
	"github.com/knadh/listmonk/internal/urlsign"
	"github.com/knadh/listmonk/models"
	"github.com/labstack/echo/v5"
)

// Public pages on brand hosts. Public routes are only served on brand
// hosts (brands.Middleware), so every request here has a brand; without
// one, the handlers fail closed with a 404. See docs/fork-plan.md §3.5.

// brandSigner signs links on the brand's root URL, stripping its path as
// the install's signer strips the root URL's.
func brandSigner(s *urlsign.Signer, b brands.Brand) *urlsign.Signer {
	u, err := url.Parse(b.RootURL)
	if err != nil {
		return s.WithBasePath("")
	}
	return s.WithBasePath(u.Path)
}

// publicURLs returns the subscriber link formats and signer for the
// request's brand host, for upstream's public handlers to build links
// with instead of the install's urlCfg. Every public request has a brand
// (brands.Middleware); without one, it falls back to the install's.
func (a *App) publicURLs(c *echo.Context) manager.CampaignURLs {
	if b, ok := brands.RequestBrand(c); ok && a.fork != nil {
		u := a.fork.resolver.BrandURLs(b)
		u.Signer = brandSigner(a.urlCfg.Signer, b)
		return u
	}
	return manager.CampaignURLs{
		RootURL:   a.urlCfg.RootURL,
		UnsubURL:  a.urlCfg.UnsubURL,
		ManageURL: a.urlCfg.ManageURL,
		OptinURL:  a.urlCfg.OptinURL,
		Signer:    a.urlCfg.Signer,
	}
}

// subManageData is upstream's sendSubManageLink e-mail data, with the
// brand's logo in the header (HeaderLogo in base.html).
type subManageData struct {
	ManageURL string
	IP        string
	UserAgent string
	logo      string
}

// HeaderLogoURL implements the HeaderLogo template function's interface.
func (d subManageData) HeaderLogoURL() string { return d.logo }

// manageThrottleKey is sendSubManageLink's throttle key: the e-mail, per
// brand host, so a request on one brand doesn't hold back another brand's
// e-mail to the same address.
func manageThrottleKey(c *echo.Context, email string) string {
	key := strings.ToLower(email)
	if b, ok := brands.RequestBrand(c); ok {
		key = strconv.Itoa(b.ID) + ":" + key
	}
	return key
}

// brandSender returns the From address and logo for e-mails to a
// subscriber of the request's brand: its first From address ("" for the
// install's) and its logo.
func (a *App) brandSender(c *echo.Context) (string, string) {
	b, ok := brands.RequestBrand(c)
	if !ok || a.fork == nil {
		return "", ""
	}
	from := ""
	if len(b.FromAddresses) > 0 {
		from = b.FromAddresses[0]
	}
	return from, a.fork.resolver.MediaURL(b, b.LogoURL)
}

// publicNotFound renders upstream's "not found" page.
func (a *App) publicNotFound(c *echo.Context) error {
	return c.Render(http.StatusNotFound, tplMessage,
		makeMsgTpl(a.i18n.T("globals.terms.notFound"), "", a.i18n.T("public.campaignNotFound")))
}

// publicError renders upstream's generic error page.
func (a *App) publicError(c *echo.Context) error {
	return c.Render(http.StatusInternalServerError, tplMessage,
		makeMsgTpl(a.i18n.T("globals.terms.error"), "", a.i18n.Ts("public.errorProcessingRequest")))
}

// BrandHome is the landing page ("/") of a brand host: a redirect to the
// brand's website. Without one, the host shows upstream's home page if it
// also serves the admin (single-host mode), else 404.
func (a *App) BrandHome(c *echo.Context) error {
	b, ok := brands.RequestBrand(c)
	if !ok {
		return a.publicNotFound(c)
	}
	if b.SiteURL != "" && !sameHost(b.SiteURL, b.Host) {
		return c.Redirect(http.StatusFound, b.SiteURL)
	}
	if brands.ServesAdmin(a.fork.cache, a.fork.hosts, c.Request().Host) {
		return c.Render(http.StatusOK, "home", publicTpl{Title: b.Name})
	}
	return a.publicNotFound(c)
}

// sameHost reports whether rawURL is on host (a site URL on the brand's own
// host would redirect "/" to itself).
func sameHost(rawURL, host string) bool {
	u, err := url.Parse(rawURL)
	return err != nil || brands.RequestHost(u.Host) == host
}

// campaignInBrand 404s unless the campaign in the param (a UUID) belongs to
// the request's brand. The dummy campaign 404s too: only the preference
// and unsubscribe page (dummyCampaignOrInBrand) and the tracking pixel
// (which records nothing for it) accept it.
func (a *App) campaignInBrand(param string, next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		return a.checkCampaignBrand(c, c.Param(param), "", next)
	}
}

// dummyCampaignOrInBrand is campaignInBrand that also lets the dummy
// campaign through: the opt-in e-mail's unsubscribe link and template
// previews use it, and the handlers behind it scope what it acts on.
func (a *App) dummyCampaignOrInBrand(param string, next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		if c.Param(param) == dummyUUID {
			return next(c)
		}
		return a.checkCampaignBrand(c, c.Param(param), "", next)
	}
}

// archiveInBrand 404s unless the archived campaign (UUID or slug in :id)
// belongs to the request's brand.
func (a *App) archiveInBrand(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		id := c.Param("id")
		if reUUID.MatchString(id) {
			return a.checkCampaignBrand(c, id, "", next)
		}
		return a.checkCampaignBrand(c, "", id, next)
	}
}

func (a *App) checkCampaignBrand(c *echo.Context, uuid, slug string, next echo.HandlerFunc) error {
	b, ok := brands.RequestBrand(c)
	if !ok {
		return a.publicNotFound(c)
	}

	brandID, found, err := a.fork.public.CampaignBrand(uuid, slug)
	if err != nil {
		a.log.Printf("error resolving campaign brand: %v", err)
		return a.publicError(c)
	}
	if !found || brandID != b.ID {
		return a.publicNotFound(c)
	}
	return next(c)
}

// subInBrand 404s unless the subscriber (:subUUID) belongs to the
// request's brand, so another brand's subscriber UUID behaves like an
// unknown one, and no view or click is recorded for a subscriber outside
// the brand. The dummy subscriber (previews) passes.
func (a *App) subInBrand(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		b, ok := brands.RequestBrand(c)
		if !ok {
			return a.publicNotFound(c)
		}

		uuid := c.Param("subUUID")
		if uuid == dummyUUID {
			// Template previews; upstream handlers treat it as no subscriber.
			return next(c)
		}
		sub, err := a.core.GetSubscriber(0, uuid, "")
		if err != nil {
			// hasSub, in front of this, renders upstream's errors.
			return a.publicNotFound(c)
		}
		in, err := a.fork.subs.InBrand(sub.ID, b.ID)
		if err != nil {
			a.log.Printf("error checking subscriber brand: %v", err)
			return a.publicError(c)
		}
		if !in {
			// Byte for byte hasSub's page for an unknown UUID.
			return c.Render(http.StatusNotFound, tplMessage,
				makeMsgTpl(a.i18n.T("globals.terms.notFound"), "",
					a.i18n.Ts("globals.messages.notFound", "name", fmt.Sprintf("{globals.terms.subscriber} (%d: %s%s)", 0, uuid, ""))))
		}
		return next(c)
	}
}

// publicBrandLists keeps the request brand's lists (upstream's public list
// endpoints and form page call it on all public lists).
func publicBrandLists(c *echo.Context, lists []models.List) []models.List {
	b, ok := brands.RequestBrand(c)
	out := []models.List{}
	if !ok {
		return out
	}
	for _, l := range lists {
		if l.BrandID == b.ID {
			out = append(out, l)
		}
	}
	return out
}

// publicBrandSubscriptions keeps the subscriptions to the request brand's
// lists (the preferences page).
func publicBrandSubscriptions(c *echo.Context, subs []models.Subscription) []models.Subscription {
	b, ok := brands.RequestBrand(c)
	out := []models.Subscription{}
	if !ok {
		return out
	}
	for _, s := range subs {
		if s.BrandID == b.ID {
			out = append(out, s)
		}
	}
	return out
}

// publicBrandOptinLists keeps the opt-in page's lists that belong to the
// request brand, and returns their UUIDs as the ones to confirm, so a
// confirmation never reaches another brand's lists.
func publicBrandOptinLists(c *echo.Context, lists []models.List) ([]models.List, []string) {
	lists = publicBrandLists(c, lists)
	uuids := make([]string, 0, len(lists))
	for _, l := range lists {
		uuids = append(uuids, l.UUID)
	}
	return lists, uuids
}

// brandProcessSubForm replaces upstream's processSubForm on brand hosts
// (public form and JSON API). Only the brand's public, active lists are
// accepted; other UUIDs are dropped as unknown ones are. An existing
// e-mail gets the subscriptions added without its name or attributes being
// touched, and a blocklisted one is left as it is. The result (has opt-in)
// depends only on the lists, so the response is the same whether or not
// the e-mail exists.
func (a *App) brandProcessSubForm(c *echo.Context) (bool, error) {
	b, ok := brands.RequestBrand(c)
	if !ok {
		return false, echo.NewHTTPError(http.StatusNotFound, a.i18n.T("public.invalidFeature"))
	}

	var req struct {
		Name          string   `form:"name" json:"name"`
		Email         string   `form:"email" json:"email"`
		FormListUUIDs []string `form:"l" json:"list_uuids"`
		Tags          []string `form:"tags" json:"tags"`
	}
	if err := c.Bind(&req); err != nil {
		return false, err
	}

	// Validate fields as upstream does.
	if len(req.Email) > 1000 {
		return false, echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("globals.messages.invalidEmail"))
	}
	em, err := a.importer.SanitizeEmail(req.Email)
	if err != nil {
		return false, echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	req.Email = em

	req.Name = strings.TrimSpace(req.Name)
	if len(req.Name) == 0 {
		req.Name = strings.Split(req.Email, "@")[0]
	} else if len(req.Name) > stdInputMaxLen {
		return false, echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("globals.messages.invalidName"))
	}

	all, err := a.core.GetLists(models.ListTypePublic, models.ListStatusActive, true, nil)
	if err != nil {
		return false, echo.NewHTTPError(http.StatusInternalServerError, a.i18n.T("public.errorProcessingRequest"))
	}
	lists, hasDouble := brands.SubscribableLists(all, b.ID, req.FormListUUIDs)
	if len(lists) == 0 {
		return false, echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("public.noListsSelected"))
	}
	listIDs := make([]int, 0, len(lists))
	for _, l := range lists {
		listIDs = append(listIDs, l.ID)
	}
	hasOptin := a.fork.optinEnabled && hasDouble

	// assertOptin (public) throttles the opt-in e-mail; with list IDs, it
	// covers only these lists (see FORK_CHANGES.md, internal/core).
	// An opt-in e-mail that fails to send after the subscriptions are saved
	// (the returned subscriber has an ID) is logged, not reported: an error
	// only for addresses that are new or pending would reveal which they are.
	ins, _, err := a.core.InsertSubscriber(models.Subscriber{
		Name:   req.Name,
		Email:  req.Email,
		Status: models.SubscriberStatusEnabled,
	}, listIDs, nil, false, true)
	if err == nil || ins.ID > 0 {
		if err != nil {
			a.log.Printf("error sending opt-in e-mail to new subscriber %d: %v", ins.ID, err)
		}
		a.publicFormTags(b.ID, ins.ID, req.Tags, lists)
		return hasOptin, nil
	}

	if e, ok := err.(*echo.HTTPError); ok && e.Code == http.StatusConflict {
		sub, err := a.core.GetSubscriber(0, "", req.Email)
		if err != nil {
			a.log.Printf("error fetching existing subscriber: %v", err)
			return false, echo.NewHTTPError(http.StatusInternalServerError, a.i18n.T("public.errorProcessingRequest"))
		}
		if sub.Status == models.SubscriberStatusBlockListed {
			return hasOptin, nil
		}

		// The subscriber's own name and attributes are written back
		// unchanged, as upstream does.
		upd, _, err := a.core.UpdateSubscriberWithLists(sub.ID, sub, listIDs, nil, false, false, true, nil, true)
		if err != nil && upd.ID == 0 {
			a.log.Printf("error adding subscriptions: %v", err)
			return false, echo.NewHTTPError(http.StatusInternalServerError, a.i18n.T("public.errorProcessingRequest"))
		}
		if err != nil {
			a.log.Printf("error sending opt-in e-mail to subscriber %d: %v", upd.ID, err)
		}
		a.publicFormTags(b.ID, sub.ID, req.Tags, lists)
		return hasOptin, nil
	}

	a.log.Printf("error inserting public subscriber: %v", err)
	return false, echo.NewHTTPError(http.StatusInternalServerError, a.i18n.T("public.errorProcessingRequest"))
}

// publicFormTags handles the form's hidden "tags" (names) for a subscriber
// who just subscribed to lists. Only the brand's tags marked publicly
// assignable count; others are ignored without a word, so a form can't
// apply or probe arbitrary tags. Anyone can submit anyone's address, so:
//   - with a single opt-in list among the lists, the tags apply now (as
//     the subscription itself does);
//   - with double opt-in lists only, they're held until the subscriber
//     confirms one of them (applyFormTags).
//
// A failure is logged, not shown.
func (a *App) publicFormTags(brandID, subID int, names []string, lists []models.List) {
	if len(names) == 0 || subID == 0 {
		return
	}
	if len(names) > 20 {
		names = names[:20]
	}
	ids, err := a.fork.tags.Resolve(brandID, names, false, true)
	if err != nil || len(ids) == 0 {
		if err != nil {
			a.log.Printf("error resolving form tags for subscriber %d: %v", subID, err)
		}
		return
	}

	var double []int
	single := false
	for _, l := range lists {
		if l.Optin == models.ListOptinDouble {
			double = append(double, l.ID)
		} else {
			single = true
		}
	}
	if single {
		_, err = a.fork.tags.Add(brandID, []int{subID}, ids, tags.SourceForm, "")
	} else {
		err = a.fork.tags.AddPending(brandID, subID, ids, double)
	}
	if err != nil {
		a.log.Printf("error adding form tags to subscriber %d: %v", subID, err)
	}
}

// applyFormTags wraps the opt-in page: after it runs, form tags held for
// the subscriber are added if they've now confirmed one of the lists the
// tags were submitted with.
func (a *App) applyFormTags(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		if err := next(c); err != nil {
			return err
		}
		b, ok := brands.RequestBrand(c)
		if !ok {
			return nil
		}
		sub, err := a.core.GetSubscriber(0, c.Param("subUUID"), "")
		if err != nil {
			return nil
		}
		if _, err := a.fork.tags.ApplyPending(b.ID, sub.ID); err != nil {
			a.log.Printf("error applying form tags to subscriber %d: %v", sub.ID, err)
		}
		return nil
	}
}

// BrandSubscriptionPrefs replaces SubscriptionPrefs on brand hosts. The
// campaign and subscriber are checked by campaignInBrand and subInBrand.
//   - Unsubscribe: the campaign's lists (upstream); with the dummy campaign
//     (opt-in e-mails), the lists in the link (upstream), else the brand's
//     unconfirmed subscriptions, of the brand only.
//   - "Unsubscribe from all": every list in the brand. Never the global
//     blocklist.
//   - Preferences: unticked lists of the brand only. The name is shared
//     across brands (owner decision).
//
// As upstream, preferences and "unsubscribe from all" need the link e-mailed
// by sendSubManageLink, which a "request-manage" form action sends.
func (a *App) BrandSubscriptionPrefs(c *echo.Context) error {
	b, ok := brands.RequestBrand(c)
	if !ok {
		return a.publicNotFound(c)
	}

	manage, _ := strconv.ParseBool(c.QueryParam("manage"))
	if manage && c.FormValue("action") == "request-manage" {
		return a.sendSubManageLink(c)
	}

	var req struct {
		Name      string   `form:"name" json:"name"`
		ListUUIDs []string `form:"l" json:"list_uuids"`
		Blocklist bool     `form:"blocklist" json:"blocklist"`
	}
	if err := c.Bind(&req); err != nil {
		return c.Render(http.StatusBadRequest, tplMessage,
			makeMsgTpl(a.i18n.T("globals.terms.error"), "", a.i18n.T("globals.messages.invalidData")))
	}

	var (
		campUUID  = c.Param("campUUID")
		subUUID   = c.Param("subUUID")
		unsubAll  = a.cfg.Privacy.AllowBlocklist && req.Blocklist
		notFound  = makeMsgTpl(a.i18n.T("globals.terms.error"), "", a.i18n.Ts("globals.messages.notFound", "name", a.i18n.T("globals.terms.subscriber")))
		procError = makeMsgTpl(a.i18n.T("globals.terms.error"), "", a.i18n.T("public.errorProcessingRequest"))
	)

	if (manage || unsubAll) && !a.hasManageAuth(c) {
		return c.Render(http.StatusForbidden, tplMessage,
			makeMsgTpl(a.i18n.T("globals.terms.error"), "", a.i18n.T("users.invalidRequest")))
	}

	sub, ok := c.Get("subscriber").(models.Subscriber)
	if !ok {
		return c.Render(http.StatusNotFound, tplMessage, notFound)
	}

	var err error
	if !manage || unsubAll {
		switch {
		case unsubAll:
			err = a.fork.subs.Unsubscribe(b.ID, []int{sub.ID})
		case campUUID == dummyUUID && len(c.QueryParams()["l"]) > 0:
			// The opt-in e-mail's lists, those of the brand only.
			err = a.unsubscribeBrandLists(b.ID, sub, c.QueryParams()["l"])
		case campUUID == dummyUUID:
			err = a.fork.subs.UnsubscribeUnconfirmed(b.ID, sub.ID)
		default:
			// The campaign's lists, limited to the brand's (a campaign
			// from before brands could span two).
			err = a.fork.subs.UnsubscribeCampaign(b.ID, sub.ID, campUUID)
		}
		if err != nil {
			a.log.Printf("error unsubscribing: %v", err)
			return c.Render(http.StatusInternalServerError, tplMessage, procError)
		}
		return c.Render(http.StatusOK, tplMessage,
			makeMsgTpl(a.i18n.T("globals.terms.unsubscribed"), "", a.i18n.T("public.unsubbedInfo")))
	}

	if !a.cfg.Privacy.AllowPreferences {
		return c.Render(http.StatusBadRequest, tplMessage,
			makeMsgTpl(a.i18n.T("globals.terms.error"), "", a.i18n.T("public.invalidFeature")))
	}

	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 256 {
		return c.Render(http.StatusBadRequest, tplMessage,
			makeMsgTpl(a.i18n.T("globals.terms.error"), "", a.i18n.T("globals.messages.invalidName")))
	}
	sub.Name = req.Name
	if _, err := a.core.UpdateSubscriber(sub.ID, sub); err != nil {
		return c.Render(http.StatusInternalServerError, tplMessage, procError)
	}

	keep := make(map[string]bool, len(req.ListUUIDs))
	for _, u := range req.ListUUIDs {
		keep[u] = true
	}
	subs, err := a.core.GetSubscriptions(0, subUUID, false)
	if err != nil {
		return c.Render(http.StatusInternalServerError, tplMessage, procError)
	}
	unsub := []string{}
	for _, s := range subs {
		if s.BrandID == b.ID && s.Type != models.ListTypePrivate && !keep[s.UUID] {
			unsub = append(unsub, s.UUID)
		}
	}
	if len(unsub) > 0 {
		if err := a.core.UnsubscribeLists([]int{sub.ID}, nil, unsub); err != nil {
			return c.Render(http.StatusInternalServerError, tplMessage, procError)
		}
	}

	return c.Render(http.StatusOK, tplMessage,
		makeMsgTpl(a.i18n.T("globals.messages.done"), "", a.i18n.T("public.prefsSaved")))
}

// unsubscribeBrandLists unsubscribes the subscriber from the lists (UUIDs)
// that belong to the brand; other UUIDs are ignored.
func (a *App) unsubscribeBrandLists(brandID int, sub models.Subscriber, uuids []string) error {
	// The query casts the UUID even when it looks up by ID, so pass both.
	subs, err := a.core.GetSubscriptions(sub.ID, sub.UUID, false)
	if err != nil {
		return err
	}
	want := make(map[string]bool, len(uuids))
	for _, u := range uuids {
		want[u] = true
	}
	unsub := []string{}
	for _, s := range subs {
		if s.BrandID == brandID && want[s.UUID] {
			unsub = append(unsub, s.UUID)
		}
	}
	if len(unsub) == 0 {
		return nil
	}
	return a.core.UnsubscribeLists([]int{sub.ID}, nil, unsub)
}

// brandNotifData is notification e-mail data with the brand's logo in the
// header (HeaderLogo in base.html).
type brandNotifData struct {
	models.SubscriberExportProfile
	logo string
}

// HeaderLogoURL implements the HeaderLogo template function's interface.
func (d brandNotifData) HeaderLogoURL() string { return d.logo }

// BrandSelfExport replaces SelfExportSubscriberData on brand hosts: the
// export holds the shared profile and only the brand's subscriptions, views
// and clicks, and is e-mailed from the brand.
func (a *App) BrandSelfExport(c *echo.Context) error {
	b, ok := brands.RequestBrand(c)
	if !ok {
		return a.publicNotFound(c)
	}
	if !a.cfg.Privacy.AllowExport {
		return c.Render(http.StatusBadRequest, tplMessage,
			makeMsgTpl(a.i18n.T("globals.terms.error"), "", a.i18n.Ts("public.invalidFeature")))
	}

	data, raw, err := a.exportSubscriberData(b.ID, 0, c.Param("subUUID"), a.cfg.Privacy.Exportable, true, nil)
	if err != nil {
		a.log.Printf("error exporting subscriber data: %s", err)
		return a.publicError(c)
	}

	var msg bytes.Buffer
	if err := notifs.Tpls.ExecuteTemplate(&msg, notifs.TplSubscriberData, brandNotifData{data, a.fork.resolver.MediaURL(b, b.LogoURL)}); err != nil {
		a.log.Printf("error compiling notification template '%s': %v", notifs.TplSubscriberData, err)
		return a.publicError(c)
	}
	subject, body := notifs.GetTplSubject(a.i18n.Ts("email.data.title"), msg.Bytes())

	from := a.cfg.FromEmail
	if len(b.FromAddresses) > 0 {
		from = b.FromAddresses[0]
	}

	const fname = "data.json"
	if err := a.emailMsgr.Push(models.Message{
		From:    from,
		To:      []string{data.Email},
		Subject: subject,
		Body:    body,
		Attachments: []models.Attachment{{
			Name:    fname,
			Content: raw,
			Header:  manager.MakeAttachmentHeader(fname, "base64", "application/json"),
		}},
	}); err != nil {
		a.log.Printf("error e-mailing subscriber profile: %s", err)
		return a.publicError(c)
	}

	return c.Render(http.StatusOK, tplMessage,
		makeMsgTpl(a.i18n.T("public.dataSentTitle"), "", a.i18n.T("public.dataSent")))
}

// BrandWipe replaces WipeSubscriberData on brand hosts: the subscriber is
// removed from the brand, and deleted only if no other brand has them.
func (a *App) BrandWipe(c *echo.Context) error {
	b, ok := brands.RequestBrand(c)
	if !ok {
		return a.publicNotFound(c)
	}
	if !a.cfg.Privacy.AllowWipe {
		return c.Render(http.StatusBadRequest, tplMessage,
			makeMsgTpl(a.i18n.T("globals.terms.error"), "", a.i18n.Ts("public.invalidFeature")))
	}

	sub, err := a.core.GetSubscriber(0, c.Param("subUUID"), "")
	if err != nil {
		return a.publicNotFound(c)
	}
	if _, _, err := a.fork.subs.Remove(b.ID, []int{sub.ID}); err != nil {
		a.log.Printf("error wiping subscriber data: %s", err)
		return a.publicError(c)
	}

	return c.Render(http.StatusOK, tplMessage,
		makeMsgTpl(a.i18n.T("public.dataRemovedTitle"), "", a.i18n.T("public.dataRemoved")))
}

// linkAlias swaps a merged install's link UUID for the link it stands for
// (brands.Public.LinkAlias: its URL was already tracked here), so the links
// in e-mails that install sent keep redirecting and counting clicks.
func (a *App) linkAlias(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		uuid, err := a.fork.public.LinkAlias(c.Param("linkUUID"))
		if err != nil {
			// Upstream's lookup still finds every link that isn't an alias.
			a.log.Printf("error looking up link alias: %v", err)
			return next(c)
		}
		if uuid != "" {
			pv := append(echo.PathValues(nil), c.PathValues()...)
			for i := range pv {
				if pv[i].Name == "linkUUID" {
					pv[i].Value = uuid
				}
			}
			c.SetPathValues(pv)
		}
		return next(c)
	}
}
