package acquisition

import (
	"context"
	"fmt"
	"time"
)

type startOffsetKey struct{}

// WithStartOffset attaches an initial phase-staggering delay to ctx so polling
// drivers spread their first cycle evenly across the polling period.
func WithStartOffset(ctx context.Context, offset time.Duration) context.Context {
	if offset <= 0 {
		return ctx
	}
	return context.WithValue(ctx, startOffsetKey{}, offset)
}

// StartOffsetFromContext extracts any phase-staggering delay attached by Engine.
func StartOffsetFromContext(ctx context.Context) time.Duration {
	if ctx == nil {
		return 0
	}
	if d, ok := ctx.Value(startOffsetKey{}).(time.Duration); ok && d > 0 {
		return d
	}
	return 0
}

// ComputeBackoff returns an exponential backoff duration capped at 30s (or base
// when base > 30s) so offline PLCs are not hammered every 200ms.
func ComputeBackoff(base time.Duration, consecutiveFailures int) time.Duration {
	if base <= 0 {
		base = time.Second
	}
	if consecutiveFailures <= 1 {
		return base
	}
	maxDelay := 30 * time.Second
	if base > maxDelay {
		maxDelay = base
	}
	delay := base
	for i := 1; i < consecutiveFailures && delay < maxDelay; i++ {
		delay *= 2
		if delay > maxDelay {
			return maxDelay
		}
	}
	return delay
}

// runPollLoop provides the shared polling skeleton for request/response drivers:
//   - phase-staggered initial delay
//   - exponential backoff on consecutive channel failures
//   - structured CycleMs latency reporting + per-tag QualityBad summary
func runPollLoop(
	ctx context.Context,
	channel Channel,
	minInterval time.Duration,
	tags []Tag,
	readFn func(context.Context, []Tag) ([]Sample, error),
	publish func(Sample),
	setStatus func(ChannelStatus),
) {
	interval := time.Duration(channel.PollIntervalMs) * time.Millisecond
	if minInterval <= 0 {
		minInterval = 200 * time.Millisecond
	}
	if interval < minInterval {
		interval = minInterval
	}

	if offset := StartOffsetFromContext(ctx); offset > 0 {
		timer := time.NewTimer(offset)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}

	failures := 0
	for {
		if ctx.Err() != nil {
			return
		}
		started := time.Now()
		samples, err := readFn(ctx, tags)
		if ctx.Err() != nil {
			return
		}
		wait := interval
		if err != nil {
			failures++
			wait = ComputeBackoff(interval, failures)
			setStatus(ChannelStatus{ID: channel.ID, State: "offline", Detail: err.Error()})
		} else {
			failures = 0
			bad := 0
			for _, sample := range samples {
				if sample.Quality == QualityBad {
					bad++
				}
				publish(sample)
			}
			ms := time.Since(started).Milliseconds()
			detail := fmt.Sprintf("OK %dms", ms)
			if bad > 0 {
				detail += fmt.Sprintf(", %d/%d tags bad", bad, len(samples))
			}
			setStatus(ChannelStatus{ID: channel.ID, State: "online", Detail: detail, CycleMs: &ms})
		}

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
