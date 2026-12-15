package texttreefill

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// openFill is a migrated database of this test's own and the pool the pass works through, holding
// no stored text but the ones the test seeds. The migrations seed the lens catalogue
// (20261123174710 and 20261123174720), whose kinds' words and sources' standards and references
// are stored texts the pass takes as it takes any other, so openFill deletes those rows: each test
// counts the texts it seeded.
func openFill(t *testing.T) (*store.Store, *store.Pool) {
	t.Helper()
	database := storetest.Open(t)
	seed(t, database, `delete from graph_nodes where kind in ('`+kindLensKind+`', '`+kindConstraint+`')`)
	fill, err := database.Pool.TextTrees()
	if err != nil {
		t.Fatalf("open the display tree fill's pool: %v", err)
	}
	return database, fill
}

// seed runs each statement against the database, failing the test on the first that will not run.
// Each is sent on its own with no arguments, which is how a statement holding several of them
// reaches Postgres whole.
func seed(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
}

// storedTreeOf is the tree the table holds for text in mode, and whether it holds one at all.
func storedTreeOf(t *testing.T, fill *store.Pool, mode pmdoc.DisplayMode, text string) ([]byte, bool) {
	t.Helper()
	key := texttrees.Key{Sum: pmdoc.TextSum(text), Mode: mode}
	stored, err := texttrees.New(fill).ReadKeys(context.Background(), []texttrees.Key{key})
	if err != nil {
		t.Fatalf("read the stored tree of %.40q: %v", text, err)
	}
	tree, held := stored[key]
	return tree, held
}

// withFillBatch stands the pass at a batch size of its own for one test, so a handful of seeded
// texts takes the several batches a corpus takes.
func withFillBatch(t *testing.T, size int) {
	t.Helper()
	was := fillBatch
	fillBatch = size
	t.Cleanup(func() { fillBatch = was })
}

// withRetainBatch stands the retention at a batch size of its own for one test, so a handful of
// seeded trees takes the several batches a table of them takes.
func withRetainBatch(t *testing.T, size int) {
	t.Helper()
	was := retainBatch
	retainBatch = size
	t.Cleanup(func() { retainBatch = was })
}

// The stored texts of one of every kind of row that holds one, each distinct so that each has a
// row of its own in the table.
const (
	commentBody       = "The *staging* run is green; see [the log](https://example.test/log)."
	messageBody       = "**Hold** the deploy until the migration lands."
	broadcastBody     = "# Maintenance\n\nThe database is read-only for ten minutes.\n"
	askQuestion       = "Ship the ~~draft~~ release today?"
	askOptionLabel    = "Ship it"
	askOptionDetail   = "Roll the release out to **every** pod."
	askAnswerText     = "Ship it, but hold the `--force` flag."
	withdrawnQuestion = "Should the old index be dropped in the same deploy?"
	resolutionReason  = "Answered in [the thread](https://example.test/thread)."
	versionMarkdown   = "## The plan\n\n1. Migrate the table.\n2. Deploy the readers.\n"
	reviewReason      = "The migration needs a `down` of its own."
	resultObserved    = "Ran `go test ./...`: **ok**, 0 failed."
	componentProse    = "The **front door** terminates TLS and routes by host."
)

// seededBodies are the texts of seedOneOfEveryKind a reader is shown as a body - a comment's, a
// message's and a broadcast's - which the pass stores in the body mode (texttrees.ModeOfKind); it
// stores every other kind's in the latest mode.
var seededBodies = []string{commentBody, messageBody, broadcastBody}

