//go:build testhooks

package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var errKilledAfterCommit = errors.New("the process ended after the commit")

// batchedDocument is a document that defers its index to the pass, with what each of its versions held.
type batchedDocument struct {
	database *store.Store
	writer   *Service
	passing  *Service
	id       string

	versions []heldVersion
	// positions and dates are those that refs held for each cited issue at some moment.
	positions map[string][]int64
	dates     map[string][]time.Time

	batches int // the commits of the passes since the last look
	between func() error
}

type heldVersion struct {
	number int
	at     time.Time
	blocks map[string]string
	tree   *pmdoc.Node
}

func batchService(t *testing.T) (*store.Store, *Service) {
	t.Helper()
	database, service := blockIndexService(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'W' || n from generate_series(3, 7) n
	`); err != nil {
		t.Fatalf("add the issues that the documents cite: %v", err)
	}
	service.blockIndexBound = 1
	return database, service
}

func newBatchedDocument(t *testing.T, database *store.Store, service *Service, slug, markdown string) *batchedDocument {
	t.Helper()
	d := &batchedDocument{
		database: database, writer: service, passing: service,
		positions: map[string][]int64{}, dates: map[string][]time.Time{},
	}
	d.id = writeDocumentThroughTheRequestPath(t, service, database, slug, markdown)
	settle(t, database, d.id)
	d.look(t)
	d.watch(service)
	return d
}

// watch counts the commits of the document's passes in service. between runs after each that is not the last.
func (d *batchedDocument) watch(service *Service) {
	d.passing = service
	service.afterBlockBatch = func(artifactID string, last bool) error {
		if artifactID != d.id {
			return nil
		}
		d.batches++
		if last || d.between == nil {
			return nil
		}
		return d.between()
	}
}

func (d *batchedDocument) newest() heldVersion { return d.versions[len(d.versions)-1] }

// look notes the newest version, and answers whether it is a new one.
func (d *batchedDocument) look(t *testing.T) bool {
	t.Helper()
	ctx := context.Background()
	var version heldVersion
	if err := d.database.Pool.QueryRow(ctx, `
		select number, created_at from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, d.id).Scan(&version.number, &version.at); err != nil {
		t.Fatalf("read the newest version: %v", err)
	}
	rows, err := d.database.Pool.Query(ctx, `
		select to_id, source_seq, created_at from refs where from_kind = 'artifact' and from_id = $1 and source_seq is not null
	`, d.id)
	if err != nil {
		t.Fatalf("read the document's references: %v", err)
	}
	var cited string
	var position int64
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&cited, &position, &at}, func() error {
		d.positions[cited] = append(d.positions[cited], position)
		d.dates[cited] = append(d.dates[cited], at)
		return nil
	}); err != nil {
		t.Fatalf("read the document's references: %v", err)
	}
	if len(d.versions) > 0 && d.newest().number == version.number {
		return false
	}
	markdown, blocks, err := d.writer.TextWithBlocks(ctx, d.id)
	if err != nil {
		t.Fatalf("read version %d: %v", version.number, err)
	}
	version.blocks = make(map[string]string, len(blocks))
	for _, block := range blocks {
		version.blocks[block.ID] = markdown[block.From:block.To]
	}
	version.tree = liveTree(t, d.writer, d.id)
	d.versions = append(d.versions, version)
	return true
}

func (d *batchedDocument) typed(t *testing.T, change func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	if err := d.writer.warmLiveDocument(context.Background(), d.id); err != nil {
		t.Fatalf("open the document: %v", err)
	}
	connection := d.writer.nextConnection.Add(1)
	d.writer.addConnection(d.id, connection, model.Actor{Kind: "user", ID: "alice"})
	editLiveTree(t, d.writer, d.id, change)
	d.writer.removeConnection(d.id, connection)
	waitForLandedAppends(t, d.writer, d.id)
}

func (d *batchedDocument) settled(t *testing.T) bool {
	t.Helper()
	settleNow(d.writer, d.id)
	if err := d.writer.roomFailure(d.id); err != nil {
		t.Fatalf("the settlement failed the document's room: %v", err)
	}
	return d.look(t)
}

// edit makes one version of the change, and answers false where it changed no text.
func (d *batchedDocument) edit(t *testing.T, change func(*pmdoc.Node) *pmdoc.Node) bool {
	t.Helper()
	d.typed(t, change)
	return d.settled(t)
}

func (d *batchedDocument) run(ctx context.Context, limit time.Duration) (indexed bool, err error) {
	indexed, _, err = d.passing.runBlockPass(ctx, owedDocument{id: d.id, version: 1}, nil, limit)
	return indexed, err
}

func (d *batchedDocument) requireIndexed(t *testing.T, what string) {
	t.Helper()
	if version := blockIndexAt(t, d.database, d.id); version == nil || *version != d.newest().number {
		t.Fatalf("%s: the index stands at version %v, want version %d", what, derefOrNil(version), d.newest().number)
	}
}

// requireIndexOfOnePass compares the index that the batches left with that of one pass over the same version, which
// begins with the index kept as "before". edited says that a version came between two batches.
func (d *batchedDocument) requireIndexOfOnePass(t *testing.T, what string, edited bool) {
	t.Helper()
	d.requireIndexed(t, what)
	keepRows(t, d.database, d.id, "batches", indexRows)
	restoreRows(t, d.database, d.id, "before", indexRows)
	between, size, batches := d.between, d.passing.blockBatchSize, d.batches
	d.between, d.passing.blockBatchSize, d.batches = nil, 1_000_000, 0
	if indexed, err := d.run(context.Background(), time.Minute); err != nil || !indexed || d.batches != 1 {
		t.Fatalf("%s: the pass that the index is compared with answered indexed=%t (%v) after %d commits, want one", what, indexed, err, d.batches)
	}
	d.between, d.passing.blockBatchSize, d.batches = between, size, batches
	keepRows(t, d.database, d.id, "alone", indexRows)
	if found := compareIndexes(t, d.database, "batches", "alone", !edited); found != indexEqual {
		t.Errorf("%s: the index of %d batches is not that of one pass: %s", what, batches, found)
	}
	d.requireDates(t, what)
	d.requirePositions(t, what)
}

