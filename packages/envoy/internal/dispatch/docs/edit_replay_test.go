package docs

// The agent edit replay runs applicable edits over pmdoc's corpus and named edge-case fixtures,
// warm and cold, writing stored results and caller answers as one JSON line per edit, each test
// to a file of its own in $AGENT_EDIT_REPLAY_DIR. The Job runs the tests in both trees and
// compares the two trees' files (scripts/edit-cost-job/verdict, replay-compare); it holds no
// allocation, recorder or splice-decision assertion.
//
// The line's columns are the ones the verdict reads (scripts/edit-cost-job/verdict/replay.go's
// replayRow), and replayRow here is that type:
//
//	{
//	  "shape": "<corpus file or fixture name>", "edit": "<edit kind>", "room": "warm" | "cold",
//	  "error": "<the refusal the edit answered, empty where it answered none>",
//	  "version_made": true, "version_markdown": "<the version's stored markdown>",
//	  "replayed_markdown": "<the replayed state rendered whole after the version's ask strip>",
//	  "version_token_json": "<the version's tree's TokenJSON bytes>",
//	  "document_token": "<the version row's own document_token>",
//	  "outcome_changed": true, "outcome_token": "<EditOutcome.Token>",
//	  "outcome_token_json": "<the post-edit tree's TokenJSON bytes>",
//	  "read_back": {"applied": 1, "unchanged": [], "written": "...", "added_ask_blocks": []},
//	  "tasks_done": 1, "tasks_total": 2, "tasks_version": 2,
//	  "lost_ops": null, "blocks": null, "tuples": null, "broken": null
//	}
//
// The task columns are the issue's stored task progress after the edit, read for a shape that is
// its issue's primary document, the one document whose version writes that progress
// (RecordTaskProgress), and null for every other shape. The replayed_markdown, lost_ops, blocks,
// tuples and broken columns are the generated replay's (edit_replay_generated_test.go), empty or
// null in every row of this one.
//
// The ids: each shape is seeded through pmdoc.ParseWithBlockIDs with a generator of its own that
// mints `seed-%08d` from 1, so both trees seed the same ids; the edits mint from
// pmdoc.SetBlockIDGenerator, which gives `edmint-%08d` from 1 for each shape. Different parse
// paths can consume that generator differently, so the comparison renames minted ids by first
// appearance in each output. Seeded, stored and browser-made ids keep their original bytes.
//
// Each row holds its own two digests to their own bytes before it is written - the version's
// document_token to the version's TokenJSON, and the outcome's Token to the post-edit tree's -
// so a file the verdict reads carries no digest that is not its bytes', and a version that stored
// no document_token fails its row.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// replayDirEnv names the directory each replay test writes its lines to, in a file of its own
// named after the test. Unset, the replay runs and writes none: the rows still assert what they
// assert, and the Job sets it.
const replayDirEnv = "AGENT_EDIT_REPLAY_DIR"

// replaySeedPrefix and replayMintPrefix are the two id prefixes of the run: the seeded ids of a
// shape's own document, which the compare keeps byte for byte, and the ids the edits mint, which
// it renames. They are the prefixes scripts/edit-cost-job/verdict/replay.go matches.
const (
	replaySeedPrefix = "seed-"
	replayMintPrefix = "edmint-"
)

// replayRow is one line of the replay file: one edit, what it stored and what it answered. It is
// the verdict's replayRow, column for column.
type replayRow struct {
	Shape            string          `json:"shape"`
	Edit             string          `json:"edit"`
	Room             string          `json:"room"`
	Error            string          `json:"error"`
	VersionMade      bool            `json:"version_made"`
	VersionMarkdown  string          `json:"version_markdown"`
	ReplayedMarkdown string          `json:"replayed_markdown"`
	VersionTokenJSON string          `json:"version_token_json"`
	DocumentToken    string          `json:"document_token"`
	OutcomeChanged   bool            `json:"outcome_changed"`
	OutcomeToken     string          `json:"outcome_token"`
	OutcomeTokenJSON string          `json:"outcome_token_json"`
	ReadBack         json.RawMessage `json:"read_back"`
	TasksDone        *int            `json:"tasks_done"`
	TasksTotal       *int            `json:"tasks_total"`
	TasksVersion     *int            `json:"tasks_version"`
	LostOps          json.RawMessage `json:"lost_ops"`
	Blocks           json.RawMessage `json:"blocks"`
	Tuples           json.RawMessage `json:"tuples"`
	Broken           []string        `json:"broken"`
}

// replayReadBack is the read-back column: what ApplyOps answered beside its token.
type replayReadBack struct {
	Applied        int             `json:"applied"`
	Unchanged      []int           `json:"unchanged"`
	Written        string          `json:"written"`
	AddedAskBlocks []AddedAskBlock `json:"added_ask_blocks"`
}

// replayShape is one document the replay edits: its name, the markdown it is seeded from, or the
// tree it is seeded from where the shape is one no markdown writes, and the edits that apply to
// it. edits nil takes the corpus edits, the kinds replayCorpusEdits finds in the seeded document.
type replayShape struct {
	name     string
	markdown string
	tree     func() *pmdoc.Node
	// craft puts content in the text of the shape's first paragraph that no write of this
	// package writes - a string embed, binary content, a format that is not an object - as a
	// crafted browser client can (editCostCraftedRoom); craftDoc does it where the content is a
	// remote update applied to the document, a move among them (editCostCraftedDocRoom).
	craft    func(txn *crdt.Transaction, text *crdt.YXmlText)
	craftDoc func(t *testing.T, doc *crdt.Doc, text *crdt.YXmlText)
	// inject writes an element this build reads and cannot create into the stored document
	// (InjectUnknownElementForTest), as a newer build's write leaves one.
	inject bool
	// primary makes each row's document its issue's primary document, whose versions write the
	// issue's task progress, which the row reads after its edit (replayRow's task columns).
	primary bool
	// prepare is what the shape's row does to the stored document before its edit: an anchored
	// comment to orphan, a version stored under another renderer.
	prepare func(t *testing.T, service *Service, artifactID string)
	edits   func(seed *pmdoc.Node) []replayEdit
}