// seedOneOfEveryKind writes one row of every kind of row outside graph_nodes that holds a stored
// text, by direct SQL and not through a write path, which is what a text written before this table
// existed is.
func seedOneOfEveryKind(t *testing.T, database *store.Store) []string {
	t.Helper()
	const artifactID = "11111111-1111-4111-8111-111111111111"
	const author = `'{"kind":"user","id":"alice"}'`
	seed(t, database,
		`insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('TEST-1', 'TEST', 1, 'Test issue', `+author+`, 'U')`,
		`insert into comments (issue_key, author, body) values ('TEST-1', `+author+`, '`+commentBody+`')`,
		`insert into messages (issue_key, author, body) values ('TEST-1', `+author+`, '`+messageBody+`')`,
		`insert into broadcasts (author, body, delivery) values (`+author+`, '`+broadcastBody+`', 'all')`,
		`insert into asks (issue_key, author, question, options, state, answer) values (
			'TEST-1', `+author+`, '`+askQuestion+`',
			'[{"id":"o1","label":"`+askOptionLabel+`","description":"`+askOptionDetail+`"}]',
			'answered',
			'{"user":"alice","selected":["o1"],"text":"`+askAnswerText+`","at":"2026-11-01T00:00:00Z"}')`,
		`insert into asks (issue_key, author, question, state, resolution) values (
			'TEST-1', `+author+`, '`+withdrawnQuestion+`', 'resolved',
			'{"kind":"withdrawn","reason":"`+resolutionReason+`","actor":{"kind":"user","id":"alice"},"at":"2026-11-01T00:00:00Z"}')`,
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ('`+artifactID+`', 'TEST-1', 'TEST', 'plan', 'Plan', 'doc', `+author+`)`,
		`insert into artifact_versions (artifact_id, number, markdown)
			values ('`+artifactID+`', 1, '`+versionMarkdown+`')`,
		`insert into artifact_reviews (artifact_id, version, state, actor, reason)
			values ('`+artifactID+`', 1, 'changes_requested', `+author+`, '`+reviewReason+`')`,
		`insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
			check_version, check_sha256, role, observed, commit_sha, verdict, actor)
			values ('TEST-1', 'TEST-1', '`+artifactID+`', 'k1', 1, 'sum', 'tester', '`+resultObserved+`',
			'`+strings.Repeat("a", 40)+`', 'pass', `+author+`)`,
		`insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('TEST', 'acme/repo', 'main', 1, `+author+`)`,
		`insert into architecture_snapshots (project_key, commit, files)
			values ('TEST', 'deadbeef', '{}')`,
		`insert into components (project_key, id, title, prose, snapshot_id, source_id)
			select 'TEST', 'front-door', 'Front door', '`+componentProse+`', snapshot.id, source.id
			  from architecture_snapshots snapshot, architecture_sources source
			 where snapshot.project_key = 'TEST' and source.project_key = 'TEST'`,
	)
	return []string{
		commentBody, messageBody, broadcastBody,
		askQuestion, askOptionLabel, askOptionDetail, askAnswerText,
		withdrawnQuestion, resolutionReason,
		versionMarkdown, reviewReason, resultObserved, componentProse,
	}
}

// Every kind of row outside graph_nodes that holds a stored text is one the pass reaches
// (TestTheFillStoresTheTreeOfEveryNodeModelText has the node model's), the two the API's census
// cannot see among them: a broadcast's body and a direct message's. Each text's stored tree is
// the bytes a reader is served, in the mode the reader is shown it in - a body in the body mode,
// which no latest-mode row of it stands beside, and every other text in the latest mode - so a
// read of it after the pass copies them and parses nothing. The pass takes one row a batch, so it
// crosses from each kind to the next at a batch's edge and reads every kind past a key, the
// component's pair of a project and an id among them: nine rows, two of them asks, and a last batch
// that finds none past the component.
func TestTheFillStoresTheTreeOfEveryKindOfStoredText(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	texts := seedOneOfEveryKind(t, database)
	withFillBatch(t, 1)

	done, err := fillVersion(ctx, fill, pmdoc.DisplayTreeVersionNow(), unpaced())
	if err != nil {
		t.Fatalf("fill the seeded texts: %v", err)
	}
	if !done.finished {
		t.Errorf("the pass did not finish; it took %d texts in %d batches", done.texts, done.batches)
	}
	if done.texts != len(texts) || done.rows != 9 || done.batches != 10 {
		t.Errorf("the pass took %d texts of %d rows in %d batches, want the %d seeded of 9 rows in 10 batches",
			done.texts, done.rows, done.batches, len(texts))
	}
	for _, text := range texts {
		mode := pmdoc.DisplayLatest
		if slices.Contains(seededBodies, text) {
			mode = pmdoc.DisplayBody
			if _, held := storedTreeOf(t, fill, pmdoc.DisplayLatest, text); held {
				t.Errorf("the body %q has a latest-mode tree, which no reader of a body asks for", text)
			}
		}
		tree, held := storedTreeOf(t, fill, mode, text)
		if !held {
			t.Errorf("no stored tree of %q in mode %d", text, mode)
			continue
		}
		if want := pmdoc.DisplayJSON(text, mode); !bytes.Equal(tree, want) {
			t.Errorf("the stored tree of %q is\n\t%s\nwant\n\t%s", text, tree, want)
		}
	}
}

// nodeModelText is one stored text of a node-model kind that seedNodeModelTexts writes: the kind
// of its row, the field it stands in, and the text.
type nodeModelText struct{ kind, field, text string }

// seedNodeModelTexts writes one row of graph_nodes of each node-model kind that holds a stored
// text - a risk, a constraint of each of its two shapes, a lens, a run of the command bar and a
// lens kind, each holding its texts in its row's attributes, and a finding of the lens, placed
// under it by its part_of tuple as the finding write places one, whose text is its `text` tuple -
// by direct SQL and not through a write path, which is what a text written before its write stored
// its tree is. Each text is distinct, so each has a row of its own in the table.
func seedNodeModelTexts(t *testing.T, database *store.Store) []nodeModelText {
	t.Helper()
	ctx := context.Background()
	const lens = "55555555-5555-4555-8555-555555555555"
	const author = `{"kind":"user","id":"alice"}`
	rows := []struct {
		kind, id string
		texts    map[string]string
	}{
		{kindRisk, "22222222-2222-4222-8222-222222222222", map[string]string{
			graphstore.AttributeHeading:      "The **migration** locks the table.",
			graphstore.AttributeEarlyWarning: "Writes *queue* behind the build.",
			graphstore.AttributePrevention:   "Build the index `concurrently`.",
		}},
		{kindConstraint, "33333333-3333-4333-8333-333333333333", map[string]string{
			graphstore.AttributeStandard:  "RFC **9110**",
			graphstore.AttributeReference: "section *9.2.2*, as [the spec](https://example.test/spec) cites it",
		}},
		{kindConstraint, "44444444-4444-4444-8444-444444444444", map[string]string{
			graphstore.AttributeMeasurement: "p99 *write* latency",
			graphstore.AttributeValue:       "**41** ms",
			graphstore.AttributeTakenWhere:  "the `staging` pod",
		}},
		{kindLens, lens, map[string]string{graphstore.AttributeVerdict: "Keep **one** region."}},
		{kindInteraction, "66666666-6666-4666-8666-666666666666", map[string]string{
			graphstore.AttributeWords: "Which **risk** comes first?",
		}},
		{kindLensKind, "fill-test", map[string]string{graphstore.AttributeWords: "the *fill* lens of this test"}},
	}
	var texts []nodeModelText
	for _, row := range rows {
		attributes, err := json.Marshal(row.texts)
		if err != nil {
			t.Fatalf("encode the attributes of the %s %s: %v", row.kind, row.id, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ($1, $2, $1, 'project', 'live', $3::jsonb, now() - interval '1 minute', $4::jsonb, 0)
		`, row.kind, row.id, string(attributes), author); err != nil {
			t.Fatalf("seed the %s %s: %v", row.kind, row.id, err)
		}
		for field, text := range row.texts {
			texts = append(texts, nodeModelText{kind: row.kind, field: field, text: text})
		}
	}
	finding := nodeModelText{kind: kindFinding, field: graphstore.AttributeText, text: "A second region *doubles* the cost."}
	id := graphstore.FindingID(lens, "f1")
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ($1, $2, $1, 'project', 'live', now() - interval '1 minute', $3::jsonb, 0)
	`, refs.BlockNodeKind, id, author); err != nil {
		t.Fatalf("seed the finding %s: %v", id, err)
	}
	for _, tuple := range []struct{ kind, toKind, toID string }{
		{graphstore.TuplePartOf, kindLens, lens},
		{graphstore.AttributeText, graphstore.KindValue, finding.text},
	} {
		if _, err := database.Pool.Exec(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ($1, $2, $3, $4, $5, now() - interval '1 minute', $6::jsonb, 0)
		`, refs.BlockNodeKind, id, tuple.kind, tuple.toKind, tuple.toID, author); err != nil {
			t.Fatalf("seed the %s tuple of the finding %s: %v", tuple.kind, id, err)
		}
	}
	return append(texts, finding)
}