// requireDates takes a row of a block that the batches dated otherwise than one pass does only where the version that
// it names came after the last one indexed before, and held the row's text in any of its blocks; and the date of a link
// only where refs held it for its target, or a version that holds the link has it.
func (d *batchedDocument) requireDates(t *testing.T, what string) {
	t.Helper()
	ctx := context.Background()
	version := func(number int) (heldVersion, bool) {
		index := slices.IndexFunc(d.versions, func(version heldVersion) bool { return version.number == number })
		if index < 0 {
			return heldVersion{}, false
		}
		return d.versions[index], true
	}
	rows, err := d.database.Pool.Query(ctx, `
		select b.block_id, b.changed_version, b.changed_at, b.text_sha256,
		       (select coalesce(max(version), 0) from kept_before_document_indexed_versions)
		from kept_batches_document_blocks b
		left join kept_alone_document_blocks a using (block_id)
		where (a.changed_version, a.changed_at) is distinct from (b.changed_version, b.changed_at)
	`)
	if err != nil {
		t.Fatalf("read the dates of the blocks: %v", err)
	}
	var block, sum string
	var changed, indexed int
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&block, &changed, &at, &sum, &indexed}, func() error {
		named, found := version(changed)
		held := false
		for _, body := range named.blocks {
			text := sha256.Sum256([]byte(body))
			held = held || hex.EncodeToString(text[:]) == sum
		}
		if !found || changed <= indexed || !named.at.Equal(at) || !held {
			t.Errorf("%s: block %s is dated to version %d at %s, want a version after %d, with its time %s, one of whose blocks held the text (held: %t)",
				what, block, changed, at, indexed, named.at, held)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the dates of the blocks: %v", err)
	}

	rows, err = d.database.Pool.Query(ctx, `select block_id, to_id, created_at from kept_batches_block_refs`)
	if err != nil {
		t.Fatalf("read the dates of the links: %v", err)
	}
	var cited string
	if _, err := pgx.ForEachRow(rows, []any{&block, &cited, &at}, func() error {
		if !slices.ContainsFunc(d.dates[cited], at.Equal) && !slices.ContainsFunc(d.versions, func(version heldVersion) bool {
			return version.at.Equal(at) && strings.Contains(version.blocks[block], cited)
		}) {
			t.Errorf("%s: the link of block %s to %s is dated %s, which is neither the date of the reference nor that of a version which holds the link",
				what, block, cited, at)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the dates of the links: %v", err)
	}
}

func (d *batchedDocument) requirePositions(t *testing.T, what string) {
	t.Helper()
	ctx := context.Background()
	rows, err := d.database.Pool.Query(ctx, `
		select r.block_id, r.to_id, r.source_seq,
		       exists (select 1 from events e where e.id = r.source_seq and e.type = 'references.published' and e.payload->>'artifact_id' = $1)
		       or exists (select 1 from kept_before_block_refs b where (b.block_id, b.to_id, b.source_seq) = (r.block_id, r.to_id, r.source_seq)),
		       r.node_address is null or r.source_seq is not distinct from (
		           select t.legacy_source_seq from kept_batches_graph_tuples t
		           where t.from_kind = r.node_kind and t.from_id = r.node_address and t.kind = r.kind and t.to_kind = r.to_kind and t.to_id = r.to_id
		           order by t.seq desc limit 1)
		from kept_batches_block_refs r
	`, d.id)
	if err != nil {
		t.Fatalf("read the positions of the links: %v", err)
	}
	var block, cited string
	var position *int64
	var published, stated bool
	if _, err := pgx.ForEachRow(rows, []any{&block, &cited, &position, &published, &stated}, func() error {
		switch {
		case position == nil:
			t.Errorf("%s: the link of block %s to %s has no position", what, block, cited)
		case !published && !slices.Contains(d.positions[cited], *position):
			t.Errorf("%s: the link of block %s to %s has the position %d, which is no event of a pass and which refs never held for it (%v)",
				what, block, cited, *position, d.positions[cited])
		case !stated:
			t.Errorf("%s: the link of block %s to %s has the position %d, and its newest tuple another one", what, block, cited, *position)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the positions of the links: %v", err)
	}
}

func (d *batchedDocument) publishedEvents(t *testing.T) []int64 {
	t.Helper()
	rows, err := d.database.Pool.Query(context.Background(), `
		select id from events where type = 'references.published' and payload->>'artifact_id' = $1 order by id
	`, d.id)
	if err != nil {
		t.Fatalf("read the published events: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the published events: %v", err)
	}
	return ids
}

func copiedNode(node *pmdoc.Node) *pmdoc.Node {
	copied := *node
	copied.Children = nil
	for _, child := range node.Children {
		copied.Children = append(copied.Children, copiedNode(child))
	}
	return &copied
}

func paragraphNodes(node *pmdoc.Node) []*pmdoc.Node {
	if node.Type == "paragraph" {
		return []*pmdoc.Node{node}
	}
	var found []*pmdoc.Node
	for _, child := range node.Children {
		found = append(found, paragraphNodes(child)...)
	}
	return found
}

func parsedNodes(t *testing.T, markdown string) []*pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	pmdoc.EnsureBlockIDs(tree)
	return tree.Children
}

// reworded gives the paragraph at position the text of markdown, and leaves it its id.
func reworded(t *testing.T, position int, markdown string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	written := parsedNodes(t, markdown)[0].Children
	return func(tree *pmdoc.Node) *pmdoc.Node {
		paragraphNodes(tree)[position].Children = written
		return tree
	}
}

func appended(t *testing.T, markdown string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	written := parsedNodes(t, markdown)
	return func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, written...)
		return tree
	}
}

// Few words, so that blocks are often equal and an edit often brings an earlier text back.
func randomText(random *rand.Rand) string {
	word := []string{"Alpha", "Beta", "Gamma", "Delta"}[random.IntN(4)]
	switch random.IntN(5) {
	case 0:
		return word + " cites nothing."
	case 1:
		return fmt.Sprintf("%s cites dispatch://CORE-%d and dispatch://CORE-%d.", word, 2+random.IntN(3), 5+random.IntN(3))
	default:
		return fmt.Sprintf("%s cites dispatch://CORE-%d.", word, 2+random.IntN(6))
	}
}

func randomBlock(random *rand.Rand) string {
	switch random.IntN(8) {
	case 0, 1:
		return ":::plan_task{}\n" + randomText(random) + "\n:::\n\n"
	case 2:
		return "- " + randomText(random) + "\n- " + randomText(random) + "\n\n"
	case 3:
		return "## " + randomText(random) + "\n\n"
	default:
		return randomText(random) + "\n\n"
	}
}

func randomMarkdown(random *rand.Rand, blocks int) string {
	var markdown strings.Builder
	for range blocks {
		markdown.WriteString(randomBlock(random))
	}
	return markdown.String()
}

// randomEdit changes texts, adds, removes, moves and retypes blocks, and at times brings back the document of an earlier
// version. It always changes something.
func (d *batchedDocument) randomEdit(t *testing.T, random *rand.Rand, changes int, undo bool) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	change := func(tree *pmdoc.Node) *pmdoc.Node {
		if undo && random.IntN(5) == 0 {
			return copiedNode(d.versions[random.IntN(len(d.versions))].tree)
		}
		for range changes {
			top := len(tree.Children)
			switch at := random.IntN(max(top, 1)); random.IntN(7) {
			case 0:
				if top > 3 {
					tree.Children = slices.Delete(tree.Children, at, at+1)
				}
			case 1:
				if top > 1 {
					moved := tree.Children[at]
					tree.Children = slices.Insert(slices.Delete(tree.Children, at, at+1), random.IntN(top), moved)
				}
			case 2:
				tree.Children = slices.Insert(tree.Children, at, parsedNodes(t, randomBlock(random))...)
			case 3:
				tree.Children[at] = retyped(t, tree.Children[at])
			default:
				if paragraphs := paragraphNodes(tree); len(paragraphs) > 0 {
					paragraphs[random.IntN(len(paragraphs))].Children = parsedNodes(t, randomText(random))[0].Children
				}
			}
		}
		return tree
	}
	return func(tree *pmdoc.Node) *pmdoc.Node {
		for before := copiedNode(tree); tree.EqualWithBlockIDs(before); {
			tree = change(tree)
		}
		return tree
	}
}

