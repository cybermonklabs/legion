package docs

import (
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAnAuthorizedDocumentWriteKeepsItsWorkMarkersServerOwned writes and reads the markers of a document's owed work as
// a request does, first with the rights that a request has on their tables today and then without any. The answers are the
// same, so no statement of the request itself reaches the tables.
func TestAnAuthorizedDocumentWriteKeepsItsWorkMarkersServerOwned(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{false, true} {
		t.Run(map[bool]string{false: "open tables", true: "closed tables"}[closed], func(t *testing.T) {
			t.Parallel()
			keepsWorkMarkersServerOwned(t, closed)
		})
	}
}

func keepsWorkMarkersServerOwned(t *testing.T, closed bool) {
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "A document whose work remains private.\n")
	if closed {
		if _, err := database.Pool.Exec(t.Context(), `revoke all on doc_settlements_pending, doc_compaction_owed from `+
			store.RequestRole+`, `+store.OpenRole); err != nil {
			t.Fatalf("take a request's rights on the work markers away: %v", err)
		}
	}
	requests := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"DOC"}, Open: true})
	ctx = store.WithOwnerRules(ctx, "the authorized document writer", []store.OwnerRule{store.OwnerMaintainsDocumentWork})
	tx, err := requests.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var visible bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from artifacts where id = $1)`, artifactID).Scan(&visible); err != nil || !visible {
		t.Fatalf("the writer reads its document: %t, %v", visible, err)
	}
	actor := model.Actor{Kind: "user", ID: "alice"}
	if err := markSettlementPending(ctx, tx, []string{artifactID}, &actor, true, true, &actor, true); err != nil {
		t.Fatalf("record settlement work: %v", err)
	}
	if err := (writeStatement{
		sql:  `insert into doc_compaction_owed (artifact_id) values ($1::uuid) on conflict do nothing`,
		args: []any{artifactID}, what: "owe the document a compaction", ownerRule: store.OwnerMaintainsDocumentWork,
	}).write(ctx, tx); err != nil {
		t.Fatalf("record compaction work: %v", err)
	}
	probe, _ := storetest.WithOwnRequestStatements(ctx)
	for _, table := range []string{"doc_settlements_pending", "doc_compaction_owed"} {
		err := pgx.BeginFunc(probe, tx, func(tx pgx.Tx) error {
			_, err := tx.Exec(probe, `select from `+table)
			return err
		})
		if refused := store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege); refused != closed {
			t.Fatalf("ordinary request SQL reads %s: %v, want it refused: %t", table, err, closed)
		}
	}
	owed, last, err := readOwedSettlement(ctx, tx, artifactID)
	if err != nil || !owed || last == nil || !last.SameAs(actor) {
		t.Fatalf("maintenance reads owed=%t writer=%+v error=%v", owed, last, err)
	}
	recorded, kept, err := readSettlementEditSource(ctx, tx, artifactID)
	if err != nil || recorded == nil || !recorded.SameAs(actor) || kept {
		t.Fatalf("maintenance reads edit source=%+v kept=%t error=%v", recorded, kept, err)
	}
	if err := clearSettlementPending(ctx, tx, artifactID, nil); err != nil {
		t.Fatal(err)
	}
	if owed, err := settlementPending(ctx, tx, artifactID); err != nil || owed {
		t.Fatalf("cleared settlement marker remains owed=%t: %v", owed, err)
	}
	var role string
	if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("the maintenance left role %q: %v", role, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var compact bool
	if err := database.Pool.QueryRow(t.Context(), `select exists(select 1 from doc_compaction_owed where artifact_id = $1)`, artifactID).Scan(&compact); err != nil || !compact {
		t.Fatalf("committed compaction work is missing: %t, %v", compact, err)
	}
}
