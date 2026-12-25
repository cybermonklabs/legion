package marks_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func keys(count int) []string {
	out := make([]string, count)
	for i := range out {
		out[i] = fmt.Sprintf("P%02d", i)
	}
	return out
}

func TestVisibilityTable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		contexts []marks.Authority
		want     native.Visibility
	}{
		{"the same list", []marks.Authority{decoded(owner, 2, "INFRA", "OPS"), decoded(owner, 2, "OPS", "INFRA")}, native.Visibility{Known: true, Projects: []string{"INFRA", "OPS"}}},
		{"an empty shared list", []marks.Authority{decoded(owner, 2), decoded(owner, 2)}, native.Visibility{Known: true, Projects: []string{}}},
		{"differing lists", []marks.Authority{decoded(owner, 2, "INFRA"), decoded(owner, 2, "OPS")}, native.Visibility{}},
		{"a list beside an empty one", []marks.Authority{decoded(owner, 2, "INFRA"), decoded(owner, 2)}, native.Visibility{}},
		{"a Void head", []marks.Authority{decoded(owner, 2, "INFRA"), marks.Void{Context: "ctx-void"}}, native.Visibility{}},
		{"an Unanswered head", []marks.Authority{decoded(owner, 2, "INFRA"), marks.Unanswered{Context: "ctx-unanswered"}}, native.Visibility{}},
		{"64 keys", []marks.Authority{decoded(owner, 2, keys(64)...)}, native.Visibility{Known: true, Projects: keys(64)}},
		{"65 keys", []marks.Authority{decoded(owner, 2, keys(65)...)}, native.Visibility{}},
		{"no matching context", []marks.Authority{decoded(other, 2, "INFRA"), decoded(owner, 3, "INFRA")}, native.Visibility{}},
		{"no context", nil, native.Visibility{}},
		{"other bindings' and owners' lists left out", []marks.Authority{decoded(owner, 2, "INFRA"), decoded(owner, 1, "OPS"), decoded(other, 2, "OPS")}, native.Visibility{Known: true, Projects: []string{"INFRA"}}},
	} {
		got := marks.Visibility(owner, 2, row.contexts)
		same(t, row.name, got, row.want)
		if got.Known {
			rec := standing(owner, 2, 3, 1)
			rec.StoredVisibility = &got
			mustEncode(t, row.name, rec)
		}
	}
}
