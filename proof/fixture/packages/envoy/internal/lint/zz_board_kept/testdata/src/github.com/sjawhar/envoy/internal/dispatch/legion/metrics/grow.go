package metrics

import "time"

func Grow(start time.Time) time.Duration { return time.Since(start) }
