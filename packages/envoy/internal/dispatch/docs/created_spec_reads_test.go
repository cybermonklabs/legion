package docs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A new artifact UUID, not a queued version of a stored document, is the proof
// that its own stored rows are absent. The stored control joins the same ledger
// and reads actual stored state; it must not receive a synthetic empty answer.
func TestOnlyACreatedSpecSkipsItsOwnStoredRows(t *testing.T) {
	t.Parallel()
	for _, fresh := range []bool{false, true} {
		name := "stored"
		if fresh {
			name = "created"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, storedID := newTestService(t)
			trace := &storetest.StatementRecorder{}
			pool := storetest.Traced(t, service.store.Pool, trace, nil)
			ctx := t.Context()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			id := storedID
			if fresh {
				id = uuid.NewString()
				ledger.RegisterPendingIssue("DOC-2")
				ledger.RegisterPendingArtifact(id, refs.DocumentAddress{RefKey: "DOC-2/spec", IssueKey: "DOC-2", Project: "DOC"})
				prepared := mustPrepareSeed(t, ":::ask{#q1}\nWhich owner?\n:::\n")
				opening, err := ledger.ReadAskOpening(joined, prepared)
				if err != nil {
					t.Fatal(err)
				}
				ledger.ReadCreatedSpecReferences(joined, prepared, opening, id, "", model.Actor{Kind: "user", ID: "alice"})
			}
			before := len(trace.Statements())
			if _, err := ciCheckRecorded(joined, tx, id, "c1"); err != nil {
				t.Fatal(err)
			}
			if _, err := readAppendGate(joined, tx, id, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := shownAskAnswers(joined, tx, id, []string{"q1"}, []askBlock{{id: "q1", question: "Which owner?"}}); err != nil {
				t.Fatal(err)
			}
			if _, err := refs.NewReader(joined, tx, model.Actor{Kind: "user", ID: "alice"}, "artifact", id, service.origins).Questions(); err != nil {
				t.Fatal(err)
			}
			statements := trace.Statements()[before:]
			for _, fragment := range []string{
				"from check_results", "from doc_updates", "from asks a where a.block_artifact_id",
				"left join artifacts a on a.id = d.id",
			} {
				sent := slices.ContainsFunc(statements, func(sql string) bool {
					return strings.Contains(strings.ToLower(oneLineSQL(sql)), fragment)
				})
				if sent == fresh {
					t.Errorf("%s sent %q = %t, want %t", name, fragment, sent, !fresh)
				}
			}
		})
	}
}
