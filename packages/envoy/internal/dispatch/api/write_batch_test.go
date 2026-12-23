//go:build testhooks

package api

import (
	"regexp"
)

// xidTakingStatement is a statement that writes, or locks a row, and so may give its transaction a
// transaction id: the first one a transaction runs opens its write phase. It is wider than
// keyed_write_guard_test.go's writeStatement, which counts a row lock as no write.
var xidTakingStatement = regexp.MustCompile(`(?is)\b(insert\s+into|update\s+\S+\s+set|delete\s+from)\b|\bfor\s+(no\s+key\s+)?update\b`)
