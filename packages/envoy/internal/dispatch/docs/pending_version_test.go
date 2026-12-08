package docs

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestOnlyAPendingArtifactSkipsItsStoredVersionRead(t *testing.T) {
	t.Parallel()
	for _, pending := range []bool{false, true} {
		name := "stored"
		if pending {
			name = "pending"
		}
		t.Run(name, func(t *testing.T) {
			service, id := newTestService(t)
			trace := &storetest.StatementRecorder{}
			pool := storetest.Traced(t, service.store.Pool, trace, nil)
			ctx := t.Context()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			address := refs.DocumentAddress{RefKey: "DOC-1/new", IssueKey: "DOC-1", Project: "DOC"}
			if pending {
				id = uuid.NewString()
				ledger.RegisterPendingArtifact(id, address)
			}
			before := len(trace.Statements())
			first, err := ledger.QueueVersion(joined, id, "First version.\n", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			statements := trace.Statements()[before:]
			sent := slices.ContainsFunc(statements, func(sql string) bool {
				return strings.Contains(oneLineSQL(sql), "select coalesce(max(number), 0), now() from artifact_versions")
			})
			if sent == pending {
				t.Errorf("stored-version read sent = %t, pending = %t\n%s", sent, pending, strings.Join(statements, "\n"))
			}
			if pending {
				ledger.RegisterPendingArtifact(id, address)
			}
			second, err := ledger.QueueVersion(joined, id, "Second version.\n", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := 2 // The stored fixture already holds version 1.
			if pending {
				want = 1
			}
			if first.Number != want || second.Number != want+1 || !first.CreatedAt.Equal(second.CreatedAt) || first.CreatedAt.IsZero() {
				t.Fatalf("versions = %+v, %+v; want %d and %d at the same transaction time", first, second, want, want+1)
			}
		})
	}
}
