package graphcensus

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// createdEventsIndex is the index of the artifact.created events by issue and document, which
// migration 20261209040244 builds for ownLiveStatement's noCreateEvent and ownCreateEvent.
const createdEventsIndex = "events_artifact_created"

// ownLiveRead is ownLiveStatement over the document row $1 and the node at its address: what the
// marker (unmarkedDocument), heldNodes and the census's rowClass each read of a document a removal
// can take.
var ownLiveRead = `
	select ` + ownLiveStatement("n", "a.id::text", "a.issue_key") + `
	from artifacts a join graph_nodes n on n.kind = '` + graphstore.KindArtifact + `' and n.id = a.ref_key
	where a.id = $1::uuid`

// ownLiveStatement's read of whether a document row has a create event of its own (its
// noCreateEvent) is a probe of events_artifact_created (migration 20261209040244), so the rows of
// events it reads stay flat however many events the row's issue holds. Before the index the read
// went through the issue's (issue_key, seq) and tested the type and the payload of every event of
// the issue, for each statement at the sentinel of each of the issue's documents.
//
// The seed is issue IDEN-1 with its node and a document of the issue with no create event of its
// own, whose node a pass writes at the sentinel, so the read walks that one state statement and
// asks noCreateEvent. The read must answer true, the node being the row's own, with the issue
// holding 10 events and then 10,000, half of them the artifact.created events of other documents
// and half issue.updated events. With hash and merge joins off and under each plan-cache mode, the
// rows of events the analyzed plan reads at 10,000 events must be no more than at 10, and the plan
// at 10,000 must read events through events_artifact_created.
//
// The control is the read at 10,000 events with events_artifact_created dropped inside the
// explaining transaction, as the database stood before its migration: it must read more rows of
// events than the read at 10 did.
func TestOwnLiveStatementReadsAnIssuesCreateEventsThroughItsIndex(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	seedIdentityIssue(t, database, at, model.Actor{Kind: "user", ID: "alice"})
	document := insertIdentityDocument(t, database, "alice", at)
	writeEveryOwedNode(t, database)
	read := explaintest.Statement{SQL: ownLiveRead, Args: []any{document}}

	held := 0
	// growTo appends events of IDEN-1 until the issue holds that many, analyzes events, and holds
	// the read to answering true over them.
	growTo := func(events int) {
		t.Helper()
		executeStatements(t, database, fmt.Sprintf(`
			insert into events (issue_key, seq, type, actor, payload, notify)
			select 'IDEN-1', g, case when g %% 2 = 0 then 'artifact.created' else 'issue.updated' end, '{"kind":"user","id":"alice"}',
			       case when g %% 2 = 0 then jsonb_build_object('artifact', jsonb_build_object('id', gen_random_uuid()::text))
			            else jsonb_build_object('n', g) end,
			       false
			from generate_series(%d, %d) as g;
			analyze events;
		`, held+1, events))
		held = events
		var own bool
		if err := database.Pool.QueryRow(ctx, ownLiveRead, document).Scan(&own); err != nil || !own {
			t.Fatalf("with %d events of the issue ownLiveStatement answers %t (%v) for the document's own node, want true", events, own, err)
		}
	}
	// eventReads is the rows of events plan reads, each read as a log names it, and whether a read
	// of events is through events_artifact_created.
	eventReads := func(plan json.RawMessage) (rows float64, reads []string, indexed bool) {
		for _, scan := range explaintest.ScanReads(t, plan) {
			if scan.Relation != "events" {
				continue
			}
			rows += scan.RowsRead
			reads = append(reads, scan.String())
			indexed = indexed || scan.Node.Index == createdEventsIndex
		}
		return rows, reads, indexed
	}
	// Every transaction a plan is read in runs under the shared wait's bound: the control's drop
	// index waits for every lock on events, and one held for ever fails it there.
	waitCtx := testwait.Context(t)

	growTo(10)
	few := map[string]float64{}
	for _, mode := range explaintest.PlanCacheModes {
		rows, reads, _ := eventReads(explaintest.ExplainAfter(t, waitCtx, database.Pool, nil, read, mode, "json"))
		few[mode] = rows
		t.Logf("with 10 events of the issue the read under %s reads %.0f rows of events:\n  %s", mode, rows, strings.Join(reads, "\n  "))
	}

	growTo(10000)
	dropped := []explaintest.Statement{{SQL: "drop index " + createdEventsIndex}}
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainAfter(t, waitCtx, database.Pool, nil, read, mode, "json")
		rows, reads, indexed := eventReads(plan)
		switch {
		case rows > few[mode]:
			t.Errorf("with 10,000 events of the issue the read under %s reads %.0f rows of events, more than the %.0f it read with 10:\n  %s\nplan:\n%s",
				mode, rows, few[mode], strings.Join(reads, "\n  "), explaintest.ExplainAfter(t, waitCtx, database.Pool, nil, read, mode, "text"))
		case !indexed:
			t.Errorf("with 10,000 events of the issue the read under %s reads events through no scan of %s:\n  %s\nplan:\n%s",
				mode, createdEventsIndex, strings.Join(reads, "\n  "), explaintest.ExplainAfter(t, waitCtx, database.Pool, nil, read, mode, "text"))
		default:
			t.Logf("with 10,000 events of the issue the read under %s reads %.0f rows of events:\n  %s", mode, rows, strings.Join(reads, "\n  "))
		}

		control, controlReads, _ := eventReads(explaintest.ExplainAfter(t, waitCtx, database.Pool, dropped, read, mode, "json"))
		if control <= few[mode] {
			t.Errorf("with %s dropped, the control, the read under %s reads %.0f rows of events with 10,000 events of the issue, no more than the %.0f it read with 10, so the check cannot tell a probe from a read of every event of the issue:\n  %s",
				createdEventsIndex, mode, control, few[mode], strings.Join(controlReads, "\n  "))
		} else {
			t.Logf("with %s dropped the read under %s reads %.0f rows of events, as the control must:\n  %s",
				createdEventsIndex, mode, control, strings.Join(controlReads, "\n  "))
		}
	}
}