// replayEdit is one edit of one shape: the operations the API's sequence runs, the summary it
// names the version with (empty: the unnamed snapshot the route takes), the precondition it
// sends, and whether it expects success. An unexpected error fails the row before comparison.
type replayEdit struct {
	name string
	ops  []model.EditOp
	// summary names the version (NamedVersion) where the batch changed the document, as the
	// edits route does for a request carrying one.
	summary string
	// precondition is read from the document the edit meets, for a conditional row.
	precondition func(t *testing.T, service *Service, artifactID string) *model.EditPrecondition
	// before is an edit the row runs through the same sequence before the one it records, for a
	// row whose subject is the second of two edits.
	before []model.EditOp
	// mustApply fails the row where the edit answered an error.
	mustApply bool
}

// replayRooms covers a resident room and a document read cold from the store.
var replayRooms = []string{"warm", "cold"}

// Replay each edit kind on each shape, warm and cold, for job.sh's byte-for-byte comparison.
// Each run also checks its own version/outcome digests, unexpected refusals and nonempty output,
// independently of what the other checkout reports. The shapes are split over the tests below,
// each writing a file of its own, so that each test ends well inside a test case's time cap under
// the race detector: the corpus in replayCorpusParts runs of its files in name order, each table
// that spends pmdoc's span budget alone, the other guarded rows, the named fixtures, and the
// schema installs.
//
//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestAgentEditsStoreTheBasesVersionsOverCorpusPart1(t *testing.T) { replayCorpusPart(t, 1) }

//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestAgentEditsStoreTheBasesVersionsOverCorpusPart2(t *testing.T) { replayCorpusPart(t, 2) }

//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestAgentEditsStoreTheBasesVersionsOverCorpusPart3(t *testing.T) { replayCorpusPart(t, 3) }

//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestAgentEditsStoreTheBasesVersionsOverCorpusPart4(t *testing.T) { replayCorpusPart(t, 4) }

//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestAgentEditsStoreTheBasesVersionsOverCorpusPart5(t *testing.T) { replayCorpusPart(t, 5) }

//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestAgentEditsStoreTheBasesVersionsOverCorpusPart6(t *testing.T) { replayCorpusPart(t, 6) }

//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestAgentEditsStoreTheBasesVersionsOverCorpusPart7(t *testing.T) { replayCorpusPart(t, 7) }

//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestAgentEditsStoreTheBasesVersionsOverCorpusPart8(t *testing.T) { replayCorpusPart(t, 8) }

//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestAgentEditsStoreTheBasesVersionsOverATableSpendingTheWholeSpanBudget(t *testing.T) {
	replayGuardedTable(t, replayWholeBudgetTable)
}

//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestAgentEditsStoreTheBasesVersionsOverATableSpendingACellPastTheSpanBudget(t *testing.T) {
	replayGuardedTable(t, replayOverBudgetTable)
}

//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestAgentEditsStoreTheBasesVersionsOverATableWhoseGapFillTheSpanBudgetStops(t *testing.T) {
	replayGuardedTable(t, replayGapFilledTable)
}

//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestAgentEditsStoreTheBasesVersionsOverGuardedShapes(t *testing.T) {
	replayOver(t, slices.DeleteFunc(replayGuardedShapes(), func(shape replayShape) bool {
		return shape.name == replayWholeBudgetTable || shape.name == replayOverBudgetTable || shape.name == replayGapFilledTable
	}))
}

//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestAgentEditsStoreTheBasesVersionsOverNamedShapes(t *testing.T) {
	replayOver(t, replayFixtureShapes())
}

//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestAgentEditsStoreTheBasesVersionsAcrossSchemaInstalls(t *testing.T) {
	run := newReplayRun(t)
	t.Run("schema-install", func(t *testing.T) { runSchemaInstallReplay(t, run) })
	run.requireRows(t, 0)
}

const replayCorpusParts = 8

const (
	replayWholeBudgetTable = "guarded/a-table-spending-the-whole-span-budget"
	replayOverBudgetTable  = "guarded/a-table-spending-a-cell-past-the-span-budget"
	replayGapFilledTable   = "guarded/a-table-whose-gap-fill-the-span-budget-stops"
)

func replayCorpusPart(t *testing.T, part int) {
	t.Helper()
	shapes := replayCorpusShapes(t)
	replayOver(t, shapes[(part-1)*len(shapes)/replayCorpusParts:part*len(shapes)/replayCorpusParts])
}

func replayGuardedTable(t *testing.T, name string) {
	t.Helper()
	for _, shape := range replayGuardedShapes() {
		if shape.name == name {
			replayOver(t, []replayShape{shape})
			return
		}
	}
	t.Fatalf("no guarded row is named %s", name)
}

func replayOver(t *testing.T, shapes []replayShape) {
	t.Helper()
	if len(shapes) == 0 {
		t.Fatal("the replay found no shape to edit")
	}
	run := newReplayRun(t)
	for _, shape := range shapes {
		// The subtest's name holds no slash, which the Go test runner reads as a level of its
		// own, so one shape is named by one -run element; the row's shape column keeps the
		// shape's own name.
		t.Run(strings.ReplaceAll(shape.name, "/", "-"), func(t *testing.T) { run.shape(t, shape) })
	}
	run.requireRows(t, len(shapes))
}

