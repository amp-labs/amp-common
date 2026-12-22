# Package: slidingwindow

A `ratelimit.Limiter` that allows `limit` tokens in any period of one window,
counted over a sliding window, and lowers the allowance while the service
answers with throttles.

## Usage

```go
// 100 calls per 10 seconds, in this process
lim := slidingwindow.New(100, 10*time.Second)

res, err := lim.Reserve(ctx, 1) // errors only for tokens < 1 or > limit; never denies
_, delay := res.Delay()         // wait this long, then read Delay again: call once it is 0

// report the outcome as with any ratelimit.Reservation
res.Done(ratelimit.Throttled, ratelimit.ThrottleParams{Delay: &retryAfter})
```

## Behaviour

- The allowance starts at `limit`
- Each `Throttled` outcome lowers it by 20%, at least 1, never below 1
- Each full window without a `Throttled` outcome doubles it, up to `limit`.
  Idle windows count, so the next `Reserve` after a quiet period doubles it once
  per window that passed
- A `Throttled` outcome with `ThrottleParams.Delay` (a Retry-After) holds every
  reservation until that time, including reservations already waiting
- A `Throttled` outcome moves every reservation still waiting to the next slot
  the lowered allowance and any Retry-After permit, in their original order.
  A reservation never moves earlier
- A reservation that has not reported an outcome is moved past a Retry-After
  when it reads `Delay`, even if its slot has passed: reaching the slot does
  not mean the call was sent, for example while another limiter holds it
- A reservation for more tokens than the lowered allowance waits until the
  window is empty and then takes it alone. More than `limit` is an error
- `Canceled` returns the reservation's tokens; `Failed` and `None` change nothing
- `Done` counts once per reservation, however often it is called

## Gotchas

- Each reserved token gets a slot: the time its call may go, which is when its
  delay ends. Slots still ahead count against later reservations, so delays
  queue up behind each other
- `Delay` reports the time left until the reservation's current slot, which a
  `Throttled` outcome can push back. A caller that has waited must read it again
  before calling, or it may call during a Retry-After
- The window slides: two bursts around a reset cannot exceed `limit` within
  any one window, unlike a bucket that refills all at once
- State is per `Limiter`. Share one instance across callers that should share
  the allowance; other processes are not counted
- A window of zero or less allows every call at once

## Testing

`slidingwindow_test.go` runs each case on its own `Limiter` with a fake clock
(`newLimiterWithClock`), listing `Reserve` calls, outcomes and later reads of a
reservation's delay, and compares the delays and the final allowance.

## Related

- `ratelimit` - the `Limiter` and `Reservation` contract this implements