// The node model's texts are stored texts of graph_nodes - a risk's three, a constraint's five, a
// lens's verdict, a run's words and a lens kind's words in the row's attributes, and a finding's
// text in its `text` tuple - which api's reads answer with their trees under `Dispatch-Trees: 1`.
// Each one written before its write stored its tree gets one from the pass of a version whose pass
// has not run, in the latest mode its reader is shown it in: the bytes that reader is served.
func TestTheFillStoresTheTreeOfEveryNodeModelText(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	texts := seedNodeModelTexts(t, database)
	version := pmdoc.DisplayTreeVersionNow()
	var passes int
	if err := database.Pool.QueryRow(ctx,
		`select count(*)::int from text_tree_rebuild where version = $1`, version).Scan(&passes); err != nil {
		t.Fatalf("read the cursor of version %d: %v", version, err)
	}
	if passes != 0 {
		t.Fatalf("the pass of version %d has run already, so this one proves nothing", version)
	}

	done, err := fillVersion(ctx, fill, version, unpaced())
	if err != nil {
		t.Fatalf("fill the seeded texts: %v", err)
	}
	if !done.finished || done.texts != len(texts) {
		t.Errorf("the pass took %d texts and finished=%v, want the %d seeded and true", done.texts, done.finished, len(texts))
	}
	for _, text := range texts {
		tree, held := storedTreeOf(t, fill, pmdoc.DisplayLatest, text.text)
		if !held {
			t.Errorf("no stored tree of the %s's %s %q", text.kind, text.field, text.text)
			continue
		}
		if want := pmdoc.DisplayJSON(text.text, pmdoc.DisplayLatest); !bytes.Equal(tree, want) {
			t.Errorf("the stored tree of the %s's %s %q is\n\t%s\nwant\n\t%s", text.kind, text.field, text.text, tree, want)
		}
	}
}

// A resumed graph-node batch uses the id portion of the (kind,id) primary key and the time bound.
func TestGraphNodeKeysetResumesPastItsKeyAndKeepsItsTimeBound(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	seed(t, database, `insert into graph_nodes
		(kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values
		('risk','a','risk','project','live','{"heading":"first"}',now()-interval '1 hour','{"kind":"user","id":"alice"}',0),
		('risk','b','risk','project','live','{"heading":"second"}',now()-interval '1 hour','{"kind":"user","id":"alice"}',0),
		('risk','c','risk','project','live','{"heading":"future"}',now()+interval '1 hour','{"kind":"user","id":"alice"}',0)`)
	withFillBatch(t, 1)
	at := cursor{through: time.Now(), kind: kindRisk, id: "a"}
	texts, rows, next, err := nextBatch(ctx, fill, at)
	if err != nil {
		t.Fatalf("read the graph-node batch: %v", err)
	}
	if rows != 1 || len(texts) != 1 || texts[0].Text != "second" || next.id != "b" || next.kind != kindRisk {
		t.Fatalf("resumed graph-node batch: rows=%d texts=%v cursor=%+v; want only second at risk/b", rows, texts, next)
	}
	texts, rows, _, err = nextBatch(ctx, fill, next)
	if err != nil || rows != 0 || len(texts) != 0 {
		t.Fatalf("batch past risk/b: rows=%d texts=%v err=%v; future node must be excluded", rows, texts, err)
	}
}

