package automation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

// Alerts are failures the owner must act on: the SMTP server refusing the
// account (authentication), throttling it (rate limits, quota), or
// refusing service (billing, suspension); a high failure rate; a sequence
// whose conditions can't be used; automation falling behind. Each kind has
// at most one open alert (repeats count on it), shown in the admin until
// dismissed, and e-mailed to the admin addresses when it opens. Ordinary
// per-recipient failures are only marked on their send.

// Alert kinds.
const (
	AlertAuth        = "smtp_auth"
	AlertThrottle    = "smtp_throttle"
	AlertBilling     = "smtp_billing"
	AlertFailureRate = "failure_rate"
	AlertLag         = "lag"
	AlertRuleCap     = "rule_cap"
	alertSequence    = "sequence:" // + ID: its conditions can't be used
)

// AlertSequence is the kind of a sequence's alert.
func AlertSequence(id int) string { return fmt.Sprintf("%s%d", alertSequence, id) }

// Failure-rate alerts: more than rateLimit of at least rateMin results in a
// rateWindow.
const (
	rateWindow = 10 * time.Minute
	rateMin    = 50
	rateLimit  = 0.2
)

// Alert is an open (or dismissed) alert.
type Alert struct {
	ID         int       `db:"id" json:"id"`
	Kind       string    `db:"kind" json:"kind"`
	Message    string    `db:"message" json:"message"`
	Count      int       `db:"count" json:"count"`
	CreatedAt  time.Time `db:"created_at" json:"created_at"`
	LastSeenAt time.Time `db:"last_seen_at" json:"last_seen_at"`
}

// Notifier e-mails a new alert to the admins.
type Notifier func(a Alert) error

// Alerts raises alerts and watches send results for them.
type Alerts struct {
	db     *sqlx.DB
	notify Notifier
	log    *log.Logger

	mu           sync.Mutex
	windowStart  time.Time
	total, fails int
	rateRaised   bool
}

// NewAlerts returns an alerter. notify may be nil.
func NewAlerts(db *sqlx.DB, notify Notifier, lg *log.Logger) *Alerts {
	return &Alerts{db: db, notify: notify, log: lg, windowStart: time.Now()}
}

// Raise opens an alert of a kind, or counts a repeat on the open one. A
// newly opened alert is e-mailed.
func (a *Alerts) Raise(ctx context.Context, kind, msg string) error {
	msg = clip(scrub(msg), 2000)
	// A kind dismissed in the last hour isn't re-opened yet: dismissing a
	// condition that persists shouldn't bring it (and its e-mail) straight
	// back.
	var recent bool
	if err := a.db.GetContext(ctx, &recent, `SELECT EXISTS (SELECT 1 FROM fork_alerts WHERE kind = $1
		AND dismissed_at > NOW() - MAKE_INTERVAL(secs => $2))`, kind, dismissCooldown.Seconds()); err != nil {
		return err
	}
	if recent {
		return nil
	}

	var out struct {
		Alert
		New bool `db:"new"`
	}
	if err := a.db.GetContext(ctx, &out, `
INSERT INTO fork_alerts (kind, message) VALUES ($1, $2)
ON CONFLICT (kind) WHERE dismissed_at IS NULL DO UPDATE
    SET count = fork_alerts.count + 1, last_seen_at = NOW()
RETURNING id, kind, message, count, created_at, last_seen_at, (xmax = 0) AS new`, kind, msg); err != nil {
		return err
	}
	if out.New {
		a.log.Printf("automation alert (%s): %s", kind, msg)
		if a.notify != nil {
			// In the background: sending mail mustn't hold up the worker.
			go func(al Alert) {
				if err := a.notify(al); err != nil {
					a.log.Printf("automation: error e-mailing alert %d: %v", al.ID, err)
				}
			}(out.Alert)
		}
	}
	return nil
}

// Result implements Alerter: it classifies a send's failure and tracks
// the failure rate.
func (a *Alerts) Result(err error) {
	ctx := context.Background()
	if kind, ok := classify(err); ok {
		if rerr := a.Raise(ctx, kind, err.Error()); rerr != nil {
			a.log.Printf("automation: error raising an alert: %v", rerr)
		}
	}

	a.mu.Lock()
	if time.Since(a.windowStart) > rateWindow {
		a.windowStart, a.total, a.fails, a.rateRaised = time.Now(), 0, 0, false
	}
	a.total++
	if err != nil {
		a.fails++
	}
	raise := !a.rateRaised && a.total >= rateMin && float64(a.fails) > rateLimit*float64(a.total)
	if raise {
		a.rateRaised = true
	}
	total, fails, since := a.total, a.fails, a.windowStart
	a.mu.Unlock()

	if raise {
		msg := fmt.Sprintf("%d of the last %d sequence e-mails failed (since %s).", fails, total, since.Format(time.RFC1123))
		if rerr := a.Raise(ctx, AlertFailureRate, msg); rerr != nil {
			a.log.Printf("automation: error raising an alert: %v", rerr)
		}
	}
}