// retyped makes a paragraph a plan task under the same id, and a plan task a paragraph.
func retyped(t *testing.T, node *pmdoc.Node) *pmdoc.Node {
	t.Helper()
	switch {
	case node.Type == "paragraph":
		task := parsedNodes(t, ":::plan_task{}\nA task.\n:::")[0]
		task.Children[0].Children = node.Children
		task.SetID(node.ID())
		return task
	case node.Type == "plan_task" && len(node.Children) == 1 && node.Children[0].Type == "paragraph":
		held := node.Children[0]
		held.SetID(node.ID())
		return held
	}
	return node
}

const batchedRuns = 24

var batchedStarts = []string{"never indexed", "indexed empty", "indexed whole"}

func TestBatchesOfADocumentNeverIndexedLeaveTheIndexOfOnePass(t *testing.T) {
	t.Parallel()
	requireIndexesOfOnePass(t, "never indexed")
}

func TestBatchesOfADocumentIndexedEmptyLeaveTheIndexOfOnePass(t *testing.T) {
	t.Parallel()
	requireIndexesOfOnePass(t, "indexed empty")
}

func TestBatchesOfADocumentIndexedWholeLeaveTheIndexOfOnePass(t *testing.T) {
	t.Parallel()
	requireIndexesOfOnePass(t, "indexed whole")
}

func requireIndexesOfOnePass(t *testing.T, start string) {
	t.Helper()
	database, service := batchService(t)
	runs, inBatches := batchedRuns/len(batchedStarts), 0
	for run := slices.Index(batchedStarts, start); run < batchedRuns; run += len(batchedStarts) {
		if randomBatches(t, database, service, run) {
			inBatches++
		}
		if t.Failed() {
			return
		}
	}
	if inBatches < runs/2 {
		t.Fatalf("%d of %d runs committed more than once, so this test proves little", inBatches, runs)
	}
}

// A batch records the second text of a block at version 2. Version 3 gives the block a text that another block has held
// since version 1, and a reader takes the newest row of a block.
func TestBatchesOfATextThatAnotherBlockHeldLeaveTheIndexOfOnePass(t *testing.T) {
	t.Parallel()
	database, service := batchService(t)
	d := newBatchedDocument(t, database, service, "overtaken-text", "The first text.\n\nThe second text.\n")
	d.edit(t, reworded(t, 0, "A new text."))
	keepRows(t, database, d.id, "before", indexRows)
	service.blockBatchSize = 1
	d.between = func() error {
		d.between = nil
		if !d.edit(t, reworded(t, 0, "The second text.")) {
			t.Fatal("the edit between two batches made no version")
		}
		return nil
	}
	if indexed, err := d.run(context.Background(), time.Minute); err != nil || !indexed {
		t.Fatalf("the overtaken pass answered indexed=%t (%v), want the document indexed", indexed, err)
	}
	if d.batches < 2 || d.between != nil {
		t.Fatalf("the pass committed %d times and version 3 did not overtake it: this test proves nothing", d.batches)
	}
	d.requireIndexOfOnePass(t, "a text that another block held", true)
}

// The pass of the release before can leave a block whose row holds a text of an older version than the newest one that
// is recorded of the block, which can also be its deletion.
func TestAPassRecordsTheTextOfABlockOverALaterOne(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name, keep string
	}{
		{name: "as this release keeps the texts"},
		{name: "as a later release keeps a text outside the table", keep: `
			create table texts_kept_elsewhere as
				select artifact_id, block_id, version, text from document_block_texts where text is not null;
			create or replace view document_block_history (artifact_id, block_id, version, present, text, text_sha256, opening) as
				select t.artifact_id, t.block_id, t.version, kept.text is not null, kept.text,
				       encode(sha256(convert_to(kept.text, 'UTF8')), 'hex'), left(kept.text, 300)
				from document_block_texts t
				left join texts_kept_elsewhere elsewhere using (artifact_id, block_id, version)
				cross join lateral (select coalesce(t.text, elsewhere.text) as text) kept;
			update document_block_texts set text = null`},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, service := batchService(t)
			d := newBatchedDocument(t, database, service, "later-texts", "The first text.\n\nThe second text.\n\nThe third text.\n")
			pass := func(what string) {
				t.Helper()
				if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed {
					t.Fatalf("%s: the pass answered indexed=%t (%v), want the document indexed", what, indexed, err)
				}
			}
			pass("of the first version")
			d.edit(t, reworded(t, 0, "A new text."))
			pass("of the second version")
			blocks := d.newest().tree.Children
			reverted, restored, sound := blocks[0].ID(), blocks[1].ID(), blocks[2].ID()
			for block, statement := range map[string]string{
				reverted: `update document_blocks set changed_version = 1, text_sha256 = encode(sha256('The first text.'), 'hex'), excerpt = 'The first text.'
					where artifact_id = $1 and block_id = $2`,
				restored: `insert into document_block_text_store (artifact_id, block_id, version, kept_text) values ($1, $2, 2, null)`,
			} {
				if _, err := database.Pool.Exec(ctx, statement, d.id, block); err != nil {
					t.Fatalf("leave the rows of the release before: %v", err)
				}
			}
			if form.keep != "" {
				if _, err := database.Pool.Exec(ctx, form.keep); err != nil {
					t.Fatalf("keep the texts outside the table: %v", err)
				}
			}
			d.edit(t, func(tree *pmdoc.Node) *pmdoc.Node {
				return appended(t, "A fourth text.")(reworded(t, 0, "The first text.")(tree))
			})
			if version := blockIndexAt(t, database, d.id); version != nil {
				t.Fatalf("the edit indexed version %d itself, so no pass completes the document", *version)
			}
			pass("of the third version")
			for block, text := range d.newest().blocks {
				if recorded, err := refs.CurrentBlockText(ctx, database.Pool, d.id, block); err != nil || recorded != text {
					t.Errorf("the newest recorded text of block %s is %q (%v), want %q", block, recorded, err, text)
				}
			}
			var again bool
			if err := database.Pool.QueryRow(ctx, `
				select exists (select 1 from document_block_text_store where artifact_id = $1 and block_id = $2 and version > 1)
			`, d.id, sound).Scan(&again); err != nil || again {
				t.Errorf("the text of block %s, which never changed, is recorded once more: %t (%v)", sound, again, err)
			}
		})
	}
}