func newReplayRun(t *testing.T) *replayRun {
	t.Helper()
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	// Nothing settles under the replay: a settlement writing a version between an edit and the
	// reading of its version would put another tree's markdown in the row.
	service.settle = stagedAhead
	run := &replayRun{database: database, service: service}
	run.open(t)
	run.seedOwner(t)
	return run
}

func (r *replayRun) requireRows(t *testing.T, shapes int) {
	t.Helper()
	if r.rows == 0 {
		t.Fatal("the replay wrote no row: an empty run is no evidence")
	}
	t.Logf("the replay ran %d edits over %d shapes", r.rows, shapes)
}

// replayRun is the one database, service and output file every row of one replay test uses, and
// the count of the rows it wrote.
type replayRun struct {
	database *store.Store
	service  *Service
	out      *os.File
	rows     int
	// documents numbers the artifacts the run makes, so each row edits one of its own.
	documents int
	// minted counts the ids the edits' generator has minted in this shape, so the two trees mint
	// the same names for the same calls.
	minted int
}

// open opens the test's own output file in the directory the environment names, where it names
// one.
func (r *replayRun) open(t *testing.T) {
	t.Helper()
	dir := os.Getenv(replayDirEnv)
	if dir == "" {
		return
	}
	path := filepath.Join(dir, t.Name()+".jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("create the replay file %s: %v", path, err)
	}
	r.out = file
	testcleanup.Add(t, func() {
		if err := file.Close(); err != nil {
			t.Errorf("close the replay file %s: %v", path, err)
		}
	})
}

// seedOwner creates the project and the issue every document of the run belongs to.
func (r *replayRun) seedOwner(t *testing.T) {
	t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('REPLAY', 'Replay', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('REPLAY-1', 'REPLAY', 1, 'Replay', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed the replay's issue: %v", err)
	}
}

// shape runs every edit of one shape, warm and cold. Both id counters start at 1 here, so the two
// trees mint the same ids for the same calls of one shape.
func (r *replayRun) shape(t *testing.T, shape replayShape) {
	t.Helper()
	seed, err := shape.seed()
	if err != nil {
		t.Fatalf("seed the shape %s: %v", shape.name, err)
	}
	r.minted = 0
	pmdoc.SetBlockIDGenerator(func() string {
		r.minted++
		return fmt.Sprintf("%s%08d", replayMintPrefix, r.minted)
	})
	defer pmdoc.SetBlockIDGenerator(nil)
	edits := shape.edits
	if edits == nil {
		edits = replayCorpusEdits
	}
	for _, edit := range edits(seed) {
		for _, room := range replayRooms {
			r.row(t, shape, edit, room)
		}
	}
}

// seed is the shape's document as both trees seed it: the markdown parsed with a generator of its
// own minting seed-%08d from 1, or the tree the shape builds, whose ids it names itself.
func (shape replayShape) seed() (*pmdoc.Node, error) {
	if shape.tree != nil {
		return shape.tree(), nil
	}
	seeded := 0
	return pmdoc.ParseWithBlockIDs(shape.markdown, func() string {
		seeded++
		return fmt.Sprintf("%s%08d", replaySeedPrefix, seeded)
	})
}

// row runs one edit of one shape against one room and writes its line.
func (r *replayRun) row(t *testing.T, shape replayShape, edit replayEdit, room string) {
	t.Helper()
	seed, err := shape.seed()
	if err != nil {
		t.Fatalf("seed %s for %s %s: %v", shape.name, edit.name, room, err)
	}
	artifactID := r.document(t, shape, seed)
	defer r.release(t, artifactID)
	if shape.prepare != nil {
		shape.prepare(t, r.service, artifactID)
		// What the preparation left in a room is stored before the row's own room is settled:
		// the edit meets the document, warm or cold, as the row names it and not as the
		// preparation left it.
		closeDocumentRoom(t, r.service, artifactID)
	}
	if room == "warm" {
		if err := r.service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the room of %s (%s %s): %v", shape.name, edit.name, room, err)
		}
		if r.service.srv.GetDoc(artifactID) == nil {
			t.Fatalf("no room of %s is resident for the warm row of %s", shape.name, edit.name)
		}
	} else if r.service.srv.GetDoc(artifactID) != nil {
		t.Fatalf("a room of %s is resident for the cold row of %s", shape.name, edit.name)
	}
	var precondition *model.EditPrecondition
	if edit.precondition != nil {
		precondition = edit.precondition(t, r.service, artifactID)
	}
	if len(edit.before) > 0 {
		if _, err := replayApply(r.service, artifactID, edit.before, "", nil); err != nil {
			t.Fatalf("the edit before %s of %s (%s) answered %v", edit.name, shape.name, room, err)
		}
	}
	before := r.versionNumber(t, artifactID)
	outcome, editErr := replayApply(r.service, artifactID, edit.ops, edit.summary, precondition)
	if editErr != nil && edit.mustApply {
		t.Fatalf("the edit %s of %s (%s) answered %v, and its row expects no error", edit.name, shape.name, room, editErr)
	}
	row := replayRow{
		Shape:          shape.name,
		Edit:           edit.name,
		Room:           room,
		Error:          errorText(editErr),
		OutcomeChanged: outcome.Changed,
		OutcomeToken:   outcome.Token,
	}
	readBack, err := json.Marshal(replayReadBack{
		Applied:        outcome.Applied,
		Unchanged:      outcome.Unchanged,
		Written:        outcome.Written,
		AddedAskBlocks: outcome.AddedAskBlocks,
	})
	if err != nil {
		t.Fatalf("encode the read-back of %s %s %s: %v", shape.name, edit.name, room, err)
	}
	row.ReadBack = readBack
	if editErr == nil {
		row.OutcomeTokenJSON = r.postEditTokenJSON(t, artifactID, shape.name, edit.name, room)
		r.holdDigest(t, row.OutcomeToken, row.OutcomeTokenJSON, "the outcome's token", shape, edit, room)
	}
	if number := r.versionNumber(t, artifactID); number > before {
		row.VersionMade = true
		row.VersionMarkdown, row.DocumentToken = r.versionRow(t, artifactID, number)
		// The version a changed batch writes is the tree the edit left, so the bytes its token
		// digests are the post-edit tree's, which the outcome's token digests too.
		row.VersionTokenJSON = row.OutcomeTokenJSON
		r.holdVersionDigest(t, number, row, shape, edit)
	}
	if shape.primary {
		row.TasksDone, row.TasksTotal, row.TasksVersion = r.taskProgress(t)
		if number := r.versionNumber(t, artifactID); row.VersionMade && (row.TasksVersion == nil || *row.TasksVersion != number) {
			t.Fatalf("the issue's task progress of %s %s %s names version %v, and the edit wrote version %d", shape.name, edit.name, room, row.TasksVersion, number)
		}
	}
	r.write(t, row)
}

