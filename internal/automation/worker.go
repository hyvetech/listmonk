// Package automation is the fork's background worker: event collection
// now; enrolment, sending and rules in later phases. It runs inside
// listmonk when automation.enabled is set.
package automation

import (
	"context"
	"log"
	"sync"
	"time"
)

// Pass is one step of a worker run. It returns how many items it handled.
type Pass struct {
	Name string
	Run  func(ctx context.Context) (int, error)
}

// Worker runs its passes in order every interval until closed. A failing
// pass is logged and the others still run.
type Worker struct {
	interval time.Duration
	passes   []Pass
	log      *log.Logger

	mu     sync.Mutex
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// DefaultInterval is used when the interval given is under a second.
const DefaultInterval = 30 * time.Second

// NewWorker returns a worker. It does nothing until Start.
func NewWorker(interval time.Duration, lg *log.Logger, passes ...Pass) *Worker {
	if interval < time.Second {
		lg.Printf("automation: interval %v is under a second; using %v", interval, DefaultInterval)
		interval = DefaultInterval
	}
	return &Worker{interval: interval, passes: passes, log: lg}
}

// Interval is how often the passes run.
func (w *Worker) Interval() time.Duration {
	return w.interval
}

// Start runs the passes now and then every interval, in a goroutine. A
// worker starts once: later calls, and calls after Close, do nothing.
func (w *Worker) Start() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		t := time.NewTicker(w.interval)
		defer t.Stop()
		for {
			w.RunOnce(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// RunOnce runs every pass once.
func (w *Worker) RunOnce(ctx context.Context) {
	for _, p := range w.passes {
		if ctx.Err() != nil {
			return
		}
		if _, err := p.Run(ctx); err != nil && ctx.Err() == nil {
			w.log.Printf("automation: %s: %v", p.Name, err)
		}
	}
}

// Close stops the worker and waits for a running pass to end (its
// transaction is rolled back if it's cut short).
// Close before Start stops the worker from ever starting.
func (w *Worker) Close() {
	w.mu.Lock()
	if w.cancel == nil {
		w.cancel = func() {}
	}
	cancel := w.cancel
	w.mu.Unlock()

	cancel()
	w.wg.Wait()
}