var (
	// An SMTP reply code: followed by an enhanced status code or text, not
	// part of an address or port.
	reCode     = regexp.MustCompile(`(?:^|[\s:])([45][0-9]{2})[ -](?:[245]\.[0-9]{1,3}\.[0-9]{1,3}\b|[A-Za-z])`)
	reThrottle = regexp.MustCompile(`(?i)rate|limit|too many|throttl|quota|try again later`)
	// The sending account (not a recipient's mailbox) refused for money or
	// standing.
	reBilling = regexp.MustCompile(`(?i)billing|payment required|insufficient (credit|funds|balance)|(your|sending|the) account (is |has been )?(suspended|disabled|blocked|locked)`)
)

// dismissCooldown is how long a dismissed kind stays closed.
const dismissCooldown = time.Hour

// smtpCode is the SMTP reply code in a message ("" if none).
func smtpCode(msg string) string {
	if m := reCode.FindStringSubmatch(msg); m != nil {
		return m[1]
	}
	return ""
}

// classify returns the alert kind of a send failure: authentication
// (530, 535), throttling (421, 450, 452 with rate-limit wording, or quota
// wording), billing or suspension. Anything else is an ordinary
// per-recipient failure.
func classify(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	// Recipient addresses (which subscribers choose) are left out, so an
	// address like billing@... can't raise an alert.
	msg := scrub(err.Error())
	code := smtpCode(msg)
	lower := strings.ToLower(msg)

	switch {
	case code == "530" || code == "535" || strings.Contains(lower, "authentication failed") || strings.Contains(lower, "auth failed"):
		return AlertAuth, true
	case reBilling.MatchString(msg):
		return AlertBilling, true
	case (code == "421" || code == "450" || code == "452") && reThrottle.MatchString(msg):
		return AlertThrottle, true
	case code == "" && reThrottle.MatchString(msg) && strings.Contains(lower, "quota"):
		return AlertThrottle, true
	}
	return "", false
}

var reAddress = regexp.MustCompile(`(?:"[^"]*"|[^\s<>"'():;,]+)@[^\s<>"'():;,]+`)

// scrub replaces e-mail addresses in a message (subscribers' addresses
// echoed by the mail server) with "<address>".
func scrub(s string) string {
	return reAddress.ReplaceAllString(s, "<address>")
}

// clip cuts s to at most n bytes on a character boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// OpenAlerts returns the alerts not yet dismissed, newest first.
func OpenAlerts(ctx context.Context, db *sqlx.DB) ([]Alert, error) {
	out := []Alert{}
	err := db.SelectContext(ctx, &out, `SELECT id, kind, message, count, created_at, last_seen_at FROM fork_alerts
		WHERE dismissed_at IS NULL ORDER BY last_seen_at DESC`)
	return out, err
}

// ErrNoAlert is returned when dismissing an alert that isn't open.
var ErrNoAlert = errors.New("no such open alert")

// DismissAlert closes an open alert.
func DismissAlert(ctx context.Context, db *sqlx.DB, id int) error {
	res, err := db.ExecContext(ctx, `UPDATE fork_alerts SET dismissed_at = NOW() WHERE id = $1 AND dismissed_at IS NULL`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoAlert
	}
	return nil
}

// lagAfter is how old an unread event may get before automation is
// reported as behind.
const lagAfter = 10 * time.Minute

// CheckLag raises a lag alert if the enroller hasn't read an event older
// than lagAfter: a transaction left open anywhere in the database cluster
// (or a prepared one) holds every event behind it.
func (a *Alerts) CheckLag(ctx context.Context) error {
	var oldest sql.NullTime
	if err := a.db.GetContext(ctx, &oldest, `SELECT MIN(e.created_at) FROM subscriber_events e, fork_cursors c
		WHERE c.name = ANY($1::TEXT[]) AND (e.xid, e.id) > (c.last_xid, c.last_id) AND e.created_at < NOW() - MAKE_INTERVAL(secs => $2)`,
		pq.Array([]string{CursorEnroller, CursorRules}), lagAfter.Seconds()); err != nil {
		return err
	}
	if !oldest.Valid {
		return nil
	}
	return a.Raise(ctx, AlertLag, fmt.Sprintf("Automation hasn't processed events since %s. A long-running or abandoned database transaction is usually the cause.",
		oldest.Time.Format(time.RFC1123)))
}
