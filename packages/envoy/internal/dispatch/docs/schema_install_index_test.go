//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // It installs block schemas for the whole process.
func TestAnEditAfterAReadTookTheWholeRenderLeavesAWholeIndex(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	f := newEditIndexFixture(t)
	byTheWrite, byTheWholePass := f.document(t, schemaInstallReplayDocument), f.document(t, schemaInstallReplayDocument)
	documents := []string{byTheWrite, byTheWholePass}
	rooms := make([]*crdt.Doc, len(documents))
	for index, artifactID := range documents {
		if err := f.service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatal(err)
		}
		rooms[index] = f.service.srv.GetDoc(artifactID)
	}
	installNow(t, f.service, sizeSchema(t, false))
	for index, artifactID := range documents {
		schemaInstallReadAll(t, f.service, artifactID)
		if f.service.srv.GetDoc(artifactID) != rooms[index] {
			t.Fatalf("the reads of %s replaced the room that was resident before the install", artifactID)
		}
		if schema, held := residentEntrySchema(t, f.service, rooms[index]); !held || schema != pmdoc.ServedSchema() {
			t.Fatalf("the reads of %s hold no whole render under the installed schema", artifactID)
		}
	}
	ops := []model.EditOp{{Op: "replace", Find: "Second paragraph.", With: "Second paragraph changed."}}
	f.indexing(t, byTheWrite, false, ops)
	written := editIndexRead(t, f.service.store, byTheWrite)
	f.indexing(t, byTheWholePass, true, ops)
	want := strings.NewReplacer(`size="30"`, `size="30m"`, "Second paragraph.", "Second paragraph changed.").Replace(schemaInstallReplayDocument)
	for _, artifactID := range documents {
		if _, got := newestVersion(t, f.service, artifactID); got != want {
			t.Fatalf("the edit of %s wrote\n%s\nwant the installed schema's spelling\n%s", artifactID, got, want)
		}
	}
	whole := editIndexRead(t, f.service.store, byTheWholePass)
	editIndexSame(t, written, whole)
	editIndexSame(t, editIndexRead(t, f.service.store, byTheWrite), whole)
}

func schemaInstallReadAll(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	ctx := context.Background()
	blocks, err := service.Blocks(ctx, artifactID)
	if err != nil || len(blocks) == 0 {
		t.Fatalf("Blocks: %d blocks, %v", len(blocks), err)
	}
	if _, _, err := service.TextWithBlocks(ctx, artifactID); err != nil {
		t.Fatalf("TextWithBlocks: %v", err)
	}
	if _, _, _, err := service.TextWithTokenAndBlocks(ctx, artifactID); err != nil {
		t.Fatalf("TextWithTokenAndBlocks: %v", err)
	}
	if _, err := service.BlockPath(ctx, artifactID, blocks[0].ID); err != nil {
		t.Fatalf("BlockPath: %v", err)
	}
}

type editIndexFixture struct {
	service   *Service
	documents int
}

func newEditIndexFixture(t *testing.T) *editIndexFixture {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed project CORE: %v", err)
	}
	service := newTestServiceOn(t, database)
	service.settle = stagedAhead
	holdRoomsResident(t, service)
	return &editIndexFixture{service: service}
}

func (f *editIndexFixture) document(t *testing.T, markdown string) string {
	t.Helper()
	f.documents++
	minted := 0
	tree, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
		minted++
		return fmt.Sprintf("b-%08d", minted)
	})
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	update, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatalf("encode the document: %v", err)
	}
	ctx := context.Background()
	issue, project := "CORE-1", "CORE"
	var artifactID string
	if err := joinedWrite(f.service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		artifact, node, err := QueueNewArtifact(ctx, ledgerFrom(ctx), NewArtifact{
			IssueKey: &issue, Project: &project, RefPrefix: issue,
			Slug: fmt.Sprintf("index-%d", f.documents), Name: "index.md", Kind: "doc",
			CreatedBy: model.Actor{Kind: "user", ID: "alice"},
		})
		if err != nil {
			return err
		}
		artifactID = artifact.ID
		return causeInWritePhase(ctx, tx, node, graphstore.NoEvent)
	}); err != nil {
		t.Fatalf("create the document: %v", err)
	}
	if _, err := NewPgVersioned(f.service.store).AppendUpdate(ctx, artifactID, update); err != nil {
		t.Fatalf("store the document: %v", err)
	}
	stored, err := documentMarkdown(tree)
	if err != nil {
		t.Fatalf("render the document: %v", err)
	}
	if _, err := f.service.store.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, artifactID, stored); err != nil {
		t.Fatalf("write version 1 of the document: %v", err)
	}
	f.reconcileIndexes(t, false)
	return artifactID
}

