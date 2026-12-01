package manager

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/knadh/listmonk/models"
)

// fakeMessenger fails messages to fail@x.test.
type fakeMessenger struct {
	mu   sync.Mutex
	sent []string
}

func (f *fakeMessenger) Name() string { return "email" }
func (f *fakeMessenger) Push(m models.Message) error {
	if m.To[0] == "fail@x.test" {
		return errors.New("550 mailbox unavailable")
	}
	f.mu.Lock()
	f.sent = append(f.sent, m.To[0])
	f.mu.Unlock()
	return nil
}
func (f *fakeMessenger) Flush() error { return nil }
func (f *fakeMessenger) Close() error { return nil }

// A message pushed outside a campaign run reports the messenger's result
// to OnDone.
func TestOnDone(t *testing.T) {
	m := newTestManager()
	fm := &fakeMessenger{}
	if err := m.AddMessenger(fm); err != nil {
		t.Fatal(err)
	}
	go m.worker()

	c := newCampaign(2)
	c.Messenger = "email"
	c.Body = `<p>Hi {{ .Subscriber.Email }}</p>`
	if err := c.CompileTemplate(m.TemplateFuncs(c)); err != nil {
		t.Fatal(err)
	}

	results := make(chan error, 2)
	for _, to := range []string{"ok@x.test", "fail@x.test"} {
		msg, err := m.NewCampaignMessage(c, models.Subscriber{UUID: "sub", Email: to})
		if err != nil {
			t.Fatal(err)
		}
		msg.OnDone = func(err error) { results <- err }
		if err := m.PushCampaignMessage(msg); err != nil {
			t.Fatal(err)
		}
	}

	var errs []error
	for range 2 {
		select {
		case err := <-results:
			errs = append(errs, err)
		case <-time.After(5 * time.Second):
			t.Fatal("OnDone not called")
		}
	}
	if errs[0] != nil || errs[1] == nil {
		t.Errorf("results %v, want nil then an error", errs)
	}
}

// The sliding window counts every message, and blocks the one that
// reaches the limit until the window ends.
func TestSlidingWindowShared(t *testing.T) {
	m := newTestManager()
	m.cfg.SlidingWindow = true
	m.cfg.SlidingWindowRate = 3
	m.cfg.SlidingWindowDuration = 1500 * time.Millisecond

	ctx := context.Background()
	start := time.Now()
	_ = m.WaitSlidingWindow(ctx)
	_ = m.waitSlidingWindow(ctx) // as a campaign pipe does
	if time.Since(start) > 200*time.Millisecond {
		t.Fatal("blocked under the limit")
	}

	// The third reaches the limit and waits out the window; a sender
	// arriving meanwhile (the other of pipe and sequences) waits too, and
	// then starts a new window instead of slipping through the old one.
	var wg sync.WaitGroup
	done := make([]time.Duration, 2)
	for i := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i == 1 {
				time.Sleep(100 * time.Millisecond)
			}
			_ = m.WaitSlidingWindow(ctx)
			done[i] = time.Since(start)
		}(i)
	}
	wg.Wait()
	if done[0] < time.Second || done[1] < time.Second {
		t.Errorf("waits ended after %v, want both after the window", done)
	}

	// A cancelled wait returns at once.
	m2 := newTestManager()
	m2.cfg.SlidingWindow, m2.cfg.SlidingWindowRate, m2.cfg.SlidingWindowDuration = true, 1, time.Hour
	cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	if err := m2.WaitSlidingWindow(cctx); err == nil || time.Since(t0) > time.Second {
		t.Errorf("cancelled wait: %v after %v", err, time.Since(t0))
	}

	// Off: never waits.
	m.cfg.SlidingWindow = false
	start = time.Now()
	for range 10 {
		_ = m.WaitSlidingWindow(ctx)
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Error("waited with the window off")
	}
}

// A full queue makes PushCampaignMessage fail with the error IsPushTimeout
// recognises (if upstream rewords it, this fails).
func TestIsPushTimeout(t *testing.T) {
	m := newTestManager() // no workers: the queue fills up
	c := newCampaign(2)
	c.Body = "x"
	if err := c.CompileTemplate(m.TemplateFuncs(c)); err != nil {
		t.Fatal(err)
	}
	var err error
	for range cap(m.campMsgQ) + 1 {
		msg, merr := m.NewCampaignMessage(c, models.Subscriber{UUID: "s"})
		if merr != nil {
			t.Fatal(merr)
		}
		if err = m.PushCampaignMessage(msg); err != nil {
			break
		}
	}
	if !IsPushTimeout(err) {
		t.Errorf("full queue: %v, want a push timeout", err)
	}
	if IsPushTimeout(errors.New("other")) || IsPushTimeout(nil) {
		t.Error("IsPushTimeout matched another error")
	}
}
