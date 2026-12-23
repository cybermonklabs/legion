// Package blocktexttest writes the block-text fixture: documents with nested identified blocks
// and many versions, each version written as a version write writes it and indexed through
// refs.IndexBlocks, for the tests of the rule that stores a version's block texts once
// (refs.HoldTexts) in refs, api, docs and graphcensus. It is a package of its own, and not part of
// refstest, because it imports refs, which refs's own tests import refstest beside. Its texts are
// this repository's own markdown (testdata, copied from skills/ and docs/plans/), so the fixture
// holds no production text, and its ids, times and texts are the same in every run, so two
// databases built by History hold the same history.
package blocktexttest

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// designSource is docs/plans/2026-03-12-workspace-management-design.md and workerSource
// skills/legion-worker/SKILL.md, as this repository held them when the fixture was written.
var (
	//go:embed testdata/workspace-management-design.md
	designSource string
	//go:embed testdata/legion-worker-skill.md
	workerSource string
)

// Project and Issue are the project and the issue every fixture document belongs to.
const (
	Project = "BTX"
	Issue   = "BTX-1"
)

// writer is the author every fixture version records.
var writer = model.Actor{Kind: "user", ID: "alice"}

// epoch is the time the first fixture document was made; each later document and version is
// dated after it, an hour apart, so the history is dated alike in every run.
var epoch = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// Fixture is the history History wrote: each document, in the order it was written.
type Fixture struct {
	Documents []*Document
}

// Document is one fixture document: its artifact id, slug and ref_key, and each version written
// so far, in order. Write and WriteUnindexed write its next version.
type Document struct {
	ID, Slug, RefKey string
	Versions         []Version
	database         *store.Store
	created          time.Time
	// tree is the tree of the latest version, which the next one is parsed over, as an upload
	// parses a replacement over the live document (pmdoc.ParseForWrite); minted counts the ids
	// the fixture gave the blocks that took a fresh one.
	tree   *pmdoc.Node
	minted int
}

// Version is one version of a fixture document: its number and time, the markdown
// artifact_versions holds, its blocks as the render gave them to the block index, in document
// order, and whether a block-aware build indexed it (document_indexed_versions holds it).
type Version struct {
	Number   int
	At       time.Time
	Markdown string
	Blocks   []model.ArtifactBlock
	Indexed  bool
}