func randomBatches(t *testing.T, database *store.Store, service *Service, run int) (inBatches bool) {
	t.Helper()
	ctx := testwait.Context(t)
	random := rand.New(rand.NewPCG(uint64(run), 7364))
	start := batchedStarts[run%len(batchedStarts)]
	what := fmt.Sprintf("run %d, %s", run, start)
	slug := fmt.Sprintf("batches-%d", run)
	service.blockBatchSize = defaultBlockBatchSize
	var d *batchedDocument
	switch start {
	case "never indexed":
		d = newBatchedDocument(t, database, service, slug, randomMarkdown(random, 6+random.IntN(8)))
	case "indexed empty":
		d = newBatchedDocument(t, database, service, slug, "")
		d.requireIndexed(t, what+", before its first block")
		d.edit(t, appended(t, randomMarkdown(random, 6+random.IntN(8))))
	case "indexed whole":
		d = newBatchedDocument(t, database, service, slug, randomMarkdown(random, 6+random.IntN(8)))
		if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed {
			t.Fatalf("%s: the first pass answered indexed=%t (%v)", what, indexed, err)
		}
		for !d.edit(t, d.randomEdit(t, random, 8, false)) {
		}
	}
	for range random.IntN(3) {
		d.edit(t, d.randomEdit(t, random, 3, true))
	}
	// An edit that leaves one block or none indexes its version itself where no more blocks stand.
	for blockIndexAt(t, database, d.id) != nil {
		d.edit(t, d.randomEdit(t, random, 3, false))
	}
	keepRows(t, database, d.id, "before", indexRows)

	d.batches, service.blockBatchSize = 0, 1+random.IntN(6)
	edits, kills, edited, counted := random.IntN(5), random.IntN(4), false, false
	d.between = func() error {
		d.look(t)
		if !counted {
			counted = true
			requireBlockCensus(t, database, what+", between two batches")
		}
		switch turn := random.IntN(3); {
		case turn == 0 && kills > 0:
			kills--
			return errKilledAfterCommit
		case turn == 1 && edits > 0:
			edits--
			edited = d.edit(t, d.randomEdit(t, random, 1+random.IntN(3), true)) || edited
		}
		return nil
	}
	for passes := 0; ; passes++ {
		indexed, err := d.run(ctx, time.Minute)
		if err != nil && !errors.Is(err, errKilledAfterCommit) {
			t.Fatalf("%s: pass %d: %v", what, passes, err)
		}
		if indexed || blockIndexAt(t, database, d.id) != nil {
			break
		}
		if passes == 50 {
			t.Fatalf("%s: %d passes left the document owed after %d batches", what, passes, d.batches)
		}
	}
	d.look(t)
	d.requireIndexOfOnePass(t, what, edited)
	t.Logf("%s: %d batches of at most %d writes, %d versions, edited between batches: %t", what, d.batches, service.blockBatchSize, len(d.versions), edited)
	return d.batches > 1
}

func requireBlockCensus(t *testing.T, database *store.Store, what string) {
	t.Helper()
	report, err := graphcensus.StoreCensus(testwait.Context(t), database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("%s: take the store census: %v", what, err)
	}
	for _, kind := range report.Kinds {
		if kind.Kind == refs.BlockNodeKind && (kind.Rows == 0 || kind.RowDifferences+kind.NodeDifferences != 0) {
			t.Errorf("%s: the census of %d block rows reads the differences %+v and %+v, want rows and no difference",
				what, kind.Rows, kind.ReportedRows, kind.ReportedNodes)
		}
	}
}

func TestEachBatchPublishesItsOwnEventAfterItsCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := batchService(t)
	d := newBatchedDocument(t, database, service, "published", "One paragraph cites dispatch://CORE-2.\n\nAnother does not.\n")
	if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed {
		t.Fatalf("the first pass answered indexed=%t (%v)", indexed, err)
	}
	var more strings.Builder
	for number := range 9 {
		fmt.Fprintf(&more, "Paragraph %d cites dispatch://CORE-2 too.\n\n", number)
	}
	d.edit(t, appended(t, more.String()))

	before := len(d.publishedEvents(t))
	d.batches, service.blockBatchSize = 0, 4
	published, stop := service.events.Subscribe()
	defer stop()
	var seen []int64
	d.between = func() error {
		event := testwait.Receive(t, "the event of the batch", published)
		var links int
		if err := database.Pool.QueryRow(ctx, `select count(*) from block_refs where artifact_id = $1 and source_seq = $2`, d.id, event.ID).Scan(&links); err != nil {
			t.Fatalf("count the links at the event: %v", err)
		}
		if event.Type != "references.published" || links == 0 || slices.Contains(seen, event.ID) {
			t.Fatalf("batch %d published event %d of type %s, at which %d links stand, after %v: want an event of its own with its links",
				d.batches, event.ID, event.Type, links, seen)
		}
		seen = append(seen, event.ID)
		return nil
	}
	if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed {
		t.Fatalf("the pass answered indexed=%t (%v)", indexed, err)
	}
	if d.batches < 3 || len(seen) != d.batches-1 {
		t.Fatalf("the pass committed %d times and published %d events before its last commit, want at least 3 commits with one event each", d.batches, len(seen))
	}
	if appended := d.publishedEvents(t)[before:]; !slices.Equal(appended[:len(seen)], seen) {
		t.Fatalf("the pass appended the events %v and published %v", appended, seen)
	}
	var waiting int
	if err := database.Pool.QueryRow(ctx, `select count(*) from block_refs where artifact_id = $1 and source_seq is null`, d.id).Scan(&waiting); err != nil || waiting != 0 {
		t.Fatalf("%d links have no position after the pass (%v)", waiting, err)
	}
}

func TestASmallDocumentIsIndexedInOneTransaction(t *testing.T) {
	t.Parallel()
	database, service := batchService(t)
	d := newBatchedDocument(t, database, service, "small", "One paragraph cites dispatch://CORE-2.\n\nAnother does not.\n")
	if indexed, err := d.run(context.Background(), time.Minute); err != nil || !indexed {
		t.Fatalf("the first pass answered indexed=%t (%v)", indexed, err)
	}
	d.edit(t, appended(t, "A third cites dispatch://CORE-2.\n\nA fourth cites dispatch://CORE-2.\n"))
	d.batches = 0
	before := len(d.publishedEvents(t))
	if indexed, err := d.run(context.Background(), time.Minute); err != nil || !indexed {
		t.Fatalf("the pass answered indexed=%t (%v)", indexed, err)
	}
	if events := len(d.publishedEvents(t)) - before; d.batches != 1 || events != 1 {
		t.Fatalf("a small document took %d commits and %d events, want one of each", d.batches, events)
	}
	d.requireIndexed(t, "after the pass")
}

func TestAnUnreadableDocumentLosesItsBlocksInBatches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := batchService(t)
	random := rand.New(rand.NewPCG(1, 7364))
	d := newBatchedDocument(t, database, service, "unreadable", randomMarkdown(random, 12))
	if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed {
		t.Fatalf("the first pass answered indexed=%t (%v)", indexed, err)
	}
	for _, statement := range []string{
		`delete from doc_updates where artifact_id = $1`,
		`delete from doc_checkpoints where artifact_id = $1`,
		`delete from doc_snapshots where artifact_id = $1`,
		`update document_block_versions set version = null where artifact_id = $1`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, d.id); err != nil {
			t.Fatalf("take the stored edits away: %v", err)
		}
	}
	reading := blockIndexProcess(t, database, "")
	reading.blockBatchSize = 3
	d.watch(reading)
	d.batches = 0
	d.between = func() error {
		if version := blockIndexAt(t, database, d.id); version != nil {
			t.Fatalf("batch %d of a pass that goes on left the index at version %d, want it owed", d.batches, *version)
		}
		return nil
	}
	if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed {
		t.Fatalf("the pass answered indexed=%t (%v)", indexed, err)
	}
	if d.batches < 3 {
		t.Fatalf("the blocks went in %d commits, want several: this test proves nothing", d.batches)
	}
	if blocks, links := countRows(t, database, "document_blocks", d.id), countRows(t, database, "block_refs", d.id); blocks != 0 || links != 0 {
		t.Fatalf("a document that cannot be read keeps %d blocks and %d links, want none", blocks, links)
	}
	d.requireIndexed(t, "after the pass")
}

