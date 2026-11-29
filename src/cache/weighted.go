package cache

import (
	"math"
	"time"
)

// weightedCount estimates the current and previous fixed-window traffic as a
// rolling window, matching the server.db rate-limit counter algorithm.
func weightedCount(count, previous int64, start, now time.Time, window time.Duration) (int, time.Time) {
	seconds := window.Seconds()
	if seconds <= 0 {
		return 0, time.Time{}
	}
	elapsed := now.Sub(start).Seconds()
	if elapsed < 0 {
		elapsed = 0
	}
	current := float64(count)
	prior := float64(previous)
	if elapsed >= seconds {
		elapsed -= seconds
		current, prior = 0, current
		if elapsed >= seconds {
			return 0, time.Time{}
		}
	}
	value := current + prior*(1-elapsed/seconds)
	return int(math.Ceil(value)), start.Add(2 * window)
}

func advanceWindow(count, previous *int64, start *time.Time, now time.Time, window time.Duration) {
	windowSeconds := int64(window / time.Second)
	if windowSeconds < 1 {
		windowSeconds = 1
	}
	if start.IsZero() {
		*start = now.UTC().Truncate(time.Second)
		return
	}
	elapsed := now.Unix() - start.Unix()
	if elapsed < windowSeconds {
		return
	}
	passed := elapsed / windowSeconds
	if passed == 1 {
		*previous = *count
	} else {
		*previous = 0
	}
	*count = 0
	*start = start.Add(time.Duration(passed*windowSeconds) * time.Second)
}
