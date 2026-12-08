# Package: slidingwindow

A `ratelimit.Limiter` that allows `limit` tokens in any period of one window,
counted over a sliding window, and lowers the allowance while the service
answers with throttles.

## Usage

```go
// 100 calls per 10 seconds, in this process
lim := slidingwindow.New(100, 10*time.Second)

res, err := lim.Reserve(ctx, 1) // errors only for tokens < 1; never denies
_, delay := res.Delay()         // wait this long, then call without asking again

// report the outcome as with any ratelimit.Reservation
res.Done(ratelimit.Throttled, ratelimit.ThrottleParams{Delay: &retryAfter})
```

## Behaviour

- The allowance starts at `limit`
- Each `Throttled` outcome lowers it by a tenth, at least 1, never below 1
- Each full window without a `Throttled` outcome raises it by a tenth, at least
  1, up to `limit`. Idle windows count, so the next `Reserve` after a quiet
  period applies one step per window that passed
- A `Throttled` outcome with `ThrottleParams.Delay` (a Retry-After) holds every
  reservation until that time
- `Canceled` returns the reservation's tokens; `Failed` and `None` change nothing
- `Done` counts once per reservation, however often it is called

## Gotchas

- A reservation takes its tokens at the time its delay ends. Waiting
  reservations count against later ones, so delays queue up behind each other
- The window slides: two bursts around a reset cannot exceed `limit` within
  any one window, unlike a bucket that refills all at once
- State is per `Limiter`. Share one instance across callers that should share
  the allowance; other processes are not counted
- A window of zero or less allows every call at once

## Testing

`slidingwindow_test.go` runs each case on its own `Limiter` with a fake clock
(`newLimiter`), listing `Reserve` calls and outcomes, and compares the delays
and the final allowance.

## Related

- `ratelimit` - the `Limiter` and `Reservation` contract this implements
