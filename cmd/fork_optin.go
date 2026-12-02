package main

import (
	"fmt"
	"html/template"
	"net/textproto"
	"net/url"

	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/internal/i18n"
	"github.com/knadh/listmonk/internal/notifs"
	"github.com/knadh/listmonk/models"
	"github.com/lib/pq"
)

// brandOptin is the opt-in e-mail data for one brand. HeaderLogoURL feeds
// the e-mail header (HeaderLogo in base.html), so a brand's opt-in shows
// its own logo, or none, never another brand's.
type brandOptin struct {
	subOptin
	logo   string
	footer string
}

// HeaderLogoURL implements the HeaderLogo template function's interface.
func (b brandOptin) HeaderLogoURL() string { return b.logo }

// BrandFooterHTML implements the EmailBrandFooter template function's
// interface.
func (b brandOptin) BrandFooterHTML() template.HTML { return brands.FooterHTML(b.footer) }

// makeOptinNotifyHook replaces upstream's makeOptinNotifyHook. It sends one
// opt-in e-mail per brand, each with only that brand's lists, URLs, logo
// and From address. Lists whose brand isn't loaded are not sent (the error is returned).
func (f *forkApp) makeOptinNotifyHook(unsubHeader bool, u *UrlConfig, q *models.Queries, i *i18n.I18n) func(sub models.Subscriber, listIDs []int) (int, error) {
	return func(sub models.Subscriber, listIDs []int) (int, error) {
		// Double opt-in lists among the given ones that the subscriber hasn't confirmed.
		var lists = []models.List{}
		if err := q.GetSubscriberLists.Select(&lists, sub.ID, nil, pq.Array(listIDs), nil, models.SubscriptionStatusUnconfirmed, models.ListOptinDouble); err != nil {
			lo.Printf("error fetching lists for opt-in: %s", err)
			return 0, err
		}

		var (
			sent     int
			firstErr error
		)
		for _, g := range brands.GroupListsByBrand(lists) {
			if err := f.sendOptin(sub, g, unsubHeader, u, i); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			sent += len(g)
		}

		return sent, firstErr
	}
}

// sendOptin sends the opt-in e-mail for lists that share a brand.
func (f *forkApp) sendOptin(sub models.Subscriber, lists []models.List, unsubHeader bool, u *UrlConfig, i *i18n.I18n) error {
	var (
		from string
		out  = subOptin{Subscriber: sub, Lists: lists}
	)

	// Every list has a brand. If it isn't loaded, don't send rather than
	// fall back to the install's URLs, logo and From address.
	b, ok := f.cache.ByID(lists[0].BrandID)
	if !ok {
		err := fmt.Errorf("brand %d of list %d not loaded", lists[0].BrandID, lists[0].ID)
		lo.Printf("error sending opt-in e-mail for subscriber %d (%s): %v", sub.ID, sub.UUID, err)
		return err
	}
	bu := f.resolver.BrandURLs(b)
	optinFmt, unsubFmt, manageFmt := bu.OptinURL, bu.UnsubURL, bu.ManageURL
	signer := brandSigner(u.Signer, b)
	if len(b.FromAddresses) > 0 {
		from = b.FromAddresses[0]
	}

	// As upstream's makeOptinNotifyHook: one expiry for all links, and the
	// lists in every link.
	expiry := signer.GetExpiry()
	qListIDs := url.Values{}
	for _, l := range lists {
		qListIDs.Add("l", l.UUID)
	}
	out.OptinURL = signer.Sign(fmt.Sprintf(optinFmt, sub.UUID, qListIDs.Encode()), expiry)
	out.UnsubURL = signer.Sign(fmt.Sprintf(unsubFmt, dummyUUID, sub.UUID)+"?"+qListIDs.Encode(), expiry)
	out.ManageURL = signer.Sign(fmt.Sprintf(manageFmt, dummyUUID, sub.UUID)+"&"+qListIDs.Encode(), expiry)

	data := brandOptin{subOptin: out, logo: f.resolver.MediaURL(b, b.LogoURL), footer: b.Footer}

	hdr := textproto.MIMEHeader{}
	hdr.Set(models.EmailHeaderSubscriberUUID, sub.UUID)
	if unsubHeader {
		hdr.Set("List-Unsubscribe-Post", "List-Unsubscribe=One-Click")
		hdr.Set("List-Unsubscribe", `<`+out.UnsubURL+`>`)
	}

	if err := notifs.NotifyFrom(from, []string{sub.Email}, i.T("globals.buttons.confirmSubscription"), notifs.TplSubscriberOptin, data, hdr); err != nil {
		lo.Printf("error sending opt-in e-mail for subscriber %d (%s): %s", sub.ID, sub.UUID, err)
		return err
	}

	return nil
}
