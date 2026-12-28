//go:build testhooks

package docs

import (
	"bytes"
	"slices"
)

func historyCarries(history []historyRow, text string) bool {
	return slices.ContainsFunc(history, func(row historyRow) bool { return bytes.Contains(row.update, []byte(text)) })
}
