package observability

import (
	"context"
	"sync"
	"time"

	"github.com/go-errors/errors"
)

// retryEscalation is how long a retried operation must keep failing before it is logged at Error.
const retryEscalation = 2 * time.Minute

// Retries tracks one operation that a loop retries on its next attempt: a poll, a refresh, a
// reconnect. Its failures are logged at Info, which stays out of Sentry, until the operation has
// failed on consecutive attempts for retryEscalation; that failure is logged once at Error, and Ok
// ends the streak. A one-off failure never reaches Sentry, and an outage reaches it once.
//
// Use it only where the next attempt retries the same work. One-shot work (a fill, a broadcast)
// must log at Error every time. The zero value is ready; a nil *Retries logs every failure at Error.
type Retries struct {
	// Interval is how often the loop attempts the operation; zero suits loops that run every few
	// seconds. A failure that comes more than retryEscalation+2*Interval after the previous one starts
	// a new streak, so attempts the loop skipped between two blips do not count as failing time.
	Interval time.Duration

	mu       sync.Mutex
	since    time.Time // first failure of the current streak; zero after a success
	last     time.Time // latest failure of the current streak
	failures int
	reported bool             // the streak has been logged at Error
	op       string           // message of the latest failure, repeated on the recovery line
	now      func() time.Time // nil means time.Now
}

// Fail logs a failed attempt. ctx's own cancellation is logged at V(1) and does not count.
func (r *Retries) Fail(ctx context.Context, err error, msg string, keysAndValues ...any) {
	log := Log(ctx)
	if Canceled(ctx, err) {
		log.V(1).Info(msg, append([]any{"error", err.Error()}, keysAndValues...)...)
		return
	}
	if r == nil {
		log.Error(err, msg, keysAndValues...)
		return
	}
	failures, failingFor, escalate := r.fail(msg)
	keysAndValues = append(keysAndValues, "failures", failures, "failingFor", failingFor.String())
	if escalate {
		log.Error(err, msg, keysAndValues...)
		return
	}
	log.Info(msg, append([]any{"error", err.Error()}, keysAndValues...)...)
}

// Ok records a successful attempt and ends the streak. It logs the recovery of a reported one.
func (r *Retries) Ok(ctx context.Context) {
	if r == nil {
		return
	}
	r.mu.Lock()
	reported, failures, failingFor, op := r.reported, r.failures, r.clock().Sub(r.since), r.op
	r.since, r.last, r.failures, r.reported, r.op = time.Time{}, time.Time{}, 0, false, ""
	r.mu.Unlock()
	if reported {
		Log(ctx).Info("retried operation recovered",
			"operation", op, "failures", failures, "failingFor", failingFor.String())
	}
}

// Observe records one attempt of an iteration that may mix retried reads with one-shot work: nil
// ends the streak, an error marked by Retryable is a failed attempt (Fail), and any other error is
// logged at Error (V(1) when it is ctx's cancellation) without touching the streak.
func (r *Retries) Observe(ctx context.Context, err error, msg string, keysAndValues ...any) {
	switch {
	case err == nil:
		r.Ok(ctx)
	case IsRetryable(err):
		r.Fail(ctx, err, msg, keysAndValues...)
	default:
		ErrorUnlessCanceled(ctx, err, msg, keysAndValues...)
	}
}

func (r *Retries) fail(msg string) (failures int, failingFor time.Duration, escalate bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock()
	if r.failures > 0 && now.Sub(r.last) > retryEscalation+2*r.Interval {
		r.failures, r.reported = 0, false
	}
	if r.failures == 0 {
		r.since = now
	}
	r.last, r.op = now, msg
	r.failures++
	failingFor = now.Sub(r.since)
	escalate = !r.reported && r.failures > 1 && failingFor >= retryEscalation
	r.reported = r.reported || escalate
	return r.failures, failingFor, escalate
}

func (r *Retries) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// KeyedRetries keeps a Retries for each key, for an operation repeated per target (an adapter), so
// one target's outage is neither hidden behind nor reset by another target's attempts. The zero value
// is ready.
type KeyedRetries struct {
	Interval time.Duration // passed to each key's Retries

	mu    sync.Mutex
	byKey map[string]*Retries
	now   func() time.Time // nil means time.Now; for tests
}

// For returns key's Retries, creating it on first use.
func (k *KeyedRetries) For(key string) *Retries {
	k.mu.Lock()
	defer k.mu.Unlock()
	r := k.byKey[key]
	if r == nil {
		if k.byKey == nil {
			k.byKey = make(map[string]*Retries)
		}
		r = &Retries{Interval: k.Interval, now: k.now}
		k.byKey[key] = r
	}
	return r
}

// Retryable marks err as coming from a step that its loop retries, for an iteration that mixes such
// steps with one-shot work. IsRetryable reports the mark; the error text and its chain are unchanged.
func Retryable(err error) error {
	if err == nil {
		return nil
	}
	return retryableError{err}
}

// IsRetryable reports whether err was marked by Retryable.
func IsRetryable(err error) bool {
	var retryable retryableError
	return errors.As(err, &retryable)
}

type retryableError struct{ error }

func (e retryableError) Unwrap() error { return e.error }