// The writer never pauses, so that each read is overtaken until the pass reads under the owner's lock.
func passBesideAWriter(t *testing.T, slug string, wrote func(d *batchedDocument, random *rand.Rand)) {
	t.Helper()
	ctx := testwait.Context(t)
	database, service := batchService(t)
	random := rand.New(rand.NewPCG(2, 7364))
	d := newBatchedDocument(t, database, service, slug, randomMarkdown(random, 160))
	keepRows(t, database, d.id, "before", indexRows)
	service.blockBatchSize = 60
	d.passing = service
	ended := make(chan error, 1)
	// The writer is this test, and only it may look at the versions.
	service.afterBlockBatch = nil
	go func() {
		for {
			indexed, _, err := service.runBlockPass(ctx, owedDocument{id: d.id, version: 1}, nil, time.Minute)
			if err != nil || indexed {
				ended <- err
				return
			}
		}
	}()
	edits := 0
	for running := true; running; {
		select {
		case err := <-ended:
			if err != nil {
				t.Fatalf("the pass beside a writer: %v", err)
			}
			running = false
		default:
			wrote(d, random)
			edits++
		}
	}
	if edits < 4 {
		t.Fatalf("the pass ended after %d edits: this test proves nothing", edits)
	}
	d.watch(service)
	d.settled(t)
	if version := blockIndexAt(t, database, d.id); version == nil || *version != d.newest().number {
		if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed {
			t.Fatalf("the pass after the last edit answered indexed=%t (%v)", indexed, err)
		}
	}
	d.requireIndexOfOnePass(t, fmt.Sprintf("beside %d edits", edits), true)
	t.Logf("the pass ended beside %d edits", edits)
}

func TestAPassEndsBesideAWriterThatNeverPauses(t *testing.T) {
	t.Parallel()
	passBesideAWriter(t, "never-pauses", func(d *batchedDocument, random *rand.Rand) {
		if !d.edit(t, d.randomEdit(t, random, 1, false)) {
			return
		}
		// A text of a later schema does not parse here, so no version dates a text of another one.
		if _, err := d.database.Pool.Exec(context.Background(), `
			insert into artifact_version_forms (version_id, schema_version)
			select id, $3::integer from artifact_versions where artifact_id = $1 and number < $2
			on conflict (version_id) do update set schema_version = excluded.schema_version
		`, d.id, d.newest().number, pmdoc.SchemaVersion()+1); err != nil {
			t.Fatalf("make the versions before the newest ones that this build does not read: %v", err)
		}
	})
}

func TestAPassEndsBesideAPersonWhoTypesOnAfterEachPause(t *testing.T) {
	t.Parallel()
	passBesideAWriter(t, "types-on", func(d *batchedDocument, random *rand.Rand) {
		d.edit(t, d.randomEdit(t, random, 1, false))
		d.typed(t, d.randomEdit(t, random, 1, false))
	})
}

func TestARunForOneDocumentLeavesTimeForTheOthers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := batchService(t)
	service.blockPassRun = 0
	paragraphs := func(count int) string { return strings.Repeat("A paragraph.\n\n", count) }
	large := createOwedDocument(t, database, service, "CORE-1", "00000000-0000-4000-8000-000000000001", "large", paragraphs(30), "")
	settle(t, database, large)
	small := make([]string, 25)
	for index := range small {
		small[index] = createOwedDocument(t, database, service, "CORE-1", fmt.Sprintf("00000000-0000-4000-8000-0000000001%02d", index),
			fmt.Sprintf("small-%d", index), paragraphs(2), "")
		settle(t, database, small[index])
	}
	service.blockBatchSize = 4
	batches := map[string]int{}
	service.afterBlockBatch = func(artifactID string, _ bool) error {
		batches[artifactID]++
		return nil
	}

	var cursors BlockIndexCursors
	var repair WindowMembershipRepair
	var logged BlockIndexTick
	liveAhead := liveAheadDocuments{}
	for tick := 1; ; tick++ {
		var wait time.Duration
		wait, cursors = service.blockIndexTick(ctx, cursors, liveAhead, &repair, &logged)
		if batches[large] != tick {
			t.Fatalf("after tick %d the large document has %d batches, want one from each tick", tick, batches[large])
		}
		if tick == 1 && blockIndexAt(t, database, small[0]) == nil {
			t.Fatal("the first tick left the document after the large one owed")
		}
		if blockIndexAt(t, database, large) != nil {
			if tick < 6 {
				t.Fatalf("30 blocks went in %d batches of at most 4", tick)
			}
			break
		}
		if wait != blockIndexStep || !slices.Equal(cursors.Unfinished, []string{large}) {
			t.Fatalf("tick %d asks for the next one after %s with %v unfinished, want it after %s with the large document", tick, wait, cursors.Unfinished, blockIndexStep)
		}
	}
	if wait, _ := service.blockIndexTick(ctx, cursors, liveAhead, &repair, &logged); wait != BlockIndexReconcileInterval {
		t.Fatalf("with nothing owed the next tick comes after %s, want %s", wait, BlockIndexReconcileInterval)
	}
	for _, document := range small {
		if blockIndexAt(t, database, document) == nil || batches[document] != 1 {
			t.Fatalf("the small document %s took %d batches, want one", document, batches[document])
		}
	}
}

// A version that defers its index owes its excerpts too, and another loop can settle that debt before the pass ends.
func TestAPassInBatchesWritesEachExcerptThatDiffers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := batchService(t)
	const first, last = 2, 7
	words := func(issue int, rewritten bool) string {
		if rewritten {
			return fmt.Sprintf("Rewritten, paragraph %d cites ", issue)
		}
		return fmt.Sprintf("Paragraph %d cites ", issue)
	}
	markdown := func(rewritten ...int) string {
		var paragraphs []string
		for issue := first; issue <= last; issue++ {
			paragraphs = append(paragraphs, words(issue, slices.Contains(rewritten, issue))+fmt.Sprintf("dispatch://CORE-%d.", issue))
		}
		return strings.Join(paragraphs, "\n\n") + "\n"
	}
	for _, owes := range []bool{true, false} {
		t.Run(fmt.Sprintf("the document owes its excerpts %t", owes), func(t *testing.T) {
			service.blockBatchSize = defaultBlockBatchSize
			d := newBatchedDocument(t, database, service, fmt.Sprintf("excerpts-owed-%t", owes), markdown())
			reconcileBlockIndex(t, service, "")
			d.requireIndexed(t, "after the first version")
			uploadDocumentVersion(t, database, service, d.id, markdown(3, 6))
			d.look(t)
			if owed := owedVersionOfDocument(t, database, d.id); owed != 2 {
				t.Fatalf("version 2 owes the excerpts of version %d, want 2", owed)
			}
			if !owes {
				if _, err := database.Pool.Exec(ctx, `delete from reference_excerpt_owed where artifact_id = $1::uuid`, d.id); err != nil {
					t.Fatalf("settle the owed row: %v", err)
				}
			}

			d.batches, service.blockBatchSize = 0, 1
			reconcileBlockIndex(t, service, "")
			d.requireIndexed(t, "after version 2")
			if d.batches < 2 {
				t.Fatalf("the pass took %d batches, want several", d.batches)
			}
			stored := readStoredRefs(t, database, d.id)
			for issue := first; issue <= last; issue++ {
				rewritten := issue == 3 || issue == 6
				want, wantVersion := words(issue, rewritten), 1
				if rewritten {
					wantVersion = 2
				}
				row := stored[refs.Target{Kind: "issue", ID: fmt.Sprintf("CORE-%d", issue)}]
				if row.ExcerptText == nil || !strings.HasPrefix(*row.ExcerptText, want) || row.ExcerptVersion == nil || *row.ExcerptVersion != wantVersion {
					t.Errorf("the mention of CORE-%d holds the excerpt %v of version %v, want %q of version %d", issue, derefOrNil(row.ExcerptText), derefOrNil(row.ExcerptVersion), want, wantVersion)
				}
			}
			if owed := owedVersionOfDocument(t, database, d.id); owed != 0 {
				t.Errorf("the pass left the excerpts of version %d owed", owed)
			}
		})
	}
}

