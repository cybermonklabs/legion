package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	generatedReplayOutEnv   = "AGENT_EDIT_GENERATED_REPLAY_OUT"
	generatedReplayCasesEnv = "AGENT_EDIT_GENERATED_REPLAY_CASES"
	generatedReplaySeed     = 7430
	generatedReplayCases    = 12
)

// TestGeneratedAgentEditsStoreTheBasesVersions replays generated sequences of agent writes, each
// a transaction of one to three operations of every kind the edit API takes (a replace, with
// marked text among the replacements and quotes that end in a paragraph's trailing white space, a
// space or a newline, an insert at the top level and into a block, a delete by block and by text, a
// move of a top-level block and of a list item, a retype of a paragraph or a callout to a callout,
// a delete_row and a delete_column), on generated documents of the corpus vocabulary, warm and
// cold. Any operation of a write may change the top-level block list. Between two operations of a
// write a browser types into a top-level block that holds a block id and that no operation of the
// write touches (every block holding one of its quotes counts as touched), or, in a write none of
// whose operations inserts, deletes, moves or retypes a top-level block, types a new paragraph
// with no block id. Before a write a person or a browser types, adds a paragraph or answers an ask
// that is open. A browser finds the text run it types into by a phrase, the first words of one of
// the block's text runs as that run spells them; a browser step that finds no text run holding its
// phrase, or an answer that finds no open ask, fails its case. A write that changed the document
// names its version as the edits route does, and causes the statements of the version's blocks in
// its transaction, as the route causes them with the version's event. Each write writes one line in
// the columns of the agent edit replay (edit_replay_test.go's replayRow) to
// $AGENT_EDIT_GENERATED_REPLAY_OUT, with the operations the write reported lost, the document's
// document_blocks rows by block id with their position and parent_block_id, the graph_tuples rows
// the write and the browser before it wrote, the rules the write broke and, where it changed the
// document, the state it read plus its own updates rendered whole after the version's ask strip, so
// the Job compares the base's file with the head's (verdict replay-compare), minted ids renamed by
// first appearance.
// The rules, which hold whatever the other tree answers: no writer but the write itself removes an
// operation's text, so the write reports no operation lost ("lost") and is not refused as lost
// ("refused"); and once the write commits, each phrase a browser typed between its operations
// stays in the live document in the block, by block id, that it was typed into, and the words of a
// new paragraph a browser typed stay in a paragraph of their own ("typed"). A sequence ends at a
// write that broke a rule, and the test logs how many ended at each; the compare holds the head to
// the rules and compares a sequence the base ended only as far as that write. Each line holds its
// own digests to bytes the test made itself, from the state the write read - the room's, or the
// store's where no room holds the document, as it stood before one of the write's operations while
// the write held no update of its own, the latest of those whose replay gives the last operation's
// token, since an operation that abandons with nothing kept sends the next one to read afresh -
// with the write's own updates applied: the last operation's token to that state, and the
// version's document token to that state too, since every ask attribute a version strips is a
// server attribute the token leaves out; a version that stored no document token fails its row.
// The seed is fixed and S, the number of generated cases, is $AGENT_EDIT_GENERATED_REPLAY_CASES
// or 12; the test logs both, and logs how many operations of each kind ran and applied and how
// many steps of each kind a browser or a person took, and fails where a kind it names applied
// none. A document holding ask blocks, none of which holds a stored state an agent's version would
// strip, is settled once after it is seeded, so its asks have rows a person can answer; each
// document's ask blocks carry ids of its own, so no settlement reads one as a copy of another
// document's ask. The regression rows run beside the generated cases: a replace whose quote ends
// at a paragraph's trailing white space, an answered ask outside the blocks an agent edit reads
// while a person has typed since the last version, an agent edit whose version strips ask blocks,
// a block moved within its parent, a block inserted before its siblings, a repeated block id
// before other blocks, which the index holds from version 1 before the first write's census
// repairs it, a delete_row and a delete_column with a browser's new paragraph between them, and a
// write that changes text in its last paragraph, then deletes that paragraph, once with a
// browser's keystroke in another block between the two operations and once without.
//
//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestGeneratedAgentEditsStoreTheBasesVersions(t *testing.T) {
	cases := generatedReplayCaseCount(t)
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	service.settle = stagedAhead
	run := &generatedReplay{replayRun: replayRun{database: database, service: service}, kinds: map[string]generatedKindCount{}}
	run.openOutput(t)
	run.seedOwner(t)
	t.Logf("the generated replay's seed is %d and S is %d", generatedReplaySeed, cases)
	t.Run("generated", func(t *testing.T) {
		for index := range cases {
			t.Run(fmt.Sprintf("case-%03d", index), func(t *testing.T) { run.runCase(t, generatedCase(index)) })
		}
	})
	t.Run("regression", func(t *testing.T) {
		for _, row := range generatedRegressionRows() {
			t.Run(strings.TrimPrefix(row.name, "regression/"), func(t *testing.T) { run.runCase(t, row) })
		}
	})
	if run.rows == 0 {
		t.Fatal("the generated replay wrote no row: an empty run is no evidence")
	}
	t.Logf("the generated replay ran %d writes", run.rows)
	t.Logf("the generated replay ended %d sequences at a write that reported a loss or refused as lost and %d at a write after which a browser's words stood outside the block typed into", run.endedLost, run.endedMoved)
	for _, kind := range generatedKinds {
		count := run.kinds[kind]
		t.Logf("the generated replay ran %d steps of the kind %s, and %d of them applied", count.ran, kind, count.applied)
		if count.applied == 0 {
			t.Errorf("no step of the kind %s applied, so the generated replay is no evidence for it", kind)
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(run.kinds)) {
		if !slices.Contains(generatedKinds, kind) {
			t.Errorf("the generated replay counted %d steps of the kind %q, which it does not name", run.kinds[kind].ran, kind)
		}
	}
}

// generatedKinds names each kind of operation the generated replay's writes run and each kind of
// step a browser or a person takes before or between them; the replay fails where one applied
// none.
var generatedKinds = []string{
	"replace", "insert at the top level", "insert into a block", "delete of a block", "delete of text",
	"move of a top-level block", "move of a list item", "retype", "delete_row", "delete_column",
	"typing before a write", "a new paragraph typed before a write", "an answer to an ask before a write",
	"typing between operations", "a new paragraph typed between operations",
}

type generatedReplay struct {
	replayRun
	endedLost, endedMoved int
	kinds                 map[string]generatedKindCount
}

// generatedKindCount is how many steps of one kind the replay ran, and how many of them applied.
type generatedKindCount struct{ ran, applied int }

type generatedReplayCase struct {
	name      string
	document  func() (*pmdoc.Node, error)
	writes    int
	rng       func() *rand.Rand
	plan      func(rng *rand.Rand, live *pmdoc.Node, write int, open map[string]bool) generatedWrite
	indexSeed bool
}

type generatedWrite struct {
	describe    []string
	before      []generatedBrowse
	steps       []generatedStep
	summary     string
	conditional bool
}

type generatedStep struct {
	kind     string
	describe string
	ops      []model.EditOp
	browse   []generatedBrowse
}

type generatedBrowse struct {
	describe  string
	phrase    string
	typed     string
	paragraph string
	answer    string
	block     string
}

type generatedBlockRow struct {
	ID       string  `json:"id"`
	Position *int    `json:"position"`
	Parent   *string `json:"parent"`
}

type generatedTupleRow struct {
	FromKind string `json:"from_kind"`
	FromID   string `json:"from_id"`
	Kind     string `json:"kind"`
	ToKind   string `json:"to_kind"`
	ToID     string `json:"to_id"`
	Asserted bool   `json:"asserted"`
}

