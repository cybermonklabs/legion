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
// schema that adds the type `inquiry`, a copy of `ask`, waiting on a person and a parent of
// `reading`, and clears that property on `ask`. The caller restores the process-wide schema
// (pmdoctest.UseBlockSchema).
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

		update graph_nodes set attributes = jsonb_set(attributes, '{parents}', coalesce(attributes->'parents', '[]'::jsonb) || '["inquiry"]'::jsonb)
		where kind = 'supertag' and id = 'reading';
	`); err != nil {
		t.Fatalf("flag inquiry and clear ask in the store's block schema: %v", err)
	}
	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the store's block schema: %v", err)
	}
}

//nolint:paralleltest // installs pmdoc's process-wide block schema through schemanodes.InstallFromStore.
func TestATypeWaitsOnAPersonByTheStoresManifest(t *testing.T) {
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
//
//nolint:paralleltest // installs pmdoc's process-wide block schema through schemanodes.InstallFromStore.
func TestTheRestoreReadsTheBlocksOfATypeThatWaitsOnAPersonByTheStoresManifest(t *testing.T) {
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
	held := r.askBlocks[artifactID]
	if _, q1 := held["q1"]; !q1 || len(held) != 1 {
		t.Errorf("the read holds the ask blocks %v of the document, want q1, the inquiry block, alone", held)
	}
}

// specHead is the spec the restore tests below start from, with no block that waits on a person.
const specHead = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n"

// inquiry is inquiryBlock under the block id id.
func inquiry(id string) string { return strings.Replace(inquiryBlock, "#q1", "#"+id, 1) }

// sourceless gives the spec an answered block of typ, which the release before's agent then
// drops, and points its ask's row at z5, a block no version of the spec held. It answers z5, the
// block's wording and the ask's id.
func sourceless(t *testing.T, issue *restoreIssue, typ string) (string, string, string) {
	t.Helper()
	issue.replaceAsPerson(issue.spec, specHead+"\n"+strings.Replace(inquiry("q5"), ":::inquiry{", ":::"+typ+"{", 1))
	held := issue.answer(issue.spec, "q5", "REST.")
	issue.replace(issue.spec, specHead)
	if _, err := issue.database.Pool.Exec(t.Context(), `update asks set block_id = 'z5' where id = $1`, held); err != nil {
		t.Fatalf("point the row of q5 at a block no version held: %v", err)
	}
	return "z5", "Which transport?", held
}

// The decisions step's restore writes each block of a type the store's manifest makes wait on a
// person with the type of the block it takes the content from: the block the decisions document
// holds, or the block of the spec's last version that held it, else the type the decisions
// document's block index holds for a block an agent dropped from its room before the room settled.
// With `inquiry` waiting and `ask` cleared, a restored inquiry block stays an inquiry block, so
// the spec's next settlement still collects it and its ask stands on it in the state it held,
// under the id it held where a row named it. That holds where the restore moves the block,
// rebuilds it from its row's wording, moves a block no row names, returns a block the spec held,
// with the reading of a decisions section that restates its ask where the pass converts, and
// rebuilds a block the room no longer holds, whether the finder's work or the pass's own plan
// of the decisions document moves it. Written as an ask block, the settlement would collect no
// block of it: it would retract the ask of a block with a row and open none for a block without
// one. A block the restore builds from its ask's row alone, with no block or index entry
// to take a type from, is an ask block while ask waits.
//
//nolint:paralleltest // installs pmdoc's process-wide block schema through schemanodes.InstallFromStore.
func TestTheRestoreKeepsTheTypeOfABlockThatWaitsOnAPerson(t *testing.T) {
	const reworded = "Which wire protocol carries the calls?"
	for _, test := range []struct {
		name string
		// waits is the type the store's manifest makes wait on a person, typ the type of the
		// block the spec holds after the restore, and state the state of its ask once the spec
		// settles.
		waits, typ, state string
		// write gives DOC-1 the block the restore writes, and answers that block, the wording it
		// must hold, and the id of the ask that names it, "" for a block no row names.
		write func(t *testing.T, issue *restoreIssue) (block, wording, held string)
		// unlisted runs the pass over no work the finder read, so the pass's own plan of the
		// decisions document moves the block (planDocumentMoves).
		unlisted bool
		// convert runs the pass with the conversion, and reading is the words that the spec's
		// restored block must hold in a reading block, "" for none.
		convert bool
		reading string
	}{
		{name: "moved with its question row", waits: "inquiry", typ: "inquiry", state: "open", write: func(t *testing.T, issue *restoreIssue) (string, string, string) {
			decisions := issue.document("decisions-md", "decisions.md", false, "decisions", "# Decisions\n\n"+inquiry("q1"))
			return "q1", "Which transport?", blockAskOn(t, issue.service, decisions, "q1").ID
		}},
		{name: "rebuilt from its row's wording", waits: "inquiry", typ: "inquiry", state: "open", write: func(t *testing.T, issue *restoreIssue) (string, string, string) {
			decisions := issue.document("decisions-md", "decisions.md", false, "decisions", "# Decisions\n\n"+inquiry("q2"))
			held := blockAskOn(t, issue.service, decisions, "q2").ID
			if _, err := issue.database.Pool.Exec(t.Context(), `update asks set question = $2, edited_at = now() where id = $1`, held, reworded); err != nil {
				t.Fatalf("reword the row of q2: %v", err)
			}
			return "q2", reworded, held
		}},
		{name: "moved with no question row", waits: "inquiry", typ: "inquiry", state: "open", write: func(t *testing.T, issue *restoreIssue) (string, string, string) {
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
		{name: "returned as the spec held it", waits: "inquiry", typ: "inquiry", state: "answered", write: func(t *testing.T, issue *restoreIssue) (string, string, string) {
			issue.replaceAsPerson(issue.spec, specHead+"\n"+inquiry("q4"))
			held := issue.answer(issue.spec, "q4", "REST.")
			issue.replace(issue.spec, specHead)
			return "q4", "Which transport?", held
		}},
		{name: "returned with the reading of the section that restates it", waits: "inquiry", typ: "inquiry", state: "answered", convert: true, reading: "We keep one port for every call.", write: func(t *testing.T, issue *restoreIssue) (string, string, string) {
			issue.replaceAsPerson(issue.spec, specHead+"\n"+inquiry("q8"))
			held := issue.answer(issue.spec, "q8", "REST.")
			issue.replace(issue.spec, specHead)
			issue.document("decisions-md", "decisions.md", false, "decisions",
				"# Decisions\n\n## Calls go over REST\n\nWe keep one port for every call. Decided in dispatch://DOC-1/ask/"+held+".\n")
			return "q8", "Which transport?", held
		}},
		{name: "rebuilt after an agent dropped it from the room before the room settled", waits: "inquiry", typ: "inquiry", state: "open", write: func(t *testing.T, issue *restoreIssue) (string, string, string) {
			decisions := issue.document("decisions-md", "decisions.md", false, "decisions", "# Decisions\n\n"+inquiry("q6"))
			held := blockAskOn(t, issue.service, decisions, "q6").ID
			browserReplaceText(t, issue.service, decisions, "# Decisions\n", agentOfTheReleaseBefore)
			return "q6", "Which transport?", held
		}},
		{name: "rebuilt by the pass's own plan after an agent dropped it from the room", waits: "inquiry", typ: "inquiry", state: "open", unlisted: true, write: func(t *testing.T, issue *restoreIssue) (string, string, string) {
			decisions := issue.document("decisions-md", "decisions.md", false, "decisions", "# Decisions\n\n"+inquiry("q7"))
			held := blockAskOn(t, issue.service, decisions, "q7").ID
			browserReplaceText(t, issue.service, decisions, "# Decisions\n", agentOfTheReleaseBefore)
			return "q7", "Which transport?", held
		}},
		{name: "built from its row alone while ask waits", waits: "ask", typ: "ask", state: "answered", write: func(t *testing.T, issue *restoreIssue) (string, string, string) {
			return sourceless(t, issue, "ask")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, installedSchema(t))
			issue := newRestoreIssue(t, specHead)
			if test.waits == "inquiry" {
				useInquiryAsTheWaitingType(t, issue.database)
			}
			block, wording, held := test.write(t, issue)

			if test.unlisted {
				issue.restoreWith(nil, test.convert)
			} else {
				issue.run(test.convert)
			}
			opener := ":::" + test.typ + "{#" + block + " "
			// holdsReading looks inside the block alone: a block that holds a reading opens and closes
			// with a fence one colon longer than the reading's.
			holdsReading := func(markdown string) bool {
				at := strings.Index(markdown, ":"+opener)
				if at < 0 {
					return false
				}
				body := markdown[at:]
				end := strings.Index(body, "\n::::\n")
				return end >= 0 && strings.Contains(body[:end], ":::reading{") && strings.Contains(body[:end], test.reading)
			}
			markdown := issue.latest(issue.spec)
			if !strings.Contains(markdown, opener) || test.typ != "ask" && strings.Contains(markdown, ":::ask{#"+block+" ") {
				t.Fatalf("the spec's newest version holds %s as another type than %s:\n%s", block, test.typ, markdown)
			}
			if !strings.Contains(markdown, wording) {
				t.Errorf("the spec's newest version holds no %q:\n%s", wording, markdown)
			}
			if test.reading != "" && !holdsReading(markdown) {
				t.Errorf("the spec's newest version holds no reading %q in %s:\n%s", test.reading, block, markdown)
			}
			settleCurrentGeneration(t, issue.service, issue.spec)
			markdown = issue.latest(issue.spec)
			if !strings.Contains(markdown, opener) {
				t.Errorf("after the spec's settlement its newest version holds %s as another type than %s:\n%s", block, test.typ, markdown)
			}
			if test.reading != "" && !holdsReading(markdown) {
				t.Errorf("after the spec's settlement its newest version holds no reading %q in %s:\n%s", test.reading, block, markdown)
			}
			rows := askRowsOn(t, issue.service, issue.spec)
			at := slices.IndexFunc(rows, func(row model.Ask) bool { return blockOf(row) == block })
			if at < 0 || rows[at].State != test.state || held != "" && rows[at].ID != held {
				t.Errorf("the spec's asks are %s, want an %s ask on %s (%q where its row was)", askRowSummaries(rows), test.state, block, held)
			}
		})
	}
}

// A block the decisions step's restore builds from its ask's row alone, with no block or index
// entry to take a type from, has no type while ask does not wait on a person: the pass fails DOC-1
// on its unresolved type, writes no version of the spec, and leaves the ask's row as it was,
// answered and naming the block.
//
//nolint:paralleltest // installs pmdoc's process-wide block schema through schemanodes.InstallFromStore.
func TestTheRestoreLeavesAnIssueUnappliedWhenItsBlockBuiltFromARowAloneHasNoTypeThatWaits(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	issue := newRestoreIssue(t, specHead)
	useInquiryAsTheWaitingType(t, issue.database)
	block, _, held := sourceless(t, issue, "inquiry")

	before := specVersions(t, issue.database, issue.spec)
	step := NewDecisionStep(issue.database, "", nil)
	step.UseDocuments(issue.service)
	pass, err := step.RestoreAndConvert(t.Context(), "DOC", false, false)
	if err != nil || len(pass.Done) != 0 || len(pass.Failed) != 1 || pass.Failed[0].Issue != "DOC-1" || !strings.Contains(pass.Failed[0].Err.Error(), "unresolved") {
		t.Fatalf("the third phase answered %v, did %+v and failed %+v, want DOC-1 failed on the unresolved type of its block", err, pass.Done, pass.Failed)
	}
	if after := specVersions(t, issue.database, issue.spec); after != before {
		t.Errorf("the spec has %d versions after the refused restore, want the %d it had", after, before)
	}
	rows := askRowsOn(t, issue.service, issue.spec)
	if at := slices.IndexFunc(rows, func(row model.Ask) bool { return blockOf(row) == block }); at < 0 || rows[at].State != "answered" || rows[at].ID != held {
		t.Errorf("the spec's asks are %s, want an answered ask on %s (%q where its row was)", askRowSummaries(rows), block, held)
	}
}
