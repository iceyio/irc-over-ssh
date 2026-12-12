package server

import "time"

// tokenBucket implements a simple per-session token-bucket rate limiter.
// Callers must hold Server.mu.
type tokenBucket struct {
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
}

func newTokenBucket(rate float64, burst int, now time.Time) *tokenBucket {
	if burst < 1 {
		burst = 1
	}
	b := float64(burst)
	return &tokenBucket{
		rate:   rate,
		burst:  b,
		tokens: b,
		last:   now,
	}
}

func (tb *tokenBucket) allow(now time.Time) bool {
	if elapsed := now.Sub(tb.last).Seconds(); elapsed > 0 {
		tb.tokens += elapsed * tb.rate
		if tb.tokens > tb.burst {
			tb.tokens = tb.burst
		}
		tb.last = now
	}
	if tb.tokens < 1 {
		return false
	}
	tb.tokens--
	return true
}
