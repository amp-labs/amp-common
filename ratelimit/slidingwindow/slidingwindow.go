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
	// allowanceCutDivisor sets the size of each cut to the allowance: 20% of it, and at least 1.
	allowanceCutDivisor = 5

	// allowanceGrowthFactor multiplies the allowance after each full window without a 429.
	allowanceGrowthFactor = 2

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

	// maxAllowance is the limit given to New: the most the allowance can reach.
	maxAllowance int
	window       time.Duration
	// clock returns the current time; tests pass a fake one.
	clock func() time.Time

	// allowance is how many tokens any one window may hold now: 429s lower it, quiet windows raise it.
	allowance int

	// allowanceChangedAt is when the allowance last went down, or when it last doubled.
	allowanceChangedAt time.Time

	// pausedUntil is the end of the longest wait a throttled call asked for.
	pausedUntil time.Time

	// slots has one time per reserved token: when that token's call may go. It keeps those that may
	// still be inside the window, in ascending order. Times after now belong to reservations still waiting.
	slots []time.Time

	// waitingReservations has the reservations whose slot may not have come yet, for a 429 to move.
	waitingReservations []*reservationState
}

// reservationState is one reservation: its slot (when its call may go), its tokens, and the reason
// for waiting until then.
type reservationState struct {
	slot   time.Time
	tokens int
	reason string

	// reportedOutcome is set once the reservation reports an outcome, after which it is never moved.
	reportedOutcome bool
}

var _ ratelimit.Limiter = (*Limiter)(nil)

// New returns a Limiter that allows limit tokens per window. A limit below 1 is treated as 1.
func New(limit int, window time.Duration) *Limiter {
	return newLimiterWithClock(limit, window, time.Now)
}

func newLimiterWithClock(limit int, window time.Duration, now func() time.Time) *Limiter {
	limit = max(limit, 1)

	return &Limiter{
		maxAllowance:       limit,
		window:             window,
		clock:              now,
		allowance:          limit,
		allowanceChangedAt: now(),
	}
}

// Reserve takes tokens at the earliest time the allowance and any requested wait permit, and
// returns a reservation whose Delay is the time until then. It never denies a call, but returns an
// error for fewer than 1 token or more than the limit given to New.
func (l *Limiter) Reserve(_ context.Context, tokens int) (ratelimit.Reservation, error) { //nolint:ireturn
	if tokens < 1 {
		return nil, fmt.Errorf("%w: got %d", ErrInvalidTokens, tokens)
	}

	if tokens > l.maxAllowance {
		return nil, fmt.Errorf("%w: got %d, limit %d", ErrTooManyTokens, tokens, l.maxAllowance)
	}

	l.mut.Lock()
	defer l.mut.Unlock()

	now := l.clock()

	l.doubleAllowancePerQuietWindow(now)
	l.dropSlotsOutsideWindow(now)
	l.dropReservationsNoLongerWaiting(now)

	slot, reason := l.nextAvailableSlot(now, tokens)
	l.addSlots(slot, tokens)

	reservation := &reservationState{slot: slot, tokens: tokens, reason: reason}
	if slot.After(now) {
		l.waitingReservations = append(l.waitingReservations, reservation)
	}

	// The fusions that combine limiters can report an outcome more than once, and a second
	// Canceled must not return tokens that belong to another reservation.
	var once sync.Once

	return ratelimit.NewReservationBuilder().
		SetDelay(func() (string, time.Duration) {
			return l.delayUntilSlot(reservation)
		}).
		SetDone(func(status ratelimit.Status, throttleParams ...ratelimit.ThrottleParams) {
			once.Do(func() {
				l.recordOutcome(reservation, status, throttleParams)
			})
		}).
		Build(), nil
}

// delayUntilSlot returns the time left until the reservation's slot. During a requested wait, a
// reservation that has not reported an outcome is first rescheduled after the wait, since a slot
// that has passed does not mean the call was sent: another limiter may still hold it.
func (l *Limiter) delayUntilSlot(reservation *reservationState) (string, time.Duration) {
	l.mut.Lock()
	defer l.mut.Unlock()

	now := l.clock()

	if !reservation.reportedOutcome && l.pausedUntil.After(now) && reservation.slot.Before(l.pausedUntil) {
		l.moveReservationToNextSlot(now, reservation)
	}

	delay := reservation.slot.Sub(now)
	if delay <= 0 {
		return "", 0
	}

	return reservation.reason, delay
}

// moveReservationToNextSlot books the reservation again at the next slot after the requested wait
// that the allowance permits, and adds it back to the waiting reservations for later 429s to move.
func (l *Limiter) moveReservationToNextSlot(now time.Time, reservation *reservationState) {
	l.removeSlots(reservation.slot, reservation.tokens)
	l.dropSlotsOutsideWindow(now)

	reservation.slot, reservation.reason = l.nextAvailableSlot(now, reservation.tokens)
	l.addSlots(reservation.slot, reservation.tokens)

	if !slices.Contains(l.waitingReservations, reservation) {
		l.waitingReservations = append(l.waitingReservations, reservation)
	}
}

