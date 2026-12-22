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
	"testing"
	"time"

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

// The fill reads each of an ask's jsonb columns for the texts the walk visits and for nothing else,
// so a malformed field that holds no text - the answer's choice, time or act, the resolution's
// actor or time, an option's id - costs no text. A text field that does not decode costs its own
// column and no other: the options whole, since a half-decoded list is no part of what a reader is
// shown, the answer's text, or the resolution's reason, with the question still taken.
func TestTheFillTakesAnAsksTextsPastAFieldThatHoldsNone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, fill := openFill(t)
	const author = `{"kind":"user","id":"alice"}`
	seed(t, database,
		`insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('TEST-1', 'TEST', 1, 'Test issue', '`+author+`', 'U')`,
	)
	for _, ask := range []struct {
		question, options, state, column, value string
		want                                    []string
	}{
		{
			"Which region?", `[{"id":5,"label":"East","description":"The **east** region."}]`, "answered", "answer",
			`{"user":"alice","selected":"o1","text":"East, for now.","at":"yesterday","act":"agent"}`,
			[]string{"Which region?", "East", "The **east** region.", "East, for now."},
		},
		{
			"Drop the index?", `[]`, "resolved", "resolution",
			`{"kind":"resolved","reason":"Dropped in *the* deploy.","actor":"alice","at":5}`,
			[]string{"Drop the index?", "Dropped in *the* deploy."},
		},
		{
			"Which pod?", `[{"label":"First"},{"label":7}]`, "answered", "answer",
			`{"user":"alice","selected":[],"text":12,"at":"2026-11-01T00:00:00Z"}`,
			[]string{"Which pod?"},
		},
		{"Keep the flag?", `[]`, "resolved", "resolution", `"withdrawn"`, []string{"Keep the flag?"}},
	} {
		var id string
		if err := database.Pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question, options, state, `+ask.column+`)
			values ('TEST-1', $1::jsonb, $2, $3::jsonb, $4, $5::jsonb)
			returning id::text
		`, author, ask.question, ask.options, ask.state, ask.value).Scan(&id); err != nil {
			t.Fatalf("seed the ask %q: %v", ask.question, err)
		}
		texts := askRowTexts(t, fill, id)
		slices.Sort(texts)
		if want := slices.Sorted(slices.Values(ask.want)); !slices.Equal(texts, want) {
			t.Errorf("the fill took %q of the ask %q, want %q", texts, ask.question, want)
		}
	}
}

// askRowTexts is the texts the ask source's scan takes of the ask id, read with the source's own
// columns.
func askRowTexts(t *testing.T, fill *store.Pool, id string) []string {
	t.Helper()
	at, err := treeSourceAt(kindAsk)
	if err != nil {
		t.Fatalf("find the ask source: %v", err)
	}
	source := treeSources[at]
	rows, err := fill.Query(context.Background(),
		`select `+source.columns+` from `+source.from+` where stored.id = $1::uuid`, id)
	if err != nil {
		t.Fatalf("read the ask %s: %v", id, err)
	}
	defer rows.Close()
	var texts []string
	for rows.Next() {
		_, _, held, err := source.scan(rows)
		if err != nil {
			t.Fatalf("read the texts of the ask %s: %v", id, err)
		}
		texts = append(texts, held...)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the texts of the ask %s: %v", id, err)
	}
	return texts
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
// version's finished cursor, after making the version's partition, as a store at it would. The
// tree bytes are no reading of any text: the retention reads none.
func seedTrees(t *testing.T, database *store.Store, version, count int) {
	t.Helper()
	if err := store.EnsureTextTreePartition(context.Background(), database.Pool, version); err != nil {
		t.Fatalf("make the partition of version %d: %v", version, err)
	}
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

// The retention bound's fallback reads the two newest versions through text_trees, the parent,
// and its copy of text_trees_by_version: every read of a partition in the bound's plan is an Index
// Only Scan, and no Seq Scan or Sort reads one, so a partition of millions of rows costs the bound a
// few index entries. The control is the same plan with index scans off, which the check refuses.
func TestTheRetentionBoundReadsEachPartitionThroughItsVersionIndex(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	now := pmdoc.DisplayTreeVersionNow()
	for _, version := range []int{now - 2, now - 1, now} {
		seedTrees(t, database, version, 3000)
	}
	seed(t, database, `analyze public.text_trees`)
	plan := func(settings ...string) json.RawMessage {
		return explaintest.AnalyzedPlanUnder(t, ctx, fill, retainBoundQuery, settings, now, "current", store.OwnerLockLegacyWindow.Seconds())
	}
	control := plan(`set local enable_indexonlyscan = off`, `set local enable_indexscan = off`, `set local enable_bitmapscan = off`)
	explaintest.RequireControlFails(t, "the retention bound planned with index scans off", "the control",
		"a bound that reads each partition through its version index from one that reads its heap", control,
		func(tb testing.TB) { requireBoundReadsPartitionsByIndex(tb, control) })
	requireBoundReadsPartitionsByIndex(t, plan())
}

// requireBoundReadsPartitionsByIndex fails tb unless plan reads at least one partition of
// text_trees and reads each with an Index Only Scan, under no Seq Scan or Sort.
func requireBoundReadsPartitionsByIndex(tb testing.TB, plan json.RawMessage) {
	tb.Helper()
	nodes := explaintest.Nodes(tb, plan)
	partition := func(node explaintest.Node) bool { return strings.HasPrefix(node.Relation, "text_trees_") }
	reads := 0
	for index, node := range nodes {
		if partition(node) {
			if node.Type != "Index Only Scan" {
				tb.Errorf("the retention bound's plan reads %s with a %s:\n%s", node.Relation, node.Type, explaintest.Outline(tb, plan))
			}
			reads++
		}
		if node.Type == "Sort" || node.Type == "Seq Scan" {
			for _, under := range explaintest.Subtree(nodes, index) {
				if partition(nodes[under]) {
					tb.Errorf("a %s of the retention bound's plan reads %s:\n%s", node.Type, nodes[under].Relation, explaintest.Outline(tb, plan))
				}
			}
		}
	}
	if reads == 0 {
		tb.Errorf("the retention bound's plan reads no partition of text_trees:\n%s", explaintest.Outline(tb, plan))
	}
}

// The retention drops the partitions of the versions below its bound - the empty legacy partition
// a database migrated from empty holds, and those of now-3 and now-2 - and keeps the build
// versions' partitions, deleting no row of text_trees, and then deletes the cursors of the versions
// it dropped. A second pass finds nothing to drop.
func TestTheRetentionDropsThePartitionsBelowItsBoundAndKeepsTheBuildVersions(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	now := pmdoc.DisplayTreeVersionNow()
	seedTrees(t, database, now-3, 7)
	seedTrees(t, database, now-2, 18)
	seedTrees(t, database, now-1, 4)
	seedTrees(t, database, now, 3)
	seed(t, database, fmt.Sprintf(`insert into text_tree_builds (build_commit, version) values ('previous', %d)`, now-1))
	fill, tracer := tracedFill(t, database, nil, 0)

	done, err := retain(ctx, fill, now, "current")
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	if want := []string{"text_trees_legacy", fmt.Sprintf("text_trees_v%d", now-3), fmt.Sprintf("text_trees_v%d", now-2)}; done.keptFrom != now-1 || !slices.Equal(done.dropped, want) || len(done.skipped) != 0 || done.cursors != 2 {
		t.Errorf("the retention kept from %d, dropped %v, skipped %v and deleted %d cursors; want %d, %v, none and 2",
			done.keptFrom, done.dropped, done.skipped, done.cursors, now-1, want)
	}
	if len(tracer.deletes) != 0 {
		t.Errorf("the retention deleted rows of text_trees, %v a statement, want none: it drops partitions", tracer.deletes)
	}
	counts := versionCounts(t, database)
	if len(counts) != 2 || counts[now] != 3 || counts[now-1] != 4 {
		t.Errorf("the table holds %v, want 4 rows at version %d and 3 at %d", counts, now-1, now)
	}
	if got, want := cursorVersions(t, database), []int{now - 1, now}; !slices.Equal(got, want) {
		t.Errorf("the cursors left are those of versions %v, want %v", got, want)
	}

	again, err := retain(ctx, fill, now, "current")
	if err != nil {
		t.Fatalf("run the retention again: %v", err)
	}
	if len(again.dropped) != 0 || again.cursors != 0 {
		t.Errorf("the second retention dropped %v and %d cursors, want none", again.dropped, again.cursors)
	}
}

// The bound never rises above the version this build runs at, even when newer trees exist.
func TestTheRetentionNeverDropsTheVersionThisBuildRunsAt(t *testing.T) {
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

	done, err := retain(ctx, fill, now, "current")
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	if done.keptFrom != now || !slices.Equal(done.dropped, []string{"text_trees_legacy"}) {
		t.Errorf("the retention kept from %d and dropped %v, want %d and the empty legacy partition alone: the two newest versions are above this build's", done.keptFrom, done.dropped, now)
	}
	if counts := versionCounts(t, database); counts[now] != 1 || counts[now+1] != 1 || counts[now+2] != 1 {
		t.Errorf("the table holds %v, want a row at each of %d, %d and %d", counts, now, now+1, now+2)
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
	if total == 0 || relation == 0 {
		t.Errorf("text_trees holds %d rows on %d bytes in all and %d bytes of table, want a size above 0: its rows live in its partitions", rows, total, relation)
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
// before Postgres compresses any of it, everything its partitions own on disk with their TOAST and
// their indexes, and their own heaps. The partitioned parent holds no rows and has no storage of its
// own, so the sizes are summed over pg_partition_tree.
func tableSize(t *testing.T, database *store.Store) (rows int, trees, total, relation int64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*)::int, coalesce(sum(octet_length(tree)), 0),
		       (select coalesce(sum(pg_total_relation_size(relid)), 0)::bigint from pg_partition_tree('text_trees')),
		       (select coalesce(sum(pg_table_size(relid)), 0)::bigint from pg_partition_tree('text_trees'))
		  from text_trees
	`).Scan(&rows, &trees, &total, &relation); err != nil {
		t.Fatalf("read the table's size: %v", err)
	}
	return rows, trees, total, relation
}
