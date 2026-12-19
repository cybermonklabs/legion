package store

import (
	"context"
	"slices"
	"testing"
)

const writingCheckEventsCheckFaultVersion = 20261212193654

// 20261212193654 admits the outcome check_fault, a write whose checker failed while it read the
// write's text. Before it the outcome check refuses check_fault; after it a row written before is
// kept, check_fault is stored with the checker's panic in its detail, and an outcome the check does
// not name, a model reader's fail-open outcome among them, is still refused.
func TestMigrationAdmitsTheWritingCheckFaultOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if err := store.migrate(ctx, migrationsThrough(t, writingCheckEventsCheckFaultVersion-1)); err != nil {
		t.Fatalf("migrate through %d: %v", writingCheckEventsCheckFaultVersion-1, err)
	}
	fault := WritingCheckEvent{
		Route: "/api/v1/issues/{key}/comments", Method: "POST", ActorKind: "session", ActorID: "s-fault",
		Outcome: "check_fault", Detail: "the writing check panicked: a rule met text it cannot read", Reader: "alice",
	}
	if err := store.InsertWritingCheckEvent(ctx, fault); err == nil {
		t.Fatal("check_fault was stored before the migration, want the outcome check to refuse it")
	}
	if err := store.InsertWritingCheckEvent(ctx, WritingCheckEvent{
		Route: "/api/v1/issues/{key}/comments", Method: "POST", ActorKind: "session", ActorID: "s-before",
		Outcome: "clean", Reader: "alice",
	}); err != nil {
		t.Fatalf("seed a row of the schema before: %v", err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, writingCheckEventsCheckFaultVersion)); err != nil {
		t.Fatalf("migrate through %d: %v", writingCheckEventsCheckFaultVersion, err)
	}
	if err := store.InsertWritingCheckEvent(ctx, fault); err != nil {
		t.Fatalf("insert a check that failed on its write: %v", err)
	}
	rows, err := store.Pool.Query(ctx, `select actor_id, outcome, coalesce(detail, '') from writing_check_events order by id`)
	if err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var actor, outcome, detail string
		if err := rows.Scan(&actor, &outcome, &detail); err != nil {
			t.Fatalf("scan a row: %v", err)
		}
		got = append(got, actor+" "+outcome+" "+detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	want := []string{"s-before clean ", "s-fault check_fault the writing check panicked: a rule met text it cannot read"}
	if !slices.Equal(got, want) {
		t.Errorf("rows = %q, want %q", got, want)
	}
	for _, outcome := range []string{"fault", "refused", "reader_error"} {
		if err := store.InsertWritingCheckEvent(ctx, WritingCheckEvent{
			Route: "/api/v1/broadcasts", Method: "POST", ActorKind: "session", ActorID: "s-other", Outcome: outcome,
		}); err == nil {
			t.Errorf("the outcome %q was stored, want the outcome check to refuse it", outcome)
		}
	}
}
