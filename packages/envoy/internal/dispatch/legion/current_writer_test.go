package legion

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestTheIntakeKeepsCurrentAndHistoryWithoutTheProjectionTrigger(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := t.Context()
	seedProject(t, db, "ALPHA")
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `drop trigger if exists legion_observations_current on legion_observations`); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	phase := Observation{IssueKey: "ALPHA-1", Field: FieldPhase, Value: json.RawMessage(`"implementing"`)}
	generation := Observation{IssueKey: phase.IssueKey, Field: FieldGeneration, Value: json.RawMessage(`1`)}
	check := func(field, want string, observed, changed time.Time, count int) {
		t.Helper()
		var value string
		var ordered, moved time.Time
		var rows int
		err := tx.QueryRow(ctx, `
			select c.value::text, c.observed_at, c.changed_at,
			       (select count(*) from legion_observations o where (o.project, o.issue_key, o.field) = (c.project, c.issue_key, c.field))
			from legion_current c join legion_observations h using (project, issue_key, field, observed_at, value)
			where c.project = 'ALPHA' and c.issue_key = 'ALPHA-1' and c.field = $1
			  and coalesce(h.changed_at, h.observed_at) = c.changed_at`, field).Scan(&value, &ordered, &moved, &rows)
		if err != nil || value != want || !ordered.Equal(observed) || !moved.Equal(changed) || rows != count {
			t.Fatalf("%s: got %s at %v, changed %v, %d history rows, error %v, want %s at %v, changed %v, %d rows", field, value, ordered, moved, rows, err, want, observed, changed, count)
		}
	}
	if n, err := recordObservations(ctx, tx, "ALPHA", at, []Observation{phase, generation}); err != nil || n != 2 {
		t.Fatalf("whole read wrote %d rows: %v", n, err)
	}
	check(FieldPhase, `"implementing"`, at, at, 1)
	earlier := at.Add(-time.Minute)
	phase.Value = json.RawMessage(`"reviewing"`)
	for _, want := range []int64{1, 0} {
		if n, err := recordEvents(ctx, tx, "ALPHA", earlier, []Observation{phase}); err != nil || n != want {
			t.Fatalf("event wrote %d rows, want %d: %v", n, want, err)
		}
	}
	check(FieldPhase, `"reviewing"`, at.Add(time.Microsecond), earlier, 2)
	if tracked, err := clearBootGenerations(ctx, tx, "ALPHA", earlier); err != nil || !tracked {
		t.Fatalf("clear generations: tracked %t, error %v", tracked, err)
	}
	check(FieldGeneration, `null`, at.Add(time.Microsecond), at.Add(time.Microsecond), 2)
	if n, err := recordObservations(ctx, tx, "ALPHA", earlier, nil); err != nil || n != 1 {
		t.Fatalf("empty snapshot wrote %d rows: %v", n, err)
	}
	check(FieldPhase, `null`, at.Add(2*time.Microsecond), earlier, 3)
}