// seedBroadcasts writes count broadcasts, each a minute older than the one before it, and answers
// them newest first. A broadcast carries no foreign key of its own, so a corpus of them is a
// corpus of stored texts and nothing else.
func seedBroadcasts(t *testing.T, database *store.Store, count int) []string {
	t.Helper()
	bodies := make([]string, count)
	for index := range bodies {
		bodies[index] = fmt.Sprintf("Broadcast **%d** of the seeded corpus.", index)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into broadcasts (author, body, delivery, created_at)
		select '{"kind":"user","id":"alice"}', body, 'all', now() - make_interval(mins => ordinality::int)
		  from unnest($1::text[]) with ordinality as seeded (body, ordinality)
	`, bodies); err != nil {
		t.Fatalf("seed %d broadcasts: %v", count, err)
	}
	return bodies
}

// A pass that stops - a shutdown, a deploy, a pod replaced - starts again at the cursor its last
// batch committed, and takes only the texts past it. The cursor is the kind the batch reached and
// the last key it stored of that kind, in the kind's key order. Making the cursor's write the thing
// under test is what the negative control turns off: a pass that stores its batch and leaves the
// cursor where it was reads the whole corpus again on the next process.
func TestTheFillResumesFromItsCursorRatherThanStartingAgain(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	const seeded = 6
	seedBroadcasts(t, database, seeded)
	withFillBatch(t, 2)
	version := pmdoc.DisplayTreeVersionNow()

	// One batch, as far as a process that is stopped right after its first batch commits gets.
	at, err := openCursor(ctx, fill, version)
	if err != nil {
		t.Fatalf("open the cursor: %v", err)
	}
	first, err := fillOneBatch(ctx, fill, texttrees.New(fill), version, at)
	if err != nil {
		t.Fatalf("take the first batch: %v", err)
	}
	if first.texts != 2 || first.next.done {
		t.Fatalf("the first batch took %d texts and said done=%v, want 2 and false", first.texts, first.next.done)
	}
	var kind, after, second string
	if err := database.Pool.QueryRow(ctx, `
		select kind, after_id, (select id::text from broadcasts order by id offset 1 limit 1)
		  from text_tree_rebuild where version = $1
	`, version).Scan(&kind, &after, &second); err != nil {
		t.Fatalf("read the cursor row: %v", err)
	}
	if kind != kindBroadcast || after != second {
		t.Errorf("the cursor row reads kind %q after %q, want %q after %q, the second broadcast in key order",
			kind, after, kindBroadcast, second)
	}

	// The process that comes back reads the cursor, not the clock.
	done, err := fillVersion(ctx, fill, version, unpaced())
	if err != nil {
		t.Fatalf("fill after the restart: %v", err)
	}
	if !done.finished {
		t.Errorf("the pass after the restart did not finish")
	}
	if want := seeded - first.texts; done.texts != want {
		t.Errorf("the pass after the restart took %d texts, want the %d past the cursor: it started again rather than resuming",
			done.texts, want)
	}
}

// A pass reads only the rows written before its time bound, text_tree_rebuild.through: a row
// written at or after it was stored by its write, or by a pass of the release before, which moves
// the bound down past the rows it stores. Of six broadcasts, the three written after a bound set
// between them get no tree from the pass, and the three before it do.
func TestTheFillReadsOnlyTheRowsBeforeItsTimeBound(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	bodies := seedBroadcasts(t, database, 6)
	version := pmdoc.DisplayTreeVersionNow()
	if _, err := database.Pool.Exec(ctx, `
		insert into text_tree_rebuild (version, through) values ($1, now() - interval '3 minutes 30 seconds')
	`, version); err != nil {
		t.Fatalf("write the bound: %v", err)
	}

	done, err := fillVersion(ctx, fill, version, unpaced())
	if err != nil || !done.finished {
		t.Fatalf("fill under the bound: finished=%v, %v", done.finished, err)
	}
	for index, body := range bodies {
		_, held := storedTreeOf(t, fill, pmdoc.DisplayBody, body)
		if before := index >= 3; held != before {
			t.Errorf("broadcast %d, written %d minutes ago, has a tree: %v, want %v", index, index+1, held, before)
		}
	}
}

// Each non-finding source can read its rows in primary-key order without a sort. This test prices
// out sorts and sequential and bitmap scans; it proves an ordered path exists, not that the
// planner chooses it. The finding source's default plan is checked separately below.
func TestEachKindsBatchReadsItsPrimaryKeyInOrder(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	for _, source := range treeSources {
		if source.kind == kindFinding {
			continue
		}
		table := strings.Fields(source.from)[0]
		for name, query := range map[string]string{"first": source.firstQuery, "after": source.afterQuery} {
			args := []any{time.Now(), fillBatch}
			if name == "after" {
				args = append(source.afterArgs(cursor{through: time.Now(), owner: "TEST", id: "00000000-0000-4000-8000-000000000000"}), fillBatch)
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			if _, err := tx.Exec(ctx, `set local enable_sort = off; set local enable_seqscan = off; set local enable_bitmapscan = off`); err != nil {
				t.Fatalf("price out the other plans: %v", err)
			}
			var raw []byte
			err = tx.QueryRow(ctx, `explain (format json) `+query, args...).Scan(&raw)
			_ = tx.Rollback(ctx)
			if err != nil {
				t.Fatalf("explain the %s read of %q: %v", name, source.kind, err)
			}
			var scanned bool
			for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, raw)) {
				if node.Type == "Sort" {
					t.Errorf("the %s read of %q sorts: no index gives its order", name, source.kind)
				}
				if node.Relation == table {
					scanned = true
					if node.Index != table+"_pkey" {
						t.Errorf("the %s read of %q reads %s by %q (%s), want its primary key's index %s_pkey",
							name, source.kind, table, node.Index, node, table)
					}
				}
			}
			if !scanned {
				t.Errorf("the %s read of %q has no scan of %s in its plan", name, source.kind, table)
			}
		}
	}
}

// The finding source's default plan must find blocks through lens placements and probe the block
// primary key by id rather than scan all block nodes. The fixture has one lens per finding.
func TestFindingBatchDefaultPlanProbesBlocksById(t *testing.T) {
	ctx := context.Background()
	database, _ := openFill(t)
	for _, query := range []string{
		`insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event)
		 select 'lens', lpad(n::text,12,'0'), 'lens','project','live','{}', now()-interval '1 hour',
		        '{"kind":"user","id":"alice"}',0 from generate_series(1,3000) n`,
		`insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event)
		 select 'block', 'lens/'||lpad(n::text,12,'0')||'#f1', 'block','project','live','{}',
		        now()-interval '1 hour','{"kind":"user","id":"alice"}',0 from generate_series(1,3000) n`,
		`insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
		 select 'block','lens/'||lpad(n::text,12,'0')||'#f1','part_of','lens',lpad(n::text,12,'0'),
		        now()-interval '1 hour','{"kind":"user","id":"alice"}',0,true from generate_series(1,3000) n`,
		`insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
		 select 'block','lens/'||lpad(n::text,12,'0')||'#f1','text','value','finding '||n,
		        now()-interval '1 hour','{"kind":"user","id":"alice"}',0,true from generate_series(1,3000) n`,
	} {
		seed(t, database, query)
	}
	seed(t, database, `analyze graph_nodes`, `analyze graph_tuples`)
	index, err := treeSourceAt(kindFinding)
	if err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := database.Pool.QueryRow(ctx, `explain (format json) `+treeSources[index].firstQuery, time.Now(), fillBatch).Scan(&raw); err != nil {
		t.Fatalf("explain the finding batch: %v", err)
	}
	var found bool
	for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, raw)) {
		if node.Relation != "graph_nodes" || node.Alias != "stored" {
			continue
		}
		found = true
		if node.Index != "graph_nodes_pkey" || !strings.Contains(node.IndexCond, "id =") {
			t.Errorf("finding batch scans stored blocks without an id probe: %s, condition %q", node, node.IndexCond)
		}
	}
	if !found {
		t.Fatal("finding batch plan has no scan of stored graph_nodes")
	}
}

// A finished pass is finished: the version's row says done, and a later tick takes no batch at
// all. That is what keeps an hourly loop from reading the whole corpus once an hour for the life
// of a build.
func TestTheFillEndsDoneAndTakesNoFurtherBatch(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	seedBroadcasts(t, database, 3)
	version := pmdoc.DisplayTreeVersionNow()

	done, err := fillVersion(ctx, fill, version, unpaced())
	if err != nil {
		t.Fatalf("fill the seeded texts: %v", err)
	}
	if !done.finished || done.texts != 3 {
		t.Fatalf("the pass took %d texts and finished=%v, want 3 and true", done.texts, done.finished)
	}
	var finished bool
	if err := database.Pool.QueryRow(ctx,
		`select done from text_tree_rebuild where version = $1`, version).Scan(&finished); err != nil {
		t.Fatalf("read the cursor row: %v", err)
	}
	if !finished {
		t.Error("the cursor row of the finished version does not say done")
	}

	again, err := fillVersion(ctx, fill, version, unpaced())
	if err != nil {
		t.Fatalf("run the finished pass again: %v", err)
	}
	if again.batches != 0 || again.texts != 0 {
		t.Errorf("the tick after the pass finished took %d texts in %d batches, want none",
			again.texts, again.batches)
	}
}

// A deploy that raises the display parser version is a deploy whose reads miss every stored tree,
// because a tree is served only at the version that read it. The pass keys on the version this
// build runs at, finds no finished row for it, and stores the new version's trees beside the old
// ones.
func TestAVersionBumpStartsAPassThatStoresTheNewVersionsTrees(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	bodies := seedBroadcasts(t, database, 3)
	was := pmdoc.DisplayTreeVersionNow()

	if _, err := fillVersion(ctx, fill, was, unpaced()); err != nil {
		t.Fatalf("fill at this version: %v", err)
	}
	restore := pmdoc.SetDisplayTreeVersionForTest(was + 1)
	defer restore()
	done, err := fillVersion(ctx, fill, pmdoc.DisplayTreeVersionNow(), unpaced())
	if err != nil {
		t.Fatalf("fill at the next version: %v", err)
	}
	if !done.finished || done.texts != len(bodies) {
		t.Fatalf("the pass at the next version took %d texts and finished=%v, want %d and true",
			done.texts, done.finished, len(bodies))
	}
	for _, body := range bodies {
		if _, held := storedTreeOf(t, fill, pmdoc.DisplayBody, body); !held {
			t.Errorf("no tree of %q at the new version", body)
		}
	}
	// The version before this one keeps its rows: the pods still running it read them.
	rows := versionCounts(t, database)
	if rows[was] != len(bodies) || rows[was+1] != len(bodies) {
		t.Errorf("the table holds %v, want %d rows at each of versions %d and %d", rows, len(bodies), was, was+1)
	}
}

// The retention drops no version while this build's own fill is unfinished: a pass stopped before
// its fill reached the end leaves the old version whole, and the pass that
// finishes the fill then drops it. The two would otherwise run over the same table at the same
// time, the delete of one version beside the inserts of another.
func TestTheRetentionWaitsUntilThisBuildsFillHasFinished(t *testing.T) {
	ctx := context.Background()
	database, _ := openFill(t)
	now := pmdoc.DisplayTreeVersionNow()
	seedTrees(t, database, now-2, 5)
	seedTrees(t, database, now-1, 5)
	seed(t, database, fmt.Sprintf(`insert into text_tree_builds (build_commit, version) values ('previous', %d)`, now-1))
	seedBroadcasts(t, database, 6)
	withFillBatch(t, 2)
	fake := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	stopped := newRestRecorder(fake)
	stopped.stop = func(rests int) bool { return rests == 0 }

	pass(ctx, database.Pool, stopped.pace(discard), "current")
	if counts := versionCounts(t, database); counts[now-2] != 5 || counts[now] != 2 {
		t.Fatalf("a pass stopped after its first batch left %v, want the 5 rows of version %d kept and the 2 trees of that batch at %d",
			counts, now-2, now)
	}

	pass(ctx, database.Pool, newRestRecorder(fake).pace(discard), "current")
	if counts := versionCounts(t, database); len(counts) != 2 || counts[now-1] != 5 || counts[now] != 6 {
		t.Errorf("the pass that finished the fill left %v, want 5 rows at version %d and 6 at %d and none at %d",
			counts, now-1, now, now-2)
	}
}

// versionCounts is how many rows text_trees holds at each display parser version.
func versionCounts(t *testing.T, database *store.Store) map[int]int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select version, count(*)::int from text_trees group by version`)
	if err != nil {
		t.Fatalf("count the stored trees by version: %v", err)
	}
	defer rows.Close()
	counts := map[int]int{}
	for rows.Next() {
		var version, count int
		if err := rows.Scan(&version, &count); err != nil {
			t.Fatalf("count the stored trees by version: %v", err)
		}
		counts[version] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the stored trees by version: %v", err)
	}
	return counts
}

