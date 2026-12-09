// Package slidingwindow provides a ratelimit.Limiter that allows a number of calls per window,
// counted over a sliding window, and lowers that number while the service throttles calls.
package slidingwindow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/amp-labs/amp-common/ratelimit"
)

// ErrInvalidTokens is returned by Reserve when it is asked for fewer than one token.
var ErrInvalidTokens = errors.New("tokens must be at least 1")

const (
	// adjustDivisor sets the size of each cut to the allowance: a tenth of it, and at least 1.
	adjustDivisor = 10

	// raiseMultiplier multiplies the allowance after each full window without a 429.
	raiseMultiplier = 2

	reasonWindow     = "sliding window limit"
	reasonRetryAfter = "service asked to wait"
)

// Limiter allows at most limit tokens in any period of one window, counted over a sliding window,
// so that a service that counts calls over a rolling window does not see two bursts around a reset.
//
// The allowance starts at limit. Each Throttled outcome lowers it by a tenth (at least 1, never
// below 1), and each full window without one doubles it, back up to limit.
// A Throttled outcome with a Delay, such as a Retry-After, holds every reservation until it passes.
//
// A reservation takes its tokens at the time its delay ends, so the caller makes the call after
// waiting without asking again. Calls made through other Limiters, or other processes, are not
// counted. A window of zero or less allows every call at once.
type Limiter struct {
	mut sync.Mutex

	maxLimit int
	window   time.Duration
	now      func() time.Time

	// limit is the current allowance per window.
	limit int

	// lastAdjusted is when the allowance last went down, or when it last doubled.
	lastAdjusted time.Time

	// pausedUntil is the end of the longest wait a throttled call asked for.
	pausedUntil time.Time

	// starts has the start time of every reserved token that may still be inside the window, in
	// ascending order. Times after now belong to reservations that are still waiting.
	starts []time.Time
}

var _ ratelimit.Limiter = (*Limiter)(nil)

// New returns a Limiter that allows limit tokens per window. A limit below 1 is treated as 1.
func New(limit int, window time.Duration) *Limiter {
	return newLimiter(limit, window, time.Now)
}

func newLimiter(limit int, window time.Duration, now func() time.Time) *Limiter {
	limit = max(limit, 1)

	return &Limiter{
		maxLimit:     limit,
		window:       window,
		now:          now,
		limit:        limit,
		lastAdjusted: now(),
	}
}

// Reserve takes tokens at the earliest time the allowance and any requested wait permit, and
// returns a reservation whose Delay is the time until then. It never denies a call.
func (l *Limiter) Reserve(_ context.Context, tokens int) (ratelimit.Reservation, error) { //nolint:ireturn
	if tokens < 1 {
		return nil, fmt.Errorf("%w: got %d", ErrInvalidTokens, tokens)
	}

	l.mut.Lock()
	defer l.mut.Unlock()

	now := l.now()

	l.raise(now)
	l.dropExpired(now)

	start, reason := l.nextStart(now, tokens)
	l.insert(start, tokens)

	delay := start.Sub(now)

	// The fusions that combine limiters can report an outcome more than once, and a second
	// Canceled must not return tokens that belong to another reservation.
	var once sync.Once

	return ratelimit.NewReservationBuilder().
		SetDelay(func() (string, time.Duration) {
			if delay <= 0 {
				return "", 0
			}

			return reason, delay
		}).
		SetDone(func(status ratelimit.Status, throttleParams ...ratelimit.ThrottleParams) {
			once.Do(func() {
				l.done(start, tokens, status, throttleParams)
			})
		}).
		Build(), nil
}

// done applies the outcome of a call to the allowance, or returns the tokens of a call not made.
func (l *Limiter) done(start time.Time, tokens int, status ratelimit.Status, params []ratelimit.ThrottleParams) {
	l.mut.Lock()
	defer l.mut.Unlock()

	now := l.now()

	switch status {
	case ratelimit.Canceled:
		l.remove(start, tokens)
	case ratelimit.Throttled:
		l.lower(now)

		for _, p := range params {
			if p.Delay != nil {
				l.pausedUntil = latest(l.pausedUntil, now.Add(*p.Delay))
			}
		}
	case ratelimit.OK:
		l.raise(now)
	case ratelimit.Failed, ratelimit.None:
		// A failure for another reason says nothing about the rate the service accepts.
	}
}

// lower takes a tenth (at least 1) off the allowance, and keeps it at 1 or more.
func (l *Limiter) lower(now time.Time) {
	l.limit = max(l.limit-adjustment(l.limit), 1)
	l.lastAdjusted = now
}

// raise doubles the allowance for each full window since it last changed, up to the limit given
// to New, so it recovers from a run of 429s in a few windows.
func (l *Limiter) raise(now time.Time) {
	if l.window <= 0 {
		return
	}

	for l.limit < l.maxLimit && now.Sub(l.lastAdjusted) >= l.window {
		l.limit = min(l.limit*raiseMultiplier, l.maxLimit)
		l.lastAdjusted = l.lastAdjusted.Add(l.window)
	}
}

// adjustment is the size of one cut to an allowance.
func adjustment(limit int) int {
	return max(limit/adjustDivisor, 1)
}

// dropExpired forgets the starts that are no longer inside the window ending now.
func (l *Limiter) dropExpired(now time.Time) {
	cutoff := now.Add(-l.window)

	expired := sort.Search(len(l.starts), func(i int) bool {
		return l.starts[i].After(cutoff)
	})

	l.starts = slices.Delete(l.starts, 0, expired)
}

// nextStart returns the earliest time from now at which tokens more starts keep every window at or
// under the allowance, and the reason for any wait.
//
// Reserved starts may lie in the future, so the check counts every start after the new window
// begins, including later ones. That covers every window the new starts fall into.
func (l *Limiter) nextStart(now time.Time, tokens int) (time.Time, string) {
	start := now

	// The number of other starts that may remain in a window holding the new ones.
	others := max(l.limit-tokens, 0)

	if count := len(l.starts); count > others {
		start = latest(start, l.starts[count-others-1].Add(l.window))
	}

	if l.pausedUntil.After(start) {
		return l.pausedUntil, reasonRetryAfter
	}

	return start, reasonWindow
}

// insert records tokens starts at start, keeping the starts in order.
func (l *Limiter) insert(start time.Time, tokens int) {
	index := sort.Search(len(l.starts), func(i int) bool {
		return l.starts[i].After(start)
	})

	l.starts = slices.Insert(l.starts, index, slices.Repeat([]time.Time{start}, tokens)...)
}

// remove forgets tokens starts at start, if they are still recorded.
func (l *Limiter) remove(start time.Time, tokens int) {
	first := sort.Search(len(l.starts), func(i int) bool {
		return !l.starts[i].Before(start)
	})

	end := first
	for end < len(l.starts) && end-first < tokens && l.starts[end].Equal(start) {
		end++
	}

	l.starts = slices.Delete(l.starts, first, end)
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}

	return b
}
