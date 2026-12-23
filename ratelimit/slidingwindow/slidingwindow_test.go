package slidingwindow

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/amp-labs/amp-common/ratelimit"
	"github.com/stretchr/testify/assert"
)

// step is one action in a test case: a Reserve call, or the outcome of an earlier reservation.
type step struct {
	at time.Duration // time since the start of the case

	tokens int // tokens to reserve; zero means this step reports an outcome or reads a delay instead

	reservationIndex int  // index, among the case's Reserve calls, of the reservation to finish or read
	readsDelay       bool // read the reservation's delay instead of reporting an outcome
	status           ratelimit.Status
	retryAfter       time.Duration
}

type result struct {
	Delays     []time.Duration // the delay of each Reserve call, in order
	DelaysRead []time.Duration // the delay read by each readDelay step, in order
	Allowance  int             // the allowance after the last step
}

func reserve(at time.Duration, tokens int) step {
	return step{at: at, tokens: tokens}
}

func reportOutcome(at time.Duration, reservation int, status ratelimit.Status) step {
	return step{at: at, reservationIndex: reservation, status: status}
}

// throttleFirstCall reports the case's first reservation as throttled, with a Retry-After if it is above 0.
func throttleFirstCall(at time.Duration, retryAfter time.Duration) step {
	return step{at: at, reservationIndex: 0, status: ratelimit.Throttled, retryAfter: retryAfter}
}

// readDelay reads an earlier reservation's delay again, as a caller does after waiting.
func readDelay(at time.Duration, reservation int) step {
	return step{at: at, reservationIndex: reservation, readsDelay: true}
}

// reserveAndThrottle reserves n tokens one at a time at the start of a case, then reports each as throttled.
func reserveAndThrottle(n int) []step {
	steps := make([]step, 0, 2*n)

	// Reserve every token before any 429 comes back, so each reservation sees the full allowance.
	for range n {
		steps = append(steps, reserve(0, 1))
	}

	// Report each reservation as throttled.
	for i := range n {
		steps = append(steps, reportOutcome(0, i, ratelimit.Throttled))
	}

	return steps
}