// seedTrees writes count rows of text_trees at version, each with a sum of its own, and the
// version's finished cursor. The tree bytes are no reading of any text: the retention reads none.
func seedTrees(t *testing.T, database *store.Store, version, count int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into text_trees (sum, mode, version, tree)
		select sha256(convert_to($1::integer || '/' || n, 'UTF8')), 0, $1::integer, '\x7b7d'::bytea
		  from generate_series(1, $2) n
	`, version, count); err != nil {
		t.Fatalf("seed %d trees at version %d: %v", count, version, err)
	}
	if _, err := database.Pool.Exec(context.Background(),
		`insert into text_tree_rebuild (version, through, done) values ($1, now(), true)`, version); err != nil {
		t.Fatalf("write the cursor of version %d: %v", version, err)
	}
}

// The retention deletes older versions in batches of at most retainBatch rows, one statement each
// and a rest after each as long as it ran, and then the cursor of every version it dropped.
func TestTheRetentionDeletesInBatchesAndKeepsTheBuildVersions(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	now := pmdoc.DisplayTreeVersionNow()
	seedTrees(t, database, now-3, 7)
	seedTrees(t, database, now-2, 18)
	seedTrees(t, database, now-1, 4)
	seedTrees(t, database, now, 3)
	seed(t, database, fmt.Sprintf(`insert into text_tree_builds (build_commit, version) values ('previous', %d)`, now-1))
	withRetainBatch(t, 10)
	fake := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	fill, tracer := tracedFill(t, database, fake, 100*time.Millisecond)
	rests := newRestRecorder(fake)

	done, err := retain(ctx, fill, now, "current", rests.pace(discard))
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	if done.trees != 25 || done.cursors != 2 {
		t.Errorf("the retention deleted %d trees and %d cursors, want 25 and 2", done.trees, done.cursors)
	}
	if want := []int64{10, 10, 5}; !slices.Equal(tracer.deletes, want) {
		t.Errorf("the retention deleted %v rows a statement, want %v: batches of at most %d", tracer.deletes, want, retainBatch)
	}
	if len(rests.rests) != 2 {
		t.Errorf("the retention rested %d times, want once after each of its two full batches: %+v", len(rests.rests), rests.rests)
	}
	for index, rest := range rests.rests {
		if rest.worked <= 0 || rest.rested < rest.worked {
			t.Errorf("rest %d was %s after %s of work, want at least as long as the work", index, rest.rested, rest.worked)
		}
	}
	counts := versionCounts(t, database)
	if len(counts) != 2 || counts[now] != 3 || counts[now-1] != 4 {
		t.Errorf("the table holds %v, want 4 rows at version %d and 3 at %d", counts, now-1, now)
	}
	var cursors []int
	rows, err := database.Pool.Query(ctx, `select version from text_tree_rebuild order by version`)
	if err != nil {
		t.Fatalf("read the cursors: %v", err)
	}
	if cursors, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
		t.Fatalf("read the cursors: %v", err)
	}
	if want := []int{now - 1, now}; !slices.Equal(cursors, want) {
		t.Errorf("the cursors left are those of versions %v, want %v", cursors, want)
	}

	// Nothing is deleted twice, and a second pass of the retention finds nothing to do.
	again, err := retain(ctx, fill, now, "current", rests.pace(discard))
	if err != nil {
		t.Fatalf("run the retention again: %v", err)
	}
	if again.trees != 0 || again.cursors != 0 {
		t.Errorf("the second retention deleted %d trees and %d cursors, want none", again.trees, again.cursors)
	}
}

// The bound never rises above the version this build runs at, even when newer trees exist.
func TestTheRetentionNeverDeletesTheVersionThisBuildRunsAt(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	now := pmdoc.DisplayTreeVersionNow()
	table := texttrees.New(fill)
	for _, version := range []int{now, now + 1, now + 2} {
		restore := pmdoc.SetDisplayTreeVersionForTest(version)
		if err := table.Store(ctx, pmdoc.DisplayLatest, fmt.Sprintf("A text stored at version %d.", version)); err != nil {
			t.Fatalf("store a tree at version %d: %v", version, err)
		}
		restore()
	}

	done, err := retain(ctx, fill, now, "current", unpaced())
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	if done.trees != 0 {
		t.Errorf("the retention deleted %d rows, want none: the two newest versions are above this build's", done.trees)
	}
	if counts := versionCounts(t, database); counts[now] != 1 {
		t.Errorf("the table holds %v, want the row at this build's version %d", counts, now)
	}
}

// withRetainBytes stands the retention at a batch of stored tree of its own for one test, so a
// handful of seeded trees takes the several batches a table of them takes.
func withRetainBytes(t *testing.T, bytes int) {
	t.Helper()
	was := retainBatchBytes
	retainBatchBytes = bytes
	t.Cleanup(func() { retainBatchBytes = was })
}

// randomTrees are count trees of size random bytes each, which Postgres cannot compress, so each
// is stored out of line at its own size.
func randomTrees(random *rand.Rand, count, size int) [][]byte {
	trees := make([][]byte, count)
	for index := range trees {
		trees[index] = make([]byte, size)
		for at := range trees[index] {
			trees[index][at] = byte(random.Uint32())
		}
	}
	return trees
}

// retainStatement is one statement of the retention on the pool a retainTrace traces: its SQL and
// arguments, whether its connection was inside a transaction as it began or as it ended, and the
// rows below the trace's bound it deleted and their stored bytes (pg_column_size), read on another
// pool once it ended.
type retainStatement struct {
	sql           string
	args          []any
	inTransaction bool
	rows, bytes   int64
}

// retainTrace records every statement on the pool it traces (storetest.Traced) that names the
// retention's tables, in the order they began.
type retainTrace struct {
	t          *testing.T
	database   *store.Store
	below      int
	mu         sync.Mutex
	statements []*retainStatement
	rows       int64
	bytes      int64
}

type retainStatementKey struct{}

// newRetainTrace is a retainTrace of the rows of text_trees below the version below, which reads
// them as they stand before the first statement.
func newRetainTrace(t *testing.T, database *store.Store, below int) *retainTrace {
	trace := &retainTrace{t: t, database: database, below: below}
	trace.rows, trace.bytes = trace.left()
	return trace
}

// left is the rows of text_trees below the trace's bound and their stored bytes.
func (r *retainTrace) left() (rows, bytes int64) {
	if err := r.database.Pool.QueryRow(context.Background(), `
		select count(*), coalesce(sum(pg_column_size(tree)), 0) from text_trees where version < $1
	`, r.below).Scan(&rows, &bytes); err != nil {
		r.t.Errorf("count the trees below version %d: %v", r.below, err)
	}
	return rows, bytes
}

func (r *retainTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "text_tree") {
		return ctx
	}
	statement := &retainStatement{sql: data.SQL, args: data.Args, inTransaction: conn.PgConn().TxStatus() != 'I'}
	r.mu.Lock()
	r.statements = append(r.statements, statement)
	r.mu.Unlock()
	return context.WithValue(ctx, retainStatementKey{}, statement)
}

func (r *retainTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	statement, ok := ctx.Value(retainStatementKey{}).(*retainStatement)
	if !ok {
		return
	}
	rows, bytes := r.left()
	r.mu.Lock()
	defer r.mu.Unlock()
	statement.inTransaction = statement.inTransaction || conn.PgConn().TxStatus() != 'I'
	statement.rows, statement.bytes = r.rows-rows, r.bytes-bytes
	r.rows, r.bytes = rows, bytes
}

// retainTraced runs the retention once at version on the fill's pool of a pool a retainTrace of
// the rows below below traces, and answers what it did and that trace.
func retainTraced(t *testing.T, database *store.Store, version, below int) (retained, *retainTrace) {
	t.Helper()
	trace := newRetainTrace(t, database, below)
	fill, err := storetest.Traced(t, database.Pool, trace, nil).TextTrees()
	if err != nil {
		t.Fatalf("open the display tree fill's pool: %v", err)
	}
	done, err := retain(context.Background(), fill, version, "current", unpaced())
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	return done, trace
}

// explainedBlocks runs EXPLAIN (ANALYZE, BUFFERS) of statement as it ran and answers the shared
// blocks its execution touched, read or found in shared buffers: on a cold cache, every one of
// them is a read.
func explainedBlocks(t *testing.T, database *store.Store, statement *retainStatement) int64 {
	t.Helper()
	var explained string
	if err := database.Pool.QueryRow(context.Background(),
		"explain (analyze, buffers, format json) "+statement.sql, statement.args...).Scan(&explained); err != nil {
		t.Fatalf("explain %q: %v", statement.sql, err)
	}
	var plans []struct {
		Plan struct {
			Hit  int64 `json:"Shared Hit Blocks"`
			Read int64 `json:"Shared Read Blocks"`
		}
	}
	if err := json.Unmarshal([]byte(explained), &plans); err != nil || len(plans) != 1 {
		t.Fatalf("read the plan of %q: %v\n%s", statement.sql, err, explained)
	}
	return plans[0].Plan.Hit + plans[0].Plan.Read
}

// retainProbeBlocks is the most blocks the retention's statements touch, all of them together,
// when there is nothing to delete: two descents of text_trees_version from its high end and a heap
// page for each, which find the two newest versions, one descent from its low end, which finds no
// row below the older of them, text_tree_rebuild's page, and the reads of the fleet's builds
// (text_tree_builds, server_processes and server_build_announcements), which hold a row a build
// or a process, none of them in this test. A level more of the index is a few more.
const retainProbeBlocks = 30

// The retention reads a few pages to find the two newest versions, however many rows the newest
// holds: of 100,000 rows at this build's version and one at the version before it, with nothing
// below that to delete, the retention's statements touch at most retainProbeBlocks blocks all
// told. A scan of the distinct versions reads past every index entry of the newest version,
// visiting its heap pages, before it meets the second.
func TestTheRetentionsReadsDoNotGrowWithTheNewestVersionsRows(t *testing.T) {
	database, _ := openFill(t)
	now := pmdoc.DisplayTreeVersionNow()
	seedTrees(t, database, now, 100000)
	seedTrees(t, database, now-1, 1)

	done, trace := retainTraced(t, database, now, now-1)
	if done.trees != 0 || done.cursors != 0 {
		t.Errorf("the retention deleted %d trees and %d cursors, want none", done.trees, done.cursors)
	}
	if counts := versionCounts(t, database); counts[now] != 100000 || counts[now-1] != 1 || len(counts) != 2 {
		t.Errorf("the table holds %v, want 100000 rows at version %d and one at %d", counts, now, now-1)
	}
	var blocks int64
	for _, statement := range trace.statements {
		touched := explainedBlocks(t, database, statement)
		t.Logf("%d blocks: %s", touched, strings.Join(strings.Fields(statement.sql), " "))
		blocks += touched
	}
	if len(trace.statements) == 0 {
		t.Fatal("the retention sent no statement naming its tables")
	}
	if blocks > retainProbeBlocks {
		t.Errorf("the retention's statements touched %d blocks over 100000 rows of the newest version, want at most %d",
			blocks, retainProbeBlocks)
	}
}

// An old version of more rows than a batch is deleted whole, a batch a statement and a statement a
// transaction: of 23 rows below the two newest versions at a batch of 5 rows, every statement of
// the retention begins and ends outside a transaction, none deletes more than 5 of them, and they
// are all gone, by at least five statements, with the version's cursor. One delete of the whole
// version is one transaction as long as the version is large.
func TestTheRetentionDeletesAnOldVersionABatchATransaction(t *testing.T) {
	database, _ := openFill(t)
	now := pmdoc.DisplayTreeVersionNow()
	const old, batch = 23, 5
	withRetainBatch(t, batch)
	for version, count := range map[int]int{now - 2: old, now - 1: 2, now: 3} {
		seedTrees(t, database, version, count)
	}

	done, trace := retainTraced(t, database, now, now-1)
	if done.trees != old || done.cursors != 1 {
		t.Errorf("the retention deleted %d trees and %d cursors, want %d and 1", done.trees, done.cursors, old)
	}
	if counts := versionCounts(t, database); len(counts) != 2 || counts[now-1] != 2 || counts[now] != 3 {
		t.Errorf("the table holds %v, want 2 rows at version %d and 3 at %d", counts, now-1, now)
	}
	deleting := 0
	for _, statement := range trace.statements {
		query := strings.Join(strings.Fields(statement.sql), " ")
		if statement.inTransaction {
			t.Errorf("the statement %q ran inside a transaction, want one of its own", query)
		}
		if statement.rows > batch {
			t.Errorf("the statement %q deleted %d rows of version %d, want at most a batch of %d", query, statement.rows, now-2, batch)
		}
		if statement.rows > 0 {
			deleting++
		}
	}
	if want := (old + batch - 1) / batch; deleting < want {
		t.Errorf("%d statements deleted the %d rows of version %d, want at least %d of at most %d rows each",
			deleting, old, now-2, want, batch)
	}
}

// A batch holds at most retainBatchBytes of stored tree, or one row whose tree alone is larger:
// of six trees of 6,000 bytes and one of 20,000 below the two newest versions, at a batch of two
// and a half 6,000-byte trees, every statement deletes at most that many stored bytes or a single
// row, and every row is deleted.
func TestARetentionBatchHoldsAtMostItsBytesOfStoredTree(t *testing.T) {
	database, _ := openFill(t)
	now := pmdoc.DisplayTreeVersionNow()
	random := rand.New(rand.NewPCG(3, 4))
	trees := randomTrees(random, 6, 6000)
	trees = slices.Insert(trees, 3, randomTrees(random, 1, 20000)...)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into text_trees (sum, mode, version, tree)
		select sha256(tree), 0, $1, tree from unnest($2::bytea[]) with ordinality as seeded (tree, at) order by at
	`, now-2, trees); err != nil {
		t.Fatalf("seed the trees of version %d: %v", now-2, err)
	}
	seedTrees(t, database, now-1, 1)
	seedTrees(t, database, now, 1)
	var stored int
	if err := database.Pool.QueryRow(context.Background(),
		`select min(pg_column_size(tree)) from text_trees where version = $1`, now-2).Scan(&stored); err != nil {
		t.Fatalf("read the stored size of a tree: %v", err)
	}
	budget := 2*stored + stored/2
	withRetainBytes(t, budget)

	done, trace := retainTraced(t, database, now, now-1)
	if done.trees != int64(len(trees)) {
		t.Errorf("the retention deleted %d trees, want %d", done.trees, len(trees))
	}
	if counts := versionCounts(t, database); len(counts) != 2 {
		t.Errorf("the table holds %v, want only versions %d and %d", counts, now-1, now)
	}
	for _, statement := range trace.statements {
		if statement.rows > 1 && statement.bytes > int64(budget) {
			t.Errorf("the statement %q deleted %d rows holding %d stored bytes, want at most %d bytes or one row",
				strings.Join(strings.Fields(statement.sql), " "), statement.rows, statement.bytes, budget)
		}
	}
}

