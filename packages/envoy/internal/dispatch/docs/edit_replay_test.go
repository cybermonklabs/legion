//go:build testhooks

package docs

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

const replayDirEnv = "AGENT_EDIT_REPLAY_DIR"

const (
	replaySeedPrefix = "seed-"
	replayMintPrefix = "edmint-"
)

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

	ReplayedTokenJSON string `json:"replayed_token_json"`
}

type replayReadBack struct {
	Applied        int             `json:"applied"`
	Unchanged      []int           `json:"unchanged"`
	Written        string          `json:"written"`
	AddedAskBlocks []AddedAskBlock `json:"added_ask_blocks"`
}

type replayShape struct {
	name     string
	markdown string
	tree     func() *pmdoc.Node

	craft    func(txn *crdt.Transaction, text *crdt.YXmlText)
	craftDoc func(t *testing.T, doc *crdt.Doc, text *crdt.YXmlText)

	inject bool

	primary bool

	prepare func(t *testing.T, service *Service, artifactID string)
	edits   func(seed *pmdoc.Node) []replayEdit
}

type replayEdit struct {
	name string
	ops  []model.EditOp

	summary string

	precondition func(t *testing.T, service *Service, artifactID string) *model.EditPrecondition

	before []model.EditOp

	mustApply bool
}

var replayRooms = []string{"warm", "cold"}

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
	t.Run("schema-install-extra", func(t *testing.T) { runSchemaInstallExtraReplay(t, run) })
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

		t.Run(strings.ReplaceAll(shape.name, "/", "-"), func(t *testing.T) { run.shape(t, shape) })
	}
	run.requireRows(t, len(shapes))
}

func newReplayRun(t *testing.T) *replayRun {
	t.Helper()
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)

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

