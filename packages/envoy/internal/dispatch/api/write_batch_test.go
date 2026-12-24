//go:build testhooks

package api

import (
	"regexp"
)

var xidTakingStatement = regexp.MustCompile(`(?is)\b(insert\s+into|update\s+\S+\s+set|delete\s+from)\b|\bfor\s+(no\s+key\s+)?update\b`)