func TestTheFormsDrainGoesOnPastAnUnfinishedDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := batchService(t)
	service.blockPassRun = 0
	large := newBatchedDocument(t, database, service, "large", strings.Repeat("A paragraph.\n\n", 30))
	after := createOwedDocument(t, database, service, "CORE-1", "", "after", "One.\n\nTwo.\n", "")
	settle(t, database, after)
	if _, err := database.Pool.Exec(ctx, `
		insert into refs_forms_owed (kind, id, enqueued_at) values ('artifact', $1::uuid, now() - interval '2 hours'), ('artifact', $2::uuid, now() - interval '1 hour')
		on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
	`, large.id, after); err != nil {
		t.Fatalf("owe both documents an index of their forms: %v", err)
	}
	service.blockBatchSize = 4
	large.batches = 0
	if wait := service.refsFormsTick(ctx, newFormsDuty()); wait != blockIndexStep {
		t.Fatalf("a drain that left a pass unfinished asks for the next one after %s, want %s", wait, blockIndexStep)
	}
	owed := formsOwedRowsOf(t, database)
	if large.batches != 1 || !slices.Equal(owed, []string{large.id}) || blockIndexAt(t, database, after) == nil {
		t.Fatalf("the drain wrote %d batches of the large document and left %v owed, want one batch, and the row after it drained", large.batches, owed)
	}
	service.blockPassRun = time.Minute
	reconcileBlockIndex(t, service, "")
	large.requireIndexed(t, "after the block-index loop")
	if owed := formsOwedRowsOf(t, database); len(owed) != 0 {
		t.Fatalf("the last batch left the rows %v in the queue of the forms, want none", owed)
	}
}