// taskProgress is the task progress the run's issue stores (RecordTaskProgress): its task items,
// the checked ones and the version of its primary document they were counted from, each nil
// where the issue stores none.
func (r *replayRun) taskProgress(t *testing.T) (done, total, version *int) {
	t.Helper()
	if err := r.database.Pool.QueryRow(context.Background(), `
		select tasks_done, tasks_total, tasks_version from issues where key = 'REPLAY-1'
	`).Scan(&done, &total, &version); err != nil {
		t.Fatalf("read the replay issue's task progress: %v", err)
	}
	return done, total, version
}

// holdDigest fails the row unless digest is the digest of its own bytes, so no line the verdict
// reads carries a digest that is not its bytes'. An empty digest - an outcome that answered no
// token - is held to nothing.
func (r *replayRun) holdDigest(t *testing.T, digest, bytes, what string, shape replayShape, edit replayEdit, room string) {
	t.Helper()
	if digest == "" {
		return
	}
	if bytes == "" {
		t.Fatalf("%s of %s %s %s is %s, and the row carries no bytes for it", what, shape.name, edit.name, room, digest)
	}
	if want := tokenHash([]byte(bytes)); digest != want {
		t.Fatalf("%s of %s %s %s is %s, and the bytes the row carries for it digest to %s", what, shape.name, edit.name, room, digest, want)
	}
}

// holdVersionDigest holds the document_token of the row's version as holdDigest holds a digest,
// and fails the row where the version stored none: every version a write makes carries the render
// stamp of its tree.
func (r *replayRun) holdVersionDigest(t *testing.T, number int, row replayRow, shape replayShape, edit replayEdit) {
	t.Helper()
	what := fmt.Sprintf("version %d's document_token", number)
	if row.DocumentToken == "" {
		t.Fatalf("%s of %s %s %s is empty: the version stored no render stamp", what, shape.name, edit.name, row.Room)
	}
	r.holdDigest(t, row.DocumentToken, row.VersionTokenJSON, what, shape, edit, row.Room)
}

// postEditTokenJSON is the TokenJSON of the document the edit left, read as the store and the
// room together hold it (storedWithUpdates), which is the tree the outcome's token was taken
// from.
func (r *replayRun) postEditTokenJSON(t *testing.T, artifactID, shape, edit, room string) string {
	t.Helper()
	tree, err := currentStoredTreeOf(context.Background(), r.service, artifactID)
	if err != nil {
		t.Fatalf("read the document %s left by %s %s %s: %v", artifactID, shape, edit, room, err)
	}
	encoded, err := tree.TokenJSON()
	if err != nil {
		t.Fatalf("encode the token of the document %s left by %s %s %s: %v", artifactID, shape, edit, room, err)
	}
	return string(encoded)
}

