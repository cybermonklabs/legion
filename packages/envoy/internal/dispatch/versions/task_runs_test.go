package versions_test

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestTaskRunStartsForIDsConsumesIDsOnce(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		number  int
		ids     []string
		pending map[string]int
		want    map[string]int
	}{
		{
			name:    "pending starts",
			number:  4,
			ids:     []string{"review", "new", "zero", "review"},
			pending: map[string]int{"review": 1, "zero": 0, "removed": 2},
			want:    map[string]int{"review": 1, "new": 4, "zero": 4},
		},
		{
			name:    "known empty pending",
			number:  4,
			ids:     []string{"review"},
			pending: map[string]int{},
			want:    map[string]int{"review": 4},
		},
		{
			name:   "first version",
			number: 1,
			ids:    []string{"review", "review"},
			want:   map[string]int{"review": 1},
		},
		{
			name:    "first version with pending starts",
			number:  1,
			ids:     []string{"review"},
			pending: map[string]int{"review": 7},
			want:    map[string]int{"review": 7},
		},
		{
			name:   "no IDs",
			number: 4,
			want:   map[string]int{},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := maps.Clone(test.pending)
			iterations, yielded := 0, 0
			ids := func(yield func(string) bool) {
				iterations++
				if iterations != 1 {
					t.Fatal("task IDs were consumed more than once")
				}
				for _, id := range test.ids {
					yielded++
					if !yield(id) {
						return
					}
				}
			}
			starts, err := versions.TaskRunStartsForIDs(t.Context(), nil, "", test.number, ids, test.pending)
			if err != nil || starts == nil || !maps.Equal(starts, test.want) {
				t.Fatalf("starts = %v, error %v; want nonnil %v", starts, err, test.want)
			}
			if iterations != 1 || yielded != len(test.ids) {
				t.Errorf("consumed task IDs %d times, yielding %d IDs; want once and %d IDs", iterations, yielded, len(test.ids))
			}
			for id := range starts {
				starts[id] = -1
			}
			if !maps.Equal(test.pending, before) {
				t.Errorf("pending starts changed to %v, want %v", test.pending, before)
			}
		})
	}
}

func TestTaskRunStartsForIDsContinuesQueuedVersions(t *testing.T) {
	t.Parallel()
	pending := map[string]int{"review": 1}
	for _, test := range []struct {
		number int
		ids    []string
		want   map[string]int
	}{
		{2, []string{"review", "added", "review"}, map[string]int{"review": 1, "added": 2}},
		{3, nil, map[string]int{}},
		{4, []string{"review"}, map[string]int{"review": 4}},
		{5, []string{"review", "added"}, map[string]int{"review": 4, "added": 5}},
	} {
		starts, err := versions.TaskRunStartsForIDs(t.Context(), nil, "", test.number, slices.Values(test.ids), pending)
		if err != nil || starts == nil || !maps.Equal(starts, test.want) {
			t.Fatalf("queued version %d starts = %v, error %v; want nonnil %v", test.number, starts, err, test.want)
		}
		pending = starts
	}
}

