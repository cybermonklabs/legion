package refs

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var heldParentsBuildingTheKeyInTheStatement = `
		select block.ordinality,
		       array_agg(current.to_kind) filter (where not current.wanted),
		       array_agg(current.to_id) filter (where not current.wanted),
		       coalesce(bool_or(current.wanted), false)
		from unnest($1::text[], $2::text[], $8::text[]) with ordinality as block (id, parent, ask)
		left join lateral (
			select held.to_kind, held.to_id,
			       held.to_kind = case when block.ask is not null then $9 when block.parent is null then $6 else $3 end
			       and held.to_id = case when block.ask is not null then block.ask
			                             when block.parent is null then $7 else $7 || '#' || block.parent end
			         as wanted
			from (
				` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted`,
	`t.from_kind = $3 and t.from_id = $7 || '#' || block.id and t.kind = $4
				  and t.to_kind <> $5`) + `
			) held
			where held.asserted
		) current on true
		group by block.ordinality
		having not coalesce(bool_or(current.wanted), false)
		    or count(*) filter (where not current.wanted) > 0
		order by block.ordinality
	`

func TestTheIndexCheckPassesTheHeldParentReadAndNamesTheOneThatBuildsItsKey(t *testing.T) {
	t.Parallel()
	request := storetest.Request(t, storetest.Open(t))
	viewer := store.WithViewer(t.Context(), store.Viewer{Open: true})
	const document = "TEST-1/spec"
	blocks, parents := []string{"b1"}, []*string{nil}

	ctx, sent := storetest.WithOwnRequestStatements(viewer)
	if _, err := heldBlockParentDifferences(ctx, request.Pool, document, blocks, parents, nil); err != nil {
		t.Fatalf("read the parents that the block holds: %v", err)
	}
	if faults := sent.LostIndexes(t); len(faults) != 0 {
		t.Errorf("the check answered %v, want no fault of the read of held parents", faults)
	}

	controlled, control := storetest.WithOwnRequestStatements(viewer)
	rows, err := request.Pool.Query(controlled, heldParentsBuildingTheKeyInTheStatement, blocks, parents, BlockNodeKind,
		graphstore.TuplePartOf, graphstore.KindValue, "artifact", document, []*string(nil), graphstore.KindAsk)
	if err != nil {
		t.Fatalf("send the control: %v", err)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the control: %v", err)
	}
	faults := control.LostIndexes(t)
	if !slices.ContainsFunc(faults, func(fault storetest.IndexFault) bool {
		return fault.Refused == nil && fault.Table == "graph_tuples" && slices.Contains(fault.Without, "from_id")
	}) {
		t.Errorf("the check answered %v of the control, want graph_tuples searched without from_id", faults)
	}
	for _, fault := range faults {
		if !strings.Contains(fault.Place, "refs."+t.Name()+" (request_index_test.go:") {
			t.Errorf("the place is %q, want the function that sent the control", fault.Place)
		}
	}
}

func TestCitedBlocksKeepBothInboundLookupKeys(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CITED")
	createReferenceIssue(t, tx, "CITED-1", "CITED")
	document, refKey := createReferenceArtifact(t, tx, "CITED-1", "CITED", "spec")
	insertReference(t, tx, "artifact", document, "block", refKey+"#b1")
	if _, err := tx.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
		values ($1::uuid, 'source', $2 || '#source', 'block', $2 || '#b2', 1)`, document, refKey); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database).Pool
	viewer := store.WithViewer(ctx, store.Viewer{Person: "alice", Open: true})
	observed, statements := storetest.WithOwnRequestStatements(viewer)
	found, err := citedBlocks(observed, requests, document, []string{"b1", "b2", "b3"})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 2 || !slices.Contains(found, Target{Kind: "block", ID: refKey + "#b1"}) ||
		!slices.Contains(found, Target{Kind: "block", ID: refKey + "#b2"}) {
		t.Fatalf("cited blocks = %+v, want b1 through refs and b2 through block_refs", found)
	}
	if faults := statements.LostIndexes(t); len(faults) != 0 {
		t.Errorf("cited-block lookup loses its inbound key: %v", faults)
	}
	controlCtx, control := storetest.WithOwnRequestStatements(viewer)
	rows, err := requests.Query(controlCtx, `
		select 'block', b.node_id
		from (
			select a.ref_key || '#' || t.id as node_id
			from unnest($2::text[]) as t (id)
			cross join (select ref_key from artifacts where id = $1::uuid) a
		) b
		where exists (select 1 from refs r where r.to_kind = 'block' and r.to_id = b.node_id)
		   or exists (select 1 from block_refs r where r.to_kind = 'block' and r.to_id = b.node_id)
	`, document, []string{"b1", "b2", "b3"})
	if err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	faults := control.LostIndexes(t)
	for _, table := range []string{"refs", "block_refs"} {
		if !slices.ContainsFunc(faults, func(fault storetest.IndexFault) bool {
			return fault.Refused == nil && fault.Table == table && slices.Contains(fault.Without, "to_id")
		}) {
			t.Errorf("key-building control faults = %v, want %s searched without to_id", faults, table)
		}
	}
}

