package store

import "time"

func MicrosecondCeiling(bound *time.Time) *time.Time {
	if bound == nil {
		return nil
	}
	ceiling := bound.Truncate(time.Microsecond)
	if ceiling.Before(*bound) {
		ceiling = ceiling.Add(time.Microsecond)
	}
	return &ceiling
}