func formsOwedRowsOf(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select id::text from refs_forms_owed order by enqueued_at`)
	if err != nil {
		t.Fatalf("read the queue of the forms: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the queue of the forms: %v", err)
	}
	return ids
}

// loadsThen runs before and after each load of the document. The reader gets it only then.
type loadsThen struct {
	VersionedStore
	document      string
	before, after func()
}

func (s *loadsThen) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	if room == s.document && s.before != nil {
		s.before()
	}
	loaded, err := s.VersionedStore.LoadDocument(ctx, room)
	if room == s.document && s.after != nil {
		s.after()
	}
	return loaded, err
}

// passingService is a process of its own, which holds no page open, with the statements that it sends under an owner's
// lock and its log.
func passingService(t *testing.T, database *store.Store) (*Service, *loadsThen, *ownerLockTracer, *storetest.LockedLog) {
	t.Helper()
	statements := &ownerLockTracer{}
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = statements })
	logs, logger := testLogger(slog.LevelInfo)
	loads := &loadsThen{VersionedStore: NewPgVersioned(traced)}
	deps := testServiceDeps(traced)
	deps.Persistence, deps.Settle, deps.Logger = loads, time.Hour, logger
	service := newSeamService(t, deps)
	service.blockIndexBound = 1
	return service, loads, statements, logs
}

const readOfAVersionToAge = "v.number > $2 and v.number < $3"

func readsUnderTheLock(statements *ownerLockTracer) (documents, versions int) {
	statements.mu.Lock()
	defer statements.mu.Unlock()
	for _, hold := range statements.done {
		for _, statement := range hold.statements {
			if strings.Contains(statement, indexedVersionRead) {
				documents++
			}
			if strings.Contains(statement, readOfAVersionToAge) {
				versions++
			}
		}
	}
	return documents, versions
}

func renderWorkUnderTheLock(statements *ownerLockTracer) uint64 {
	statements.mu.Lock()
	defer statements.mu.Unlock()
	var work uint64
	for _, hold := range statements.done {
		work += hold.renderedWork
	}
	return work
}

//nolint:paralleltest // pmdoc.RenderWork counts the renders of every goroutine of the process: a pass renders the document that it loads in another one, and a test beside this one would add its own.
func TestAPassThatIsAlwaysOvertakenReadsUnderTheLock(t *testing.T) {
	ctx := context.Background()
	database, writer := batchService(t)
	d := newBatchedDocument(t, database, writer, "overtaken", strings.Repeat("A paragraph that [never closes.\n\n", 40))
	d.edit(t, reworded(t, 0, "The first edit."))
	passing, loads, statements, _ := passingService(t, database)
	d.watch(passing)
	passing.blockPassRun, passing.blockBatchSize = 0, 4
	// The windows of a tick read the document too, and the next pass would find it in the cache.
	passing.reads = newDocumentReads(0)
	loads.document = d.id
	var cursors BlockIndexCursors
	var repair WindowMembershipRepair
	var logged BlockIndexTick
	for tick := range overtakenReadsBeforeLock {
		loads.after = func() {
			loads.after = nil
			d.edit(t, reworded(t, 0, fmt.Sprintf("An edit that overtakes read %d.", tick)))
		}
		if _, cursors = passing.blockIndexTick(ctx, cursors, liveAheadDocuments{}, &repair, &logged); loads.after != nil {
			t.Fatalf("tick %d did not load the document: this test proves nothing", tick)
		}
		if count := passing.blockPasses.of(d.id).overtaken; count != tick+1 {
			t.Fatalf("after %d overtaken reads the count is %d", tick+1, count)
		}
	}
	if documents, _ := readsUnderTheLock(statements); documents != 0 {
		t.Fatalf("%d of the first %d reads were made under the lock, want none", documents, overtakenReadsBeforeLock)
	}
	if work := renderWorkUnderTheLock(statements); work != 0 {
		t.Fatalf("the first %d reads did render work of %d under the lock, want none", overtakenReadsBeforeLock, work)
	}
	batches := d.batches
	_, cursors = passing.blockIndexTick(ctx, cursors, liveAheadDocuments{}, &repair, &logged)
	if documents, _ := readsUnderTheLock(statements); documents != 1 || d.batches != batches+1 {
		t.Fatalf("after %d overtaken reads the next tick read the document %d times under the lock and wrote %d batches, want one of each",
			overtakenReadsBeforeLock, documents, d.batches-batches)
	}
	if renderWorkUnderTheLock(statements) == 0 {
		t.Fatalf("after %d overtaken reads the next tick did no render work under the lock, where it read the document: the tracer sees no render there",
			overtakenReadsBeforeLock)
	}
	if count := passing.blockPasses.of(d.id).overtaken; count != 0 {
		t.Fatalf("after a batch written under the lock the count is %d, want it to start again", count)
	}
	passing.blockPassRun = time.Minute
	passing.blockIndexTick(ctx, cursors, liveAheadDocuments{}, &repair, &logged)
	d.requireIndexed(t, "once the writer stopped")
}

func TestAReadUnderTheLockTakesTheNewestVersionWhileAnEditFollowsIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, writer := batchService(t)
	d := newBatchedDocument(t, database, writer, "typed-on", strings.Repeat("A paragraph.\n\n", 12))
	d.edit(t, reworded(t, 0, "The newest version."))
	d.typed(t, reworded(t, 0, "An edit that no version holds yet."))
	passing, loads, statements, _ := passingService(t, database)
	d.watch(passing)
	loads.document = d.id
	loads.before = func() {
		t.Error("the pass read the document with the edit after its newest version: this test proves nothing of the stored edits")
	}
	passing.blockPasses.update(d.id, func(state *blockPassState) { state.overtaken = overtakenReadsBeforeLock })
	if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed {
		t.Fatalf("the read under the lock answered indexed=%t (%v)", indexed, err)
	}
	if documents, _ := readsUnderTheLock(statements); documents != 1 {
		t.Fatalf("the pass read the newest version %d times under the lock, want once", documents)
	}
	d.requireIndexed(t, "while an edit follows the newest version")
}

func TestAPassReadsWithoutTheLockAgainAfterItFailedUnderIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, writer := batchService(t)
	d := newBatchedDocument(t, database, writer, "fails-once", "One.\n\nTwo.\n\nThree.\n")
	passing, _, statements, _ := passingService(t, database)
	d.watch(passing)
	passing.blockPasses.update(d.id, func(state *blockPassState) { state.overtaken = overtakenReadsBeforeLock })
	failed := errors.New("the batch fails once")
	passing.afterBlockIndexWrite = func(string, int, bool) error { return failed }
	if _, err := d.run(ctx, time.Minute); !errors.Is(err, failed) {
		t.Fatalf("the run under the lock answered %v, want %v", err, failed)
	}
	passing.afterBlockIndexWrite = nil
	if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed {
		t.Fatalf("the next run answered indexed=%t (%v)", indexed, err)
	}
	if documents, _ := readsUnderTheLock(statements); documents != 1 {
		t.Fatalf("the two runs read the document %d times under the lock, want the failed run's read alone", documents)
	}
	d.requireIndexed(t, "after the failed run")
}

func TestABatchUnderTheLockGrowsWhileItIsShort(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, writer := batchService(t)
	d := newBatchedDocument(t, database, writer, "grows", strings.Repeat("A paragraph.\n\n", 200))
	passing, _, _, logs := passingService(t, database)
	d.watch(passing)
	passing.blockBatchSize = 8
	var held time.Duration
	written := 0
	passing.afterBlockIndexWrite = func(_ string, writes int, _ bool) error {
		written = writes
		time.Sleep(held)
		return nil
	}
	lockedBatch := func(most int) {
		t.Helper()
		passing.blockPasses.update(d.id, func(state *blockPassState) { state.overtaken = overtakenReadsBeforeLock })
		if _, err := d.run(ctx, 0); !errors.Is(err, errPassUnfinished) {
			t.Fatalf("the run of one batch answered %v, want more to do", err)
		}
		if written > most || 2*written <= most {
			t.Fatalf("a batch of %d wrote %d rows and links, want more than half of that and no more", most, written)
		}
	}
	lockedBatch(8)
	lockedBatch(16)
	held = lockedBatchTime / 4
	lockedBatch(32)
	lockedBatch(32)
	if state := passing.blockPasses.of(d.id); state.stopped {
		t.Fatal("a batch that grew counts as one that was stopped at the limit: the last batch would have none")
	}
	if size := passing.sizeAfterLockedBatch(32, batchResult{writes: 15}); size != 32 {
		t.Fatalf("a batch of 32 that wrote 15 rows is followed by one of %d, want 32: its size did not limit it", size)
	}
	passing.halveBatches(d.id)
	held = 0
	lockedBatch(16)

	for range manyTimesOvertaken {
		passing.noteOvertaken(d.id)
	}
	if named := linesHolding(logs.String(), "edits keep overtaking the block index"); strings.Count(named, d.id) != 1 || !strings.Contains(named, "batches=5") {
		t.Fatalf("after %d overtaken reads the log names the pass in %q, want one line with its 5 batches", manyTimesOvertaken, named)
	}
	passing.blockPasses.forget(d.id)
	d.requirePass(ctx, t, "after the batches")
}

func TestAReadUnderTheLockReadsOnlyTheNewVersions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, writer := batchService(t)
	d := newBatchedDocument(t, database, writer, "many-versions", "One.\n\nTwo cites dispatch://CORE-2.\n\nThree.\n")
	const versions, since = 100, 20
	addVersions := func(upTo int) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version)
			select v.artifact_id, n, v.markdown, v.authors, v.doc_update_version
			from artifact_versions v, generate_series((select max(number) + 1 from artifact_versions where artifact_id = $1), $2::integer) n
			where v.artifact_id = $1 and v.number = 1
		`, d.id, upTo); err != nil {
			t.Fatalf("write versions up to %d: %v", upTo, err)
		}
	}
	addVersions(versions - since)
	passing, loads, statements, _ := passingService(t, database)
	d.watch(passing)
	read := 0
	beforeRead := func() {
		if read == versions/2 {
			addVersions(versions)
		}
	}
	statements.beforeStatement = func(statement string) {
		if strings.Contains(statement, readOfAVersionToAge) {
			read++
			beforeRead()
		}
	}
	overtaken := func(state *blockPassState) { state.overtaken = overtakenReadsBeforeLock }

	passing.blockPasses.update(d.id, overtaken)
	limits := passing.store.Pool.TurnLimits()
	limitSteps(passing, quickHold)
	loaded := make(chan struct{})
	loads.after = func() {
		defer close(loaded)
		pastTheLimit(t)
	}
	if _, err := d.run(ctx, time.Minute); !errors.Is(err, errPassUnfinished) || d.batches != 0 {
		t.Fatalf("a read under the lock past its limit answered %v after %d batches, want the run to end with nothing written", err, d.batches)
	}
	testwait.Receive(t, "the stopped read to end", loaded)
	loads.after = nil
	if state := passing.blockPasses.of(d.id); state.overtaken != 0 || state.ages.Version < versions-1 {
		t.Fatalf("after the limit the state is %d overtaken reads and ages to version %d, want 0 and at least %d", state.overtaken, state.ages.Version, versions-1)
	}
	aged := read

	passing.store.Pool.SetTurnLimitsForTest(limits)
	passing.blockPasses.update(d.id, overtaken)
	reads, held := make(chan struct{}), make(chan struct{})
	goOn := sync.OnceFunc(func() { close(held) })
	t.Cleanup(goOn)
	beforeRead = sync.OnceFunc(func() {
		close(reads)
		<-held
	})
	issue := store.IssueOwner("CORE-1")
	release := storetest.HoldInTurn(t, passing.store, issue)
	ended := make(chan error, 1)
	go func() {
		indexed, err := d.run(ctx, time.Minute)
		if err == nil && !indexed {
			err = errors.New("the document is not indexed")
		}
		ended <- err
	}()
	letsWritesGo := func() bool {
		givingWay, placed := 0, 0
		testwait.Eventually(t, "the pass to wait behind a write", func() bool {
			givingWay, placed = passing.store.Pool.StepsWaitingForOwnerForTest(issue)
			return givingWay+placed == 1
		})
		return givingWay == 1
	}
	if !letsWritesGo() {
		t.Fatal("a batch that reads under the lock takes its place in the order at once, want it to let the writes go first")
	}
	addVersions(versions + since)
	release()
	testwait.Receive(t, "the pass to read the versions that came while it let the writes go first", reads)
	release = storetest.HoldInTurn(t, passing.store, issue)
	goOn()
	if letsWritesGo() {
		t.Fatal("the pass has read the versions and lets writes go first again, and each is one more version to read under the lock")
	}
	release()
	if err := testwait.Receive(t, "the pass to end", ended); err != nil {
		t.Fatalf("the read under the lock: %v", err)
	}
	if documents, older := readsUnderTheLock(statements); documents == 0 || older > 2 {
		t.Fatalf("the pass read the document %d times and %d older versions under the lock, want the document, and the versions before the lock", documents, older)
	}
	if aged < versions-2 || read > aged+since+2 {
		t.Fatalf("the stopped run read %d of the %d older versions, and the next run %d for %d new ones: want each once", aged, versions-1, read-aged, since)
	}
	if version := blockIndexAt(t, database, d.id); version == nil || *version != versions+since {
		t.Fatalf("the index stands at %v, want version %d", derefOrNil(version), versions+since)
	}
}