func generatedReplayCaseCount(t *testing.T) int {
	t.Helper()
	raw := os.Getenv(generatedReplayCasesEnv)
	if raw == "" {
		return generatedReplayCases
	}
	cases, err := strconv.Atoi(raw)
	if err != nil || cases < 1 {
		t.Fatalf("%s=%q is no count of cases of at least 1", generatedReplayCasesEnv, raw)
	}
	return cases
}

func (g *generatedReplay) openOutput(t *testing.T) {
	t.Helper()
	path := os.Getenv(generatedReplayOutEnv)
	if path == "" {
		return
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("create the generated replay file %s: %v", path, err)
	}
	g.out = file
	testcleanup.Add(t, func() {
		if err := file.Close(); err != nil {
			t.Errorf("close the generated replay file %s: %v", path, err)
		}
	})
}

func (g *generatedReplay) runCase(t *testing.T, c generatedReplayCase) {
	t.Helper()
	g.minted = 0
	pmdoc.SetBlockIDGenerator(func() string {
		g.minted++
		return fmt.Sprintf("%s%08d", replayMintPrefix, g.minted)
	})
	defer pmdoc.SetBlockIDGenerator(nil)
	for _, room := range replayRooms {
		g.runDocument(t, c, room)
	}
}

func (g *generatedReplay) runDocument(t *testing.T, c generatedReplayCase, room string) {
	t.Helper()
	seed, err := c.document()
	if err != nil {
		t.Fatalf("seed the document of %s: %v", c.name, err)
	}
	for _, block := range seed.Children {
		if block.Type == "ask" && block.ID() != "" {
			block.Attrs.BlockID = pmdoc.Some(fmt.Sprintf("%s-%d", block.ID(), g.documents+1))
		}
	}
	artifactID := g.document(t, replayShape{name: c.name}, seed)
	defer g.release(t, artifactID)
	if generatedSettles(seed) {
		if err := g.service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the room of %s to settle its asks: %v", c.name, err)
		}
		settleNow(g.service, artifactID)
		closeDocumentRoom(t, g.service, artifactID)
	}
	if c.indexSeed {
		g.indexSeed(t, artifactID, seed)
		g.holdRepeatedIDIndexed(t, artifactID, seed)
	}
	var refKey string
	if err := g.database.Pool.QueryRow(context.Background(), `select ref_key from artifacts where id = $1`, artifactID).Scan(&refKey); err != nil {
		t.Fatalf("read the reference key of %s: %v", artifactID, err)
	}
	rng := c.rng()
	order := map[string]int{}
	for index := range c.writes {
		write := c.plan(rng, readPointTree(t, g.service, artifactID), index, g.openAsks(t, artifactID))
		broken := g.runWrite(t, c.name, room, artifactID, refKey, index, write, order)
		switch {
		case slices.Contains(broken, "lost") || slices.Contains(broken, "refused"):
			g.endedLost++
			return
		case slices.Contains(broken, "typed"):
			g.endedMoved++
			return
		}
	}
}

func (g *generatedReplay) runWrite(t *testing.T, shape, room, artifactID, refKey string, index int, write generatedWrite, order map[string]int) []string {
	t.Helper()
	ctx := context.Background()
	describe := append([]string{fmt.Sprintf("write %d", index)}, write.describe...)
	seq := g.tupleSeq(t)
	for _, browse := range write.before {
		g.browse(t, artifactID, browse)
		g.count(generatedBrowseKind(browse, "before a write"), true)
		describe = append(describe, "before the write: "+browse.describe)
	}
	var precondition *model.EditPrecondition
	if write.conditional {
		precondition = replayValidToken(t, g.service, artifactID)
		describe = append(describe, fmt.Sprintf("conditional %t", precondition != nil))
	}
	if room == "warm" {
		if err := g.service.warmLiveDocument(ctx, artifactID); err != nil {
			t.Fatalf("load the room of %s for %s: %v", shape, describe[0], err)
		}
		if g.service.srv.GetDoc(artifactID) == nil {
			t.Fatalf("no room of %s is resident for the warm %s", shape, describe[0])
		}
	} else {
		closeDocumentRoom(t, g.service, artifactID)
	}
	before := g.versionNumber(t, artifactID)
	row := replayRow{Shape: shape, Room: room}
	var refusals []string
	readBacks := make([]*replayReadBack, 0, len(write.steps))
	var lastToken string
	changed := false
	var versionTokenJSON string
	tx, err := g.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s of %s: %v", describe[0], shape, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := g.service.Join(ctx, tx)
	defer ledger.Discard()
	var points [][]byte
	var typed []generatedBrowse
	refusedLost := false
	for at, step := range write.steps {
		if open := joinedLiveWrite(joined, artifactID); open == nil || len(open.updates) == 0 {
			points = append(points, g.readPoint(t, artifactID))
		}
		describe = append(describe, fmt.Sprintf("operation %d: %s", at, step.describe))
		condition := precondition
		if at > 0 {
			condition = nil
		}
		outcome, err := g.service.ApplyOps(joined, artifactID, step.ops, editCostActor, condition)
		g.count(step.kind, err == nil)
		if err != nil {
			refusals = append(refusals, fmt.Sprintf("operation %d: %v", at, err))
			readBacks = append(readBacks, nil)
		} else {
			changed = changed || outcome.Changed
			lastToken = outcome.Token
			readBacks = append(readBacks, &replayReadBack{Applied: outcome.Applied, Unchanged: outcome.Unchanged, Written: outcome.Written, AddedAskBlocks: outcome.AddedAskBlocks})
		}
		for _, browse := range step.browse {
			g.browse(t, artifactID, browse)
			g.count(generatedBrowseKind(browse, "between operations"), true)
			typed = append(typed, browse)
			describe = append(describe, fmt.Sprintf("after operation %d: %s", at, browse.describe))
		}
	}
	if joinedLiveWrite(joined, artifactID) != nil {
		replayed := g.replayedWrite(t, joined, artifactID, points, lastToken)
		row.OutcomeTokenJSON = generatedTokenJSON(t, replayed)
		if changed {
			versionTokenJSON = row.OutcomeTokenJSON
			row.ReplayedMarkdown = replayedVersionMarkdown(t, tx, artifactID, replayed)
			var written VersionResult
			var err error
			if write.summary != "" {
				written, err = g.service.NamedVersion(joined, artifactID, write.summary, editCostActor)
			} else {
				written, err = g.service.SnapshotVersion(joined, artifactID, editCostActor)
			}
			if err == nil {
				err = causeInWritePhase(joined, tx, written.Blocks, graphstore.NoEvent)
			}
			if err != nil {
				refusedLost = refusedLost || errors.As(err, new(*ErrEditLost))
				refusals = append(refusals, fmt.Sprintf("version: %v", err))
			}
		}
	}
	if err := ledger.Commit(ctx); err != nil {
		refusedLost = refusedLost || errors.As(err, new(*ErrEditLost))
		refusals = append(refusals, fmt.Sprintf("commit: %v", err))
	}
	lost, verdict := ledger.LostOps(artifactID)
	row.Edit = strings.Join(describe, "; ")
	row.Error = strings.ReplaceAll(strings.Join(refusals, "\n"), artifactID, "<document>")
	row.OutcomeChanged = changed
	if lastToken != "" && row.OutcomeTokenJSON != "" {
		row.OutcomeToken = lastToken
	}
	g.holdDigest(t, row.OutcomeToken, row.OutcomeTokenJSON, "the last operation's token", replayShape{name: shape}, replayEdit{name: row.Edit}, room)
	if number := g.versionNumber(t, artifactID); number > before {
		row.VersionMade = true
		row.VersionMarkdown, row.DocumentToken = g.versionRow(t, artifactID, number)
		row.VersionTokenJSON = versionTokenJSON
		g.holdVersionDigest(t, number, row, replayShape{name: shape}, replayEdit{name: row.Edit})
	}
	row.ReadBack = generatedJSON(t, readBacks)
	if verdict {
		if lost == nil {
			lost = []int{}
		}
		row.LostOps = generatedJSON(t, lost)
	} else {
		row.LostOps = json.RawMessage(`null`)
	}
	if len(lost) > 0 {
		row.Broken = append(row.Broken, "lost")
	}
	if refusedLost {
		row.Broken = append(row.Broken, "refused")
	}
	if g.misplaced(t, artifactID, typed) {
		row.Broken = append(row.Broken, "typed")
	}
	row.Blocks = generatedJSON(t, g.blocks(t, artifactID, order))
	row.Tuples = generatedJSON(t, g.tuples(t, artifactID, refKey, seq, order))
	g.write(t, row)
	return row.Broken
}