// BlockIDs is every block id any version of d holds, sorted.
func (d *Document) BlockIDs() []string {
	seen := map[string]struct{}{}
	for _, version := range d.Versions {
		for _, block := range version.Blocks {
			seen[block.ID] = struct{}{}
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// Hold is refs.HoldTexts as refstest.RequireSpansConsistent takes it (refstest.Hold): beside each
// row, the id of its holder, empty for its own text, and its start and length in characters.
func Hold(ids []string, texts []*string) ([]string, []int, []int) {
	spans := refs.HoldTexts(ids, texts)
	heldIn, starts, lengths := make([]string, len(spans)), make([]int, len(spans)), make([]int, len(spans))
	for index, span := range spans {
		heldIn[index], starts[index], lengths[index] = span.HeldIn, span.Start, span.Length
	}
	return heldIn, starts, lengths
}

// History writes the block-text fixture into database, a migrated test database, through the
// writer of this build (refs.IndexBlocks) and answers what it wrote. It holds:
//
//   - nested identified blocks: a list in a list, paragraphs in a plan_task and in a check, a list
//     and a list in it in a callout (plan_task and check hold paragraphs only, in the block
//     schema), and a blockquote;
//   - a table and a code block;
//   - many versions, with leaf edits, blocks a move passes (a fresh id, an unchanged text), and a
//     deletion of a typed block with a later restore of the same id;
//   - a version that writes only deletions, and one no block-aware build indexed;
//   - a version of more than 2,000 rows;
//   - multibyte text before and inside a held span, two equal paragraphs in one version, and an
//     empty text;
//   - documents of production's shape (shaped.go), which bring the whole fixture's text rows a
//     version, indexed versions a document, raw bytes of a text at its 50th, 90th and 99th
//     percentiles and held share near production's (Production*).
func History(t testing.TB, database *store.Store) *Fixture {
	t.Helper()
	return HistoryWatched(t, database, nil)
}

// HistoryWatched is History calling after, where it is not nil, right after each version's write
// has committed, with the document and the version it wrote.
func HistoryWatched(t testing.TB, database *store.Store, after func(*Document, Version)) *Fixture {
	t.Helper()
	fixture := &Fixture{}
	newDocument := func(slug string) *Document {
		d := NewDocument(t, database, slug, epoch.Add(time.Duration(len(fixture.Documents))*24*time.Hour))
		fixture.Documents = append(fixture.Documents, d)
		return d
	}
	write := func(d *Document, markdown string) {
		if after != nil {
			after(d, d.Write(t, markdown))
		} else {
			d.Write(t, markdown)
		}
	}

	// A design document as docs/plans holds it: headings, paragraphs, an ordered list, code blocks,
	// bullet lists and tables, written first in part and then whole.
	design := newDocument("workspace-design")
	whole := designSource
	write(design, before(t, whole, "## Repo Management & Auto-Cloning"))
	write(design, whole)
	// Two leaf edits: a paragraph of its own, and one in an ordered list, whose text changes with
	// it.
	whole = replaced(t, whole, "three compounding issues:", "three issues that compound:")
	whole = replaced(t, whole, "Not XDG-compliant.", "It is not XDG-compliant.")
	write(design, whole)
	// A version that writes only deletions: a paragraph of the document's own.
	whole = replaced(t, whole, "Legion manages its own repo clones (fully isolated from personal checkouts), auto-discovers repos from issue metadata, uses XDG-compliant directories, and renames the core unit from \"team\" to \"legion.\"\n\n", "")
	write(design, whole)
	requireOnlyDeletions(t, database, design)
	// A version no block-aware build indexed, and the next one, indexed over the index of the one
	// before it.
	whole = replaced(t, whole, "| Repo clones, workspaces |", "| Repo clones and workspaces |")
	design.WriteUnindexed(t, whole)
	// A move: a paragraph taken to another section takes a fresh id with its text unchanged, as do
	// the blocks it passes.
	moved := "Minimal. The controller already includes repo info in dispatch prompts.\n\n"
	whole = replaced(t, whole, moved, "")
	whole = replaced(t, whole, "## Multi-Legion Support\n\n", "## Multi-Legion Support\n\n"+moved)
	write(design, whole)

	// A skill as skills/ holds it: front matter, an ordered list of multi-line items, and lists in
	// lists.
	worker := newDocument("legion-worker")
	skill := workerSource
	write(worker, skill)
	// A leaf edit in a list in a list: the leaf and both lists change.
	skill = replaced(t, skill, "a planner on a decision the plan itself needs,", "a planner on a decision its plan needs,")
	write(worker, skill)
	// Two equal paragraphs in one version, whose text the ordered list also holds.
	skill += "\nA record beats your memory.\n\nA record beats your memory.\n"
	write(worker, skill)
	// An empty text: the paragraph of an empty list item.
	skill += "\n- \n- Read no list for your work, even one naming you.\n"
	write(worker, skill)

	// Typed blocks, composed from the sentences of both: paragraphs in a plan_task and in a check,
	// a list in a list in a callout, a blockquote, multibyte text before and inside a held span, a
	// table and a code block. The plan_task is deleted and then restored under its own id.
	typed := newDocument("typed-blocks")
	write(typed, typedBlocks(t, typedTask, "User can override with `--port` or `LEGION_DAEMON_PORT`.", stalePID))
	edited := "A user can override it with `--port` or `LEGION_DAEMON_PORT`."
	write(typed, typedBlocks(t, typedTask, edited, stalePID))
	write(typed, typedBlocks(t, "", edited, stalePID))
	write(typed, typedBlocks(t, typedTask, edited, stalePID))
	write(typed, typedBlocks(t, typedTask, edited, "Stale PID detection: if a legion's PID is dead, the port is reclaimed."))

	// A version of more than 2,000 rows: a list of 2,100 items, each a sentence of the sources. The
	// next version cuts the list to its first 700 items and edits one of them.
	long := newDocument("long-list")
	write(long, longList(t, 2100, ""))
	write(long, longList(t, 700, "Item 350 — this item was edited."))

	// Documents of production's shape (shaped.go), which bring the fixture's text rows a version,
	// versions a document, sizes of a text and held share near production's: each a title and
	// sections of lists, half of them in a blockquote, written in 7 or 8 versions, each version
	// after the first a leaf edit.
	for number := range shapedDocuments {
		d := newDocument(fmt.Sprintf("shaped-%02d", number))
		shaped := newShapedDocument(number)
		for version := 1; version <= shapedVersions(number); version++ {
			if version > 1 {
				shaped.edit(version)
			}
			write(d, shaped.markdown())
		}
	}
	return fixture
}

// stalePID and typedTask are what typedBlocks writes in its check and as its plan_task.
const (
	stalePID  = "Stale PID detection: if a legion's PID is dead, reclaim the port."
	typedTask = ":::plan_task{#t-task steps=\"implementer reviewer\"}\nA refused completion is information, not a retry loop.\n\nQuote the answer verbatim to the architect, and do what its code asks in `skill://legion-worker/references/stop-rules.md`.\n:::\n\n"
)

// typedBlocks is the typed-blocks document: task, its plan_task or none, the callout's second
// nested item as override, and the check's first paragraph as check.
func typedBlocks(t testing.TB, task, override, check string) string {
	t.Helper()
	for _, sentence := range []string{
		"Your role prompt gives the workspace, the push, the handoff, `handoff_complete`, the waits and the pod release; this skill adds the rest.",
		"A refused completion is information, not a retry loop.",
		"A running instance (daemon + controller + workers, focused on one project) is a **legion**.",
		"**Repos shared across legions**: A repo is a git clone — safe to share since jj workspaces provide isolation.",
		"**Clone-on-demand** — first issue from a new repo triggers a clone.",
		"Workspace management moves into the daemon. The daemon resolves issue ID → repo → clone → workspace.",
		"Auto-assigned from base (13370, 13371, ...) by scanning `legions.json` for in-use ports.",
		"User can override with `--port` or `LEGION_DAEMON_PORT`.",
		"Serve port auto-assigned similarly (base 13381).",
		"**State vs data split**: `XDG_STATE_HOME` for ephemeral operational state (workers.json, logs).",
		stalePID,
	} {
		if !strings.Contains(designSource, sentence) && !strings.Contains(workerSource, sentence) {
			t.Fatalf("the fixture's sentence %q is in neither source: the sources moved, so the fixture must be written again", sentence)
		}
	}
	return "# Phase work\n\n" +
		"Your role prompt gives the workspace, the push, the handoff, `handoff_complete`, the waits and the pod release; this skill adds the rest.\n\n" +
		task +
		":::check{#t-check serves=\"dispatch://" + Issue + "/spec#b-r1\" surface=\"api\" run=\"go test ./x\"}\n" + check + "\n\n" +
		"A running instance (daemon + controller + workers, focused on one project) is a **legion**.\n:::\n\n" +
		":::callout{#t-callout kind=\"note\" title=\"The repo pool\"}\n" +
		"**Repos shared across legions**: A repo is a git clone — safe to share since jj workspaces provide isolation.\n\n" +
		"- **Clone-on-demand** — first issue from a new repo triggers a clone.\n" +
		"- Workspace management moves into the daemon. The daemon resolves issue ID → repo → clone → workspace.\n" +
		"  - Auto-assigned from base (13370, 13371, ...) by scanning `legions.json` for in-use ports.\n" +
		"  - " + override + "\n" +
		"- Serve port auto-assigned similarly (base 13381).\n:::\n\n" +
		"> **State vs data split**: `XDG_STATE_HOME` for ephemeral operational state (workers.json, logs).\n>\n" +
		"> Workspace management moves into the daemon. The daemon resolves issue ID → repo → clone → workspace.\n\n" +
		"| Variable | Default | Contents |\n|----------|---------|----------|\n| `XDG_DATA_HOME` | `~/.local/share` | Repo clones, workspaces |\n\n" +
		"```bash\nlegion start sjawhar/42          # Auto-assigns port, writes legions.json\n```\n"
}

// longList is a heading and a list of items items, each numbered and holding one of the sources'
// list items in turn, with item 350 replaced by edit where edit is not empty.
func longList(t testing.TB, items int, edit string) string {
	t.Helper()
	var sentences []string
	for _, line := range strings.Split(designSource, "\n") {
		if item, ok := strings.CutPrefix(line, "- "); ok {
			sentences = append(sentences, item)
		}
	}
	if len(sentences) < 20 {
		t.Fatalf("the design source holds %d list items, want at least 20", len(sentences))
	}
	var list strings.Builder
	list.WriteString("# Every item\n\n")
	for item := 1; item <= items; item++ {
		if item == 350 && edit != "" {
			fmt.Fprintf(&list, "- %s\n", edit)
			continue
		}
		fmt.Fprintf(&list, "- Item %d — %s\n", item, sentences[item%len(sentences)])
	}
	return list.String()
}

// NewDocument creates an empty document slug of the fixture's issue in database, made at created,
// with ids derived from its slug; the fixture's project and issue first, where database holds
// neither yet.
func NewDocument(t testing.TB, database *store.Store, slug string, created time.Time) *Document {
	t.Helper()
	ctx := context.Background()
	d := &Document{
		ID:       fixtureUUID("artifact/" + slug),
		Slug:     slug,
		RefKey:   graphstore.ArtifactRefKey(Issue, Project, "", slug),
		database: database,
		created:  created,
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture document %s: %v", slug, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('` + Project + `', 'Block texts', 'alice') on conflict (key) do nothing`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 values ('` + Issue + `', '` + Project + `', 1, 'Block texts', '{"kind":"user","id":"alice"}', 'U') on conflict (key) do nothing`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("create the fixture's project and issue: %v", err)
		}
	}
	var refKey string
	if err := tx.QueryRow(ctx, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values ($1, $2, $3, $4, $4 || '.md', 'doc', false, '{"kind":"user","id":"alice"}', $5)
		returning ref_key
	`, d.ID, Issue, Project, slug, created).Scan(&refKey); err != nil {
		t.Fatalf("create the fixture document %s: %v", slug, err)
	}
	if refKey != d.RefKey {
		t.Fatalf("the fixture document %s has the ref_key %s, want %s", slug, refKey, d.RefKey)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture document %s: %v", slug, err)
	}
	return d
}

// Write writes markdown as d's next version and indexes it, as a version write does: the
// markdown is parsed over the latest version's tree (pmdoc.ParseForWrite), so each block it
// leaves unchanged keeps its id and each other block takes a fresh one, which the fixture numbers
// in document order (b1, b2, …) so the ids are the same in every run; the version stores the
// render and its blocks are the render's, indexed through refs.IndexBlocks in a transaction of
// their own. The fixture records no event, so what the index states in the node and tuple store
// beside its rows is left unappended, as a test that indexes a version itself leaves it.
func (d *Document) Write(t testing.TB, markdown string) Version {
	t.Helper()
	return d.write(t, markdown, true)
}

// WriteUnindexed writes markdown as d's next version as Write does, but leaves it unindexed, as
// a version no block-aware build indexed: document_indexed_versions does not hold it and no
// block text is recorded at it, and the next indexed version is indexed over the index of the one
// before it.
func (d *Document) WriteUnindexed(t testing.TB, markdown string) Version {
	t.Helper()
	return d.write(t, markdown, false)
}

func (d *Document) write(t testing.TB, markdown string, indexed bool) Version {
	t.Helper()
	ctx := context.Background()
	tree, err := pmdoc.ParseForWrite(markdown, d.tree)
	if err != nil {
		t.Fatalf("parse version %d of %s: %v", len(d.Versions)+1, d.Slug, err)
	}
	d.numberFreshIDs(tree)
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatalf("render version %d of %s: %v", len(d.Versions)+1, d.Slug, err)
	}
	version := Version{Number: len(d.Versions) + 1, Markdown: rendered, Indexed: indexed}
	version.At = d.created.Add(time.Duration(version.Number) * time.Hour)
	version.Blocks = make([]model.ArtifactBlock, len(offsets))
	for index, offset := range offsets {
		version.Blocks[index] = model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To, Attributes: offset.Attributes}
	}
	authors, err := json.Marshal([]model.Actor{writer})
	if err != nil {
		t.Fatalf("encode the authors of version %d of %s: %v", version.Number, d.Slug, err)
	}
	tx, err := d.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin version %d of %s: %v", version.Number, d.Slug, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	statement, args, err := versions.Insert(versions.InsertParams{
		Columns:       `id, artifact_id, number, authors, created_at`,
		Values:        `$1, $2, $3, $4, $5`,
		Args:          []any{fixtureUUID(fmt.Sprintf("version/%s/%d", d.Slug, version.Number)), d.ID, version.Number, authors, version.At},
		Markdown:      rendered,
		SchemaVersion: pmdoc.DocumentSince(tree),
	})
	if err != nil {
		t.Fatalf("write the insert of version %d of %s: %v", version.Number, d.Slug, err)
	}
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		t.Fatalf("write version %d of %s: %v", version.Number, d.Slug, err)
	}
	if indexed {
		_, won, _, err := refs.IndexBlocks(ctx, tx, versions.HeadForm, d.ID, version.Number, version.At, rendered, version.Blocks, nil, nil, text.Origins{}, refs.TypedFacts{})
		if err != nil {
			t.Fatalf("index version %d of %s: %v", version.Number, d.Slug, err)
		}
		if !won {
			t.Fatalf("the index of version %d of %s lost the revision fence, so it wrote nothing", version.Number, d.Slug)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit version %d of %s: %v", version.Number, d.Slug, err)
	}
	d.tree = tree
	d.Versions = append(d.Versions, version)
	return version
}

// numberFreshIDs gives each block of tree whose id the parse minted (pmdoc.EnsureBlockIDs, a
// random uuid) the next id of d's own count, in document order: a block the parse carried from
// the latest version, and a typed block whose markdown names its id, keep theirs.
func (d *Document) numberFreshIDs(tree *pmdoc.Node) {
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		id, ok := node.Attrs.BlockID.Get()
		if !ok {
			return true
		}
		if _, err := uuid.Parse(id); err == nil {
			d.minted++
			node.Attrs.BlockID = pmdoc.Some(fmt.Sprintf("b%d", d.minted))
		}
		return true
	})
}

// fixtureUUID is the uuid the fixture gives name, the same in every run.
func fixtureUUID(name string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("https://dispatch.example/blocktexttest/"+name)).String()
}

// before is source up to the first occurrence of marker, which must be in it.
func before(t testing.TB, source, marker string) string {
	t.Helper()
	head, _, found := strings.Cut(source, marker)
	if !found {
		t.Fatalf("the fixture's source holds no %q: the source moved, so the fixture must be written again", marker)
	}
	return head
}

// replaced is source with its one occurrence of old replaced by replacement.
func replaced(t testing.TB, source, old, replacement string) string {
	t.Helper()
	if count := strings.Count(source, old); count != 1 {
		t.Fatalf("the fixture's source holds %q %d times, want once: the source moved, so the fixture must be written again", old, count)
	}
	return strings.Replace(source, old, replacement, 1)
}

// requireOnlyDeletions fails t unless the latest version of d recorded only deletions, which is
// the shape the fixture's edit there is meant to give.
func requireOnlyDeletions(t testing.TB, database *store.Store, d *Document) {
	t.Helper()
	var texts, deletions int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) filter (where text is not null), count(*) filter (where text is null)
		from document_block_history where artifact_id = $1 and version = $2
	`, d.ID, len(d.Versions)).Scan(&texts, &deletions); err != nil {
		t.Fatalf("read the rows of version %d of %s: %v", len(d.Versions), d.Slug, err)
	}
	if texts != 0 || deletions == 0 {
		t.Fatalf("version %d of %s recorded %d texts and %d deletions, want deletions only", len(d.Versions), d.Slug, texts, deletions)
	}
}