// recordOutcome applies the outcome of a call to the allowance, or returns the tokens of a call not made.
func (l *Limiter) recordOutcome(
	reservation *reservationState, status ratelimit.Status, throttleParams []ratelimit.ThrottleParams,
) {
	l.mut.Lock()
	defer l.mut.Unlock()

	now := l.clock()

	reservation.reportedOutcome = true

	switch status {
	case ratelimit.Canceled:
		l.removeSlots(reservation.slot, reservation.tokens)
	case ratelimit.Throttled:
		l.cutAllowanceBy20Percent(now)

		for _, throttleParam := range throttleParams {
			if throttleParam.Delay != nil {
				l.pausedUntil = laterTime(l.pausedUntil, now.Add(*throttleParam.Delay))
			}
		}

		l.rescheduleWaitingReservations(now)
	case ratelimit.OK:
		l.doubleAllowancePerQuietWindow(now)
	case ratelimit.Failed, ratelimit.None:
		// A failure for another reason says nothing about the rate the service accepts.
	}
}

// rescheduleWaitingReservations moves every reservation still waiting to the next slot the lowered
// allowance and any requested wait permit, keeping their order. A reservation never moves earlier.
func (l *Limiter) rescheduleWaitingReservations(now time.Time) {
	l.dropReservationsNoLongerWaiting(now)

	// Take back the tokens of every waiting reservation, to book them again below.
	for _, reservation := range l.waitingReservations {
		l.removeSlots(reservation.slot, reservation.tokens)
	}

	slices.SortStableFunc(l.waitingReservations, func(a, b *reservationState) int {
		return a.slot.Compare(b.slot)
	})

	l.dropSlotsOutsideWindow(now)

	// Book them again in their original order, so earlier reservations get the earlier slots.
	for _, reservation := range l.waitingReservations {
		slot, reason := l.nextAvailableSlot(now, reservation.tokens)
		if slot.After(reservation.slot) {
			reservation.slot, reservation.reason = slot, reason
		}

		l.addSlots(reservation.slot, reservation.tokens)
	}
}

// dropReservationsNoLongerWaiting takes off the waiting list the reservations whose slot has come or
// that have reported an outcome, which are never moved.
func (l *Limiter) dropReservationsNoLongerWaiting(now time.Time) {
	l.waitingReservations = slices.DeleteFunc(l.waitingReservations, func(reservation *reservationState) bool {
		return reservation.reportedOutcome || !reservation.slot.After(now)
	})
}

// cutAllowanceBy20Percent takes 20% (at least 1) off the allowance, and keeps it at 1 or more.
func (l *Limiter) cutAllowanceBy20Percent(now time.Time) {
	l.allowance = max(l.allowance-twentyPercentOfAllowance(l.allowance), 1)
	l.allowanceChangedAt = now
}

// doubleAllowancePerQuietWindow doubles the allowance for each full window since it last changed, up
// to the limit given to New, so it recovers from a run of 429s in a few windows.
func (l *Limiter) doubleAllowancePerQuietWindow(now time.Time) {
	if l.window <= 0 {
		return
	}

	for l.allowance < l.maxAllowance && now.Sub(l.allowanceChangedAt) >= l.window {
		l.allowance = min(l.allowance*allowanceGrowthFactor, l.maxAllowance)
		l.allowanceChangedAt = l.allowanceChangedAt.Add(l.window)
	}
}

// twentyPercentOfAllowance is 20% of the allowance, at least 1: the size of one cut after a 429.
func twentyPercentOfAllowance(limit int) int {
	return max(limit/allowanceCutDivisor, 1)
}

// dropSlotsOutsideWindow forgets the slots that are no longer inside the window ending now.
func (l *Limiter) dropSlotsOutsideWindow(now time.Time) {
	windowStart := now.Add(-l.window)

	slotsOutsideWindow := sort.Search(len(l.slots), func(i int) bool {
		return l.slots[i].After(windowStart)
	})

	l.slots = slices.Delete(l.slots, 0, slotsOutsideWindow)
}

// nextAvailableSlot returns the earliest time from now at which `tokens` more slots keep every window at
// or under the allowance, and the reason for any wait.
//
// Reserved slots may lie in the future, so the check counts every slot after the new window
// begins, including later ones. That covers every window the new slots fall into. Tokens beyond
// the allowance leave room for no existing slot, so they wait until the window is empty.
func (l *Limiter) nextAvailableSlot(now time.Time, tokens int) (time.Time, string) {
	slot := now

	// The number of existing slots that may share a window with the new ones.
	existingSlotsAllowed := max(l.allowance-tokens, 0)

	if existingSlots := len(l.slots); existingSlots > existingSlotsAllowed {
		slot = laterTime(slot, l.slots[existingSlots-existingSlotsAllowed-1].Add(l.window))
	}

	if l.pausedUntil.After(slot) {
		return l.pausedUntil, reasonRetryAfter
	}

	return slot, reasonWindow
}

// addSlots records `tokens` slots at time slot, keeping the slots in order.
func (l *Limiter) addSlots(slot time.Time, tokens int) {
	insertAt := sort.Search(len(l.slots), func(i int) bool {
		return l.slots[i].After(slot)
	})

	l.slots = slices.Insert(l.slots, insertAt, slices.Repeat([]time.Time{slot}, tokens)...)
}

// removeSlots forgets up to `tokens` slots at time slot, if they are still recorded.
func (l *Limiter) removeSlots(slot time.Time, tokens int) {
	removeFromIndex := sort.Search(len(l.slots), func(i int) bool {
		return !l.slots[i].Before(slot)
	})

	// Cover up to `tokens` slots at that time; removeToIndex ends one past the last slot removed.
	removeToIndex := removeFromIndex
	for removeToIndex < len(l.slots) && removeToIndex-removeFromIndex < tokens && l.slots[removeToIndex].Equal(slot) {
		removeToIndex++
	}

	l.slots = slices.Delete(l.slots, removeFromIndex, removeToIndex)
}

// laterTime returns the later of two times.
func laterTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}

	return b
}
