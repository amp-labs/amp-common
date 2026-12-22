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

var (
	// ErrInvalidTokens is returned by Reserve when it is asked for fewer than one token.
	ErrInvalidTokens = errors.New("tokens must be at least 1")

	// ErrTooManyTokens is returned by Reserve when it is asked for more tokens than the limit given to
	// New, which no window could ever hold.
	ErrTooManyTokens = errors.New("tokens must be at most the limit")
)

const (
	// adjustDivisor sets the size of each cut to the allowance: 20% of it, and at least 1.
	adjustDivisor = 5

	// raiseMultiplier multiplies the allowance after each full window without a 429.
	raiseMultiplier = 2

	reasonWindow     = "sliding window limit"
	reasonRetryAfter = "service asked to wait"
)

// Limiter allows at most limit tokens in any period of one window, counted over a sliding window,
// so that a service that counts calls over a rolling window does not see two bursts around a reset.
//
// The allowance starts at limit. Each Throttled outcome lowers it by 20% (at least 1, never
// below 1), and each full window without one doubles it, back up to limit.
// A Throttled outcome with a Delay, such as a Retry-After, holds every reservation until it passes.
//
// A reservation takes its tokens at the time its delay ends, so the caller makes the call after
// waiting without asking again. A Throttled outcome moves the reservations still waiting to the
// earliest times the lowered allowance and any requested wait permit, and a reservation that has not
// reported an outcome is moved past a requested wait when it reads Delay, so a caller that has waited
// must read Delay again before making the call. A reservation for more tokens than the lowered
// allowance waits for an empty window. Calls made through other Limiters, or other processes, are
// not counted. A window of zero or less allows every call at once.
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

	// waiting has the reservations that may not have started yet, for a Throttled outcome to move.
	waiting []*booking
}

