package pcloud

import (
	"context"
	"errors"
	"io"
	"time"
)

// How long a request may go without a single byte moving in either direction.
// They bound silence, not duration: a slow transfer that still moves never ends
// because of them. Changes get longer, since pCloud may work on a large copy or
// fetch a remote URL before it answers, and giving up early leaves the outcome
// unknown.
const (
	defaultReadStall   = time.Minute
	defaultChangeStall = 10 * time.Minute
	// oauthTimeout bounds the one-shot code exchange as a whole.
	oauthTimeout = time.Minute
)

// ErrStalled replaces the bare "context canceled" of a request given up on.
var ErrStalled = errors.New("no data from pCloud for too long, gave up")

// stallGuard cancels a request once it has been silent for limit.
type stallGuard struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	timer  *time.Timer
	limit  time.Duration
}

func newStallGuard(ctx context.Context, limit time.Duration) *stallGuard {
	ctx, cancel := context.WithCancelCause(ctx)
	g := &stallGuard{ctx: ctx, cancel: cancel, limit: limit}
	g.timer = time.AfterFunc(limit, func() { cancel(ErrStalled) })
	return g
}

// stop releases the guard; the request must be finished by then.
func (g *stallGuard) stop() {
	g.timer.Stop()
	g.cancel(nil)
}

// explain returns ErrStalled if the guard is what ended the request, else err.
func (g *stallGuard) explain(err error) error {
	if err != nil && errors.Is(context.Cause(g.ctx), ErrStalled) {
		return ErrStalled
	}
	return err
}

// watch returns r with every byte read from it counting as a sign of life.
func (g *stallGuard) watch(r io.ReadCloser) io.ReadCloser { return &watchedBody{r, g} }

type watchedBody struct {
	io.ReadCloser
	guard *stallGuard
}

func (b *watchedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.guard.timer.Reset(b.guard.limit)
	}
	return n, err
}
