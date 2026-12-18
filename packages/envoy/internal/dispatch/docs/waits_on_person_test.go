package docs

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// inquiryBlock is a block of `inquiry`, the type useInquiryAsTheWaitingType makes wait on a
// person, and nonwaitingAskBlock an ask block, which that manifest no longer treats as one.
const (
	inquiryBlock = `:::inquiry{#q1 urgency="med"}
Which transport?

- REST
- gRPC
:::
`
	nonwaitingAskBlock = `:::ask{#a1 urgency="med"}
Which region?

- East
- West
:::
`
)

// useInquiryAsTheWaitingType installs, through the server's path for the store's manifest, a block
// schema that adds the type `inquiry`, a copy of `ask`, waiting on a person, and clears that
// property on `ask`. The caller restores the process-wide schema (pmdoctest.UseBlockSchema).
func useInquiryAsTheWaitingType(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select kind, 'inquiry', supertag, visibility, state,
		       attributes || jsonb_build_object('waits_on_person', true, 'position', (
		           select max((attributes->>'position')::integer) + 1
		           from graph_nodes where kind = 'supertag' and attributes->>'block_type' = 'true'
		       )), made_at, made_by, source_event
		from graph_nodes where kind = 'supertag' and id = 'ask';

		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select kind, 'inquiry/' || split_part(id, '/', 2), supertag, visibility, state,
		       attributes, made_at, made_by, source_event
		from graph_nodes where kind = 'attribute' and id like 'ask/%';

		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
		select from_kind, 'inquiry/' || split_part(from_id, '/', 2), kind, to_kind, 'inquiry', at, who,
		       source_event, legacy_source_seq, asserted
		from graph_tuples
		where kind = 'attribute_of' and from_kind = 'attribute' and to_kind = 'supertag' and to_id = 'ask';

		update graph_nodes set attributes = attributes || '{"waits_on_person":false}'::jsonb
		where kind = 'supertag' and id = 'ask';
	`); err != nil {
		t.Fatalf("flag inquiry and clear ask in the store's block schema: %v", err)
	}
	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the store's block schema: %v", err)
	}
}

func TestATypeWaitsOnAPersonByTheStoresManifest(t *testing.T) {
	// Not parallel: installs pmdoc's process-wide block schema through schemanodes.InstallFromStore.
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	database := storetest.Open(t)
	useInquiryAsTheWaitingType(t, database)
	const markdown = inquiryBlock + "\n" + nonwaitingAskBlock
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the document against the store's schema: %v", err)
	}
	var visited []string
	pmdoc.WalkAskBlocks(tree, func(id string) { visited = append(visited, id) })
	if !slices.Equal(visited, []string{"q1"}) {
		t.Errorf("WalkAskBlocks visited %q, want only %q", visited, "q1")
	}
	askOnly, err := pmdoc.Parse(nonwaitingAskBlock)
	if err != nil {
		t.Fatal(err)
	}
	if pmdoc.HoldsAskBlock(askOnly) {
		t.Error("HoldsAskBlock returned true for a1 alone, want false")
	}

	artifactID := createDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	if _, err := joinedReplaceText(service, artifactID, markdown, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("upload the document with q1 and a1: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if rows := askRowsOn(t, service, artifactID); len(rows) != 1 || blockOf(rows[0]) != "q1" || rows[0].State != "open" {
		t.Errorf("upload's asks: %s; want one open ask on q1 and none on a1", askRowSummaries(rows))
	}
}

// The decisions step's read of an issue's ask blocks (issueRestore.readState) takes the blocks of
// every type the store's manifest says waits on a person, and no block of a type it does not: with
// `inquiry` waiting and `ask` cleared, the read holds the document's inquiry block q1 as an ask
// block and not its ask block a1, both in the block index's rows it selects and in the type it
// reads off each. A read that names the type `ask` holds a1 and not q1.
func TestTheRestoreReadsTheBlocksOfATypeThatWaitsOnAPersonByTheStoresManifest(t *testing.T) {
	// Not parallel: installs pmdoc's process-wide block schema through schemanodes.InstallFromStore.
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	database := storetest.Open(t)
	useInquiryAsTheWaitingType(t, database)
	ctx := t.Context()

	artifactID := createDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	if _, err := joinedReplaceText(service, artifactID, inquiryBlock+"\n"+nonwaitingAskBlock, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("upload the document with q1 and a1: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	var indexed []string
	rows, err := database.Pool.Query(ctx, `select block_id || ':' || type from document_blocks where artifact_id = $1 and block_id in ('q1', 'a1') order by block_id`, artifactID)
	if err != nil {
		t.Fatalf("read the block index of the document: %v", err)
	}
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("read a row of the block index: %v", err)
		}
		indexed = append(indexed, row)
	}
	rows.Close()
	if !slices.Equal(indexed, []string{"a1:ask", "q1:inquiry"}) {
		t.Fatalf("the block index holds %q, want a1 as an ask block and q1 as an inquiry block", indexed)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(ctx) })
	// The spec is a document the issue does not hold, so the read selects the document's blocks by
	// their type alone.
	r := &issueRestore{tx: tx, issue: "DOC-1", spec: issueDocument{id: uuid.NewString()}}
	if err := r.readState(ctx, false); err != nil {
		t.Fatalf("read the issue's state: %v", err)
	}
	if held := r.askBlocks[artifactID]; !held["q1"] || held["a1"] || len(held) != 1 {
		t.Errorf("the read holds the ask blocks %v of the document, want q1, the inquiry block, alone", held)
	}
}

// The decisions step's restore writes a block of a type the store's manifest makes wait on a
// person, other than ask, into the spec with its own type, so the spec's next settlement still
// collects it and keeps its question open: with `inquiry` waiting and `ask` cleared, each inquiry
// block of the decisions document moves into the spec as an inquiry block, and once the spec
// settles an ask is open on the spec's block, under the ask id it held where it held one. That
// holds for each of the restore's three ways of writing the block: from the block it moves, from
// its question row's wording where the row's question differs from the block's, and for a block
// no row names. Written as an ask block, the settlement would collect no block of it: it would
// retract the open ask of a block with a row and open none for a block without one.
func TestTheRestoreKeepsTheTypeOfABlockThatWaitsOnAPerson(t *testing.T) {
	const reworded = "Which wire protocol carries the calls?"
	inquiry := func(id string) string { return strings.Replace(inquiryBlock, "#q1", "#"+id, 1) }
	for _, test := range []struct {
		name string
		// write gives DOC-1 its decisions document, and answers the block the spec must hold, the
		// wording it must hold, and the id of the ask that names it, "" for a block no row names.
		write func(t *testing.T, issue *restoreIssue) (block, wording, held string)
	}{
		{"moved with its question row", func(t *testing.T, issue *restoreIssue) (string, string, string) {
			decisions := issue.document("decisions-md", "decisions.md", false, "decisions", "# Decisions\n\n"+inquiry("q1"))
			return "q1", "Which transport?", blockAskOn(t, issue.service, decisions, "q1").ID
		}},
		{"rebuilt from its row's wording", func(t *testing.T, issue *restoreIssue) (string, string, string) {
			decisions := issue.document("decisions-md", "decisions.md", false, "decisions", "# Decisions\n\n"+inquiry("q2"))
			held := blockAskOn(t, issue.service, decisions, "q2").ID
			if _, err := issue.database.Pool.Exec(t.Context(), `update asks set question = $2, edited_at = now() where id = $1`, held, reworded); err != nil {
				t.Fatalf("reword the row of q2: %v", err)
			}
			return "q2", reworded, held
		}},
		{"moved with no question row", func(t *testing.T, issue *restoreIssue) (string, string, string) {
			// A row-backed block beside it gives the step work on DOC-1; a closed issue's
			// settlement indexes q3 and opens no ask for it.
			decisions := issue.document("decisions-md", "decisions.md", false, "decisions", "# Decisions\n\n"+inquiry("p3"))
			alice := model.Actor{Kind: "user", ID: "alice"}
			if _, err := joinedReplaceText(issue.service, decisions, "# Decisions\n\n"+inquiry("p3")+"\n"+inquiry("q3"), alice); err != nil {
				t.Fatalf("add q3 to the decisions document: %v", err)
			}
			if _, err := issue.database.Pool.Exec(t.Context(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
				t.Fatalf("close DOC-1: %v", err)
			}
			settleCurrentGeneration(t, issue.service, decisions)
			if _, err := issue.database.Pool.Exec(t.Context(), `update issues set closed_at = null where key = 'DOC-1'`); err != nil {
				t.Fatalf("open DOC-1 again: %v", err)
			}
			for _, row := range askRowsOn(t, issue.service, decisions) {
				if blockOf(row) == "q3" {
					t.Fatalf("the closed issue's settlement opened ask %s on q3, want q3 with no row", row.ID)
				}
			}
			return "q3", "Which transport?", ""
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Not parallel: installs pmdoc's process-wide block schema through schemanodes.InstallFromStore.
			pmdoctest.UseBlockSchema(t, installedSchema(t))
			issue := newRestoreIssue(t, "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n")
			useInquiryAsTheWaitingType(t, issue.database)
			block, wording, held := test.write(t, issue)

			issue.run(false)
			markdown := issue.latest(issue.spec)
			if !strings.Contains(markdown, ":::inquiry{#"+block+" ") || strings.Contains(markdown, ":::ask{#"+block+" ") {
				t.Fatalf("the spec's newest version holds %s as another type than inquiry:\n%s", block, markdown)
			}
			if !strings.Contains(markdown, wording) {
				t.Errorf("the spec's newest version holds no %q:\n%s", wording, markdown)
			}
			settleCurrentGeneration(t, issue.service, issue.spec)
			rows := askRowsOn(t, issue.service, issue.spec)
			at := slices.IndexFunc(rows, func(row model.Ask) bool { return blockOf(row) == block })
			if at < 0 || rows[at].State != "open" || held != "" && rows[at].ID != held {
				t.Errorf("after the spec's settlement its asks are %s, want an open ask on %s (%q where its row was)", askRowSummaries(rows), block, held)
			}
		})
	}
}

// A block the restore builds from its ask's row alone holds no type of its own: it is an ask block
// while the installed manifest makes ask wait on a person, and otherwise its type is unresolved and
// the restore refuses it, naming ask, rather than writing a block no settlement would collect.
func TestARestoredBlockWithNoSourceIsAnAskOnlyWhileAskWaits(t *testing.T) {
	// Not parallel: installs pmdoc's process-wide block schema through schemanodes.InstallFromStore.
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	if typ, err := restoredBlockType("ask-1", nil); err != nil || typ != "ask" {
		t.Fatalf("with ask waiting, a block with no source is %q (%v), want an ask block", typ, err)
	}
	useInquiryAsTheWaitingType(t, storetest.Open(t))
	typ, err := restoredBlockType("ask-1", nil)
	if err == nil || typ != "" || !strings.Contains(err.Error(), "ask-1") || !strings.Contains(err.Error(), "unresolved") {
		t.Fatalf("with ask not waiting, a block with no source is %q (%v), want a refusal naming ask-1 and its unresolved type", typ, err)
	}
}
