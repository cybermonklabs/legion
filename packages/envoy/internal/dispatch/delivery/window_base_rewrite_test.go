package delivery

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A push moves the base as a confirmed rewrite where its event says it was forced, or where it
// creates or deletes the branch. Only a changed tip whose push names no force flag is a move the
// window cannot judge, and an ordinary push that names its flag moves no base. A flag other than
// "true" or "false", which only a malformed envelope carries, names no flag.
//
// Fails where a push that creates or deletes the branch with no force flag counts as uncertain, or
// where a flag of "unknown" counts as a flag (windowPushMovesBase reading the field as it is): that
// push then moves no base.
func TestABaseMoveIsUncertainOnlyWhereItsPushNamesNoForceFlag(t *testing.T) {
	t.Parallel()
	zero := strings.Repeat("0", 40)
	for _, row := range []struct {
		name, before, after, forced string
		moved, uncertain            bool
	}{
		{name: "a force push", before: "base", after: "base-2", forced: "true", moved: true},
		{name: "an ordinary push", before: "base", after: "base-2", forced: "false"},
		{name: "a changed tip with no force flag", before: "base", after: "base-2", moved: true, uncertain: true},
		{name: "a changed tip whose force flag is neither true nor false", before: "base", after: "base-2", forced: "unknown", moved: true, uncertain: true},
		{name: "a branch created with no force flag", before: zero, after: "base-2", moved: true},
		{name: "a branch deleted with no force flag", before: "base", after: zero, moved: true},
		{name: "a branch created by a push that says it was not forced", before: zero, after: "base-2", forced: "false", moved: true},
		{name: "a branch created by a push whose force flag is neither true nor false", before: zero, after: "base-2", forced: "unknown", moved: true},
		{name: "a branch deleted by a push whose force flag is neither true nor false", before: "base", after: zero, forced: "unknown", moved: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := map[string]string{"ref": "refs/heads/main", "before": row.before, "after": row.after}
			if row.forced != "" {
				p[contracts.GithubPushForcedField] = row.forced
			}
			_, moved := windowPushMovesBase(p)
			if uncertain := moved && windowPushMoveUncertain(p); moved != row.moved || uncertain != row.uncertain {
				t.Errorf("a push from %s to %s with force flag %q moves the base %t (uncertain %t); want %t (uncertain %t)",
					row.before, row.after, row.forced, moved, uncertain, row.moved, row.uncertain)
			}
		})
	}
}