func TestAReadUnderTheLockThatEndsAtTheLimitIsCounted(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, writer := batchService(t)
	d := newBatchedDocument(t, database, writer, "no-connection", strings.Repeat("A paragraph.\n\n", 12))
	passing, _, _, _ := passingService(t, database)
	d.watch(passing)
	passing.blockBatchSize = 5
	if _, err := d.run(ctx, 0); !errors.Is(err, errPassUnfinished) || d.batches != 1 {
		t.Fatalf("the first run answered %v after %d batches, want one batch and more to do", err, d.batches)
	}
	standing := countRows(t, database, "document_blocks", d.id)

	rooms, err := passing.store.Pool.Rooms()
	if err != nil {
		t.Fatalf("open the pool of the rooms: %v", err)
	}
	held := make([]*pgxpool.Conn, rooms.Config().MaxConns)
	for index := range held {
		if held[index], err = rooms.Acquire(ctx); err != nil {
			t.Fatalf("take connection %d of the rooms: %v", index, err)
		}
	}
	release := func() {
		for _, connection := range held {
			connection.Release()
		}
		held = nil
	}
	defer release()
	passing.blockPasses.update(d.id, func(state *blockPassState) { state.overtaken = overtakenReadsBeforeLock })
	limits := passing.store.Pool.TurnLimits()
	counts := limitSteps(passing, quickHold)
	if _, err := d.run(ctx, time.Minute); !errors.Is(err, errPassUnfinished) {
		t.Fatalf("with no connection for its read the pass answered %v, want the run to end", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction beside the pass: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := lockArtifactOwner(ctx, tx, d.id); err != nil {
		t.Fatalf("take the owner's lock after the run: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("give the owner's lock back: %v", err)
	}
	requireHoldEnds(t, counts, "block-index", 1, 0)
	if size := passing.batchSize(d.id); size != 5 {
		t.Fatalf("after a read that ended at the limit a batch has %d writes, want the 5 of before", size)
	}
	if blocks := countRows(t, database, "document_blocks", d.id); blocks != standing {
		t.Fatalf("the run that ended left %d blocks, want the %d of the batch before", blocks, standing)
	}
	release()
	passing.store.Pool.SetTurnLimitsForTest(limits)
	if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed {
		t.Fatalf("the next run answered indexed=%t (%v)", indexed, err)
	}
	d.requireIndexed(t, "after the next run")
}

func TestAReadUnderTheLockLeavesItsBatchAShare(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		size int
		read time.Duration
		want int
	}{
		{2000, 0, 2000},
		{2000, 500 * time.Millisecond, 1600},
		{2000, 1250 * time.Millisecond, 1000},
		{2000, 2 * time.Second, 500},
		{2000, 3 * time.Second, 500},
		{3, 2 * time.Second, 1},
		{1, 2 * time.Second, 1},
	} {
		if got := lockedBatchShare(test.size, test.read); got != test.want {
			t.Errorf("after a read of %s a batch of %d writes %d, want %d", test.read, test.size, got, test.want)
		}
	}
}

func TestBothLoopsPassOverOneDocumentAtOnce(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, writer := batchService(t)
	random := rand.New(rand.NewPCG(3, 7364))
	d := newBatchedDocument(t, database, writer, "both-loops", randomMarkdown(random, 120))
	for range 5 {
		d.edit(t, d.randomEdit(t, random, 5, false))
	}
	keepRows(t, database, d.id, "before", indexRows)
	if _, err := database.Pool.Exec(ctx, `
		insert into refs_forms_owed (kind, id) values ('artifact', $1::uuid) on conflict do nothing
	`, d.id); err != nil {
		t.Fatalf("owe the document an index of its forms: %v", err)
	}
	passing, _, _, logs := passingService(t, database)
	passing.blockBatchSize = 10
	indexed := func() (bool, error) {
		var version *int
		err := database.Pool.QueryRow(ctx, `select version from document_block_versions where artifact_id = $1`, d.id).Scan(&version)
		return version != nil, err
	}
	loops := map[string]func() error{
		"the block-index loop": func() error {
			_, err := passing.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAheadDocuments{})
			return err
		},
		"the forms drain": func() error {
			_, err := passing.ReconcileRefsForms(ctx, refs.RefsFormsOwed, refs.Owed{}, newFormsLiveAhead())
			return err
		},
	}
	ended := make(chan error, len(loops))
	for name, loop := range loops {
		go func() {
			for {
				if err := loop(); err != nil {
					ended <- fmt.Errorf("%s: %w", name, err)
					return
				}
				if done, err := indexed(); err != nil || done {
					ended <- err
					return
				}
			}
		}()
	}
	for range loops {
		if err := testwait.Receive(t, "a loop to end", ended); err != nil {
			t.Fatal(err)
		}
	}
	if failed := linesHolding(logs.String(), "skipped"); failed != "" {
		t.Fatalf("a loop skipped the document:\n%s", failed)
	}
	d.watch(passing)
	d.requireIndexOfOnePass(t, "both loops at once", false)
}