func (f *editIndexFixture) indexing(t *testing.T, artifactID string, whole bool, ops []model.EditOp) {
	t.Helper()
	before, _ := newestVersion(t, f.service, artifactID)
	if err := joinedWrite(f.service, func(ctx context.Context) error {
		outcome, err := f.service.ApplyOps(ctx, artifactID, ops, schemaInstallReplayActor, nil)
		if err != nil {
			return err
		}
		if !outcome.Changed {
			return errors.New("the edit changed nothing")
		}
		var version VersionResult
		if whole {
			version, err = f.deferredVersion(ctx, artifactID)
		} else {
			version, err = f.service.SnapshotVersion(ctx, artifactID, schemaInstallReplayActor)
		}
		if err != nil {
			return err
		}
		if !version.Wrote {
			return errors.New("the edit wrote no version")
		}
		return queueRequestVersionEvent(ctx, f.service, artifactID, schemaInstallReplayActor, version)
	}); err != nil {
		t.Fatalf("the edit of %s: %v", artifactID, err)
	}
	after, _ := newestVersion(t, f.service, artifactID)
	if after != before+1 {
		t.Fatalf("the edit of %s left version %d, want %d", artifactID, after, before+1)
	}
	if whole {
		if state := f.indexState(t, artifactID, after); !state.owed || state.indexed {
			t.Fatalf("the reference write of %s version %d indexed inline: owed %t, indexed %t", artifactID, after, state.owed, state.indexed)
		}
		if documents := f.reconcileIndexes(t, true); documents == 0 {
			t.Fatalf("the reference copy of %s version %d reconciled no document", artifactID, after)
		}
	}
	f.requireIndexed(t, artifactID, after)
}

func (f *editIndexFixture) deferredVersion(ctx context.Context, artifactID string) (VersionResult, error) {
	tx, _ := txFromContext(ctx)
	if err := oweDocumentIndex(ctx, tx, artifactID, refs.BlockIndexMarkingRule); err != nil {
		return VersionResult{}, err
	}
	rendered, capture, err := f.service.captureLiveTextAndAuthors(ctx, artifactID, nil)
	if err != nil {
		return VersionResult{}, err
	}
	mergeAuthor(capture.authors, schemaInstallReplayActor)
	bound := f.service.blockIndexBound
	f.service.blockIndexBound = 0
	defer func() { f.service.blockIndexBound = bound }()
	written, err := f.service.writeVersionTx(ctx, tx, artifactID, rendered, schemaInstallReplayActor, &versionWrite{
		authors: actorSlice(capture.authors), capture: &capture, docUpdateVersion: rendered.head, deferBlockIndex: true,
	})
	if err != nil {
		return VersionResult{}, err
	}
	return VersionResult{Version: written.version, Wrote: true, Changes: written.changes, Blocks: written.blocks}, nil
}

func (f *editIndexFixture) reconcileIndexes(t *testing.T, drainTexts bool) int {
	t.Helper()
	documents := 0
	var tick BlockIndexTick
	for range 4 {
		tick = reconcileBlockIndex(t, f.service, "")
		documents += tick.Documents
		if tick.Documents == 0 && (!drainTexts || tick.Texts == 0 && tick.OwedDocuments == 0 && tick.OwedTexts == 0) {
			return documents
		}
	}
	if tick.OwedDocuments != 0 || drainTexts && tick.OwedTexts != 0 {
		t.Fatalf("the block index still owes work after four ticks: %+v", tick)
	}
	return documents
}

type editIndexState struct {
	version int
	owed    bool
	indexed bool
}

func (f *editIndexFixture) indexState(t *testing.T, artifactID string, version int) editIndexState {
	t.Helper()
	var state editIndexState
	if err := f.service.store.Pool.QueryRow(context.Background(), `
		select coalesce(b.version, 0), b.version is null or b.store_owed_at is not null,
		       exists (select 1 from document_indexed_versions v where v.artifact_id = b.artifact_id and v.version = $2)
		from document_block_versions b where b.artifact_id = $1
	`, artifactID, version).Scan(&state.version, &state.owed, &state.indexed); err != nil {
		t.Fatalf("read the index state of %s version %d: %v", artifactID, version, err)
	}
	return state
}

func (f *editIndexFixture) requireIndexed(t *testing.T, artifactID string, version int) {
	t.Helper()
	state := f.indexState(t, artifactID, version)
	if state.version != version || state.owed || !state.indexed {
		t.Fatalf("the index of %s stands at version %d, owed %t, version %d indexed %t; want version %d indexed", artifactID, state.version, state.owed, version, state.indexed, version)
	}
}

type editIndexSnapshot struct {
	Refs      []string
	Blocks    []string
	Texts     []string
	BlockRefs []string
	Indexed   []string
	Tuples    []string
}

