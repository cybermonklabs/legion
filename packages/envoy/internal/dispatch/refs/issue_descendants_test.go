package refs

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
)

func TestIssueDescendantsAreFiniteInCyclesAndPast32(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'Deep child ' || n, 'CORE-' || (n - 1),
		'{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(2, 41) n order by n`); err != nil {
		t.Fatal(err)
	}
	want := make([]string, 40)
	for i := range want {
		want[i] = fmt.Sprintf("CORE-%d", i+2)
	}
	slices.Sort(want)
	check := func(t *testing.T) {
		t.Helper()
		got, err := IssueDescendants(ctx, tx, privateReader, "CORE-1")
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("distinct descendants excluding requested root: got %v, want %v", got, want)
		}
	}
	t.Run("deeper-than-32", check)
	// The create/reparent routes refuse this retained corrupt shape.
	if _, err := tx.Exec(ctx, `update issues set parent_key = 'CORE-41' where key = 'CORE-1'`); err != nil {
		t.Fatal(err)
	}
	t.Run("cycle-through-root", check)
	t.Run("short-cycle-through-root", func(t *testing.T) {
		short := prefixFixture(t)
		if _, err := short.Exec(ctx, `insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			values ('CORE-2', 'CORE', 2, 'Child', 'CORE-1', '{"kind":"user","id":"alice"}', 'A'),
			       ('CORE-3', 'CORE', 3, 'Grandchild', 'CORE-2', '{"kind":"user","id":"alice"}', 'B')`); err != nil {
			t.Fatal(err)
		}
		if _, err := short.Exec(ctx, `update issues set parent_key = 'CORE-3' where key = 'CORE-1'`); err != nil {
			t.Fatal(err)
		}
		got, err := IssueDescendants(ctx, short, privateReader, "CORE-1")
		if err != nil {
			t.Fatal(err)
		}
		wantShort := []string{"CORE-2", "CORE-3"}
		if !reflect.DeepEqual(got, wantShort) {
			t.Errorf("short cycle through root: got %v, want %v", got, wantShort)
		}
	})
}
