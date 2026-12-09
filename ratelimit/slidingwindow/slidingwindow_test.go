package slidingwindow

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/amp-labs/amp-common/ratelimit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// step is one action in a test case: a Reserve call, or the outcome of an earlier reservation.
type step struct {
	at time.Duration // time since the start of the case

	tokens int // tokens to reserve; zero means this step reports an outcome instead

	reservation int // index, among the case's Reserve calls, of the reservation to finish
	status      ratelimit.Status
	retryAfter  time.Duration
}

type result struct {
	Delays []time.Duration // the delay of each Reserve call, in order
	Limit  int             // the allowance after the last step
}

func reserve(at time.Duration, tokens int) step {
	return step{at: at, tokens: tokens}
}

func finish(at time.Duration, reservation int, status ratelimit.Status) step {
	return step{at: at, reservation: reservation, status: status}
}

// throttleAll reserves n tokens one at a time at the start of a case, then reports each as throttled.
func throttleAll(n int) []step {
	steps := make([]step, 0, 2*n)

	// Reserve every token before any 429 comes back, so each reservation sees the full allowance.
	for range n {
		steps = append(steps, reserve(0, 1))
	}

	// Report each reservation as throttled.
	for i := range n {
		steps = append(steps, finish(0, i, ratelimit.Throttled))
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
			want:  result{Delays: []time.Duration{0, 0, 0, 9 * time.Second}, Limit: 3},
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
			want: result{Delays: []time.Duration{0, 0, 0, 0, 8500 * time.Millisecond}, Limit: 3},
		},
		{
			name:  "waiting reservations count against later ones",
			limit: 1,
			steps: []step{reserve(0, 1), reserve(0, 1), reserve(0, 1)},
			want:  result{Delays: []time.Duration{0, window, 2 * window}, Limit: 1},
		},
		{
			name:  "reserves several tokens at once",
			limit: 5,
			steps: []step{reserve(0, 3), reserve(time.Second, 3)},
			want:  result{Delays: []time.Duration{0, 9 * time.Second}, Limit: 5},
		},
		{
			name:  "each 429 lowers the allowance by a tenth",
			limit: 100,
			steps: []step{
				reserve(0, 1), reserve(0, 1),
				finish(0, 0, ratelimit.Throttled), finish(0, 1, ratelimit.Throttled),
			},
			want: result{Delays: []time.Duration{0, 0}, Limit: 81},
		},
		{
			name:  "a 429 lowers a small allowance by 1, and never below 1",
			limit: 2,
			steps: []step{
				reserve(0, 1), reserve(0, 1),
				finish(0, 0, ratelimit.Throttled), finish(0, 1, ratelimit.Throttled),
			},
			want: result{Delays: []time.Duration{0, 0}, Limit: 1},
		},
		{
			name:  "a full window without a 429 doubles the allowance, up to the limit",
			limit: 10,
			steps: slices.Concat(
				throttleAll(6), // 4
				[]step{
					reserve(10*time.Second, 1), finish(10*time.Second, 6, ratelimit.OK), // 8
					reserve(20*time.Second, 1), finish(20*time.Second, 7, ratelimit.OK), // 10
				},
			),
			want: result{Delays: []time.Duration{0, 0, 0, 0, 0, 0, 0, 0}, Limit: 10},
		},
		{
			name:  "idle windows each double the allowance",
			limit: 10,
			steps: slices.Concat(
				throttleAll(8),                     // 2
				[]step{reserve(25*time.Second, 1)}, // 4, then 8
			),
			want: result{Delays: []time.Duration{0, 0, 0, 0, 0, 0, 0, 0, 0}, Limit: 8},
		},
		{
			name:  "a Retry-After holds every reservation until it passes",
			limit: 10,
			steps: []step{
				reserve(0, 1),
				{at: 0, reservation: 0, status: ratelimit.Throttled, retryAfter: 30 * time.Second},
				reserve(time.Second, 1),
			},
			want: result{Delays: []time.Duration{0, 29 * time.Second}, Limit: 9},
		},
		{
			name:  "a canceled reservation returns its tokens",
			limit: 1,
			steps: []step{
				reserve(0, 1), finish(time.Second, 0, ratelimit.Canceled), reserve(time.Second, 1),
			},
			want: result{Delays: []time.Duration{0, 0}, Limit: 1},
		},
		{
			name:  "finishing a reservation twice counts once",
			limit: 2,
			steps: []step{
				reserve(0, 1), reserve(0, 1),
				finish(0, 0, ratelimit.Canceled), finish(0, 0, ratelimit.Canceled),
				reserve(time.Second, 1), reserve(time.Second, 1),
			},
			want: result{Delays: []time.Duration{0, 0, 0, 9 * time.Second}, Limit: 2},
		},
		{
			name:  "other failures leave the allowance alone",
			limit: 10,
			steps: []step{reserve(0, 1), finish(0, 0, ratelimit.Failed)},
			want:  result{Delays: []time.Duration{0}, Limit: 10},
		},
	}

	var waitGroup sync.WaitGroup

	for _, testCase := range tests {
		waitGroup.Go(func() {
			base := time.Unix(1_700_000_000, 0)
			now := base

			lim := newLimiter(testCase.limit, window, func() time.Time { return now })

			var (
				reservations []ratelimit.Reservation
				got          result
			)

			for _, s := range testCase.steps {
				now = base.Add(s.at)

				if s.tokens == 0 {
					var params []ratelimit.ThrottleParams
					if s.retryAfter > 0 {
						params = append(params, ratelimit.ThrottleParams{Delay: &s.retryAfter})
					}

					reservations[s.reservation].Done(s.status, params...)

					continue
				}

				rsrv, err := lim.Reserve(t.Context(), s.tokens)
				if err != nil {
					t.Errorf("%s: Reserve: %v", testCase.name, err)

					return
				}

				_, delay := rsrv.Delay()

				reservations = append(reservations, rsrv)
				got.Delays = append(got.Delays, delay)
			}

			got.Limit = lim.limit

			assert.Equal(t, testCase.want, got, testCase.name)
		})
	}

	waitGroup.Wait()
}

func TestLimiterRejectsFewerThanOneToken(t *testing.T) {
	t.Parallel()

	rsrv, err := New(1, time.Second).Reserve(t.Context(), 0)

	require.ErrorIs(t, err, ErrInvalidTokens)
	assert.Nil(t, rsrv)
}
