package pgmigrate

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg"
)

// ExecIndexRebuildOutlivingCancel drops each INVALID copy a cut-off rebuild of its index left on its
// table - <index>_ccnew and <index>_ccold, either with the number Postgres appends where the name is
// taken - then rebuilds the index under its own name, as a new index. An INVALID index whose name
// only begins with the index's and goes on past the copies' suffix is no copy of it, and stays.
// IndexRebuildLeftovers reads the three copies before and none after.
func TestExecIndexRebuildDropsTheCopiesARebuildLeftAndRebuilds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, "create table things (kind text); insert into things values ('same'), ('same'); create index things_kind on things (kind)"); err != nil {
		t.Fatal(err)
	}
	before := indexState(t, ctx, conn, "things_kind")
	copies := []string{"things_kind_ccnew", "things_kind_ccnew1", "things_kind_ccold"}
	for _, name := range append(slices.Clone(copies), "things_kind_ccnew_other") {
		leaveInvalidIndex(t, ctx, conn, name, "things", "kind")
	}
	read, err := IndexRebuildLeftovers(ctx, conn, "things", "things_kind")
	if err != nil {
		t.Fatal(err)
	}
	var leftovers []string
	for _, leftover := range read {
		if leftover.Index != "things_kind" {
			t.Fatalf("IndexRebuildLeftovers read %+v, a copy of another index", leftover)
		}
		leftovers = append(leftovers, strings.TrimPrefix(leftover.Leftover, "public."))
	}
	if !slices.Equal(leftovers, copies) {
		t.Fatalf("IndexRebuildLeftovers read %v, want %v", leftovers, copies)
	}

	sent := 0
	rebuild := IndexRebuild{Name: "things_kind rebuild", Schema: "public", Table: "things", Index: "things_kind"}
	if err := (Locking{}).ExecIndexRebuildOutlivingCancel(ctx, conn, rebuild, nil, func() { sent++ }); err != nil {
		t.Fatalf("ExecIndexRebuildOutlivingCancel = %v, want nil", err)
	}
	after := indexState(t, ctx, conn, "things_kind")
	if want := (relation{OID: after.OID, Index: true, Valid: true, Table: "things"}); after != want || after.OID == before.OID {
		t.Fatalf("things_kind = %+v (was oid %d), want a new valid index on things", after, before.OID)
	}
	for _, name := range copies {
		if left := indexState(t, ctx, conn, name); left != (relation{}) {
			t.Errorf("%s = %+v after the rebuild, want it dropped", name, left)
		}
	}
	if other := indexState(t, ctx, conn, "things_kind_ccnew_other"); !other.Index || other.Valid {
		t.Errorf("things_kind_ccnew_other = %+v after the rebuild, want the INVALID index left as it was", other)
	}
	if sent != 1 {
		t.Errorf("sent was called %d times, want once, before the rebuild's statement", sent)
	}
	if read, err := IndexRebuildLeftovers(ctx, conn, "things", "things_kind"); err != nil || len(read) != 0 {
		t.Errorf("IndexRebuildLeftovers read %+v, %v after the rebuild; want none", read, err)
	}
}

// A rebuild of an index whose name, with its copy's suffix, would pass the 63 bytes Postgres keeps
// is refused before the session is touched: Postgres would shorten the copy's name, and no later
// rebuild could tell that copy for a leftover.
func TestExecIndexRebuildRefusesAnIndexWhoseCopysNameWouldBeShortened(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	long := strings.Repeat("x", maxIdentifierBytes-rebuildCopySuffix+1)
	err := (Locking{}).ExecIndexRebuildOutlivingCancel(ctx, conn, IndexRebuild{Name: "long", Table: "things", Index: long}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Fatalf("ExecIndexRebuildOutlivingCancel of a %d-byte index = %v, want a refusal", len(long), err)
	}
}
