//go:build testhooks

package storetest

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestASearchValueKeepsTheIndexUnderARowPolicy finds an issue by a key that the statement computes from another table's row. As the
// computed value itself the key is no search of the index, and as a store.SearchValue it is, in a scalar read and in an exists that
// ends in offset 0.
func TestASearchValueKeepsTheIndexUnderARowPolicy(t *testing.T) {
	t.Parallel()
	database := Open(t)
	requireJudgedProcesses(t, database.Pool)
	request := Request(t, database)
	const computed = `coalesce(asked.answer->>'issue', '')`
	for name, read := range map[string]func(value string) string{
		"a scalar read": func(value string) string {
			return `select (select found.title from issues found where found.key = ` + value + `) from asks asked`
		},
		"an exists that ends in offset 0": func(value string) string {
			return `select exists (select 1 from issues found where found.key = ` + value + ` offset 0) from asks asked`
		},
	} {
		for value, loses := range map[string]bool{computed: true, store.SearchValue(computed): false} {
			ctx, sent := WithOwnRequestStatements(store.WithViewer(t.Context(), store.Viewer{Open: true}))
			if _, err := request.Pool.Exec(ctx, read(value)); err != nil {
				t.Fatalf("send %s with %s: %v", name, value, err)
			}
			lost := slices.ContainsFunc(sent.LostIndexes(t), func(fault IndexFault) bool {
				return fault.Table == "issues" && slices.Contains(fault.Without, "key")
			})
			if lost != loses {
				t.Errorf("%s with %s loses the index of the key: %t, want %t", name, value, lost, loses)
			}
		}
	}
}