// The shape of the corpus this change shipped against: 140,622 stored texts holding 5.8 GB of
// markdown, an average of 41.2 KB a text, most of them short and a few very long - an issue
// comment is a paragraph, a document version is the whole document and every version of it is a
// text of its own. The buckets below are a mix of that average and that skew: per thousand texts,
// 600 of a few hundred bytes, 250 of a few kilobytes, 100 of tens of kilobytes, 42 of hundreds
// and 8 of megabytes, which the generator writes as 42 KB a text, since it fills each bucket's
// size with whole sentences and stops just past it.
var corpusMix = []struct {
	texts int
	size  int
}{
	{texts: 600, size: 300},
	{texts: 250, size: 3 << 10},
	{texts: 100, size: 30 << 10},
	{texts: 42, size: 300 << 10},
	{texts: 8, size: 3 << 20},
}

// The real corpus the pass has to get through, from the census this change was specified against
// (sjawhar/legion#2712, INFRA-635).
const (
	corpusTexts = 140622
	corpusBytes = 5.8e9
	corpusBound = 24 * time.Hour
)

// The pass gets through the whole corpus well inside a day at two workers and at its pace, a rest
// after each batch as long as the batch ran (pacer). What is measured is a pass over a seeded
// corpus of corpusMix's shape - every batch, every reading, every insert and every rest the real
// pass makes - and what is extrapolated from it is the time the same pass takes over 140,622 texts
// and 5.8 GB, by text and by byte, plus the count of the rows left, which is the one read that
// grows with the corpus rather than with the batch: a batch reads its rows by key, but the pass
// counts every row under its bound once as it begins (rowsLeft).
//
// Seeding a corpus of 5.8 GB to measure the same rate would take an hour of a CI run and a disk
// to put it on; the rate per byte and per text is what the bound needs, and that is measured
// here.
func TestTheFillGetsThroughTheCorpusWellWithinADayAtTwoWorkers(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	texts, bytes := seedCorpus(t, database)

	started := time.Now()
	done, err := fillVersion(ctx, fill, pmdoc.DisplayTreeVersionNow(), newPacer(clock.Real(), discard))
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("fill the seeded corpus: %v", err)
	}
	if !done.finished || done.texts != texts {
		t.Fatalf("the pass took %d texts in %d batches and finished=%v, want %d and true",
			done.texts, done.batches, done.finished, texts)
	}

	// The count a pass makes as it begins, over the seeded corpus: every row of every kind under
	// the bound, read once a pass however many batches follow.
	counted := time.Now()
	if _, err := rowsLeft(ctx, fill, cursor{through: time.Now()}); err != nil {
		t.Fatalf("time the count of the rows left: %v", err)
	}
	count := time.Duration(float64(time.Since(counted)) * corpusTexts / float64(texts))

	byText := time.Duration(float64(elapsed) * corpusTexts / float64(texts))
	byByte := time.Duration(float64(elapsed) * corpusBytes / float64(bytes))
	projected := max(byText, byByte) + count

	rows, trees, total, relation := tableSize(t, database)
	if rows != texts {
		t.Errorf("the table holds %d trees, want one for each of the %d texts", rows, texts)
	}
	t.Logf("seeded %d texts, %d bytes of markdown; the pass stored them in %s with %d workers in %d batches",
		texts, bytes, elapsed.Round(time.Millisecond), fillWorkers, done.batches)
	t.Logf("measured rate: %.1f texts a second, %.2f MB of markdown a second",
		float64(texts)/elapsed.Seconds(), float64(bytes)/elapsed.Seconds()/(1<<20))
	t.Logf("text_trees after the pass: %d rows holding %d bytes of tree, %d bytes on disk in all, %d bytes of table",
		rows, trees, total, relation)
	t.Logf("extrapolated to %d texts and %.1f GB: %s by text, %s by byte, %s of the count, %s in all",
		corpusTexts, corpusBytes/1e9, byText.Round(time.Second), byByte.Round(time.Second),
		count.Round(time.Second), projected.Round(time.Second))
	if projected >= corpusBound {
		t.Errorf("the pass projects to %s over the whole corpus, want under %s", projected, corpusBound)
	}
}