// booking is the time a reservation's tokens start, and the reason for waiting until then.
type booking struct {
	start  time.Time
	tokens int
	reason string

	// finished is set once the reservation reports an outcome, after which it is never moved.
	finished bool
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
// returns a reservation whose Delay is the time until then. It never denies a call, but returns an
// error for fewer than 1 token or more than the limit given to New.
func (l *Limiter) Reserve(_ context.Context, tokens int) (ratelimit.Reservation, error) { //nolint:ireturn
	if tokens < 1 {
		return nil, fmt.Errorf("%w: got %d", ErrInvalidTokens, tokens)
	}

	if tokens > l.maxLimit {
		return nil, fmt.Errorf("%w: got %d, limit %d", ErrTooManyTokens, tokens, l.maxLimit)
	}

	l.mut.Lock()
	defer l.mut.Unlock()

	now := l.now()

	l.doubleAllowancePerQuietWindow(now)
	l.forgetCallsOutsideWindow(now)
	l.forgetStartedCalls(now)

	start, reason := l.earliestStart(now, tokens)
	l.addStarts(start, tokens)

	book := &booking{start: start, tokens: tokens, reason: reason}
	if start.After(now) {
		l.waiting = append(l.waiting, book)
	}

	// The fusions that combine limiters can report an outcome more than once, and a second
	// Canceled must not return tokens that belong to another reservation.
	var once sync.Once

	return ratelimit.NewReservationBuilder().
		SetDelay(func() (string, time.Duration) {
			return l.timeUntilStart(book)
		}).
		SetDone(func(status ratelimit.Status, throttleParams ...ratelimit.ThrottleParams) {
			once.Do(func() {
				l.recordOutcome(book, status, throttleParams)
			})
		}).
		Build(), nil
}

// timeUntilStart returns the time left until the reservation's start. During a requested wait, a
// reservation that has not reported an outcome is first rescheduled after the wait, since a start
// that has passed does not mean the call was sent: another limiter may still hold it.
func (l *Limiter) timeUntilStart(book *booking) (string, time.Duration) {
	l.mut.Lock()
	defer l.mut.Unlock()

	now := l.now()

	if !book.finished && l.pausedUntil.After(now) && book.start.Before(l.pausedUntil) {
		l.rescheduleAfterPause(now, book)
	}

	delay := book.start.Sub(now)
	if delay <= 0 {
		return "", 0
	}

	return book.reason, delay
}

// rescheduleAfterPause books the reservation again at the earliest start after the requested wait
// that the allowance permits, and adds it back to the waiting reservations for later 429s to move.
func (l *Limiter) rescheduleAfterPause(now time.Time, book *booking) {
	l.removeStarts(book.start, book.tokens)
	l.forgetCallsOutsideWindow(now)

	book.start, book.reason = l.earliestStart(now, book.tokens)
	l.addStarts(book.start, book.tokens)

	if !slices.Contains(l.waiting, book) {
		l.waiting = append(l.waiting, book)
	}
}

// recordOutcome applies the outcome of a call to the allowance, or returns the tokens of a call not made.
func (l *Limiter) recordOutcome(book *booking, status ratelimit.Status, params []ratelimit.ThrottleParams) {
	l.mut.Lock()
	defer l.mut.Unlock()

	now := l.now()

	book.finished = true

	switch status {
	case ratelimit.Canceled:
		l.removeStarts(book.start, book.tokens)
	case ratelimit.Throttled:
		l.cutAllowanceBy20Percent(now)

		for _, p := range params {
			if p.Delay != nil {
				l.pausedUntil = later(l.pausedUntil, now.Add(*p.Delay))
			}
		}

		l.rescheduleWaitingCalls(now)
	case ratelimit.OK:
		l.doubleAllowancePerQuietWindow(now)
	case ratelimit.Failed, ratelimit.None:
		// A failure for another reason says nothing about the rate the service accepts.
	}
}

// rescheduleWaitingCalls moves every reservation still waiting to the earliest start the lowered
// allowance and any requested wait permit, keeping their order. A reservation never moves earlier.
func (l *Limiter) rescheduleWaitingCalls(now time.Time) {
	l.forgetStartedCalls(now)

	// Take back the tokens of every waiting reservation, to book them again below.
	for _, book := range l.waiting {
		l.removeStarts(book.start, book.tokens)
	}

	slices.SortStableFunc(l.waiting, func(a, b *booking) int {
		return a.start.Compare(b.start)
	})

	l.forgetCallsOutsideWindow(now)

	// Book them again in their original order, so earlier reservations get the earlier starts.
	for _, book := range l.waiting {
		start, reason := l.earliestStart(now, book.tokens)
		if start.After(book.start) {
			book.start, book.reason = start, reason
		}

		l.addStarts(book.start, book.tokens)
	}
}

// forgetStartedCalls forgets the reservations that have started or finished, which are never moved.
func (l *Limiter) forgetStartedCalls(now time.Time) {
	l.waiting = slices.DeleteFunc(l.waiting, func(book *booking) bool {
		return book.finished || !book.start.After(now)
	})
}

// cutAllowanceBy20Percent takes 20% (at least 1) off the allowance, and keeps it at 1 or more.
func (l *Limiter) cutAllowanceBy20Percent(now time.Time) {
	l.limit = max(l.limit-twentyPercentOfAllowance(l.limit), 1)
	l.lastAdjusted = now
}

// doubleAllowancePerQuietWindow doubles the allowance for each full window since it last changed, up
// to the limit given to New, so it recovers from a run of 429s in a few windows.
func (l *Limiter) doubleAllowancePerQuietWindow(now time.Time) {
	if l.window <= 0 {
		return
	}

	for l.limit < l.maxLimit && now.Sub(l.lastAdjusted) >= l.window {
		l.limit = min(l.limit*raiseMultiplier, l.maxLimit)
		l.lastAdjusted = l.lastAdjusted.Add(l.window)
	}
}

// twentyPercentOfAllowance is 20% of the allowance, at least 1: the size of one cut after a 429.
func twentyPercentOfAllowance(limit int) int {
	return max(limit/adjustDivisor, 1)
}

// forgetCallsOutsideWindow forgets the starts that are no longer inside the window ending now.
func (l *Limiter) forgetCallsOutsideWindow(now time.Time) {
	cutoff := now.Add(-l.window)

	expired := sort.Search(len(l.starts), func(i int) bool {
		return l.starts[i].After(cutoff)
	})

	l.starts = slices.Delete(l.starts, 0, expired)
}

// earliestStart returns the earliest time from now at which tokens more starts keep every window at or
// under the allowance, and the reason for any wait.
//
// Reserved starts may lie in the future, so the check counts every start after the new window
// begins, including later ones. That covers every window the new starts fall into. Tokens beyond
// the allowance leave room for no other start, so they wait until the window is empty.
func (l *Limiter) earliestStart(now time.Time, tokens int) (time.Time, string) {
	start := now

	// The number of other starts that may remain in a window holding the new ones.
	others := max(l.limit-tokens, 0)

	if count := len(l.starts); count > others {
		start = later(start, l.starts[count-others-1].Add(l.window))
	}

	if l.pausedUntil.After(start) {
		return l.pausedUntil, reasonRetryAfter
	}

	return start, reasonWindow
}

// addStarts records tokens starts at start, keeping the starts in order.
func (l *Limiter) addStarts(start time.Time, tokens int) {
	index := sort.Search(len(l.starts), func(i int) bool {
		return l.starts[i].After(start)
	})

	l.starts = slices.Insert(l.starts, index, slices.Repeat([]time.Time{start}, tokens)...)
}

// removeStarts forgets tokens starts at start, if they are still recorded.
func (l *Limiter) removeStarts(start time.Time, tokens int) {
	first := sort.Search(len(l.starts), func(i int) bool {
		return !l.starts[i].Before(start)
	})

	end := first
	for end < len(l.starts) && end-first < tokens && l.starts[end].Equal(start) {
		end++
	}

	l.starts = slices.Delete(l.starts, first, end)
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}

	return b
}
