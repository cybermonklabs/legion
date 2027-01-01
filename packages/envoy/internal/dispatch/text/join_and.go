package text

import "strings"

// JoinAnd writes items as a list in words: "a", "a and b", "a, b and c". It answers "" for no item.
func JoinAnd(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}
