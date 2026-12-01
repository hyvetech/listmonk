package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/koanf/v2"
	"github.com/knadh/listmonk/internal/automation"
	"github.com/knadh/listmonk/internal/core"
	"github.com/knadh/listmonk/internal/i18n"
	"github.com/knadh/listmonk/internal/manager"
	"github.com/knadh/listmonk/internal/notifs"
	"github.com/knadh/listmonk/models"
)

// startAutomation starts the automation workers (collect, rules and enroll;
// send) if automation.enabled is on. It runs after the campaign manager starts:
// sequence e-mails go through it.
func (f *forkApp) startAutomation(db *sqlx.DB, ko *koanf.Koanf, co *core.Core, mgr *manager.Manager, in *i18n.I18n) {
	if !ko.Bool("automation.enabled") {
		lo.Printf("automation is off (automation.enabled)")
		return
	}
	if !ko.Bool("privacy.individual_tracking") {
		lo.Printf("automation: individual tracking is off, so clicks and opens can't be collected")
	}

	ctx := context.Background()
	batch := ko.Int("automation.batch_size")
	alerts := automation.NewAlerts(db, alertNotifier(in, forkAdminURL(ko)), lo)
	col := automation.NewCollector(db, batch, collectLag)
	enr := automation.NewEnroller(db, batch, lo)
	enr.Alerts = alerts
	rul := automation.NewRuleEngine(db, automation.NewActor(db, f.tags), batch, f.ruleHourCap, lo)
	rul.Alerts = alerts
	snd := automation.NewSender(db, &stepMailer{core: co, mgr: mgr, cache: map[int]cachedCampaign{}}, f.tags, batch, lo, alerts)
	for _, start := range []func(context.Context) error{col.Start, rul.Start, enr.Start, snd.Start} {
		if err := start(ctx); err != nil {
			lo.Printf("automation: %v; not starting the worker", err)
			return
		}
	}

	// Sending runs on its own: a send pass can wait out a sliding-window
	// limit, and events (a purchase stopping a sequence) must not wait
	// behind it.
	every := ko.Duration("automation.interval")
	f.sender = snd
	f.worker = automation.NewWorker(every, lo,
		automation.Pass{Name: "collect", Run: col.Run},
		automation.Pass{Name: "rules", Run: rul.Run},
		automation.Pass{Name: "enroll", Run: enr.Run},
		automation.Pass{Name: "lag", Run: func(ctx context.Context) (int, error) { return 0, alerts.CheckLag(ctx) }},
	)
	f.sendWorker = automation.NewWorker(every, lo, automation.Pass{Name: "send", Run: snd.Run})
	f.worker.Start()
	f.sendWorker.Start()
}

// alertNotifier e-mails a new automation alert to the admin addresses
// (app.notify_emails), linking to the Automations page.
func alertNotifier(in *i18n.I18n, adminURL string) automation.Notifier {
	return func(a automation.Alert) error {
		title := in.T("automation.alert." + alertKind(a.Kind))
		return notifs.NotifySystem(in.Ts("automation.alertSubject", "title", title), "fork-automation-alert", map[string]string{
			"Title":   title,
			"Message": a.Message,
			"Help":    in.T("automation.alertHelp"),
			"URL":     adminURL + "/admin/automations",
		}, nil)
	}
}

// alertKind is the i18n key part of an alert kind (sequence alerts share
// one).
func alertKind(kind string) string {
	if strings.HasPrefix(kind, "sequence:") {
		return "sequence"
	}
	return kind
}

// stepMailer sends sequence step e-mails through the campaign manager, as
// upstream's test sends do: the step's campaign, prepared once (inline
// images, attachments, compiled templates) and checked for changes at
// most every campaignTTL, rendered for one subscriber and pushed onto the
// shared message queue, after the shared sliding-window limit.
type stepMailer struct {
	core *core.Core
	mgr  *manager.Manager

	mu    sync.Mutex
	cache map[int]cachedCampaign
}

type cachedCampaign struct {
	c       *models.Campaign
	checked time.Time

	// As read: preparing the campaign rewrites its template body (inline
	// images), so changes are detected against these.
	updatedAt time.Time
	tplBody   string
}

// campaignTTL is how long a prepared step campaign is used before checking
// whether it (or its template) changed.
const campaignTTL = 30 * time.Second

// Send implements automation.Mailer.
func (m *stepMailer) Send(ctx context.Context, campID, subID int, onDone func(error)) error {
	c, err := m.campaign(campID)
	if err != nil {
		return err
	}
	sub, err := m.core.GetSubscriber(subID, "", "")
	if err != nil {
		return err
	}
	msg, err := m.mgr.NewCampaignMessage(c, sub)
	if err != nil {
		return automation.Permanent(fmt.Errorf("error rendering the e-mail: %w", err))
	}

	if err := m.mgr.WaitSlidingWindow(ctx); err != nil {
		return err
	}
	msg.OnDone = onDone
	if err := m.mgr.PushCampaignMessage(msg); err != nil {
		if manager.IsPushTimeout(err) {
			return automation.ErrBusy
		}
		return err
	}
	return nil
}

// campaign returns campaign id prepared for sending.
func (m *stepMailer) campaign(id int) (*models.Campaign, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	cached, ok := m.cache[id]
	if ok && time.Since(cached.checked) < campaignTTL {
		return cached.c, nil
	}

	fresh, err := m.core.GetCampaign(id, "", "")
	if err != nil {
		return nil, err
	}
	if ok && cached.updatedAt.Equal(fresh.UpdatedAt.Time) && cached.tplBody == fresh.TemplateBody {
		cached.checked = time.Now()
		m.cache[id] = cached
		return cached.c, nil
	}

	updatedAt, tplBody := fresh.UpdatedAt.Time, fresh.TemplateBody
	c := &fresh
	if !m.mgr.HasMessenger(c.Messenger) {
		return nil, automation.Permanent(fmt.Errorf("unknown messenger %q", c.Messenger))
	}
	if err := m.mgr.LoadInlineImages(c); err != nil {
		return nil, err
	}
	// Loaded once here, so pushes never change the shared campaign.
	if err := m.mgr.AttachMedia(c); err != nil {
		return nil, err
	}
	if err := c.CompileTemplate(m.mgr.TemplateFuncs(c)); err != nil {
		return nil, automation.Permanent(fmt.Errorf("error compiling the e-mail: %w", err))
	}
	m.cache[id] = cachedCampaign{c: c, checked: time.Now(), updatedAt: updatedAt, tplBody: tplBody}
	return c, nil
}
