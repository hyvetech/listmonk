package manager

import (
	"errors"
	"html/template"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/knadh/listmonk/models"
	null "gopkg.in/volatiletech/null.v6"
)

// linkStore is a Store that only registers links.
type linkStore struct{ Store }

func (linkStore) CreateLink(url string) (string, error) { return "link-uuid:" + url, nil }

type fakeResolver struct{ urls CampaignURLs }

func (f fakeResolver) CampaignURLs(c *models.Campaign) (CampaignURLs, bool, error) {
	if c.ID == 3 {
		return CampaignURLs{}, false, errors.New("brand not loaded")
	}
	return f.urls, c.ID == 1, nil
}

func (f fakeResolver) TemplateFuncs(c *models.Campaign) template.FuncMap {
	footer := ""
	if c != nil && c.ID == 1 {
		footer = "1 Beta Way <b>"
	}
	return template.FuncMap{"BrandFooter": func() string { return footer }}
}

func newTestManager() *Manager {
	return New(Config{
		IndividualTracking: true,
		RootURL:            "http://root.test",
		UnsubURL:           "http://root.test/subscription/%s/%s",
		OptinURL:           "http://root.test/subscription/optin/%s?%s",
		MessageURL:         "http://root.test/campaign/%s/%s",
		ViewTrackURL:       "http://root.test/campaign/%s/%s/px.png",
		LinkTrackURL:       "http://root.test/link/%s/%s/%s",
		ArchiveURL:         "http://root.test/archive",
	}, linkStore{}, nil, log.New(io.Discard, "", 0))
}

func render(t *testing.T, m *Manager, c *models.Campaign) (string, string) {
	t.Helper()
	if err := c.CompileTemplate(m.TemplateFuncs(c)); err != nil {
		t.Fatal(err)
	}
	msg, err := m.NewCampaignMessage(c, models.Subscriber{UUID: "sub"})
	if err != nil {
		t.Fatal(err)
	}
	return string(msg.Body()), string(msg.AltBody())
}

const testBody = `<a href="{{ UnsubscribeURL . }}">u</a> {{ TrackView . }} ` +
	`<a href="{{ TrackLink "http://root.test/uploads/doc.pdf" . }}">d</a> ` +
	`<img src="http://root.test/uploads/a.png"> {{ MessageURL . }} {{ RootURL }} {{ ArchiveURL }} [{{ BrandFooter }}]`

func newCampaign(id int) *models.Campaign {
	return &models.Campaign{
		Base:        models.Base{ID: id},
		UUID:        "camp",
		ContentType: models.CampaignContentTypeHTML,
		Body:        testBody,
		AltBody:     null.StringFrom(`alt http://root.test/uploads/a.png`),
	}
}

func TestCampaignURLsFromResolver(t *testing.T) {
	m := newTestManager()
	m.SetResolver(fakeResolver{urls: CampaignURLs{
		RootURL:      "https://beta.test",
		UnsubURL:     "https://beta.test/subscription/%s/%s",
		OptinURL:     "https://beta.test/subscription/optin/%s?%s",
		MessageURL:   "https://beta.test/campaign/%s/%s",
		ViewTrackURL: "https://beta.test/campaign/%s/%s/px.png",
		LinkTrackURL: "https://beta.test/link/%s/%s/%s",
		ArchiveURL:   "https://beta.test/archive",
		MediaFrom:    "http://root.test/uploads/",
		MediaTo:      "https://beta.test/uploads/",
	}})

	body, alt := render(t, m, newCampaign(1))
	for _, want := range []string{
		`href="https://beta.test/subscription/camp/sub"`,
		`src="https://beta.test/campaign/camp/sub/px.png"`,
		// Linked media is registered at the brand host.
		`https://beta.test/link/link-uuid:https://beta.test/uploads/doc.pdf/camp/sub`,
		`<img src="https://beta.test/uploads/a.png">`,
		`https://beta.test/campaign/camp/sub`,
		`https://beta.test https://beta.test/archive`,
		// Escaped as plain text.
		`[1 Beta Way &lt;b&gt;]`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "root.test") {
		t.Errorf("body still has the install's root URL:\n%s", body)
	}
	if alt != "alt https://beta.test/uploads/a.png" {
		t.Errorf("alt body = %q", alt)
	}
}

func TestCampaignURLsFallback(t *testing.T) {
	m := newTestManager()
	m.SetResolver(fakeResolver{})

	// Campaign 2 has no brand: install-wide URLs, no media rewrite.
	body, _ := render(t, m, newCampaign(2))
	for _, want := range []string{
		`href="http://root.test/subscription/camp/sub"`,
		`<img src="http://root.test/uploads/a.png">`,
		`http://root.test http://root.test/archive`,
		`[]`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q:\n%s", want, body)
		}
	}

	// No resolver at all: upstream behaviour.
	m = newTestManager()
	c := newCampaign(1)
	c.Body = strings.Replace(c.Body, "[{{ BrandFooter }}]", "", 1)
	body, _ = render(t, m, c)
	if !strings.Contains(body, `href="http://root.test/subscription/camp/sub"`) {
		t.Errorf("no resolver: body = %s", body)
	}
}

func TestCampaignURLsUnresolvedFails(t *testing.T) {
	m := newTestManager()
	m.SetResolver(fakeResolver{})

	// Campaign 3 has a brand that can't be resolved: no message rather than
	// one with the install's URLs.
	c := newCampaign(3)
	if err := c.CompileTemplate(m.TemplateFuncs(c)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.NewCampaignMessage(c, models.Subscriber{UUID: "sub"}); err == nil {
		t.Error("NewCampaignMessage: want an error for an unresolved brand")
	}
}
