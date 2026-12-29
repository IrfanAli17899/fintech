package obs

import "time"

// StartTimer starts measuring elapsed time on the monotonic clock and returns
// a function that reads it. For latency only: modules never read the wall
// clock, because stored and compared times come from the database's clock.
func StartTimer() func() time.Duration {
	start := time.Now()
	return func() time.Duration { return time.Since(start) }
}
