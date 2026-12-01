package manager

import (
	"context"
	"time"

	"github.com/knadh/listmonk/models"
)

// Fork: sequence sends (internal/automation) push single messages through
// the same queue as campaigns. These share the sliding-window limit between
// the two, so the limit covers everything sent, and let a sequence's step
// e-mail be prepared once for many sends.

// hasSlidingWindow reports whether a sliding-window limit is configured.
func (m *Manager) hasSlidingWindow() bool {
	return m.cfg.SlidingWindow && m.cfg.SlidingWindowRate > 0 && m.cfg.SlidingWindowDuration.Seconds() > 1
}

// waitSlidingWindow counts one message against the sliding window and,
// when the window's limit is reached, sleeps until the window ends. The
// lock is held while sleeping, so every sender (campaign pipes and
// sequences) waits out the same window. A cancelled ctx stops the wait
// (the count stays at the limit, so the next caller waits the rest).
func (m *Manager) waitSlidingWindow(ctx context.Context) error {
	m.slidingMut.Lock()
	defer m.slidingMut.Unlock()

	diff := time.Since(m.slidingStart)
	if diff >= m.cfg.SlidingWindowDuration {
		m.slidingStart = time.Now()
		m.slidingCount = 0
		diff = 0
	}

	m.slidingCount++
	if m.slidingCount < m.cfg.SlidingWindowRate {
		return nil
	}

	wait := m.cfg.SlidingWindowDuration - diff
	m.log.Printf("messages exceeded (%d) for the window (%v since %s). Sleeping for %s.",
		m.slidingCount, m.cfg.SlidingWindowDuration, m.slidingStart.Format(time.RFC822Z), wait.Round(time.Second))

	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
		return ctx.Err()
	}
	m.slidingStart = time.Now()
	m.slidingCount = 0
	return nil
}

// WaitSlidingWindow is waitSlidingWindow for messages pushed outside a
// campaign run (sequence sends), when a sliding window is configured.
func (m *Manager) WaitSlidingWindow(ctx context.Context) error {
	if !m.hasSlidingWindow() {
		return nil
	}
	return m.waitSlidingWindow(ctx)
}

// AttachMedia loads a campaign's file attachments, once: a campaign that
// is prepared once and sent many times (a sequence step) must have them
// loaded before its first push, so pushes never modify it.
func (m *Manager) AttachMedia(c *models.Campaign) error {
	return m.attachMedia(c)
}

// IsPushTimeout reports whether err is PushCampaignMessage's error for a
// queue that stayed full (the message wasn't queued; trying later works).
// Upstream returns it as a plain error, so this matches its text; a test
// pins it.
func IsPushTimeout(err error) bool {
	return err != nil && err.Error() == "message push timed out"
}