// document stores one more document of the shape: the artifact row, the seeded tree as its whole
// history (encodeDocumentTree, as editCostTreeRoom seeds one) and version 1 of its rendering, as
// a document created from text stands before an agent edits it.
func (r *replayRun) document(t *testing.T, shapeOf replayShape, seed *pmdoc.Node) string {
	shape := shapeOf.name
	t.Helper()
	ctx := context.Background()
	r.documents++
	markdown, err := documentMarkdown(seed)
	if err != nil {
		t.Fatalf("render the seeded document of %s: %v", shape, err)
	}
	update, err := encodeDocumentTree(seed)
	if err != nil {
		t.Fatalf("encode the seeded document of %s: %v", shape, err)
	}
	if shapeOf.craft != nil || shapeOf.craftDoc != nil {
		update = replayCrafted(t, shapeOf, update)
	}
	var artifactID string
	if shapeOf.primary {
		// One document of an issue is its primary one: the row's own document takes the place
		// of the one an earlier row of the shape made primary.
		if _, err := r.database.Pool.Exec(ctx, `
			update artifacts set is_primary = false where issue_key = 'REPLAY-1' and is_primary
		`); err != nil {
			t.Fatalf("free the replay issue's primary document for %s: %v", shape, err)
		}
	}
	if err := r.database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('REPLAY-1', 'REPLAY', $1, 'replay.md', 'doc', $2, '{"kind":"user","id":"alice"}')
		returning id::text
	`, fmt.Sprintf("replay-%d", r.documents), shapeOf.primary).Scan(&artifactID); err != nil {
		t.Fatalf("create the document of %s: %v", shape, err)
	}
	if _, err := NewPgVersioned(r.database).AppendUpdate(ctx, artifactID, update); err != nil {
		t.Fatalf("store the seeded document of %s: %v", shape, err)
	}
	if shapeOf.inject {
		if err := r.service.InjectUnknownElementForTest(ctx, artifactID); err != nil {
			t.Fatalf("write an element this build cannot create into %s: %v", shape, err)
		}
		// The injection writes through a room; the row names the room its edit meets, so what
		// the injection loaded goes before the row's own warm or cold step.
		closeDocumentRoom(t, r.service, artifactID)
	}
	if _, err := r.database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, artifactID, markdown); err != nil {
		t.Fatalf("write version 1 of the document of %s: %v", shape, err)
	}
	return artifactID
}

// release closes the row's room, so the next row's document is the only one the service holds.
func (r *replayRun) release(t *testing.T, artifactID string) {
	t.Helper()
	closeDocumentRoom(t, r.service, artifactID)
}

// versionNumber is the document's latest version number, zero where it has none.
func (r *replayRun) versionNumber(t *testing.T, artifactID string) int {
	t.Helper()
	var number int
	if err := r.database.Pool.QueryRow(context.Background(), `
		select coalesce(max(number), 0) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&number); err != nil {
		t.Fatalf("read the latest version of %s: %v", artifactID, err)
	}
	return number
}