// seedCorpus writes broadcasts of corpusMix's shape, newest first, and answers how many texts and
// how many bytes of markdown it wrote. They are written by direct SQL, which is what every text
// written before this table existed is: no row of text_trees comes with them.
//
// One round of the mix is a thousand texts and about 41 MB, which is what CI seeds. An operator
// measuring the whole corpus rather than its rate sets LEGION_FILL_CORPUS_ROUNDS: 140 rounds is
// 140,000 texts and about 5.8 GB, the corpus this change was specified against, and takes a disk
// and an hour that no CI run has (INFRA-635).
func seedCorpus(t *testing.T, database *store.Store) (texts, written int) {
	t.Helper()
	ctx := context.Background()
	// A fixed seed, so two runs of this test measure the same corpus.
	random := rand.New(rand.NewPCG(1, 2))
	minute := 0
	rounds := corpusRounds(t)
	for round := 0; round < rounds; round++ {
		for _, bucket := range corpusMix {
			for taken := 0; taken < bucket.texts; taken += corpusSeedBatch {
				bodies := make([]string, 0, corpusSeedBatch)
				ages := make([]int32, 0, corpusSeedBatch)
				for range min(corpusSeedBatch, bucket.texts-taken) {
					bodies = append(bodies, markdownOfSize(random, bucket.size))
					minute++
					ages = append(ages, int32(minute))
				}
				if _, err := database.Pool.Exec(ctx, `
				insert into broadcasts (author, body, delivery, created_at)
				select '{"kind":"user","id":"alice"}', body, 'all', now() - make_interval(mins => age)
				  from unnest($1::text[], $2::int[]) as seeded (body, age)
			`, bodies, ages); err != nil {
					t.Fatalf("seed %d texts of %d bytes: %v", len(bodies), bucket.size, err)
				}
				for _, body := range bodies {
					written += len(body)
				}
				texts += len(bodies)
			}
		}
	}
	return texts, written
}