func TestLimiter(t *testing.T) {
	t.Parallel()

	const window = 10 * time.Second

	tests := []struct {
		name  string
		limit int
		steps []step
		want  result
	}{
		{
			name:  "allows the limit at once, then waits for the oldest call to leave the window",
			limit: 3,
			steps: []step{reserve(0, 1), reserve(0, 1), reserve(0, 1), reserve(time.Second, 1)},
			want:  result{Delays: []time.Duration{0, 0, 0, 9 * time.Second}, Allowance: 3},
		},
		{
			name:  "counts over a sliding window, so calls just before a reset still count after it",
			limit: 3,
			steps: []step{
				reserve(0, 1),
				reserve(9*time.Second, 1),
				reserve(9*time.Second, 1),
				reserve(10500*time.Millisecond, 1),
				reserve(10500*time.Millisecond, 1),
			},
			want: result{Delays: []time.Duration{0, 0, 0, 0, 8500 * time.Millisecond}, Allowance: 3},
		},
		{
			name:  "waiting reservations count against later ones",
			limit: 1,
			steps: []step{reserve(0, 1), reserve(0, 1), reserve(0, 1)},
			want:  result{Delays: []time.Duration{0, window, 2 * window}, Allowance: 1},
		},
		{
			name:  "reserves several tokens at once",
			limit: 5,
			steps: []step{reserve(0, 3), reserve(time.Second, 3)},
			want:  result{Delays: []time.Duration{0, 9 * time.Second}, Allowance: 5},
		},
		{
			name:  "each 429 lowers the allowance by 20%",
			limit: 100,
			steps: []step{
				reserve(0, 1), reserve(0, 1),
				reportOutcome(0, 0, ratelimit.Throttled), reportOutcome(0, 1, ratelimit.Throttled),
			},
			want: result{Delays: []time.Duration{0, 0}, Allowance: 64},
		},
		{
			name:  "a 429 lowers a small allowance by 1, and never below 1",
			limit: 2,
			steps: []step{
				reserve(0, 1), reserve(0, 1),
				reportOutcome(0, 0, ratelimit.Throttled), reportOutcome(0, 1, ratelimit.Throttled),
			},
			want: result{Delays: []time.Duration{0, 0}, Allowance: 1},
		},
		{
			name:  "a full window without a 429 doubles the allowance, up to the limit",
			limit: 10,
			steps: slices.Concat(
				reserveAndThrottle(6), // 3
				[]step{
					reserve(10*time.Second, 1), reportOutcome(10*time.Second, 6, ratelimit.OK), // 6
					reserve(20*time.Second, 1), reportOutcome(20*time.Second, 7, ratelimit.OK), // 10
				},
			),
			want: result{Delays: []time.Duration{0, 0, 0, 0, 0, 0, 0, 0}, Allowance: 10},
		},
		{
			name:  "idle windows each double the allowance",
			limit: 10,
			steps: slices.Concat(
				reserveAndThrottle(7),              // 2
				[]step{reserve(25*time.Second, 1)}, // 4, then 8
			),
			want: result{Delays: []time.Duration{0, 0, 0, 0, 0, 0, 0, 0}, Allowance: 8},
		},
		{
			name:  "a Retry-After holds reservations made after it until it passes",
			limit: 10,
			steps: []step{
				reserve(0, 1),
				throttleFirstCall(0, 30*time.Second),
				reserve(time.Second, 1),
			},
			want: result{Delays: []time.Duration{0, 29 * time.Second}, Allowance: 8},
		},
		{
			name:  "a Retry-After also holds reservations already waiting",
			limit: 1,
			steps: []step{
				reserve(0, 1), // A, sent at once
				reserve(0, 1), // B, waits until 10s
				throttleFirstCall(2*time.Second, 30*time.Second),
				readDelay(10*time.Second, 1), // B has waited, and must wait until 32s
			},
			want: result{
				Delays:     []time.Duration{0, window},
				DelaysRead: []time.Duration{22 * time.Second},
				Allowance:  1,
			},
		},
		{
			name:  "a Retry-After holds a reservation whose slot has passed but that has not reported",
			limit: 1,
			steps: []step{
				reserve(0, 1), // A, sent at once
				reserve(0, 1), // B, may go at 10s, but is still held at 11s
				throttleFirstCall(11*time.Second, 30*time.Second),
				readDelay(11*time.Second, 1), // B moves to 41s
				reserve(11*time.Second, 1),
			},
			want: result{
				Delays:     []time.Duration{0, window, 40 * time.Second}, // the new call goes after B
				DelaysRead: []time.Duration{30 * time.Second},
				Allowance:  1,
			},
		},
		{
			name:  "a batch larger than the lowered allowance waits for an empty window",
			limit: 5,
			steps: []step{
				reserve(0, 1),
				throttleFirstCall(0, 0), // 4 per window
				reserve(0, 5),           // goes alone, once the first call leaves the window
				reserve(0, 1),           // waits until 3 of the batch leave
			},
			want: result{Delays: []time.Duration{0, window, 2 * window}, Allowance: 4},
		},
		{
			name:  "a 429 moves reservations already waiting under the lowered allowance",
			limit: 5,
			steps: []step{
				reserve(0, 1), reserve(0, 1), reserve(0, 1), reserve(0, 1), reserve(0, 1),
				reserve(0, 1), reserve(0, 1), reserve(0, 1), reserve(0, 1), reserve(0, 1),
				throttleFirstCall(time.Second, 0), // 4 per window, so the fifth waiting one moves a window later
				readDelay(time.Second, 8), readDelay(time.Second, 9),
			},
			want: result{
				Delays:     []time.Duration{0, 0, 0, 0, 0, window, window, window, window, window},
				DelaysRead: []time.Duration{9 * time.Second, 19 * time.Second},
				Allowance:  4,
			},
		},
		{
			name:  "canceling a moved reservation returns its new slot",
			limit: 1,
			steps: []step{
				reserve(0, 1),
				reserve(0, 1),
				throttleFirstCall(2*time.Second, 30*time.Second), // the second moves to 32s
				reportOutcome(3*time.Second, 1, ratelimit.Canceled),
				reserve(33*time.Second, 1), // after the pause, with no slot left at 32s
			},
			want: result{Delays: []time.Duration{0, window, 0}, Allowance: 1},
		},
		{
			name:  "a canceled reservation returns its tokens",
			limit: 1,
			steps: []step{
				reserve(0, 1), reportOutcome(time.Second, 0, ratelimit.Canceled), reserve(time.Second, 1),
			},
			want: result{Delays: []time.Duration{0, 0}, Allowance: 1},
		},
		{
			name:  "finishing a reservation twice counts once",
			limit: 2,
			steps: []step{
				reserve(0, 1), reserve(0, 1),
				reportOutcome(0, 0, ratelimit.Canceled), reportOutcome(0, 0, ratelimit.Canceled),
				reserve(time.Second, 1), reserve(time.Second, 1),
			},
			want: result{Delays: []time.Duration{0, 0, 0, 9 * time.Second}, Allowance: 2},
		},
		{
			name:  "other failures leave the allowance alone",
			limit: 10,
			steps: []step{reserve(0, 1), reportOutcome(0, 0, ratelimit.Failed)},
			want:  result{Delays: []time.Duration{0}, Allowance: 10},
		},
	}

	var waitGroup sync.WaitGroup

	for _, testCase := range tests {
		waitGroup.Go(func() {
			caseStart := time.Unix(1_700_000_000, 0)
			now := caseStart

			limiter := newLimiterWithClock(testCase.limit, window, func() time.Time { return now })

			var (
				reservations []ratelimit.Reservation
				got          result
			)

			for _, testStep := range testCase.steps {
				now = caseStart.Add(testStep.at)

				if testStep.readsDelay {
					_, delay := reservations[testStep.reservationIndex].Delay()
					got.DelaysRead = append(got.DelaysRead, delay)

					continue
				}

				if testStep.tokens == 0 {
					var params []ratelimit.ThrottleParams
					if testStep.retryAfter > 0 {
						params = append(params, ratelimit.ThrottleParams{Delay: &testStep.retryAfter})
					}

					reservations[testStep.reservationIndex].Done(testStep.status, params...)

					continue
				}

				reservation, err := limiter.Reserve(t.Context(), testStep.tokens)
				if err != nil {
					t.Errorf("%s: Reserve: %v", testCase.name, err)

					return
				}

				_, delay := reservation.Delay()

				reservations = append(reservations, reservation)
				got.Delays = append(got.Delays, delay)
			}

			got.Allowance = limiter.allowance

			assert.Equal(t, testCase.want, got, testCase.name)
		})
	}

	waitGroup.Wait()
}

func TestLimiterRejectsTokensOutsideTheLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		tokens  int
		wantErr error
	}{
		{name: "fewer than one token", tokens: 0, wantErr: ErrInvalidTokens},
		{name: "more tokens than the limit", tokens: 3, wantErr: ErrTooManyTokens},
	}

	var waitGroup sync.WaitGroup

	for _, testCase := range tests {
		waitGroup.Go(func() {
			type outcome struct {
				WantedError   bool
				NoReservation bool
			}

			reservation, err := New(2, time.Second).Reserve(t.Context(), testCase.tokens)

			got := outcome{WantedError: errors.Is(err, testCase.wantErr), NoReservation: reservation == nil}

			assert.Equal(t, outcome{WantedError: true, NoReservation: true}, got, testCase.name)
		})
	}

	waitGroup.Wait()
}
