package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runAcrossARetirement[R any](t *testing.T, database *store.Store, document, pass, waiter string, run func(context.Context, *store.Store) (R, error)) (R, error) {
	t.Helper()
	ctx := t.Context()
	application := "retirement-" + document
	call := storetest.SingleConnectionNamed(t, database, application)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, _, err := lockArtifactOwner(ctx, holder, document); err != nil {
		t.Fatalf("take the owner lock of %s: %v", document, err)
	}
	var assigned bool
	if err := holder.QueryRow(ctx, `select pg_current_xact_id_if_assigned() is not null`).Scan(&assigned); err != nil {
		t.Fatalf("read the retirement's transaction id: %v", err)
	}
	if assigned {
		t.Fatalf("the retirement holds a transaction id once it holds the owner lock of %s, before it writes: the event log's horizon would wait for it", document)
	}
	var answer R
	returned := make(chan error, 1)
	go func() {
		var err error
		answer, err = run(ctx, call)
		returned <- err
	}()
	pid := storetest.LockWaitingBackend(t, database, application, returned)
	if early, answered := storetest.WaitForQueuedBehind(t, holder, pid, returned); answered {
		t.Fatalf("%s returned (%v) before %s, on backend %d, queued behind the owner lock of %s", pass, early, waiter, pid, document)
	}
	if running := statementOf(t, database, pid); !strings.Contains(running, "as owner_lock") {
		t.Fatalf("%s, on backend %d, waits behind the owner lock of %s running %q, want the owner lock's statement", waiter, pid, document, running)
	}
	if _, err := RetireDocument(ctx, holder, events.NewBroker(), document, model.Actor{Kind: "user", ID: "alice"}, "The test retires it."); err != nil {
		t.Fatalf("retire %s while %s waits on its owner lock: %v", document, waiter, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement of %s: %v", document, err)
	}
	err = testwait.Receive(t, pass+" to return once the retirement committed", returned)
	return answer, err
}

func retireCommitted(t *testing.T, database *store.Store, document string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement of %s: %v", document, err)
	}
	defer tx.Rollback(ctx)
	if _, err := RetireDocument(ctx, tx, events.NewBroker(), document, model.Actor{Kind: "user", ID: "alice"}, "The test retires it."); err != nil {
		t.Fatalf("retire %s: %v", document, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement of %s: %v", document, err)
	}
}

type documentRows struct{ table, where string }

var (
	documentBlockRefRows = documentRows{"block_refs", `artifact_id = $1::uuid`}
	documentRefRows      = documentRows{"refs", `from_kind = 'artifact' and from_id = $1::text`}
)

var retiredDocumentRows = []documentRows{
	{"document_blocks", `artifact_id = $1::uuid`},
	documentBlockRefRows,
	{"document_block_texts", `artifact_id = $1::uuid`},
	documentRefRows,
}

func retiredDocumentFingerprints(t *testing.T, database *store.Store, document string) []string {
	t.Helper()
	fingerprints := make([]string, len(retiredDocumentRows))
	for index, rows := range retiredDocumentRows {
		fingerprints[index] = documentRowsFingerprint(t, database, rows, document)
		t.Logf("the retired document holds %s rows of %s", rowsOfFingerprint(fingerprints[index]), rows.table)
	}
	return fingerprints
}

func requireRetiredDocumentRowsStood(t *testing.T, database *store.Store, document, pass string, before []string) {
	t.Helper()
	for index, rows := range retiredDocumentRows {
		if after := documentRowsFingerprint(t, database, rows, document); after != before[index] {
			t.Errorf("%s wrote the retired document's rows of %s: it held %s rows and left %s, or rewrote one, want every row as it stood",
				pass, rows.table, rowsOfFingerprint(before[index]), rowsOfFingerprint(after))
		}
	}
}

func documentRowsFingerprint(t *testing.T, database *store.Store, rows documentRows, document string) string {
	t.Helper()
	var fingerprint string
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*)::text || '|' || coalesce(string_agg(held::text || '@' || held.xmin::text, ',' order by held::text), '')
		 from `+rows.table+` held where `+rows.where, document).Scan(&fingerprint); err != nil {
		t.Fatalf("fingerprint the rows of %s of %s: %v", rows.table, document, err)
	}
	return fingerprint
}

func rowsOfFingerprint(fingerprint string) string {
	count, _, _ := strings.Cut(fingerprint, "|")
	return count
}