// versionRow is the markdown and the document token one version row stored; the token is the
// empty string for a version written with no render stamp.
func (r *replayRun) versionRow(t *testing.T, artifactID string, number int) (string, string) {
	t.Helper()
	var markdown string
	var token *string
	if err := r.database.Pool.QueryRow(context.Background(), `
		select markdown, document_token from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, number).Scan(&markdown, &token); err != nil {
		t.Fatalf("read version %d of %s: %v", number, artifactID, err)
	}
	if token == nil {
		return markdown, ""
	}
	return markdown, *token
}

// write appends one row to the replay file, where the run has one.
func (r *replayRun) write(t *testing.T, row replayRow) {
	t.Helper()
	r.rows++
	if r.out == nil {
		return
	}
	line, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("encode the replay row %s %s %s: %v", row.Shape, row.Edit, row.Room, err)
	}
	if _, err := r.out.Write(append(line, '\n')); err != nil {
		t.Fatalf("write the replay row %s %s %s: %v", row.Shape, row.Edit, row.Room, err)
	}
}

// replayApply runs one edit as the edits route runs it: ApplyOps and, where the batch changed the
// document, the version the route names after it - a named version for a request carrying a
// summary, the unnamed snapshot for one carrying none (api/artifacts.go's applyEdits).
func replayApply(service *Service, artifactID string, ops []model.EditOp, summary string, precondition *model.EditPrecondition) (EditOutcome, error) {
	var outcome EditOutcome
	err := joinedWrite(service, func(ctx context.Context) (err error) {
		outcome, err = service.ApplyOps(ctx, artifactID, ops, editCostActor, precondition)
		if err != nil || !outcome.Changed {
			return err
		}
		if summary != "" {
			_, err = service.NamedVersion(ctx, artifactID, summary, editCostActor)
			return err
		}
		_, err = service.SnapshotVersion(ctx, artifactID, editCostActor)
		return err
	})
	return outcome, err
}

// errorText is the refusal an edit answered, or the empty string where it answered none.
func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// replayFixtureShapes combines the named fixtures built by replayNamedShapes and replayMoreShapes
// with the answered copies of another document's ask.
func replayFixtureShapes() []replayShape {
	shapes := replayNamedShapes()
	shapes = append(shapes, replayMoreShapes()...)
	for index := range shapes {
		if shapes[index].name == "named/answered-copy-of-another-documents-ask" {
			shapes[index].prepare = func(t *testing.T, service *Service, artifactID string) {
				seedEditCostCopySource(t, service, artifactID, "copied", nil)
			}
		}
	}
	for _, row := range editCostCopyWordingRows() {
		shapes = append(shapes, replayShape{
			name:     "named/answered-copy-" + row.id,
			markdown: row.document(),
			prepare: func(t *testing.T, service *Service, artifactID string) {
				seedEditCostCopySource(t, service, artifactID, row.id, row.change)
			},
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{
					name:      "edit-the-paragraph",
					ops:       []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}},
					mustApply: true,
				}}
			},
		})
	}
	return shapes
}

// replayCorpusShapes is one shape per document of pmdoc's corpus, in file-name order.
func replayCorpusShapes(t *testing.T) []replayShape {
	t.Helper()
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("the corpus: %v (%d documents)", err, len(paths))
	}
	sort.Strings(paths)
	shapes := make([]replayShape, 0, len(paths))
	for _, path := range paths {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		shapes = append(shapes, replayShape{
			name:     "corpus/" + strings.TrimSuffix(filepath.Base(path), ".md"),
			markdown: string(markdown),
		})
	}
	return shapes
}

// replayGuardedShapes turns each editCostGuardedRows case into a replay shape with its own edit.
func replayGuardedShapes() []replayShape {
	var shapes []replayShape
	for _, row := range editCostGuardedRows() {
		ops := row.ops
		shape := replayShape{
			name:     "guarded/" + strings.ReplaceAll(row.name, " ", "-"),
			markdown: row.markdown,
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "guarded", ops: ops}}
			},
		}
		if row.tree != nil {
			tree := row.tree
			shape.tree = func() *pmdoc.Node { return replayTreeCopy(tree) }
		}
		shapes = append(shapes, shape)
	}
	return shapes
}

// replayCorpusEdits is every edit kind that applies to a seeded corpus document: a replace inside
// a textblock, an insert after a block, a delete of a block, a move, a retype, a delete_row and a
// delete_column where it holds a table, and a replace that changes nothing. A kind the shape has
// no target for is left out, which is what "every edit kind that applies to it" means.
//
// No corpus row expects the edit to be taken: a shape of the corpus can refuse any of these -
// a replace whose words a typed block requires, a document whose blocks are a table's - and that
// refusal is a column the two trees are held to, byte for byte. The rows that expect the edit to
// be taken are the named shapes below, whose documents the test writes itself.
func replayCorpusEdits(seed *pmdoc.Node) []replayEdit {
	var edits []replayEdit
	ids := replayTopLevelIDs(seed)
	quote, held := replayQuote(seed)
	first := 0
	if held {
		edits = append(edits,
			replayEdit{
				name: "replace",
				ops:  []model.EditOp{{Op: "replace", Find: quote, With: "the replay replacement", Occurrence: &first}},
			},
			replayEdit{
				name: "replace-nothing",
				ops:  []model.EditOp{{Op: "replace", Find: quote, With: quote, Occurrence: &first}},
			},
		)
	}
	if len(ids) > 0 {
		edits = append(edits,
			replayEdit{
				name: "insert-after-block",
				ops:  []model.EditOp{{Op: "insert", After: "block:" + ids[0], Markdown: "The replay inserted this paragraph.\n"}},
			},
			replayEdit{name: "delete-block", ops: []model.EditOp{{Op: "delete", Block: ids[len(ids)-1]}}},
			replayEdit{name: "move-to-start", ops: []model.EditOp{{Op: "move", Block: ids[len(ids)-1], Before: "start"}}},
			replayEdit{name: "retype-paragraph", ops: []model.EditOp{{Op: "retype", Block: ids[0], Type: "paragraph"}}},
		)
	}
	if table, held := replayTableID(seed); held {
		edits = append(edits,
			replayEdit{name: "delete-row", ops: []model.EditOp{{Op: "delete_row", Block: table, Index: json.RawMessage(`1`)}}},
			replayEdit{name: "delete-column", ops: []model.EditOp{{Op: "delete_column", Block: table, Index: json.RawMessage(`0`)}}},
		)
	}
	return edits
}

// replayTopLevelIDs is the block id of each top-level block of the seeded document, in document
// order.
func replayTopLevelIDs(seed *pmdoc.Node) []string {
	var ids []string
	for _, child := range seed.Children {
		if id := child.ID(); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// replayQuote is the run of text an operation names: the first text node of at least four
// characters, once its surrounding space is cut, whose characters are letters, digits and
// spaces alone, so the replace that writes it back writes no markdown the parse reads otherwise;
// where the shape holds no such run, the first run of four characters at all. The operation
// names it with occurrence 0, so a document repeating it is edited at its first.
func replayQuote(seed *pmdoc.Node) (string, bool) {
	var plain, any string
	var walk func(node *pmdoc.Node)
	walk = func(node *pmdoc.Node) {
		if plain != "" {
			return
		}
		if node.Type == "text" {
			if trimmed := strings.TrimSpace(node.Text); len([]rune(trimmed)) >= 4 && !strings.ContainsAny(trimmed, "\n\r") {
				if any == "" {
					any = trimmed
				}
				if replayPlainText(trimmed) {
					plain = trimmed
					return
				}
			}
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	walk(seed)
	if plain != "" {
		return plain, true
	}
	return any, any != ""
}

// replayPlainText says text holds letters, digits and spaces alone.
func replayPlainText(text string) bool {
	for _, character := range text {
		switch {
		case character >= 'a' && character <= 'z',
			character >= 'A' && character <= 'Z',
			character >= '0' && character <= '9',
			character == ' ':
		default:
			return false
		}
	}
	return true
}

// replayTableID is the id of the document's first table, and false where it holds none.
func replayTableID(seed *pmdoc.Node) (string, bool) {
	for _, child := range seed.Children {
		if child.Type != "table" {
			continue
		}
		if id := child.ID(); id != "" {
			return id, true
		}
	}
	return "", false
}

// replayTreeCopy is a deep copy of a fixture tree, so each row of a shape built from a tree is
// seeded from a document of its own and no row's write reaches another's.
func replayTreeCopy(tree *pmdoc.Node) *pmdoc.Node {
	if tree == nil {
		return nil
	}
	copied := &pmdoc.Node{Type: tree.Type, Text: tree.Text, Attrs: tree.Attrs}
	copied.Attrs.Block = maps.Clone(tree.Attrs.Block)
	if cell, ok := copied.Attrs.Core.(pmdoc.TableCellAttrs); ok {
		if widths, held := cell.Colwidth.Get(); held {
			cell.Colwidth = pmdoc.Some(append([]float64(nil), widths...))
			copied.Attrs.Core = cell
		}
	}
	if tree.Marks != nil {
		copied.Marks = append(make([]pmdoc.Mark, 0, len(tree.Marks)), tree.Marks...)
	}
	for _, child := range tree.Children {
		copied.Children = append(copied.Children, replayTreeCopy(child))
	}
	return copied
}

// replayValidToken is the precondition a conditional row sends: the token the document stands
// at now, read outside the write as a caller reads it before it sends an edit. A document whose
// tree this build cannot token - a crafted content the schema refuses - carries none, and the
// row runs unconditional, which is the request such a caller can send.
func replayValidToken(t *testing.T, service *Service, artifactID string) *model.EditPrecondition {
	t.Helper()
	outcome, err := joinedApplyOps(service, artifactID, nil, editCostActor, nil)
	if err != nil {
		return nil
	}
	return &model.EditPrecondition{Document: outcome.Token}
}

// replayNamedShapes lists edge cases absent from the corpus, each with its applicable edits.
func replayNamedShapes() []replayShape {
	first := 0
	paragraphs := "Alpha paragraph holds the words the edit rewrites.\n\nBravo paragraph stands untouched beside it.\n"
	return []replayShape{
		{
			// A batch of two operations, each inserting an unnamed typed block, whose second
			// block's minted id lands in the stored markdown.
			name:     "named/two-unnamed-typed-blocks",
			markdown: paragraphs,
			edits: func(seed *pmdoc.Node) []replayEdit {
				ids := replayTopLevelIDs(seed)
				return []replayEdit{{
					name: "two-typed-inserts",
					ops: []model.EditOp{
						{Op: "insert", After: "block:" + ids[0], Markdown: ":::callout{kind=\"note\" title=\"\"}\nThe first callout.\n:::\n"},
						{Op: "insert", After: "block:" + ids[1], Markdown: ":::callout{kind=\"note\" title=\"\"}\nThe second callout.\n:::\n"},
					},
					mustApply: true,
				}}
			},
		},
		{
			// Moving the last A before the first in A, B, A tests token-based Changed,
			// with a summary and without one.
			name:     "named/repeated-paragraph-moved",
			markdown: "Alpha paragraph.\n\nBravo paragraph.\n\nAlpha paragraph.\n",
			edits: func(seed *pmdoc.Node) []replayEdit {
				ids := replayTopLevelIDs(seed)
				move := []model.EditOp{{Op: "move", Block: ids[2], Before: "block:" + ids[0]}}
				return []replayEdit{
					{name: "move-unnamed", ops: move, mustApply: true},
					{name: "move-named", ops: move, summary: "The move", mustApply: true},
				}
			},
		},
		{
			// One of two adjacent identical paragraphs moved before the other, with a summary.
			name:     "named/adjacent-identical-paragraphs-moved",
			markdown: "Alpha paragraph.\n\nAlpha paragraph.\n\nBravo paragraph.\n",
			edits: func(seed *pmdoc.Node) []replayEdit {
				ids := replayTopLevelIDs(seed)
				return []replayEdit{{
					name:      "move-named",
					ops:       []model.EditOp{{Op: "move", Block: ids[1], Before: "block:" + ids[0]}},
					summary:   "The move",
					mustApply: true,
				}}
			},
		},
		{
			// A loose-list replacement beside untouched blocks must preserve spreads and bytes.
			name:     "named/loose-list-replaced",
			markdown: "Intro paragraph.\n\n- one\n\n- two\n\nOutro paragraph.\n",
			edits: func(seed *pmdoc.Node) []replayEdit {
				ids := replayTopLevelIDs(seed)
				return []replayEdit{{
					name: "replace-the-list",
					ops: []model.EditOp{
						{Op: "insert", After: "block:" + ids[1], Markdown: "- three\n- four\n"},
						{Op: "delete", Block: ids[1]},
					},
					mustApply: true,
				}}
			},
		},
		{
			// An insert of `Intro.` before a document that opens with a front-matter delimiter and
			// a body paragraph, which is refused, and a delete of the first paragraph of a
			// document whose second block is that delimited text.
			name:     "named/front-matter-opening",
			markdown: "---\nx\n---\n\nBody paragraph stands under it.\n",
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{
					name: "insert-before-the-front-matter",
					ops:  []model.EditOp{{Op: "insert", Before: "start", Markdown: "Intro.\n"}},
				}}
			},
		},
		{
			name:     "named/delimited-text-second",
			markdown: "First paragraph.\n\n---\nx\n---\n",
			edits: func(seed *pmdoc.Node) []replayEdit {
				ids := replayTopLevelIDs(seed)
				return []replayEdit{{name: "delete-the-first-paragraph", ops: []model.EditOp{{Op: "delete", Block: ids[0]}}}}
			},
		},
		{
			// A conditional edit with a valid document-token precondition, and the same edit
			// unconditional, on a document holding a string-valued embed in one paragraph.
			name:     "named/conditional-token",
			markdown: paragraphs,
			edits: func(*pmdoc.Node) []replayEdit {
				ops := []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands", Occurrence: &first}}
				return []replayEdit{
					{name: "conditional", ops: ops, precondition: replayValidToken, mustApply: true},
					{name: "unconditional", ops: ops, mustApply: true},
				}
			},
		},
		{
			// A batch of two operations whose first makes a list loose and whose second replaces
			// an item of it.
			name:     "named/list-made-loose",
			markdown: "- one\n- two\n\nOutro paragraph.\n",
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{
					name: "loosen-then-replace",
					ops: []model.EditOp{
						{Op: "insert", After: "one", Markdown: "A paragraph inside the first item.\n"},
						{Op: "replace", Find: "two", With: "three", Occurrence: &first},
					},
				}}
			},
		},
		{
			// A batch that orphans a comment anchor and leaves the words as they were, which the
			// token sees and the markdown does not: the edit writes the
			// marked words again, so the mark goes and no byte of the markdown moves.
			name:     "named/anchor-only-orphan",
			markdown: paragraphs,
			prepare: func(t *testing.T, service *Service, artifactID string) {
				t.Helper()
				mark := MarkSpec{Kind: MarkComment, ID: "11111111-1111-4111-8111-111111111111", By: editCostBrowser}
				if _, err := joinedMarkQuote(service, artifactID, mark, "holds the words", nil); err != nil {
					t.Fatalf("anchor a comment on the document: %v", err)
				}
			},
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{
					name:      "rewrite-the-marked-words",
					ops:       []model.EditOp{{Op: "replace", Find: "holds the words", With: "holds the words", Occurrence: &first}},
					mustApply: true,
				}}
			},
		},
		{
			// A document whose latest version another renderer stored, and a no-op edit on it.
			name:     "named/another-renderers-version",
			markdown: paragraphs,
			prepare: func(t *testing.T, service *Service, artifactID string) {
				t.Helper()
				if _, err := service.store.Pool.Exec(context.Background(), `
					update artifact_versions set renderer_version = $2
					where artifact_id = $1 and number = 1
				`, artifactID, pmdoc.RendererVersion+1); err != nil {
					t.Fatalf("store version 1 under another renderer: %v", err)
				}
			},
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{
					name:      "no-op",
					ops:       []model.EditOp{{Op: "replace", Find: "Alpha paragraph", With: "Alpha paragraph", Occurrence: &first}},
					mustApply: true,
				}}
			},
		},
		{
			// Repair an untouched typed block's NUL-containing id beside the edited block.
			name: "named/typed-block-id-holding-nul",
			tree: func() *pmdoc.Node {
				return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
					{
						Type:     "paragraph",
						Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000001")},
						Children: []*pmdoc.Node{{Type: "text", Text: "Alpha paragraph holds the words the edit rewrites."}},
					},
					{
						Type:  "callout",
						Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("c\x00d"), Block: pmdoc.BlockValues{"kind": "note", "title": ""}},
						Children: []*pmdoc.Node{{
							Type:     "paragraph",
							Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000002")},
							Children: []*pmdoc.Node{{Type: "text", Text: "The callout stands untouched."}},
						}},
					},
				}}
			},
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{
					name:      "edit-the-neighbour",
					ops:       []model.EditOp{{Op: "replace", Find: "holds the words", With: "now holds the words", Occurrence: &first}},
					mustApply: true,
				}}
			},
		},
		{
			// A stored rendering respelled under the same renderer stamp, with no content
			// change since it: an edit changing nothing must write no version.
			name:     "named/respelled-stored-version",
			markdown: "snake_case here\n",
			prepare: func(t *testing.T, service *Service, artifactID string) {
				t.Helper()
				if _, err := service.store.Pool.Exec(context.Background(), `
					update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1
				`, artifactID, "snake\\_case here\n"); err != nil {
					t.Fatalf("store an older renderer's spelling of version 1: %v", err)
				}
			},
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{
					name:      "no-op-on-the-respelled-version",
					ops:       []model.EditOp{{Op: "replace", Find: "snake_case", With: "snake_case", Occurrence: &first}},
					mustApply: true,
				}}
			},
		},
		{
			// Two renderings that differ only at their start, a leading empty paragraph, which
			// no markdown writes: both checkouts must agree on the version decision.
			name: "named/leading-empty-paragraph",
			tree: func() *pmdoc.Node {
				return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
					{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000011")}},
					{
						Type:     "paragraph",
						Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000012")},
						Children: []*pmdoc.Node{{Type: "text", Text: "Alpha paragraph holds the words the edit rewrites."}},
					},
					{
						Type:     "paragraph",
						Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000013")},
						Children: []*pmdoc.Node{{Type: "text", Text: "Bravo paragraph stands untouched beside it."}},
					},
				}}
			},
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{
					name:      "edit-under-the-empty-paragraph",
					ops:       []model.EditOp{{Op: "replace", Find: "holds the words", With: "now holds the words", Occurrence: &first}},
					mustApply: true,
				}}
			},
		},
		{
			// A primary document holding task items beside a paragraph whose inline html the
			// writer rule marks and which reads back at its place, so the narrowed rule splices
			// the edit that checks a task item: the issue's task progress reaches the edit's
			// version, as independently counted from the whole tree.
			name:     "named/primary-tasks-beside-inline-html",
			markdown: "- [ ] first task\n- [ ] second task\n\nA paragraph beside <span>x</span> here.\n",
			primary:  true,
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{
					name:      "check-a-task",
					ops:       []model.EditOp{{Op: "replace", Find: "- [ ] first task", With: "- [x] first task"}},
					mustApply: true,
				}}
			},
		},
	}
}

// replayCrafted is update with the shape's craft run on the text of the document's first
// paragraph, inside one transaction, or its craftDoc applied to the document: content a crafted
// browser client can write and no write of this package writes (editCostCraftedRoom and
// editCostCraftedDocRoom do the same for a room of their own).
func replayCrafted(t *testing.T, shapeOf replayShape, update []byte) []byte {
	t.Helper()
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		t.Fatalf("decode the seeded document of %s to craft it: %v", shapeOf.name, err)
	}
	text := openingText(doc, "Alpha paragraph")
	if text == nil {
		t.Fatalf("the seeded document of %s holds no paragraph opening with Alpha paragraph", shapeOf.name)
	}
	if shapeOf.craft != nil {
		doc.Transact(func(txn *crdt.Transaction) { shapeOf.craft(txn, text) }, nil)
	} else {
		shapeOf.craftDoc(t, doc, text)
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}
