package graphcensus

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// markedWindows is how many windows of documents the marker marks
// TestTheObjectPassReadExaminesOneWindowOfKeysPerStatement seeds ahead of the one document it owes.
const markedWindows = 10

// artifactReadAsItStood is the artifact kind's read as it stood before it read one window of keys
// a statement: the marker tested on each row of the scan in key order until the limit's rows
// passed it, so a run of rows the marker marks was read through in one statement, to the end of
// the table where no row after them was owed.
var artifactReadAsItStood = `
		select a.ref_key, a.created_at, a.created_by, a.project_key, a.session_id, null::jsonb, null::text, ` + ownCreateEvent("a") + `, a.id::text
		from artifacts a
		where a.ref_key > $1 and octet_length(a.ref_key) <= ` + strconv.Itoa(graphstore.MaxAddressBytes) + `
		  and ` + unmarkedDocument("a") + `
		order by a.ref_key limit $2`

// The object pass's read of a kind's rows (objectKind.read) examines one window of backfillBatch
// keys a statement, whatever its marker marks, and the walk over the windows still reaches and
// writes the row it owes past them. The seed is issue ORPH-1 with its node, markedWindows ×
// backfillBatch documents of the issue each given its node by a first pass, so the marker marks
// every one, and then one document owed its node whose ref_key sorts after all of them.
//
//   - The artifact read from the start of the key, with hash and merge joins off and under each
//     plan-cache mode, reads at most backfillBatch rows of artifacts and answers no row of them.
//   - Read window by window from the start of the key (readObjectWindow), the walk takes
//     markedWindows windows that answer nothing and are not the last, then one that answers the
//     owed document alone and is the last.
//   - A pass of one batch writes the owed document's node, live in ORPH, answers no More, and the
//     project census then reads the store complete.
//
// The control is the read as it stood (artifactReadAsItStood), whose marker filtered the scan
// under its limit: under each mode it reads more than backfillBatch rows of artifacts in the one
// statement, so the check can tell a read of one window from a read through every marked row.
func TestTheObjectPassReadExaminesOneWindowOfKeysPerStatement(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seedOrphanIssueWithAsks(t, database, 0)
	executeStatements(t, database, fmt.Sprintf(`
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		select 'ORPH-1', 'ORPH', 'a-' || lpad(g::text, 5, '0') || '-md', 'Marked', 'doc', '{"kind":"user","id":"alice"}'::jsonb
		from generate_series(1, %d) as g;
	`, markedWindows*backfillBatch))
	writeEveryOwedNode(t, database)
	const owed = orphanIssue + "/z-md"
	executeStatements(t, database, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('ORPH-1', 'ORPH', 'z-md', 'Owed', 'doc', '{"kind":"user","id":"alice"}');
		analyze artifacts, artifact_retirements, graph_nodes, graph_tuples, events;
	`)
	kind := objectKindOf(t, graphstore.KindArtifact)

	// artifactReads is the rows of artifacts plan reads, over every node that reads them.
	artifactReads := func(plan json.RawMessage) (float64, []string) {
		var rows float64
		var reads []string
		for _, read := range explaintest.ScanReads(t, plan) {
			if read.Relation == "artifacts" {
				rows += read.RowsRead
				reads = append(reads, read.String())
			}
		}
		return rows, reads
	}
	requireOneWindow := func(t testing.TB, plan json.RawMessage, subject string) {
		if rows, reads := artifactReads(plan); rows > backfillBatch {
			t.Errorf("%s reads %.0f rows of artifacts in one statement, want one window, %d at most:\n  %s", subject, rows, backfillBatch,
				strings.Join(reads, "\n  "))
		}
	}
	// Every transaction a plan is read in runs under the shared wait's bound.
	waitCtx := testwait.Context(t)
	for _, mode := range explaintest.PlanCacheModes {
		read := explaintest.Statement{SQL: kind.read, Args: []any{kind.start, backfillBatch}}
		plan := explaintest.ExplainAfter(t, waitCtx, database.Pool, nil, read, mode, "json")
		subject := "the artifact read under " + mode
		requireOneWindow(t, plan, subject)
		if rows, reads := artifactReads(plan); !t.Failed() {
			t.Logf("%s reads %.0f rows of artifacts:\n  %s", subject, rows, strings.Join(reads, "\n  "))
		}
		stood := explaintest.Statement{SQL: artifactReadAsItStood, Args: []any{kind.start, backfillBatch}}
		control := explaintest.ExplainAfter(t, waitCtx, database.Pool, nil, stood, mode, "json")
		explaintest.RequireControlFails(t, "the artifact read as it stood under "+mode, "the control",
			"a read of one window from a read through every marked row", control,
			func(t testing.TB) { requireOneWindow(t, control, "the artifact read as it stood under "+mode) })
	}

	var answered []string
	windows := 0
	for after := kind.start; ; {
		window, err := readObjectWindow(ctx, database, kind, after, backfillBatch)
		if err != nil {
			t.Fatalf("read window %d of the documents: %v", windows+1, err)
		}
		windows++
		for _, row := range window.rows {
			answered = append(answered, row.ID)
		}
		if window.exhausted {
			break
		}
		if window.reached == after {
			t.Fatalf("window %d reached no key past %q and is not the last: the walk would read it for ever", windows, after)
		}
		after = window.reached
	}
	if windows != markedWindows+1 || len(answered) != 1 || answered[0] != owed {
		t.Fatalf("the walk read %d windows answering %q, want %d windows answering %s alone", windows, answered, markedWindows+1, owed)
	}

	pass, err := WriteOwedObjectNodes(ctx, database, 1)
	if err != nil || pass.Rows != 1 || pass.More || pass.Moved != nil {
		t.Fatalf("a pass of one batch answered %+v (%v), want the owed document's row written and no More", pass, err)
	}
	if node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, owed); err != nil || !held ||
		node.Project != "ORPH" || node.State != graphstore.StateLive {
		t.Errorf("after the pass the node of %s is %+v (held %t, %v), want it live in ORPH", owed, node, held, err)
	}
	requireComplete(t, ctx, database, "after the pass")
}