func (g *generatedReplay) misplaced(t *testing.T, artifactID string, typed []generatedBrowse) bool {
	t.Helper()
	if len(typed) == 0 {
		return false
	}
	tree := readPointTree(t, g.service, artifactID)
	for _, browse := range typed {
		if browse.paragraph != "" {
			if !slices.ContainsFunc(tree.Children, func(block *pmdoc.Node) bool {
				return block.Type == "paragraph" && readPointTextOf(block) == browse.paragraph
			}) {
				return true
			}
			continue
		}
		if browse.block == "" {
			continue
		}
		var held *pmdoc.Node
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if held == nil && node.ID() == browse.block {
				held = node
			}
			return held == nil
		})
		if held == nil || !strings.Contains(readPointTextOf(held), browse.typed) {
			return true
		}
	}
	return false
}

// replayedVersionMarkdown is the markdown a version of the replayed state stores when it is
// rendered whole: the state with the version's ask strip applied (storableVersionTree), rendered.
func replayedVersionMarkdown(t *testing.T, tx pgx.Tx, artifactID string, replayed *pmdoc.Node) string {
	t.Helper()
	stored, err := currentStorableVersionTree(tx, artifactID, replayed)
	if err != nil {
		t.Fatalf("strip the replayed state of %s as its version would: %v", artifactID, err)
	}
	markdown, err := documentMarkdown(stored)
	if err != nil {
		t.Fatalf("render the replayed state of %s whole: %v", artifactID, err)
	}
	return markdown
}