type replayRun struct {
	database *store.Store
	service  *Service
	out      *os.File
	rows     int

	documents int

	minted int
}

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
	if editErr != nil {
		row.Error = replayError(row.Error, artifactID, r.askNames(t, artifactID))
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

func (r *replayRun) askNames(t *testing.T, artifactID string) map[string]string {
	t.Helper()
	rows, err := r.database.Pool.Query(context.Background(), `
		select id::text, coalesce(block_id, '') from asks where block_artifact_id = $1 or artifact_id = $1
	`, artifactID)
	if err != nil {
		t.Fatalf("read the asks of %s: %v", artifactID, err)
	}
	defer rows.Close()
	names := map[string]string{}
	for rows.Next() {
		var askID, blockID string
		if err := rows.Scan(&askID, &blockID); err != nil {
			t.Fatalf("read an ask of %s: %v", artifactID, err)
		}
		names[askID] = "ask@" + blockID
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the asks of %s: %v", artifactID, err)
	}
	return names
}

func replayError(text, artifactID string, askNames map[string]string) string {
	text = strings.ReplaceAll(text, artifactID, "<document>")
	for id, name := range askNames {
		text = strings.ReplaceAll(text, id, name)
	}
	return text
}

func (r *replayRun) taskProgress(t *testing.T) (done, total, version *int) {
	t.Helper()
	if err := r.database.Pool.QueryRow(context.Background(), `
		select tasks_done, tasks_total, tasks_version from issues where key = 'REPLAY-1'
	`).Scan(&done, &total, &version); err != nil {
		t.Fatalf("read the replay issue's task progress: %v", err)
	}
	return done, total, version
}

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

func (r *replayRun) holdVersionDigest(t *testing.T, number int, row replayRow, shape replayShape, edit replayEdit) {
	t.Helper()
	what := fmt.Sprintf("version %d's document_token", number)
	if row.DocumentToken == "" {
		t.Fatalf("%s of %s %s %s is empty: the version stored no render stamp", what, shape.name, edit.name, row.Room)
	}
	r.holdDigest(t, row.DocumentToken, row.VersionTokenJSON, what, shape, edit, row.Room)
}

func (r *replayRun) postEditTokenJSON(t *testing.T, artifactID, shape, edit, room string) string {
	t.Helper()
	tree, err := r.service.storedTree(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document %s left by %s %s %s: %v", artifactID, shape, edit, room, err)
	}
	encoded, err := tree.TokenJSON()
	if err != nil {
		t.Fatalf("encode the token of the document %s left by %s %s %s: %v", artifactID, shape, edit, room, err)
	}
	return string(encoded)
}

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

func (r *replayRun) release(t *testing.T, artifactID string) {
	t.Helper()
	closeDocumentRoom(t, r.service, artifactID)
}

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

func (r *replayRun) versionRow(t *testing.T, artifactID string, number int) (string, string) {
	t.Helper()
	var markdown string
	var token *string
	if err := r.database.Pool.QueryRow(context.Background(), `
		select coalesce(markdown, ''), document_token from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, number).Scan(&markdown, &token); err != nil {
		t.Fatalf("read version %d of %s: %v", number, artifactID, err)
	}
	if token == nil {
		return markdown, ""
	}
	return markdown, *token
}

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

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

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
		)
	}
	if source := slices.IndexFunc(seed.Children, replayRetypable); source >= 0 {
		edits = append(edits, replayEdit{name: "retype-to-a-callout", ops: []model.EditOp{replayRetype(seed.Children[source].ID(), "warning")}})
	}
	if table, held := replayTableID(seed); held {
		edits = append(edits,
			replayEdit{name: "delete-row", ops: []model.EditOp{{Op: "delete_row", Block: table, Index: json.RawMessage(`1`)}}},
			replayEdit{name: "delete-column", ops: []model.EditOp{{Op: "delete_column", Block: table, Index: json.RawMessage(`0`)}}},
		)
	}
	return edits
}

func replayTopLevelIDs(seed *pmdoc.Node) []string {
	var ids []string
	for _, child := range seed.Children {
		if id := child.ID(); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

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

func replayRetypable(block *pmdoc.Node) bool {
	return block.ID() != "" && (block.Type == "paragraph" || block.Type == "callout")
}

func replayRetype(blockID, kind string) model.EditOp {
	return model.EditOp{Op: "retype", Block: blockID, Type: "callout", Attributes: replayAttributes(map[string]any{"kind": kind, "title": "Retyped"})}
}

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

func replayValidToken(t *testing.T, service *Service, artifactID string) *model.EditPrecondition {
	t.Helper()
	outcome, err := joinedApplyOps(service, artifactID, nil, editCostActor, nil)
	if err != nil {
		return nil
	}
	return &model.EditPrecondition{Document: outcome.Token}
}

func replayNamedShapes() []replayShape {
	first := 0
	paragraphs := "Alpha paragraph holds the words the edit rewrites.\n\nBravo paragraph stands untouched beside it.\n"
	return []replayShape{
		{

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
			name:     "named/retype-sources",
			markdown: "Alpha paragraph holds the words the edit retypes.\n\n:::callout{kind=\"note\" title=\"\"}\nBravo callout stands beside it.\n:::\n\n## Charlie heading closes the document\n",
			edits: func(seed *pmdoc.Node) []replayEdit {
				ids := replayTopLevelIDs(seed)
				return []replayEdit{
					{name: "retype-a-paragraph-to-a-callout", ops: []model.EditOp{replayRetype(ids[0], "warning")}, mustApply: true},
					{name: "retype-a-callout-to-another-kind", ops: []model.EditOp{replayRetype(ids[1], "warning")}, mustApply: true},
					{name: "retype-to-a-type-the-schema-does-not-declare", ops: []model.EditOp{{Op: "retype", Block: ids[0], Type: "paragraph"}}},
					{name: "retype-a-heading", ops: []model.EditOp{replayRetype(ids[2], "warning")}},
				}
			},
		},
		{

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

func replayCrafted(t *testing.T, shapeOf replayShape, update []byte) []byte {
	t.Helper()
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		t.Fatalf("decode the seeded document of %s to craft it: %v", shapeOf.name, err)
	}
	var text *crdt.YXmlText
	doc.Transact(func(txn *crdt.Transaction) {
		text = openingTextInTransaction(txn, "Alpha paragraph")
	}, nil)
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
