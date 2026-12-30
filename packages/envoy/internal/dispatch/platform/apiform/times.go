package apiform

import (
	"time"
)

func TimestampPtr(value *time.Time) *string {
	if value == nil {
		return nil
	}
	text := Timestamp(*value)
	return &text
}

func Timestamp(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}