func TestCanonicalSourceExpressionsKeepTheirLookupKeys(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	// A reader who sees every project passes without any source lookup, so one project stays out of this reader's sight.
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('UNSEEN', 'Unseen', 'alice')`); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Open: true})
	observed, statements := storetest.WithOwnRequestStatements(ctx)
	for _, kind := range []string{"issue", "artifact", "ask", "comment", "message", "component", "result", "project", "handoff", "block", "ask_block", "comment_block", "message_block"} {
		rows, err := request.Pool.Query(observed, `select `+sourceVisibility("'"+kind+"'", `asked.prefix || asked.id`)+`
			from unnest($1::text[], $2::text[]) asked(prefix, id)`, []string{""}, []string{"missing"})
		if err != nil {
			t.Fatalf("read the canonical %s source: %v", kind, err)
		}
		var seen bool
		for rows.Next() {
			if err := rows.Scan(&seen); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			if seen {
				t.Errorf("the missing %s source is visible", kind)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	if faults := statements.LostIndexes(t); len(faults) != 0 {
		t.Errorf("canonical source expressions lose lookup parity: %v", faults)
	}
}

func TestHeldBlockProbesKeepTheirPlainSourceAndTargetKeys(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	refstest.SeedGraphArms(t, database)
	request := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	observed, statements := storetest.WithOwnRequestStatements(ctx)
	for _, probe := range []struct {
		kind, table, column string
	}{
		{"artifact", "block_refs", "artifact_id"},
		{"ask", "ask_block_refs", "ask_id"},
		{"comment", "comment_block_refs", "comment_id"},
		{"message", "message_block_refs", "message_id"},
	} {
		var id, toKind, toID string
		if err := database.Pool.QueryRow(t.Context(), `select `+probe.column+`::text, to_kind, to_id
			from `+probe.table+` order by `+probe.column+`, to_kind, to_id limit 1`).Scan(&id, &toKind, &toID); err != nil {
			t.Fatal(err)
		}
		for _, input := range []struct {
			kind, id, targetKind, targetID string
			want                           bool
		}{
			{probe.kind, id, toKind, toID, true},
			{probe.kind, "not-a-uuid", toKind, toID, false},
			{probe.kind, id, "missing-kind", toID, false},
			{probe.kind, id, toKind, "missing-target", false},
			{"missing-kind", id, toKind, toID, false},
		} {
			var held bool
			if err := request.Pool.QueryRow(observed, `select `+blockHolds("g", probe.kind, probe.table, probe.column)+`
				from (select $1::text as from_kind, $2::text as from_id, $3::text as to_kind, $4::text as to_id) g`,
				input.kind, input.id, input.targetKind, input.targetID).Scan(&held); err != nil {
				t.Fatalf("%s probe: %v", probe.table, err)
			}
			if held != input.want {
				t.Errorf("%s probe of %+v = %t", probe.table, input, held)
			}
		}
		controlCtx, control := storetest.WithOwnRequestStatements(ctx)
		var held bool
		if err := request.Pool.QueryRow(controlCtx, `select exists (
			select 1 from `+probe.table+` b
			where b.`+probe.column+`::text = g.from_id and b.to_kind = g.to_kind and b.to_id = g.to_id)
			from (select $1::text as from_id, $2::text as to_kind, $3::text as to_id) g`,
			id, toKind, toID).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if !held {
			t.Errorf("%s cast-on-indexed-side control missed its seeded link", probe.table)
		}
		faults := control.LostIndexes(t)
		if !slices.ContainsFunc(faults, func(fault storetest.IndexFault) bool {
			return fault.Refused == nil && fault.Table == probe.table && slices.Contains(fault.Without, probe.column)
		}) {
			t.Errorf("%s cast-on-indexed-side control faults = %v, want lost %s", probe.table, faults, probe.column)
		}
	}
	if faults := statements.LostIndexes(t); len(faults) != 0 {
		t.Errorf("held-block probes lose lookup parity: %v", faults)
	}
}

func TestAskCountsKeepTheKeysOfTheLinksToEachAskAndItsParts(t *testing.T) {
	t.Parallel()
	request := storetest.Request(t, storetest.Open(t))
	viewer := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	first, second := uuid.NewString(), uuid.NewString()
	for _, asks := range [][]string{{first}, {first, second}} {
		ctx, sent := storetest.WithOwnRequestStatements(viewer)
		batch := &pgx.Batch{}
		if err := QueueAskBacklinkCounts(ctx, batch, model.BrowserActor("alice"), asks, map[string]int{}); err != nil {
			t.Fatal(err)
		}
		if err := request.Pool.SendBatch(ctx, batch).Close(); err != nil {
			t.Fatalf("count %d asks: %v", len(asks), err)
		}
		for _, fault := range sent.LostIndexes(t) {
			if fault.Function == "" {
				t.Errorf("the count of %d asks: %s", len(asks), fault)
			}
		}
	}
}
