package legiontest

import (
	"cmp"
	"maps"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

// TestTheSeedLeavesLegionCurrentAsTheIntakeWould: a seed of a history with every shape that adds
// observations turned on leaves in legion_current one row per issue and field the sampler
// recorded, holding the field's newest observation at its moment, and a changed_at that is the
// moment of the newest observation that moved the field from the value before it, null for a field
// no observation moved after its first. Every field of the history moves, so the run also records
// two fields that never move, one observed once and one observed twice with one value, and two
// fields of a row the project held before the seed: one the seed moves, whose first observation
// moves it from the held value, and one it observes again at the held value, which keeps the
// held changed_at. The answer is worked out here from the held rows and the rows build recorded,
// in time order with ties in the order they were recorded, so a statement that kept an older
// value, broke a tie of one moment the other way, set changed_at on a value no observation moved,
// or read no held row fails it.
func TestTheSeedLeavesLegionCurrentAsTheIntakeWould(t *testing.T) {
	database := storetest.Open(t)
	spec := Spec{
		Project: "LEGION", Trees: 6, Now: time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC),
		Queued: true, InBacklogOrIcebox: true, AwaitingChildren: true, Verifying: true, DeploymentStep: true,
	}
	type field struct{ issue, name string }
	type row struct {
		value    string
		observed time.Time
		changed  *time.Time
	}
	run := build(spec)
	first := run.rows.issueKeys[0]
	run.observe(first, "unmoved.once", `"once"`, spec.Now.Add(-time.Hour))
	run.observe(first, "unmoved.twice", `"twice"`, spec.Now.Add(-2*time.Hour))
	run.observe(first, "unmoved.twice", `"twice"`, spec.Now.Add(-time.Hour))
	run.observe(first, "held.moved", `"after"`, spec.Now.Add(-time.Hour))
	run.observe(first, "held.kept", `"same"`, spec.Now.Add(-time.Hour))
	recorded := run.rows
	order := make([]int, len(recorded.observeAt))
	for index := range order {
		order[index] = index
	}
	slices.SortStableFunc(order, func(a, b int) int { return recorded.observeAt[a].Compare(recorded.observeAt[b]) })
	heldAt, heldChanged := spec.Now.Add(-3*time.Hour), spec.Now.Add(-4*time.Hour)
	want := map[field]row{
		{first, "held.moved"}: {value: `"before"`, observed: heldAt, changed: &heldChanged},
		{first, "held.kept"}:  {value: `"same"`, observed: heldAt, changed: &heldChanged},
	}
	for _, index := range order {
		at := recorded.observeAt[index]
		key := field{recorded.observeIssues[index], recorded.observeFields[index]}
		value := recorded.observeValues[index]
		held, seen := want[key]
		next := row{value: value, observed: at, changed: held.changed}
		if seen && compact(held.value) != compact(value) {
			next.changed = &at
		}
		want[key] = next
	}
	if len(want) == 0 {
		t.Fatal("the history recorded no observation")
	}

	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, next_number) values ($1, $1, 'alice', $2)
	`, spec.Project, spec.IssueOffset+len(run.rows.issueKeys)+1); err != nil {
		t.Fatalf("write the project: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into legion_current (project, issue_key, field, value, observed_at, changed_at)
		values ($1, $2, 'held.moved', '"before"', $3, $4), ($1, $2, 'held.kept', '"same"', $3, $4)
	`, spec.Project, first, heldAt, heldChanged); err != nil {
		t.Fatalf("write the held rows: %v", err)
	}
	if err := run.write(t.Context(), database.Pool); err != nil {
		t.Fatalf("write the history: %v", err)
	}

	rows, err := database.Pool.Query(t.Context(), `
		select issue_key, field, value::text, observed_at, changed_at from legion_current where project = $1
	`, spec.Project)
	if err != nil {
		t.Fatalf("read legion_current: %v", err)
	}
	got := map[field]row{}
	for rows.Next() {
		var key field
		var one row
		if err := rows.Scan(&key.issue, &key.name, &one.value, &one.observed, &one.changed); err != nil {
			t.Fatalf("scan legion_current: %v", err)
		}
		got[key] = one
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read legion_current: %v", err)
	}
	if len(got) != len(want) {
		t.Errorf("legion_current holds %d rows of %s, want %d, one per issue and field the sampler recorded", len(got), spec.Project, len(want))
	}
	moved := 0
	for _, key := range slices.SortedFunc(maps.Keys(want), func(a, b field) int {
		return cmp.Or(cmp.Compare(a.issue, b.issue), cmp.Compare(a.name, b.name))
	}) {
		wanted, held := want[key], got[key]
		if wanted.changed != nil {
			moved++
		}
		if compact(held.value) != compact(wanted.value) || !held.observed.Equal(wanted.observed) || !sameMoment(held.changed, wanted.changed) {
			t.Errorf("%s/%s is %s at %s changed %v, want %s at %s changed %v",
				key.issue, key.name, held.value, held.observed, held.changed, wanted.value, wanted.observed, wanted.changed)
		}
	}
	if moved == 0 || moved == len(want) {
		t.Errorf("%d of the %d fields moved after their first observation, want some and not all: the history shows neither rule", moved, len(want))
	}
}

// compact is a JSON value's text without spaces, so the sampler's text and the text Postgres
// writes of the same jsonb compare equal.
func compact(value string) string {
	out := make([]byte, 0, len(value))
	quoted, escaped := false, false
	for index := range len(value) {
		c := value[index]
		switch {
		case escaped:
			escaped = false
		case quoted && c == '\\':
			escaped = true
		case c == '"':
			quoted = !quoted
		case !quoted && (c == ' ' || c == '\n' || c == '\t'):
			continue
		}
		out = append(out, c)
	}
	return string(out)
}

// sameMoment is whether two optional moments are both absent or the same instant.
func sameMoment(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}