func TestTaskRunStartsForIDsReadsStoredPredecessor(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storetest.Open(t)
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	for _, test := range []struct {
		name           string
		text           string
		stored         string
		schemaVersion  int
		missingVersion bool
		missingForm    bool
		fileVersion    bool
		wantReview     int
		wantStatements int
	}{
		{name: "stored starts", text: task, stored: `{"review": 1, "removed": 1}`, wantReview: 1, wantStatements: 1},
		{name: "stored zero starts", text: task, stored: `{"review": 0}`, wantReview: 3, wantStatements: 1},
		{name: "stored empty starts", text: task, stored: `{}`, wantReview: 3, wantStatements: 1},
		{name: "missing starts", text: task, wantReview: 1, wantStatements: 2},
		{name: "missing form", text: task, missingForm: true, wantReview: 1, wantStatements: 2},
		{name: "missing predecessor", missingVersion: true, wantReview: 3, wantStatements: 1},
		{name: "file predecessor", fileVersion: true, wantReview: 3, wantStatements: 1},
		{name: "unreadable schema", text: task, schemaVersion: pmdoc.SchemaVersion() + 1, wantReview: 3, wantStatements: 2},
		{name: "deleted task", text: "No tasks.\n", wantReview: 3, wantStatements: 2},
		{name: "unreadable predecessor", text: ":::unknown\nplan_task\n:::\n", wantReview: 3, wantStatements: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			document := seedDocument(t, db, "RUN", "RUN-1", 1, test.name)
			first := insertWholeVersion(t, db, document, 1, task, 1)
			if _, err := db.Pool.Exec(ctx, `update artifact_version_forms set task_run_starts = '{"review": 1}' where version_id = $1`, first); err != nil {
				t.Fatal(err)
			}
			if test.fileVersion {
				if _, err := db.Pool.Exec(ctx, `
					insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
					values ($1, 2, '\x0102', 'application/octet-stream', 2, 'abcd', '[]')`, document); err != nil {
					t.Fatal(err)
				}
			} else if !test.missingVersion {
				prior := insertWholeVersion(t, db, document, 2, test.text, max(test.schemaVersion, 1))
				if test.missingForm {
					if _, err := db.Pool.Exec(ctx, `delete from artifact_version_forms where version_id = $1`, prior); err != nil {
						t.Fatal(err)
					}
				} else if test.stored != "" {
					if _, err := db.Pool.Exec(ctx, `update artifact_version_forms set task_run_starts = $2::jsonb where version_id = $1`, prior, test.stored); err != nil {
						t.Fatal(err)
					}
				}
			}
			q := &countingQuerier{Querier: db.Pool}
			iterations := 0
			ids := func(yield func(string) bool) {
				iterations++
				if iterations != 1 {
					t.Fatal("task IDs were consumed more than once")
				}
				for _, id := range []string{"review", "new", "review"} {
					if !yield(id) {
						return
					}
				}
			}
			starts, err := versions.TaskRunStartsForIDs(ctx, q, document, 3, ids, nil)
			want := map[string]int{"review": test.wantReview, "new": 3}
			if err != nil || starts == nil || !maps.Equal(starts, want) {
				t.Fatalf("starts = %v, error %v; want nonnil %v", starts, err, want)
			}
			if iterations != 1 {
				t.Errorf("consumed task IDs %d times, want once", iterations)
			}
			if q.statements != test.wantStatements {
				t.Errorf("read predecessor/history in %d statements, want %d", q.statements, test.wantStatements)
			}
		})
	}
}

func TestTaskRunStartsForIDsReturnsReadErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storetest.Open(t)
	t.Run("predecessor read", func(t *testing.T) {
		starts, err := versions.TaskRunStartsForIDs(ctx, db.Pool, "not-a-uuid", 2, slices.Values([]string{"review"}), nil)
		if starts != nil || !store.ReadSQLState(err).Is("22P02") {
			t.Fatalf("starts = %v, error %v; want nil starts and SQLSTATE 22P02", starts, err)
		}
	})
	t.Run("legacy reconstruction", func(t *testing.T) {
		document := seedDocument(t, db, "RUN", "RUN-1", 1, "corrupt-plan")
		const task = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
		insertWholeVersion(t, db, document, 1, task, 1)
		insertWholeVersion(t, db, document, 2, task, 1)
		wrong := sha256.Sum256([]byte("wrong\n"))
		delta, err := json.Marshal([]string{task})
		if err != nil {
			t.Fatal(err)
		}
		plantDelta(t, db, document, 1, 2, string(delta), wrong[:], len(task))
		starts, err := versions.TaskRunStartsForIDs(ctx, db.Pool, document, 3, slices.Values([]string{"review"}), nil)
		if starts != nil || !store.ReadSQLState(err).Is("XX001") {
			t.Fatalf("starts = %v, error %v; want nil starts and SQLSTATE XX001", starts, err)
		}
	})
}

func TestTaskRunStartsForWriteExtractsBeforePending(t *testing.T) {
	t.Parallel()
	for _, pending := range []map[string]int{nil, {}, {"review": 1}} {
		starts, err := versions.TaskRunStartsForWrite(t.Context(), nil, "", 2, ":::unknown\nplan_task\n:::\n", pending)
		if starts != nil || !errors.Is(err, pmdoc.ErrSchema) {
			t.Errorf("pending %v: starts = %v, error %v; want nil starts and the stored-reader refusal", pending, starts, err)
		}
	}
	starts, err := versions.TaskRunStartsForWrite(t.Context(), nil, "", 2, ":::unknown\nBody.\n:::\n", nil)
	if err != nil || starts == nil || len(starts) != 0 {
		t.Errorf("without the literal spelling: starts = %v, error %v; want nonnil empty starts without parsing", starts, err)
	}
}
