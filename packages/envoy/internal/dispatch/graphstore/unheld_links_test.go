package graphstore

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAWritesUnheldLinksAreRetractedUnderItsEventWithoutBeingRead (UnheldLinks): QueueCaused
// retracts, under the write's event and in the order of the nodes it names, then of kind and far
// end, every link the store asserts now out of those nodes that the write does not keep. It
// retracts no link of a kind it excepts, none it keeps, none the store retracted already, none
// out of a node it does not name, and no attribute; the statement reads the links itself, so its
// caller read none of them.
func TestAWritesUnheldLinksAreRetractedUnderItsEventWithoutBeingRead(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	who := model.Actor{Kind: "user", ID: "alice"}
	at := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	const seeded, retracted, cause = int64(9600001), int64(9600002), int64(9600003)
	const b1, b2, other = "UNHELD-1/spec#b1", "UNHELD-1/spec#b2", "UNHELD-2/spec#x1"
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('block', $1, 'mentions', 'issue', 'UNHELD-11', now(), '{}', $4, true),
			('block', $1, 'mentions', 'issue', 'UNHELD-12', now(), '{}', $4, true),
			('block', $1, 'in_document', 'artifact', 'UNHELD-1/spec', now(), '{}', $4, true),
			('block', $1, 'part_of', 'block', $2, now(), '{}', $4, true),
			('block', $1, 'mentions', 'issue', 'UNHELD-13', now(), '{}', $4, true),
			('block', $1, 'state', 'value', 'live', now(), '{}', $4, true),
			('block', $2, 'implements', 'issue', 'UNHELD-14', now(), '{}', $4, true),
			('block', $3, 'mentions', 'issue', 'UNHELD-11', now(), '{}', $4, true)`, b1, b2, other, seeded); err != nil {
		t.Fatalf("seed the links: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('block', $1, 'mentions', 'issue', 'UNHELD-13', now(), '{}', $2, false)`, b1, retracted); err != nil {
		t.Fatalf("seed the retracted link: %v", err)
	}
	runInOneTransaction(t, database, "the retraction of the unheld links", func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			QueueCaused(b, Uncaused{Unheld: &UnheldLinks{
				FromKind: "block", FromIDs: []string{b1, b2}, Except: []string{"in_document", TuplePartOf},
				Kept: []Tuple{{FromID: b1, Kind: "mentions", ToKind: "issue", ToID: "UNHELD-12"}},
				At:   at, Who: who,
			}}, cause)
			return nil
		})
	})
	var writers writerEncoder
	written, err := writers.encode(who)
	if err != nil {
		t.Fatalf("encode the writer: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `
		select from_id || ' ' || kind || ' ' || to_kind || ':' || to_id, asserted, at = $2, who = $3::jsonb
		from graph_tuples where source_event = $1 order by seq`, cause, at, written)
	if err != nil {
		t.Fatalf("read the retractions: %v", err)
	}
	type retraction struct {
		Link                   string
		Asserted, Dated, Wrote bool
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[retraction])
	if err != nil {
		t.Fatalf("read the retractions: %v", err)
	}
	want := []retraction{
		{b1 + " mentions issue:UNHELD-11", false, true, true},
		{b2 + " implements issue:UNHELD-14", false, true, true},
	}
	if !slices.Equal(got, want) {
		t.Errorf("the write retracted %+v under its event, want %+v: each link of the named nodes it does not keep, and no link it keeps, excepts or found retracted, none of another node and no attribute", got, want)
	}
}

// TestUnheldLinksExceptQuotesKinds (UnheldLinks): a kind in Except that holds a quote is compared
// as a literal, not parsed as SQL, so only links of that kind are excepted and the rest are
// retracted.
func TestUnheldLinksExceptQuotesKinds(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	who := model.Actor{Kind: "user", ID: "alice"}
	at := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	const seeded, cause = int64(9600011), int64(9600012)
	const block = "UNHELD-3/spec#b1"
	const quotedKind = "bob's_link"
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('block', $1, $2, 'issue', 'UNHELD-31', now(), '{}', $3, true),
			('block', $1, 'mentions', 'issue', 'UNHELD-32', now(), '{}', $3, true)`, block, quotedKind, seeded); err != nil {
		t.Fatalf("seed the links: %v", err)
	}
	runInOneTransaction(t, database, "the retraction with a quoted excepted kind", func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			QueueCaused(b, Uncaused{Unheld: &UnheldLinks{
				FromKind: "block", FromIDs: []string{block}, Except: []string{quotedKind},
				At: at, Who: who,
			}}, cause)
			return nil
		})
	})
	rows, err := database.Pool.Query(ctx, `
		select kind || ' ' || to_id from graph_tuples
		where source_event = $1 and not asserted order by seq`, cause)
	if err != nil {
		t.Fatalf("read the retractions: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the retractions: %v", err)
	}
	if want := []string{"mentions UNHELD-32"}; !slices.Equal(got, want) {
		t.Errorf("retracted %v, want %v: the quoted kind is excepted and the unheld mention is retracted", got, want)
	}
}
