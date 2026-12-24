package store

import (
	"strconv"
	"time"
)

func StatementTimeout(d time.Duration) time.Duration {
	return time.Duration(max(d.Milliseconds(), 1)) * time.Millisecond
}

func StatementTimeoutSetting(d time.Duration) string {
	return "set local statement_timeout = " + strconv.FormatInt(StatementTimeout(d).Milliseconds(), 10)
}