func editIndexSame(t *testing.T, write, whole editIndexSnapshot) {
	t.Helper()
	for _, part := range []struct {
		name         string
		write, whole []string
	}{
		{"refs", write.Refs, whole.Refs},
		{"document_blocks", write.Blocks, whole.Blocks},
		{"document_block_texts", write.Texts, whole.Texts},
		{"block_refs", write.BlockRefs, whole.BlockRefs},
		{"document_indexed_versions", write.Indexed, whole.Indexed},
		{"the stated tuples", write.Tuples, whole.Tuples},
	} {
		if slices.Equal(part.write, part.whole) {
			continue
		}
		for at := range max(len(part.write), len(part.whole)) {
			got, want := editIndexAt(part.write, at), editIndexAt(part.whole, at)
			if got == want {
				continue
			}
			t.Fatalf("%s row %d of the edited document reads\n  %s\nand the whole index's reads\n  %s\n(%d rows against %d)",
				part.name, at+1, got, want, len(part.write), len(part.whole))
		}
	}
}

func editIndexAt(rows []string, at int) string {
	if at >= len(rows) {
		return "(no row)"
	}
	return rows[at]
}

func editIndexRead(t *testing.T, database *store.Store, artifactID string) editIndexSnapshot {
	t.Helper()
	ctx := context.Background()
	var refKey string
	if err := database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, artifactID).Scan(&refKey); err != nil {
		t.Fatalf("read the ref key of %s: %v", artifactID, err)
	}
	names := &editIndexNames{artifactID: artifactID, refKey: refKey, times: map[time.Time]int{}, asks: map[string]string{}}
	asks, err := database.Pool.Query(ctx, `select id::text, block_id from asks where block_artifact_id = $1 and block_id is not null`, artifactID)
	if err != nil {
		t.Fatalf("read the block asks of %s: %v", artifactID, err)
	}
	defer asks.Close()
	for asks.Next() {
		var id, block string
		if err := asks.Scan(&id, &block); err != nil {
			t.Fatalf("read the block asks of %s: %v", artifactID, err)
		}
		names.asks[id] = "<ask of " + block + ">"
	}
	if err := asks.Err(); err != nil {
		t.Fatalf("read the block asks of %s: %v", artifactID, err)
	}
	snapshot := editIndexSnapshot{}
	snapshot.Refs = editIndexRows1(t, database, names, `
		select to_kind, to_id, coalesce(excerpt_block_id, ''), coalesce(excerpt_text, ''),
			coalesce(excerpt_version::text, ''), created_at
		from refs where from_kind = 'artifact' and from_id = $1
		order by to_kind, to_id
	`, artifactID)
	snapshot.Blocks = editIndexRows1(t, database, names, `
		select block_id, node_id, type, text_sha256, excerpt, changed_version::text, changed_at,
			coalesce(parent_block_id, '(top)'), coalesce(position::text, '(none)')
		from document_blocks where artifact_id = $1 order by block_id
	`, artifactID)
	snapshot.Texts = editIndexRows1(t, database, names, `
		select block_id, version::text, coalesce(text, '(deleted)')
		from document_block_texts where artifact_id = $1 order by block_id, version
	`, artifactID)
	snapshot.BlockRefs = editIndexRows1(t, database, names, `
		select block_id, from_node, to_kind, to_id, kind, created_version::text, created_at
		from block_refs where artifact_id = $1 order by block_id, to_kind, to_id, kind
	`, artifactID)
	snapshot.Indexed = editIndexRows1(t, database, names, `
		select version::text from document_indexed_versions where artifact_id = $1 order by version
	`, artifactID)
	snapshot.Tuples = editIndexRows1(t, database, names, `
		select t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.asserted::text
		from graph_tuples t
		where t.from_id = $1 or t.from_id like $1 || '#%' or t.to_id = $1 or t.to_id like $1 || '#%'
		order by t.seq
	`, refKey)
	return snapshot
}

type editIndexNames struct {
	artifactID string
	refKey     string
	asks       map[string]string
	times      map[time.Time]int
}

func (n *editIndexNames) value(value any) string {
	switch typed := value.(type) {
	case time.Time:
		rank, named := n.times[typed]
		if !named {
			rank = len(n.times) + 1
			n.times[typed] = rank
		}
		return fmt.Sprintf("time#%d", rank)
	case string:
		out := strings.ReplaceAll(typed, n.artifactID, "<document>")
		for id, name := range n.asks {
			out = strings.ReplaceAll(out, id, name)
		}
		return strings.ReplaceAll(out, n.refKey, "<document>")
	default:
		return fmt.Sprintf("%v", typed)
	}
}

func editIndexRows1(t *testing.T, database *store.Store, names *editIndexNames, query string, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("read the index rows: %v", err)
	}
	defer rows.Close()
	var read []string
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("scan an index row: %v", err)
		}
		parts := make([]string, 0, len(values))
		for _, value := range values {
			parts = append(parts, names.value(value))
		}
		read = append(read, strings.Join(parts, " | "))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the index rows: %v", err)
	}
	return read
}
