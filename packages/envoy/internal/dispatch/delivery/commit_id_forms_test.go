package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// upsertHeadRow stores a pull's head and, beside it, the base commit only where base and head are
// whole commit ids of one form: 40 lowercase hex digits in a SHA-1 repository, 64 in a SHA-256 one.
// A fake Queryer records the exact values the write sends; no database is opened.

type commitIDFormsAppliedRow struct{}

func (commitIDFormsAppliedRow) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("fake row: scan into %d destinations, want 1", len(dest))
	}
	applied, ok := dest[0].(*bool)
	if !ok {
		return fmt.Errorf("fake row: destination is %T, want *bool", dest[0])
	}
	*applied = true
	return nil
}

type commitIDFormsWrite struct {
	sql  string
	args []any
}

func (w *commitIDFormsWrite) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	w.sql, w.args = sql, args
	return commitIDFormsAppliedRow{}
}

func (w *commitIDFormsWrite) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("fake queryer: upsertHeadRow reads no rows")
}

func TestCommitIDFormsUpsertHeadRowBase(t *testing.T) {
	t.Parallel()
	a40, b40, c40 := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	a64, b64, c64 := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	for _, tc := range []struct {
		name, head, base, merge, wantBase string
	}{
		{name: "sha1", head: a40, base: b40, merge: c40, wantBase: b40},
		{name: "sha256", head: a64, base: b64, merge: c64, wantBase: b64},
		{name: "base 40 with head 64", head: a64, base: b40, merge: c64},
		{name: "base 64 with head 40", head: a40, base: b64, merge: c40},
		{name: "uppercase base 64", head: a64, base: strings.Repeat("B", 64), merge: c64},
		{name: "uppercase head 64", head: strings.Repeat("A", 64), base: b64, merge: c64},
		{name: "uppercase base 40", head: a40, base: strings.Repeat("B", 40), merge: c40},
		{name: "39 digits", head: strings.Repeat("a", 39), base: strings.Repeat("b", 39), merge: strings.Repeat("c", 39)},
		{name: "63 digits", head: strings.Repeat("a", 63), base: strings.Repeat("b", 63), merge: strings.Repeat("c", 63)},
		{name: "65 digits", head: strings.Repeat("a", 65), base: strings.Repeat("b", 65), merge: strings.Repeat("c", 65)},
		{name: "zero base 64", head: a64, base: strings.Repeat("0", 64), merge: c64},
		{name: "zero head 64", head: strings.Repeat("0", 64), base: b64, merge: c64},
		{name: "zero base 40", head: a40, base: strings.Repeat("0", 40), merge: c40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			write := &commitIDFormsWrite{}
			const heldRepositoryID int64 = 93
			head := PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: tc.head, HeadRef: "feature", BaseRef: "main",
				BaseSHA: tc.base, State: "merged", MergeCommitSHA: tc.merge, PullRepositoryID: 91, PullRequestID: 92,
				HeldRepositoryID: heldRepositoryID}
			applied, err := upsertHeadRow(t.Context(), write, head)
			if err != nil || !applied {
				t.Fatalf("upsertHeadRow = %t, %v; want the fake write applied", applied, err)
			}
			if write.sql != upsertHeadQuery || len(write.args) != 25 {
				t.Fatalf("upsertHeadRow sent %d values; want the full 25-argument upsertHeadQuery", len(write.args))
			}
			// $3 is head_sha, $15 merge_commit_sha and $24 base_sha.
			if write.args[2] != tc.head || write.args[14] != tc.merge || write.args[23] != tc.wantBase {
				t.Fatalf("upsertHeadRow(head %d, base %d digits) sent head %q, merge %q, base %q; want head %q, merge %q, base %q",
					len(tc.head), len(tc.base), write.args[2], write.args[14], write.args[23], tc.head, tc.merge, tc.wantBase)
			}
			if write.args[24] != heldRepositoryID {
				t.Fatalf("upsertHeadRow sent the wrong held repository ID: %v", write.args[24])
			}
		})
	}
}
