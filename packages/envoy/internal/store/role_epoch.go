package store

import (
	"strconv"
	"strings"
)

func parseEpochGrantID(grantID string) (epoch uint64, ok bool) {
	prefix, random, found := strings.Cut(grantID, "-")
	if !found || len(random) != 32 {
		return 0, false
	}
	for i := range len(random) {
		c := random[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return 0, false
		}
	}
	return positiveDecimal(prefix)
}

func positiveDecimal(s string) (uint64, bool) {
	if s == "" || s[0] == '0' {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 64)
	return v, err == nil
}

func formatEpochGrantID(epoch uint64, randomID string) string {
	return strconv.FormatUint(epoch, 10) + "-" + randomID
}
