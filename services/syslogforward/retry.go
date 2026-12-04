package syslogforward

import (
	"math"
	"math/rand"
	"time"
)

// retryBackoff returns the wait before attempt number zero-based `attempt`
// of a failed send. The result is capped, and jitter is applied inside the
// cap so it can never extend a retry beyond the documented bound. Jitter
// prevents every target of an unreachable receiver from reconnecting in
// lock-step.
func retryBackoff(attempt int, base time.Duration) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	d := float64(base) * math.Pow(2, float64(attempt))
	capD := float64(30 * time.Second)
	if d > capD {
		d = capD
	}
	// Jitter stays within 80-100% of the (already capped) delay, so the
	// absolute maximum is the cap itself.
	spread := d * 0.2
	d -= rand.Float64() * spread //nolint:gosec
	if d < 0 {
		d = 0
	}
	return time.Duration(d)
}
