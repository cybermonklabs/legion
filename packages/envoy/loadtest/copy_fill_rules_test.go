package main

import (
	"context"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestPrepareReadsTheFunctionsOfTheMeaningVectorsFill runs the statement of cluster.sh's prepare on the
// schema of this commit's migrations, which no fake database can hold it to.
func TestPrepareReadsTheFunctionsOfTheMeaningVectorsFill(t *testing.T) {
	t.Parallel()
	statement, err := exec.Command("bash", "-c", `source cluster/cluster.sh && printf %s "$PREPARE_FILL_RULES_SQL"`).Output()
	if err != nil || len(statement) == 0 {
		t.Fatalf("read PREPARE_FILL_RULES_SQL of cluster.sh: %q, %v", statement, err)
	}
	ctx := context.Background()
	pool := storetest.Open(t).Pool
	run := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	rules := func(state string) map[string]string {
		t.Helper()
		var line string
		if err := pool.QueryRow(ctx, string(statement)).Scan(&line); err != nil {
			t.Fatalf("read the fill's functions: %v", err)
		}
		fields := strings.Split(line, ";")
		if fields[0] != state {
			t.Fatalf("the fill reads as %q, want %q: %s", fields[0], state, line)
		}
		sums := map[string]string{}
		for _, field := range fields[1:] {
			name, sum, _ := strings.Cut(field, "=")
			if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(sum) {
				t.Fatalf("the function %q has the sum %q: %s", name, sum, line)
			}
			sums[name] = sum
		}
		return sums
	}
	const batch, owner = "meaning_vectors_fill_batch(integer)", "meaning_vectors_owner(text,text)"

	run(`update public.meaning_vectors_fill set done = false`)
	rules("open")
	run(`update public.meaning_vectors_fill set done = true`)
	before := rules("done")
	if before[batch] == "" || before[owner] == "" {
		t.Fatalf("the fill's functions are %v, want %s and %s, which it calls, among them", before, batch, owner)
	}
	run(`create function public.meaning_vectors_no_part_of_the_fill() returns integer language sql as 'select 1'`)
	run(`create or replace function public.meaning_vectors_owner(p_kind text, p_id text)
		returns table (owner_id text, project_key text, author_kind text) language sql stable as 'select p_id, p_kind, p_kind'`)
	after := rules("done")
	if after[owner] == before[owner] || after[batch] != before[batch] {
		t.Errorf("after a change of %s the functions are %v, before it %v", owner, after, before)
	}
	for name := range after {
		if before[name] == "" {
			t.Errorf("%s, which the fill does not call, is among its functions", name)
		}
	}
}

// TestAStepAtItsLimitNamesTheRowsOfItsFill runs the statement by which cluster.sh's prepare reads what a step
// at its limit does, on the tables of a fill. It asks for a table by its name, so a name that no fill creates
// is no error and reads as no rows.
func TestAStepAtItsLimitNamesTheRowsOfItsFill(t *testing.T) {
	t.Parallel()
	statement, err := exec.Command("bash", "-c", `source cluster/cluster.sh && printf %s "$PREPARE_LIMIT_SQL"`).Output()
	if err != nil || len(statement) == 0 {
		t.Fatalf("read PREPARE_LIMIT_SQL of cluster.sh: %q, %v", statement, err)
	}
	pool := storetest.Open(t).Pool
	for _, sql := range []string{copySearchFillDDL, `insert into loadtest_fills.search_items_kinds (kind, place, total, rows) values ('issue', 0, 9, 4), ('comment', 1, 9, 3)`} {
		if _, err := pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	var filled string
	if err := pool.QueryRow(t.Context(), `select coalesce(reading ->> 'filled_rows', 'none') from (`+string(statement)+`) s (reading)`).Scan(&filled); err != nil {
		t.Fatal(err)
	}
	if filled != "7" {
		t.Errorf("the statement reads the filled rows %s, want 7", filled)
	}
}