// openAsks is the block ids of the document's asks that are open, the ones a person can answer.
func (g *generatedReplay) openAsks(t *testing.T, artifactID string) map[string]bool {
	t.Helper()
	rows, err := g.database.Pool.Query(context.Background(), `
		select block_id from asks where block_artifact_id = $1 and state = $2
	`, artifactID, asks.StateOpen)
	if err != nil {
		t.Fatalf("read the open asks of %s: %v", artifactID, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the open asks of %s: %v", artifactID, err)
	}
	open := make(map[string]bool, len(ids))
	for _, id := range ids {
		open[id] = true
	}
	return open
}

// indexSeed indexes version 1 of the document from its seeded tree as the whole index pass does,
// with the ids the seed holds, so the index holds the seed's repeated block id before the first
// write's census repairs it.
func (g *generatedReplay) indexSeed(t *testing.T, artifactID string, seed *pmdoc.Node) {
	t.Helper()
	ctx := context.Background()
	markdown, blocks, err := currentDocumentBlocks(seed)
	if err != nil {
		t.Fatalf("read the blocks of the seed of %s: %v", artifactID, err)
	}
	tx, err := g.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the index of version 1 of %s: %v", artifactID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var versionAt time.Time
	if err := tx.QueryRow(ctx, `select created_at from artifact_versions where artifact_id = $1 and number = 1`, artifactID).Scan(&versionAt); err != nil {
		t.Fatalf("read version 1 of %s: %v", artifactID, err)
	}
	if err := indexVersionWithoutTree(ctx, tx, g.service, artifactID, 1, versionAt, markdown, blocks, blockOffsetsOf(blocks)); err != nil {
		t.Fatalf("index version 1 of %s: %v", artifactID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the index of version 1 of %s: %v", artifactID, err)
	}
}

// holdRepeatedIDIndexed fails the case unless the seed holds a top-level block id twice and the
// document's index holds a row of that id before the first write.
func (g *generatedReplay) holdRepeatedIDIndexed(t *testing.T, artifactID string, seed *pmdoc.Node) {
	t.Helper()
	seen := map[string]bool{}
	repeated := ""
	for _, block := range seed.Children {
		if id := block.ID(); id != "" && seen[id] && repeated == "" {
			repeated = id
		}
		seen[block.ID()] = true
	}
	if repeated == "" {
		t.Fatalf("the seed of %s holds no repeated block id for the index to hold", artifactID)
	}
	var indexed bool
	if err := g.database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from document_blocks where artifact_id = $1 and block_id = $2)
	`, artifactID, repeated).Scan(&indexed); err != nil {
		t.Fatalf("read the index of %s: %v", artifactID, err)
	}
	if !indexed {
		t.Fatalf("the index of %s holds no row of the repeated block id %s before the first write", artifactID, repeated)
	}
}

// count counts one step of a kind the replay ran, and whether it applied.
func (g *generatedReplay) count(kind string, applied bool) {
	count := g.kinds[kind]
	count.ran++
	if applied {
		count.applied++
	}
	g.kinds[kind] = count
}

// generatedBrowseKind is the kind of a browser's or a person's step, taken when it names.
func generatedBrowseKind(browse generatedBrowse, when string) string {
	switch {
	case browse.answer != "":
		return "an answer to an ask " + when
	case browse.paragraph != "":
		return "a new paragraph typed " + when
	}
	return "typing " + when
}

func generatedTokenJSON(t *testing.T, tree *pmdoc.Node) string {
	t.Helper()
	encoded, err := tree.TokenJSON()
	if err != nil {
		t.Fatalf("encode the token of a replayed document: %v", err)
	}
	return string(encoded)
}

func generatedJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode a column of the generated replay: %v", err)
	}
	return encoded
}

func (g *generatedReplay) readPoint(t *testing.T, artifactID string) []byte {
	t.Helper()
	if g.service.srv.GetDoc(artifactID) != nil {
		return readPointRoomState(t, g.service, artifactID)
	}
	return readPointStoredState(t, g.service, artifactID)
}

func (g *generatedReplay) replayedWrite(t *testing.T, joined context.Context, artifactID string, points [][]byte, token string) *pmdoc.Node {
	t.Helper()
	updates := readPointWriteUpdates(t, joined, artifactID)
	latest := readPointReplayOf(t, points[len(points)-1], updates)
	if token == "" {
		return latest
	}
	for at := len(points) - 1; at >= 0; at-- {
		replayed := latest
		if at < len(points)-1 {
			replayed = readPointReplayOf(t, points[at], updates)
		}
		if tokenHash([]byte(generatedTokenJSON(t, replayed))) == token {
			return replayed
		}
	}
	return latest
}

// browse takes a browser's or a person's step, and fails the case where the step finds no open ask
// or no top-level text run holding its phrase.
func (g *generatedReplay) browse(t *testing.T, artifactID string, browse generatedBrowse) {
	t.Helper()
	ctx := context.Background()
	if browse.answer != "" {
		var askID string
		err := g.database.Pool.QueryRow(ctx, `
			select id::text from asks where block_artifact_id = $1 and block_id = $2 and state = $3
		`, artifactID, browse.answer, asks.StateOpen).Scan(&askID)
		if errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("%s: no open ask holds the block", browse.describe)
		}
		if err != nil {
			t.Fatalf("read the ask of block %s: %v", browse.answer, err)
		}
		text := "The answer the generated replay gives."
		at := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
		change := asks.Answered(model.AskAnswer{User: editCostBrowser.ID, Selected: []string{}, Text: &text, At: at})
		change.Who, change.At = editCostBrowser, at
		settleAskAs(t, g.service, artifactID, browse.answer, askID, editCostBrowser, change)
		return
	}
	if g.service.srv.GetDoc(artifactID) == nil {
		readPointLoadRoom(t, g.service, artifactID)
	}
	connection := g.service.nextConnection.Add(1)
	g.service.addConnection(artifactID, connection, editCostBrowser)
	defer g.service.removeConnection(artifactID, connection)
	found := false
	err := g.service.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		if browse.paragraph != "" {
			end := fragment.Len()
			transact(func(txn *crdt.Transaction) {
				paragraph := crdt.NewYXmlElement("paragraph")
				fragment.InsertElement(txn, end, paragraph)
				run := crdt.NewYXmlText()
				paragraph.InsertText(txn, 0, run)
				run.Insert(txn, 0, browse.paragraph, nil)
			})
			found = true
			return
		}
		var run *crdt.YXmlText
		fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
			element, isElement := child.(*crdt.YXmlElement)
			if !isElement {
				return true
			}
			if id, _ := element.GetAttribute(pmdoc.BlockIDAttr); browse.block != "" && id != browse.block {
				return true
			}
			element.EachChild(func(_ int, inner crdt.XMLNode) bool {
				if text, isText := inner.(*crdt.YXmlText); isText && strings.Contains(text.ToString(), browse.phrase) {
					run = text
				}
				return run == nil
			})
			return run == nil
		})
		if run == nil {
			return
		}
		transact(func(txn *crdt.Transaction) { run.Insert(txn, 0, browse.typed, nil) })
		found = true
	})
	if !found && (err == nil || errors.Is(err, ygws.ErrNoChanges)) {
		t.Fatalf("%s: no top-level text run holds the phrase %q", browse.describe, browse.phrase)
	}
	if err != nil {
		t.Fatalf("the browser's edit %s: %v", browse.describe, err)
	}
}

func (g *generatedReplay) tupleSeq(t *testing.T) int64 {
	t.Helper()
	var seq int64
	if err := g.database.Pool.QueryRow(context.Background(), `select coalesce(max(seq), 0) from graph_tuples`).Scan(&seq); err != nil {
		t.Fatalf("read the end of the tuple log: %v", err)
	}
	return seq
}

func (g *generatedReplay) blocks(t *testing.T, artifactID string, order map[string]int) []generatedBlockRow {
	t.Helper()
	rows, err := g.database.Pool.Query(context.Background(), `
		select block_id, position, parent_block_id from document_blocks where artifact_id = $1
	`, artifactID)
	if err != nil {
		t.Fatalf("read the document_blocks rows of %s: %v", artifactID, err)
	}
	blocks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (generatedBlockRow, error) {
		var block generatedBlockRow
		err := row.Scan(&block.ID, &block.Position, &block.Parent)
		return block, err
	})
	if err != nil {
		t.Fatalf("read the document_blocks rows of %s: %v", artifactID, err)
	}
	slices.SortStableFunc(blocks, func(a, b generatedBlockRow) int {
		switch {
		case a.Position == nil && b.Position == nil:
			return strings.Compare(a.ID, b.ID)
		case a.Position == nil:
			return 1
		case b.Position == nil:
			return -1
		case *a.Position != *b.Position:
			return *a.Position - *b.Position
		}
		return strings.Compare(a.ID, b.ID)
	})
	for _, block := range blocks {
		if _, seen := order[block.ID]; !seen {
			order[block.ID] = len(order)
		}
	}
	return blocks
}

func (g *generatedReplay) tuples(t *testing.T, artifactID, refKey string, seq int64, order map[string]int) []generatedTupleRow {
	t.Helper()
	ctx := context.Background()
	askRows, err := g.database.Pool.Query(ctx, `
		select id::text, coalesce(block_id, '') from asks where block_artifact_id = $1 or artifact_id = $1
	`, artifactID)
	if err != nil {
		t.Fatalf("read the asks of %s: %v", artifactID, err)
	}
	askBlocks := map[string]string{}
	var askID, blockID string
	if _, err := pgx.ForEachRow(askRows, []any{&askID, &blockID}, func() error {
		askBlocks[askID] = blockID
		return nil
	}); err != nil {
		t.Fatalf("read the asks of %s: %v", artifactID, err)
	}
	rows, err := g.database.Pool.Query(ctx, `
		select from_kind, from_id, kind, to_kind, to_id, asserted from graph_tuples where seq > $1 order by seq
	`, seq)
	if err != nil {
		t.Fatalf("read the tuples written since %d: %v", seq, err)
	}
	written, err := pgx.CollectRows(rows, pgx.RowToStructByPos[generatedTupleRow])
	if err != nil {
		t.Fatalf("read the tuples written since %d: %v", seq, err)
	}
	normal := func(id string) (string, bool) {
		switch {
		case id == artifactID:
			return "<document>", true
		case id == refKey || strings.HasPrefix(id, refKey+"#"):
			return id, true
		}
		if block, held := askBlocks[id]; held {
			return "ask@" + block, true
		}
		return id, false
	}
	var tuples []generatedTupleRow
	for _, tuple := range written {
		from, fromHeld := normal(tuple.FromID)
		to, toHeld := normal(tuple.ToID)
		if !fromHeld && !toHeld {
			continue
		}
		tuple.FromID, tuple.ToID = from, to
		tuples = append(tuples, tuple)
	}
	canonical := func(id string) string {
		for _, prefix := range []string{refKey + "#", "ask@"} {
			if block, cut := strings.CutPrefix(id, prefix); cut {
				if at, seen := order[block]; seen {
					return fmt.Sprintf("%s%08d", prefix, at)
				}
			}
		}
		return id
	}
	key := func(tuple generatedTupleRow) string {
		return strings.Join([]string{tuple.FromKind, canonical(tuple.FromID), tuple.Kind, tuple.ToKind, canonical(tuple.ToID), strconv.FormatBool(tuple.Asserted)}, "\x00")
	}
	slices.SortStableFunc(tuples, func(a, b generatedTupleRow) int { return strings.Compare(key(a), key(b)) })
	return tuples
}

var (
	generatedNames = []string{"Alpha", "Bravo", "Charlie", "Delta", "Echo", "Foxtrot", "Golf", "Hotel", "India", "Juliet", "Kilo", "Lima", "Mike", "November"}
	generatedWords = []string{"amber", "basil", "cedar", "dune", "ember", "fern", "grove", "harbor", "iris", "juniper", "kelp", "lumen", "maple", "nectar", "opal", "pine", "quartz", "reed", "sage", "thistle"}
)

func generatedCase(index int) generatedReplayCase {
	rng := rand.New(rand.NewPCG(generatedReplaySeed, uint64(index)))
	word := func() string { return generatedWords[rng.IntN(len(generatedWords))] }
	names := slices.Clone(generatedNames)
	rng.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
	var markdown strings.Builder
	blocks := 0
	if rng.IntN(6) == 0 {
		fmt.Fprintf(&markdown, "---\ntitle: %s\n---\n\n", word())
		blocks++
	}
	var notes, storedAsks []string
	var paragraphs []int
	for _, name := range names[:4+rng.IntN(5)] {
		lower := strings.ToLower(name)
		switch rng.IntN(19) {
		case 0, 1, 2:
			fmt.Fprintf(&markdown, "%s paragraph holds %s and %s near %s.\n\n", name, word(), word(), name)
			paragraphs = append(paragraphs, blocks)
		case 3:
			fmt.Fprintf(&markdown, "%s paragraph holds **%s** beside *%s* near %s.\n\n", name, word(), word(), name)
			paragraphs = append(paragraphs, blocks)
		case 4:
			fmt.Fprintf(&markdown, "%s paragraph cites dispatch://REPLAY-1 beside %s near %s.\n\n", name, word(), name)
			paragraphs = append(paragraphs, blocks)
		case 5:
			fmt.Fprintf(&markdown, "%s paragraph holds `a ~~~ %s` near %s.\n\n", name, word(), name)
			paragraphs = append(paragraphs, blocks)
		case 6:
			fmt.Fprintf(&markdown, "## %s heading names %s\n\n", name, word())
		case 7:
			fmt.Fprintf(&markdown, "- %s item one holds %s\n- %s item two holds %s\n- %s item three holds %s\n\n", name, word(), name, word(), name, word())
		case 8:
			fmt.Fprintf(&markdown, "- %s item one holds %s\n\n- %s item two holds %s\n\n", name, word(), name, word())
		case 9:
			fmt.Fprintf(&markdown, "- %s item one holds %s\n\n  %s item one goes on with %s.\n\n- %s item two holds %s\n\n", name, word(), name, word(), name, word())
		case 10:
			fmt.Fprintf(&markdown, "- [ ] %s task one holds %s\n- [x] %s task two holds %s\n\n", name, word(), name, word())
		case 11:
			fmt.Fprintf(&markdown, "1. %s step one holds %s\n2. %s step two holds %s\n\n", name, word(), name, word())
		case 12:
			fmt.Fprintf(&markdown, "| %s key | value |\n| --- | --- |\n| %s first | %s |\n| %s second | %s |\n| %s third | %s |\n\n", name, name, word(), name, word(), name, word())
		case 13:
			fmt.Fprintf(&markdown, "```\n%s code holds %s\n```\n\n", name, word())
		case 14:
			fmt.Fprintf(&markdown, ":::callout{kind=\"note\" title=\"\"}\n%s callout holds %s.\n:::\n\n", name, word())
		case 15:
			fmt.Fprintf(&markdown, ":::ask{#q-%s urgency=\"low\" multiple=\"false\"}\n%s asks which day?\n\n- Friday\n- Monday\n:::\n\n", lower, name)
			storedAsks = append(storedAsks, "q-"+lower)
		case 16:
			fmt.Fprintf(&markdown, ":::ask{#q-%s urgency=\"med\" multiple=\"false\"}\n%s asks which store holds %s?\n:::\n\n", lower, name, word())
		case 17:
			fmt.Fprintf(&markdown, "> %s quote holds %s.\n\n", name, word())
		case 18:
			fmt.Fprintf(&markdown, "%s paragraph cites a note[^n-%s] near %s.\n\n", name, lower, name)
			notes = append(notes, fmt.Sprintf("[^n-%s]: %s note holds %s.\n\n", lower, name, word()))
		}
		blocks++
	}
	for _, note := range notes {
		markdown.WriteString(note)
	}
	trailing, bom := -1, -1
	space := []string{" ", "  "}[rng.IntN(2)]
	if len(paragraphs) > 0 && rng.IntN(4) > 0 {
		trailing = paragraphs[rng.IntN(len(paragraphs))]
	}
	if len(paragraphs) > 0 && rng.IntN(4) == 0 {
		bom = paragraphs[rng.IntN(len(paragraphs))]
	}
	text := markdown.String()
	return generatedReplayCase{
		name:   fmt.Sprintf("generated/case-%03d", index),
		writes: 2 + rng.IntN(3),
		document: func() (*pmdoc.Node, error) {
			tree, err := generatedSeeded(text)
			if err != nil {
				return nil, err
			}
			if trailing >= 0 && trailing < len(tree.Children) && tree.Children[trailing].Type == "paragraph" {
				if last := generatedTextNodes(tree.Children[trailing]); len(last) > 0 {
					last[len(last)-1].Text += space
				}
			}
			if bom >= 0 && bom < len(tree.Children) && tree.Children[bom].Type == "paragraph" {
				if first := generatedTextNodes(tree.Children[bom]); len(first) > 0 {
					first[0].Text = "\uFEFF" + first[0].Text
				}
			}
			for _, block := range tree.Children {
				if block.Type == "ask" && slices.Contains(storedAsks, block.ID()) {
					generatedAnswerStored(block)
				}
			}
			return tree, nil
		},
		rng:  func() *rand.Rand { return rand.New(rand.NewPCG(generatedReplaySeed+1, uint64(index))) },
		plan: generatedPlan,
	}
}

func generatedSeeded(markdown string) (*pmdoc.Node, error) {
	seeded := 0
	return pmdoc.ParseWithBlockIDs(markdown, func() string {
		seeded++
		return fmt.Sprintf("%s%08d", replaySeedPrefix, seeded)
	})
}

func generatedTextNodes(node *pmdoc.Node) []*pmdoc.Node {
	var texts []*pmdoc.Node
	var walk func(*pmdoc.Node)
	walk = func(node *pmdoc.Node) {
		if node.Type == "text" {
			texts = append(texts, node)
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	walk(node)
	return texts
}

func generatedAnswerStored(block *pmdoc.Node) {
	values := pmdoc.BlockValues{"state": "answered", "answered_by": editCostBrowser.ID, "answered_at": "2026-12-01T12:00:00Z"}
	for name, value := range block.Attrs.Block {
		if _, set := values[name]; !set {
			values[name] = value
		}
	}
	block.Attrs.Block = values
}

func generatedSettles(tree *pmdoc.Node) bool {
	asks := 0
	for _, block := range tree.Children {
		if block.Type != "ask" {
			continue
		}
		if _, stored := block.Attrs.Block["state"]; stored {
			return false
		}
		asks++
	}
	return asks > 0
}

func generatedQuote(rng *rand.Rand, block *pmdoc.Node) (string, bool) {
	var candidates []string
	for _, node := range generatedTextNodes(block) {
		if strings.ContainsAny(node.Text, "\n\r") {
			continue
		}
		if fields := strings.Fields(node.Text); len(fields) >= 2 {
			candidates = append(candidates, node.Text)
		}
	}
	if len(candidates) == 0 {
		return "", false
	}
	text := candidates[rng.IntN(len(candidates))]
	if last := candidates[len(candidates)-1]; strings.HasSuffix(last, " ") && rng.IntN(4) > 0 {
		text = last
	}
	trimmed := strings.TrimRight(text, " ")
	fields := strings.Fields(trimmed)
	if trimmed != text && rng.IntN(4) > 0 {
		return strings.Join(fields[len(fields)-2:], " ") + []string{text[len(trimmed):], " ", "\n"}[rng.IntN(3)], true
	}
	return strings.Join(fields[:min(len(fields), 2+rng.IntN(2))], " "), true
}

func generatedSpaced(live *pmdoc.Node) []int {
	var spaced []int
	for index, block := range live.Children {
		if slices.ContainsFunc(generatedTextNodes(block), func(node *pmdoc.Node) bool {
			return !strings.ContainsAny(node.Text, "\n\r") && strings.HasSuffix(node.Text, " ")
		}) {
			spaced = append(spaced, index)
		}
	}
	return spaced
}

func generatedHolders(live *pmdoc.Node, index int, quote string) []int {
	holders := []int{index}
	needle := strings.TrimRight(quote, " \n")
	for at, block := range live.Children {
		if at != index && strings.Contains(readPointTextOf(block), needle) {
			holders = append(holders, at)
		}
	}
	return holders
}

func generatedTopIDs(live *pmdoc.Node) []int {
	var ids []int
	for index, block := range live.Children {
		if block.ID() != "" {
			ids = append(ids, index)
		}
	}
	return ids
}

func generatedBlockOf(live *pmdoc.Node, index int) string {
	return fmt.Sprintf("block %d (%s)", index, live.Children[index].Type)
}

func generatedPlan(rng *rand.Rand, live *pmdoc.Node, write int, open map[string]bool) generatedWrite {
	word := func() string { return generatedWords[rng.IntN(len(generatedWords))] }
	var plan generatedWrite
	touched := map[int]bool{}
	structural := false
	for range 1 + rng.IntN(3) {
		step, at, changesList := generatedOperation(rng, live, write)
		for _, block := range at {
			touched[block] = true
		}
		structural = structural || changesList
		plan.steps = append(plan.steps, step)
	}
	for at := range len(plan.steps) - 1 {
		if rng.IntN(2) == 0 {
			continue
		}
		if !structural && rng.IntN(3) == 0 {
			text := fmt.Sprintf("Browser %s paragraph typed with no block id in write %d.", word(), write)
			plan.steps[at].browse = append(plan.steps[at].browse, generatedBrowse{describe: fmt.Sprintf("a browser types a new paragraph %q", text), paragraph: text})
			continue
		}
		if browse, ok := generatedTyping(rng, live, touched, fmt.Sprintf("Browser %s typed in write %d.%d, ", word(), write, at)); ok {
			plan.steps[at].browse = append(plan.steps[at].browse, browse)
		}
	}
	if write > 0 && rng.IntN(2) == 0 {
		var questions []string
		for _, block := range live.Children {
			if block.Type == "ask" && open[block.ID()] {
				questions = append(questions, block.ID())
			}
		}
		if len(questions) > 0 {
			question := questions[rng.IntN(len(questions))]
			plan.before = append(plan.before, generatedBrowse{describe: "a person answers the ask of block " + question, answer: question})
			if browse, ok := generatedTyping(rng, live, nil, fmt.Sprintf("Browser %s typed, ", word())); ok {
				plan.before = append(plan.before, browse)
			}
		}
	}
	switch rng.IntN(4) {
	case 0:
		if browse, ok := generatedTyping(rng, live, nil, fmt.Sprintf("Browser %s typed, ", word())); ok {
			plan.before = append(plan.before, browse)
		}
	case 1:
		text := fmt.Sprintf("Browser %s paragraph typed before the write.", word())
		plan.before = append(plan.before, generatedBrowse{describe: fmt.Sprintf("a browser types a new paragraph %q", text), paragraph: text})
	}
	if rng.IntN(3) == 0 {
		plan.summary = fmt.Sprintf("Generated write %d", write)
	}
	plan.conditional = rng.IntN(4) == 0
	return plan
}

func generatedTyping(rng *rand.Rand, live *pmdoc.Node, touched map[int]bool, typed string) (generatedBrowse, bool) {
	var candidates []int
	for index, block := range live.Children {
		if touched[index] || (block.Type != "paragraph" && block.Type != "heading") || (touched != nil && block.ID() == "") {
			continue
		}
		if fields := strings.Fields(readPointTextOf(block)); len(fields) > 0 {
			candidates = append(candidates, index)
		}
	}
	if len(candidates) == 0 {
		return generatedBrowse{}, false
	}
	index := candidates[rng.IntN(len(candidates))]
	phrase := generatedPhrase(live.Children[index])
	for _, earlier := range live.Children[:index] {
		if strings.Contains(readPointTextOf(earlier), phrase) {
			return generatedBrowse{}, false
		}
	}
	return generatedBrowse{
		describe: fmt.Sprintf("a browser types %q into %s", typed, generatedBlockOf(live, index)),
		phrase:   phrase,
		typed:    typed,
		block:    live.Children[index].ID(),
	}, true
}

// generatedPhrase is the phrase a browser finds its text run in block by: the first three words of
// the block's first text run that holds a word, or all of its words where it holds fewer, spelled
// as the run spells them. browse searches the room's Yjs text runs, and each run holds the text
// between two of the block's inline nodes, such as a footnote reference, with its white space as
// typed: words read across an inline node, or joined by one space where the run holds two, stand in
// no run, and a step by them makes no update.
func generatedPhrase(block *pmdoc.Node) string {
	var run strings.Builder
	for _, child := range block.Children {
		if child.Type == "text" {
			run.WriteString(child.Text)
			continue
		}
		if phrase := generatedRunPhrase(run.String()); phrase != "" {
			return phrase
		}
		run.Reset()
	}
	return generatedRunPhrase(run.String())
}

// generatedRunPhrase is run from its first word through its third, or through its last where it
// holds fewer, with the white space between them as run holds it, and the empty string where run
// holds no word.
func generatedRunPhrase(run string) string {
	run = strings.TrimLeftFunc(run, unicode.IsSpace)
	end := 0
	for range 3 {
		word := strings.IndexFunc(run[end:], func(r rune) bool { return !unicode.IsSpace(r) })
		if word < 0 {
			break
		}
		end += word
		space := strings.IndexFunc(run[end:], unicode.IsSpace)
		if space < 0 {
			return run
		}
		end += space
	}
	return run[:end]
}

func generatedOperation(rng *rand.Rand, live *pmdoc.Node, write int) (generatedStep, []int, bool) {
	word := func() string { return generatedWords[rng.IntN(len(generatedWords))] }
	first := 0
	ids := generatedTopIDs(live)
	var items, tables, containers []int
	var itemIDs []string
	for index, block := range live.Children {
		switch block.Type {
		case "table":
			if block.ID() != "" {
				tables = append(tables, index)
			}
		case "callout", "blockquote":
			if block.ID() != "" {
				containers = append(containers, index)
			}
		}
		for _, item := range block.Children {
			if item.Type == "list_item" && item.ID() != "" {
				items = append(items, index)
				itemIDs = append(itemIDs, item.ID())
			}
		}
	}
	replacement := func() string {
		switch rng.IntN(3) {
		case 0:
			return fmt.Sprintf("**%s** %s", word(), word())
		case 1:
			return fmt.Sprintf("%s *%s*", word(), word())
		}
		return fmt.Sprintf("%s %s", word(), word())
	}
	for {
		switch rng.IntN(16) {
		case 0, 1, 2, 3, 4:
			index := rng.IntN(len(live.Children))
			if spaced := generatedSpaced(live); len(spaced) > 0 && rng.IntN(2) == 0 {
				index = spaced[rng.IntN(len(spaced))]
			}
			quote, ok := generatedQuote(rng, live.Children[index])
			if !ok {
				continue
			}
			with := replacement()
			if strings.HasSuffix(quote, " ") {
				with += " "
			}
			return generatedStep{
				kind:     "replace",
				describe: fmt.Sprintf("replace %q in %s with %q", quote, generatedBlockOf(live, index), with),
				ops:      []model.EditOp{{Op: "replace", Find: quote, With: with, Occurrence: &first}},
			}, generatedHolders(live, index, quote), false
		case 5, 6:
			markdown := []string{
				fmt.Sprintf("Inserted %s paragraph of write %d holds %s.\n", word(), write, word()),
				fmt.Sprintf("## Inserted %s heading of write %d\n", word(), write),
				fmt.Sprintf("- Inserted %s item of write %d\n- Inserted %s item beside it\n", word(), write, word()),
				fmt.Sprintf(":::callout{kind=\"note\" title=\"\"}\nInserted %s callout of write %d.\n:::\n", word(), write),
			}[rng.IntN(4)]
			switch {
			case len(ids) > 0 && rng.IntN(2) == 0:
				index := ids[rng.IntN(len(ids))]
				return generatedStep{
					kind:     "insert at the top level",
					describe: fmt.Sprintf("insert %q after %s", markdown, generatedBlockOf(live, index)),
					ops:      []model.EditOp{{Op: "insert", After: "block:" + live.Children[index].ID(), Markdown: markdown}},
				}, []int{index}, true
			case rng.IntN(2) == 0:
				return generatedStep{kind: "insert at the top level", describe: fmt.Sprintf("insert %q at the start", markdown), ops: []model.EditOp{{Op: "insert", Before: "start", Markdown: markdown}}}, nil, true
			}
			return generatedStep{kind: "insert at the top level", describe: fmt.Sprintf("insert %q at the end", markdown), ops: []model.EditOp{{Op: "insert", After: "end", Markdown: markdown}}}, nil, true
		case 7:
			markdown := fmt.Sprintf("Inside %s paragraph of write %d.\n", word(), write)
			if len(containers) > 0 && rng.IntN(2) == 0 {
				index := containers[rng.IntN(len(containers))]
				return generatedStep{
					kind:     "insert into a block",
					describe: fmt.Sprintf("insert %q into %s", markdown, generatedBlockOf(live, index)),
					ops:      []model.EditOp{{Op: "insert", Into: "block:" + live.Children[index].ID(), Markdown: markdown}},
				}, []int{index}, false
			}
			if len(items) == 0 {
				continue
			}
			at := rng.IntN(len(items))
			quote, ok := generatedQuote(rng, generatedItem(live, itemIDs[at]))
			if !ok {
				continue
			}
			return generatedStep{
				kind:     "insert into a block",
				describe: fmt.Sprintf("insert %q after %q in an item of %s", markdown, quote, generatedBlockOf(live, items[at])),
				ops:      []model.EditOp{{Op: "insert", After: quote, Markdown: markdown}},
			}, generatedHolders(live, items[at], quote), false
		case 8:
			if len(ids) < 3 {
				continue
			}
			index := ids[rng.IntN(len(ids))]
			return generatedStep{kind: "delete of a block", describe: "delete " + generatedBlockOf(live, index), ops: []model.EditOp{{Op: "delete", Block: live.Children[index].ID()}}}, []int{index}, true
		case 9:
			index := rng.IntN(len(live.Children))
			quote, ok := generatedQuote(rng, live.Children[index])
			if !ok {
				continue
			}
			return generatedStep{
				kind:     "delete of text",
				describe: fmt.Sprintf("delete the text %q of %s", quote, generatedBlockOf(live, index)),
				ops:      []model.EditOp{{Op: "delete", Find: quote, Occurrence: &first}},
			}, generatedHolders(live, index, quote), true
		case 10, 11:
			if len(ids) < 2 {
				continue
			}
			moved := ids[rng.IntN(len(ids))]
			op := model.EditOp{Op: "move", Block: live.Children[moved].ID()}
			at := []int{moved}
			var where string
			switch anchor := ids[rng.IntN(len(ids))]; {
			case anchor != moved && rng.IntN(3) > 0:
				op.Before = "block:" + live.Children[anchor].ID()
				where = "before " + generatedBlockOf(live, anchor)
				at = append(at, anchor)
			case rng.IntN(2) == 0:
				op.Before, where = "start", "to the start"
			default:
				op.After, where = "end", "to the end"
			}
			return generatedStep{kind: "move of a top-level block", describe: fmt.Sprintf("move %s %s", generatedBlockOf(live, moved), where), ops: []model.EditOp{op}}, at, true
		case 12:
			if len(itemIDs) < 2 {
				continue
			}
			moved, anchor := rng.IntN(len(itemIDs)), rng.IntN(len(itemIDs))
			if moved == anchor {
				continue
			}
			return generatedStep{
				kind:     "move of a list item",
				describe: fmt.Sprintf("move list item %d of %s before list item %d of %s", moved, generatedBlockOf(live, items[moved]), anchor, generatedBlockOf(live, items[anchor])),
				ops:      []model.EditOp{{Op: "move", Block: itemIDs[moved], Before: "block:" + itemIDs[anchor]}},
			}, []int{items[moved], items[anchor]}, true
		case 13:
			var retypable []int
			for _, index := range ids {
				if kind := live.Children[index].Type; kind == "paragraph" || kind == "callout" {
					retypable = append(retypable, index)
				}
			}
			if len(retypable) == 0 {
				continue
			}
			index := retypable[rng.IntN(len(retypable))]
			kind := []string{"note", "warning"}[rng.IntN(2)]
			return generatedStep{
				kind:     "retype",
				describe: fmt.Sprintf("retype %s to a %s callout", generatedBlockOf(live, index), kind),
				ops:      []model.EditOp{{Op: "retype", Block: live.Children[index].ID(), Type: "callout", Attributes: map[string]any{"kind": kind, "title": "Retyped"}}},
			}, []int{index}, true
		case 14, 15:
			if len(tables) == 0 {
				continue
			}
			index := tables[rng.IntN(len(tables))]
			op := []string{"delete_row", "delete_column"}[rng.IntN(2)]
			at := strconv.Itoa(rng.IntN(2))
			if op == "delete_row" {
				at = strconv.Itoa(1 + rng.IntN(2))
			}
			return generatedStep{
				kind:     op,
				describe: fmt.Sprintf("%s %s of %s", op, at, generatedBlockOf(live, index)),
				ops:      []model.EditOp{{Op: op, Block: live.Children[index].ID(), Index: json.RawMessage(at)}},
			}, []int{index}, false
		}
	}
}

func generatedItem(live *pmdoc.Node, id string) *pmdoc.Node {
	for _, block := range live.Children {
		for _, item := range block.Children {
			if item.ID() == id {
				return item
			}
		}
	}
	return &pmdoc.Node{}
}

func generatedIDHolding(live *pmdoc.Node, phrase string) string {
	for _, block := range live.Children {
		if strings.Contains(readPointTextOf(block), phrase) {
			return block.ID()
		}
	}
	return ""
}

func generatedItemIDs(live *pmdoc.Node) []string {
	var ids []string
	for _, block := range live.Children {
		for _, item := range block.Children {
			if item.Type == "list_item" {
				ids = append(ids, item.ID())
			}
		}
	}
	return ids
}

func generatedReplace(find, with string) generatedStep {
	first := 0
	return generatedStep{
		kind:     "replace",
		describe: fmt.Sprintf("replace %q with %q", find, with),
		ops:      []model.EditOp{{Op: "replace", Find: find, With: with, Occurrence: &first}},
	}
}

// generatedIndexed is the case with version 1 of its document indexed from its seed (indexSeed).
func generatedIndexed(c generatedReplayCase) generatedReplayCase {
	c.indexSeed = true
	return c
}

func generatedFixed(name, markdown string, edit func(*pmdoc.Node), writes ...func(live *pmdoc.Node) generatedWrite) generatedReplayCase {
	return generatedReplayCase{
		name:   "regression/" + name,
		writes: len(writes),
		document: func() (*pmdoc.Node, error) {
			tree, err := generatedSeeded(markdown)
			if err == nil && edit != nil {
				edit(tree)
			}
			return tree, err
		},
		rng: func() *rand.Rand { return nil },
		plan: func(_ *rand.Rand, live *pmdoc.Node, write int, _ map[string]bool) generatedWrite {
			return writes[write](live)
		},
	}
}

func generatedRegressionRows() []generatedReplayCase {
	const prose = "Alpha paragraph holds amber near Alpha.\n\n"
	replace := func(find, with string) func(*pmdoc.Node) generatedWrite {
		return func(*pmdoc.Node) generatedWrite {
			return generatedWrite{steps: []generatedStep{generatedReplace(find, with)}}
		}
	}
	return []generatedReplayCase{
		generatedFixed("trailing-white-space", "Ship it.\n\nAfter the ship paragraph holds words.\n", func(tree *pmdoc.Node) {
			if texts := generatedTextNodes(tree.Children[0]); len(texts) > 0 {
				texts[len(texts)-1].Text += " "
			}
		},
			replace("Ship it. ", "Ship it now. "),
			replace("it now.\n", "it today.\n"),
		),
		generatedFixed("answered-ask-outside-the-read-blocks",
			prose+":::ask{#q-store urgency=\"med\" multiple=\"false\"}\nWhich store holds the corpus?\n:::\n\nBravo paragraph holds basil near Bravo.\n\nCharlie paragraph holds cedar near Charlie.\n", nil,
			replace("Alpha paragraph holds", "Alpha paragraph now holds"),
			func(live *pmdoc.Node) generatedWrite {
				question := live.Children[slices.IndexFunc(live.Children, func(block *pmdoc.Node) bool { return block.Type == "ask" })].ID()
				return generatedWrite{
					before: []generatedBrowse{
						{describe: "a person answers the ask of block " + question, answer: question},
						{describe: "a person types into the Bravo paragraph", phrase: "Bravo paragraph holds", typed: "Typed by a person, "},
					},
					steps: []generatedStep{generatedReplace("Charlie paragraph holds", "Charlie paragraph still holds")},
				}
			},
		),
		generatedFixed("stripped-ask-version",
			prose+":::ask{#q-day urgency=\"low\" multiple=\"false\"}\nWhich day?\n\n- Friday\n- Monday\n:::\n\nBravo paragraph holds basil near Bravo.\n",
			func(tree *pmdoc.Node) { generatedAnswerStored(tree.Children[1]) },
			replace("Bravo paragraph holds", "Bravo paragraph now holds"),
			replace("Alpha paragraph holds", "Alpha paragraph still holds"),
		),
		generatedFixed("moved-within-its-parent",
			prose+"- First item holds basil\n- Second item holds cedar\n- Third item holds dune\n\nBravo paragraph holds ember near Bravo.\n", nil,
			replace("Alpha paragraph holds", "Alpha paragraph now holds"),
			func(live *pmdoc.Node) generatedWrite {
				items := generatedItemIDs(live)
				return generatedWrite{steps: []generatedStep{{
					kind:     "move of a list item",
					describe: "move the third list item before the first",
					ops:      []model.EditOp{{Op: "move", Block: items[2], Before: "block:" + items[0]}},
				}}}
			},
			func(live *pmdoc.Node) generatedWrite {
				return generatedWrite{steps: []generatedStep{{
					kind:     "move of a top-level block",
					describe: "move the Bravo paragraph before the Alpha paragraph",
					ops:      []model.EditOp{{Op: "move", Block: generatedIDHolding(live, "Bravo paragraph"), Before: "block:" + generatedIDHolding(live, "Alpha paragraph")}},
				}}}
			},
		),
		generatedFixed("inserted-before-its-siblings",
			prose+"- First item holds basil\n- Second item holds cedar\n\nBravo paragraph holds ember near Bravo.\n", nil,
			replace("Alpha paragraph holds", "Alpha paragraph now holds"),
			func(*pmdoc.Node) generatedWrite {
				return generatedWrite{steps: []generatedStep{{
					kind:     "insert at the top level",
					describe: "insert a paragraph at the start",
					ops:      []model.EditOp{{Op: "insert", Before: "start", Markdown: "Opening paragraph inserted first.\n"}},
				}}}
			},
			func(live *pmdoc.Node) generatedWrite {
				return generatedWrite{steps: []generatedStep{{
					kind:     "insert into a block",
					describe: "insert a list item before the first item",
					ops:      []model.EditOp{{Op: "insert", Before: "block:" + generatedItemIDs(live)[0], Markdown: "- Zero item holds fern\n"}},
				}}}
			},
		),
		generatedIndexed(generatedFixed("repeated-block-id",
			prose+"Alpha again holds basil near Alpha.\n\nBravo paragraph holds cedar near Bravo.\n\nCharlie paragraph holds dune near Charlie.\n",
			func(tree *pmdoc.Node) { tree.Children[1].Attrs.BlockID = tree.Children[0].Attrs.BlockID },
			replace("Bravo paragraph holds", "Bravo paragraph now holds"),
			replace("Charlie paragraph holds", "Charlie paragraph still holds"),
			func(live *pmdoc.Node) generatedWrite {
				return generatedWrite{steps: []generatedStep{{
					kind:     "move of a top-level block",
					describe: "move the Charlie paragraph before the Bravo paragraph",
					ops:      []model.EditOp{{Op: "move", Block: generatedIDHolding(live, "Charlie paragraph"), Before: "block:" + generatedIDHolding(live, "Bravo paragraph")}},
				}}}
			},
		)),
		generatedFixed("table-rows-and-columns",
			prose+"| Key | Value | Note |\n| --- | --- | --- |\n| first | basil | one |\n| second | cedar | two |\n| third | dune | three |\n\nBravo paragraph holds ember near Bravo.\n", nil,
			func(live *pmdoc.Node) generatedWrite {
				table := live.Children[slices.IndexFunc(live.Children, func(block *pmdoc.Node) bool { return block.Type == "table" })].ID()
				const typed = "Browser paragraph typed between the table's operations."
				return generatedWrite{steps: []generatedStep{
					{
						kind:     "delete_row",
						describe: "delete_row 1 of the table",
						ops:      []model.EditOp{{Op: "delete_row", Block: table, Index: json.RawMessage("1")}},
						browse:   []generatedBrowse{{describe: fmt.Sprintf("a browser types a new paragraph %q", typed), paragraph: typed}},
					},
					{
						kind:     "delete_column",
						describe: "delete_column 1 of the table",
						ops:      []model.EditOp{{Op: "delete_column", Block: table, Index: json.RawMessage("1")}},
					},
				}}
			},
		),
		generatedFixed("changed-then-deleted-last-paragraph",
			prose+"Bravo paragraph holds basil near Bravo.\n\nOmega paragraph closes the document.\n", nil,
			func(live *pmdoc.Node) generatedWrite { return generatedSelfDeleted(live, nil) },
		),
		generatedFixed("changed-then-deleted-last-paragraph-beside-a-keystroke",
			prose+"Bravo paragraph holds basil near Bravo.\n\nOmega paragraph closes the document.\n", nil,
			func(live *pmdoc.Node) generatedWrite {
				return generatedSelfDeleted(live, []generatedBrowse{{
					describe: "a browser types into the Bravo paragraph",
					phrase:   "Bravo paragraph holds",
					typed:    "Browser keystroke typed, ",
					block:    generatedIDHolding(live, "Bravo paragraph"),
				}})
			},
		),
	}
}

func generatedSelfDeleted(live *pmdoc.Node, between []generatedBrowse) generatedWrite {
	changed := generatedReplace("Omega paragraph closes", "Omega paragraph now closes")
	changed.browse = between
	return generatedWrite{steps: []generatedStep{changed, {
		kind:     "delete of a block",
		describe: "delete the Omega paragraph",
		ops:      []model.EditOp{{Op: "delete", Block: generatedIDHolding(live, "Omega paragraph")}},
	}}}
}