// corpusRounds is how many rounds of corpusMix seedCorpus writes: one, which is what CI measures
// the rate from, or what LEGION_FILL_CORPUS_ROUNDS names for an operator measuring a corpus of
// the real one's size. A value that is not a positive number fails the test rather than being
// read as one, so a mistyped run is never reported as the thousand-text run.
func corpusRounds(t *testing.T) int {
	t.Helper()
	written := os.Getenv("LEGION_FILL_CORPUS_ROUNDS")
	if written == "" {
		return 1
	}
	rounds, err := strconv.Atoi(written)
	if err != nil || rounds < 1 {
		t.Fatalf("LEGION_FILL_CORPUS_ROUNDS=%q, want a positive number of rounds of corpusMix", written)
	}
	return rounds
}

// corpusSeedBatch is how many texts one seeding statement carries: enough that the small buckets
// go in one statement each, few enough that the megabyte bucket does not build a statement of
// hundreds of megabytes.
const corpusSeedBatch = 8

// markdownOfSize is about size bytes of the markdown a stored text holds: paragraphs with the
// marks a comment carries, a heading every few of them, and a list. It is built from a word list
// and numbers that vary rather than one repeated phrase, so the parse it costs is the parse a
// real text costs and the trees it makes compress about as a real text's do.
func markdownOfSize(random *rand.Rand, size int) string {
	words := []string{
		"deploy", "migration", "index", "rolled", "pod", "answer", "release", "commit", "handed",
		"reviewer", "database", "connection", "cursor", "branch", "version", "document", "lease",
		"backfill", "compaction", "excerpt", "snapshot", "artifact", "broadcast", "question",
		"paragraph", "sentence", "statement", "transaction", "checkpoint", "listener", "queue",
		"schedule", "approval", "retention", "parser", "renderer", "attribute", "heading",
		"timestamp", "identifier", "fallback", "threshold", "allocation", "measurement",
	}
	word := func() string { return words[random.IntN(len(words))] }
	var text strings.Builder
	text.Grow(size + 64)
	for paragraph := 0; text.Len() < size; paragraph++ {
		switch paragraph % 7 {
		case 0:
			fmt.Fprintf(&text, "## %s %s %d\n\n", word(), word(), random.IntN(100000))
		case 3:
			for item := range 4 {
				fmt.Fprintf(&text, "%d. The %s of %d is **%s**.\n", item+1, word(), random.IntN(100000), word())
			}
			text.WriteString("\n")
		default:
			for sentence := 0; sentence < 6 && text.Len() < size; sentence++ {
				fmt.Fprintf(&text, "The %s of the %s is `%s-%d`, and [%s](https://example.test/%s/%d) is *%s*. ",
					word(), word(), word(), random.IntN(100000), word(), word(), random.IntN(100000), word())
			}
			text.WriteString("\n\n")
		}
	}
	return text.String()
}

// tableSize is what text_trees holds and what it costs: its rows, the bytes of tree in them
// before Postgres compresses any of it, everything the table owns on disk with its TOAST and its
// index, and the table's own heap.
func tableSize(t *testing.T, database *store.Store) (rows int, trees, total, relation int64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*)::int, coalesce(sum(octet_length(tree)), 0),
		       pg_total_relation_size('text_trees'), pg_table_size('text_trees')
		  from text_trees
	`).Scan(&rows, &trees, &total, &relation); err != nil {
		t.Fatalf("read the table's size: %v", err)
	}
	return rows, trees, total, relation
}
