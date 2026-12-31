//go:build testhooks

package docs

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

type restoreWorkReads struct{ count atomic.Int64 }

func (reads *restoreWorkReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.Contains(query.SQL, "select work.shape, work.issue_key") {
		reads.count.Add(1)
	}
	return ctx
}

func (*restoreWorkReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

//nolint:paralleltest // it installs a process-wide block schema.
func TestADecisionRestorePassReadsItsWorkOncePerServedSchema(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	issue := newRestoreIssue(t, "# Spec\n\nPlain spec.\n")
	other := issue.another(2, "# Spec\n\nAnother plain spec.\n")
	reads := &restoreWorkReads{}
	step := NewDecisionStep(storetest.TracedStore(t, issue.database, reads), catchUpCommit, nil)
	step.UseDocuments(issue.service)
	snapshot := decisionRestoreWork{service: step}
	ctx := context.Background()
	if err := snapshot.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{issue.key, other.key} {
		if _, err := step.restoreIssueSnapshot(ctx, key, &snapshot, false, false); err != nil {
			t.Fatal(err)
		}
	}
	if got := reads.count.Load(); got != 1 {
		t.Fatalf("two issues read the whole work set %d times, want once", got)
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{issue.key, other.key} {
		if _, err := step.restoreIssueSnapshot(ctx, key, &snapshot, false, false); err != nil {
			t.Fatal(err)
		}
	}
	if got := reads.count.Load(); got != 2 {
		t.Fatalf("two issues after the install read the whole work set %d times, want one refresh", got)
	}
	if readRetired(t, issue.database, issue.spec) || readRetired(t, issue.database, other.spec) {
		t.Fatal("a restore-only pass retired a spec")
	}
}
