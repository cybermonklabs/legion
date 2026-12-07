package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	sourceCreatedAt = "2026-12-01T12:34:56.123Z"
	sourceLegacyAt  = "2026-12-02T12:34:56.123Z"
)

// markedReadState encodes the document and its margin map together. The legacy record holds
// only at, as a carried entry may; a normal record's createdAt takes precedence over at.
func markedReadState(t *testing.T, count int) ([]byte, string) {
	t.Helper()
	markdown := strings.Repeat("Before marked words after.\n\n", count)
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	margin := make(map[string]any, count)
	for index, paragraph := range tree.Children {
		id := fmt.Sprintf("comment-%06d", index)
		paragraph.Children = []*pmdoc.Node{
			{Type: "text", Text: "Before "},
			{Type: "text", Text: "marked words", Marks: []pmdoc.Mark{{Type: string(MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(id), By: pmdoc.Some("alice")}}}}},
			{Type: "text", Text: " after."},
		}
		switch index {
		case 1:
			margin[id] = map[string]any{"at": sourceLegacyAt}
		case 2:
			if count == 3 {
				// A live anchor can have no margin record, as an anchored ask does.
				paragraph.Children[1].Marks[0].Type = string(MarkAsk)
				continue
			}
			fallthrough
		default:
			margin[id] = map[string]any{"createdAt": sourceCreatedAt, "at": sourceLegacyAt}
		}
	}
	state, err := encodeDocumentTreeHolding(tree, nil, margin)
	if err != nil {
		t.Fatal(err)
	}
	return state, strings.TrimSuffix(markdown, "\n")
}

// The cache keeps the raw times and byte ranges from the fold even when it keeps no tree.
func TestAColdReadKeepsItsMarginTimesWithoutHoldingTheTree(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	persistence := &loadCountingStore{VersionedStore: versioned}
	artifactID := createDocument(t, database, "source ranges")
	service := newReadCacheService(t, database, persistence)
	state, markdown := markedReadState(t, 3)
	appendUpdates(t, versioned, artifactID, state)

	plain, err := service.KeptText(t.Context(), artifactID, false)
	if err != nil || plain.Markdown != markdown || plain.Token == "" {
		t.Fatalf("cold text = %q, token %q, error %v; want %q and a token", plain.Markdown, plain.Token, err, markdown)
	}
	if len(plain.Sources.Anchors) != 0 || len(plain.Sources.TopLevel) != 0 {
		t.Errorf("text without a sources request returned sources: %#v", plain.Sources)
	}
	ctx := WithTextSources(t.Context())
	for _, mode := range []struct {
		name       string
		withBlocks bool
		read       func() (AskedText, error)
	}{
		{"kept", false, func() (AskedText, error) { return service.KeptText(ctx, artifactID, false) }},
		{"with asks", true, func() (AskedText, error) { return service.TextWithAsks(ctx, artifactID, true) }},
	} {
		t.Run(mode.name, func(t *testing.T) {
			got, err := mode.read()
			if err != nil || got.Markdown != plain.Markdown || got.Token != plain.Token {
				t.Fatalf("cached text = %q, token %q, error %v; want %q and %q", got.Markdown, got.Token, err, plain.Markdown, plain.Token)
			}
			if loads := persistence.loads.Load(); loads != 1 {
				t.Errorf("cold loads = %d, want 1 after filling the cache without requesting sources", loads)
			}
			if len(got.Sources.TopLevel) != 3 || len(got.Sources.Anchors) != 3 {
				t.Fatalf("cached read returned %d top-level ranges and %d anchor segments, want 3 of each", len(got.Sources.TopLevel), len(got.Sources.Anchors))
			}
			if mode.withBlocks && len(got.Blocks) != len(got.Sources.TopLevel) {
				t.Fatalf("cached read returned %d blocks, want %d top-level ranges", len(got.Blocks), len(got.Sources.TopLevel))
			}
			for index, block := range got.Sources.TopLevel {
				if block.ID == "" || block.Type != "paragraph" || block.From != index*len("Before marked words after.\n\n") {
					t.Errorf("top-level child %d = %#v, want the paragraph's ID, type and byte range", index, block)
				}
				if mode.withBlocks && got.Blocks[index].ID != block.ID {
					t.Errorf("top-level child %d ID = %q, blocks entry ID = %q; want the same ID", index, block.ID, got.Blocks[index].ID)
				}
				anchor := got.Sources.Anchors[index]
				from := block.From + len("Before ")
				wantRange := pmdoc.RenderSourceRange{From: from, To: from + len("marked words"), OK: true}
				wantTime := []*string{new(sourceCreatedAt), new(sourceLegacyAt), nil}[index]
				wantType := []MarkKind{MarkComment, MarkComment, MarkAsk}[index]
				if anchor.Mark.Type != string(wantType) || anchor.Mark.Attrs.ID().Value() != fmt.Sprintf("comment-%06d", index) || anchor.Mark.Attrs.By().Value() != "alice" || anchor.Range != wantRange || !reflect.DeepEqual(anchor.CreatedAt, wantTime) {
					t.Errorf("anchor %d = %#v, want %s from alice over bytes %v with time %v", index, anchor, wantType, wantRange, wantTime)
				}
			}
		})
	}
}

func TestAnOlderVersionsRecordNeverReplacesANewerOne(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	ctx := t.Context()
	// Each record belongs to a real version. Insert versions directly so the ledger cannot
	// populate the table before these delayed record writes exercise its upsert.
	if _, err := service.store.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select $1, n, 'Record fence', '[]' from generate_series(11, 13) n
	`, artifactID); err != nil {
		t.Fatalf("insert versions 11 through 13: %v", err)
	}
	for _, step := range []struct{ put, want int }{{12, 12}, {11, 12}, {13, 13}} {
		if err := service.storeVersionSources(ctx, artifactID, step.put, []byte(fmt.Sprint(step.put))); err != nil {
			t.Fatalf("store version %d's source record: %v", step.put, err)
		}
		var number int
		var record []byte
		err := service.store.Pool.QueryRow(ctx, `select number, sources from artifact_version_sources where artifact_id = $1`, artifactID).Scan(&number, &record)
		if err != nil || number != step.want || string(record) != fmt.Sprint(step.want) {
			t.Errorf("after storing version %d: record = (%d, %q), error %v; want version %d's record alone", step.put, number, record, err, step.want)
		}
	}
}

// A failed record backfill changes neither the text nor the sources returned by that read.
func TestASettledTextReadSurvivesAFailedVersionRecordStore(t *testing.T) {
	t.Parallel()
	lines, logger := testLogger(slog.LevelWarn)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	const markdown = "The tern circles above the water.\n"
	seedSettledDocument(t, service, artifactID, markdown)
	ctx := t.Context()
	if _, err := service.store.Pool.Exec(ctx, `delete from artifact_version_sources where artifact_id = $1`, artifactID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.store.Pool.Exec(ctx, `alter table artifact_version_sources add check (false) not valid`); err != nil {
		t.Fatal(err)
	}
	text, err := service.KeptText(WithTextSources(ctx), artifactID, false)
	if err != nil || text.Markdown != markdown || text.Token == "" {
		t.Fatalf("read with a failing record store = %q, token %q, error %v; want stored markdown and a token", text.Markdown, text.Token, err)
	}
	if len(text.Sources.TopLevel) != 1 || text.Sources.TopLevel[0].ID == "" {
		t.Errorf("read with a failing record store returned %d top-level ranges, want the paragraph's range and ID", len(text.Sources.TopLevel))
	}
	if log := lines.String(); !strings.Contains(log, "level=WARN") || !strings.Contains(log, artifactID) || !strings.Contains(log, "23514") {
		t.Errorf("failed record store logged %q, want a warning naming the artifact and the check-constraint error", log)
	}
}

func TestAVersionTheRestoreWritesStoresItsTreeAndSources(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = 24 * time.Hour
	const text = "The restore keeps this version's text."
	seedServiceText(t, service, artifactID, text+"\n")
	ctx := t.Context()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the restore's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.joinAtOnce(ctx, tx)
	defer ledger.Discard()
	written, err := service.snapshotVersion(joined, artifactID, DecisionStepActor, false, decisionStepCases{})
	if err != nil || !written.Wrote {
		t.Fatalf("snapshot the restore's text: wrote %t, error %v; want a new version", written.Wrote, err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the restore's version: %v", err)
	}
	var markdown string
	if err := service.store.Pool.QueryRow(ctx, `
		select markdown from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, written.Version.Number).Scan(&markdown); err != nil {
		t.Fatalf("read the restore's committed version: %v", err)
	}
	if strings.TrimSpace(markdown) != text {
		t.Fatalf("committed markdown = %q, want the restore's text %q", markdown, text)
	}
	var record []byte
	err = service.store.Pool.QueryRow(ctx, `
		select sources from artifact_version_sources where artifact_id = $1 and number = $2
	`, artifactID, written.Version.Number).Scan(&record)
	if err != nil {
		t.Errorf("read the restore's version sources: %v", err)
	} else if sources, ok := decodeVersionSources(record, len(markdown)); !ok || len(sources.TopLevel) != 1 || sources.TopLevel[0].ID == "" {
		t.Errorf("version sources = %#v, decoded %t; want the paragraph's range and live ID", sources, ok)
	} else {
		block := sources.TopLevel[0]
		if block.Type != "paragraph" || block.From < 0 || block.To > len(markdown) || block.From > block.To ||
			strings.TrimSpace(markdown[block.From:block.To]) != text {
			t.Errorf("version source block = %#v; want the range of the restore's paragraph", block)
		}
	}
	sum := pmdoc.TextSum(markdown)
	var treeJSON, displayRecord []byte
	if err := service.store.Pool.QueryRow(ctx, `
		select tree from text_trees where sum = $1 and mode = $2 and version = $3
	`, sum[:], pmdoc.DisplayLatest, pmdoc.DisplayTreeVersionNow()).Scan(&treeJSON); err != nil {
		t.Fatalf("read the restore's display tree: %v", err)
	}
	var tree struct {
		Type    string `json:"type"`
		Content []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"content"`
	}
	if err := json.Unmarshal(treeJSON, &tree); err != nil {
		t.Fatalf("decode the restore's display tree: %v", err)
	}
	if tree.Type != "doc" || len(tree.Content) != 1 {
		t.Fatalf("stored display tree = %#v, want one paragraph", tree)
	}
	paragraph := tree.Content[0]
	if paragraph.Type != "paragraph" || len(paragraph.Content) != 1 {
		t.Fatalf("stored paragraph = %#v, want the restore's text", paragraph)
	}
	if leaf := paragraph.Content[0]; leaf.Type != "text" || leaf.Text != text {
		t.Errorf("stored paragraph content = %#v, want %q", paragraph.Content, text)
	}
	if err := service.store.Pool.QueryRow(ctx, `
		select sources from text_tree_sources where sum = $1 and mode = $2 and version = $3
	`, sum[:], pmdoc.DisplayLatest, pmdoc.DisplayTreeVersionNow()).Scan(&displayRecord); err != nil {
		t.Fatalf("read the restore's display sources: %v", err)
	}
	_, wantSources := pmdoc.ReadForDisplayWithSources(markdown, pmdoc.DisplayLatest)
	if got, ok := pmdoc.ReadDisplaySources(displayRecord); !ok || !reflect.DeepEqual(got, wantSources) {
		t.Errorf("stored display sources = %#v, decoded %t; want %#v", got, ok, wantSources)
	}
}

// The low-level writer must not store a source record when the tree renders text other
// than the version's markdown, even if both strings have the same byte length.
func TestAVersionStoresOnlyTheRecordOfItsOwnMarkdown(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	actor := model.Actor{Kind: "user", ID: "alice"}
	seedServiceText(t, service, artifactID, "Source text.\n")
	tree := liveTree(t, service, artifactID)
	canonical, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatalf("render the fixture's live tree: %v", err)
	}
	for _, row := range []struct {
		markdown string
		want     bool
	}{{canonical, true}, {strings.Replace(canonical, "Source", "Target", 1), false}} {
		var number int
		err := joinedWrite(service, func(ctx context.Context) error {
			tx, _ := txFromContext(ctx)
			written, err := service.writeVersionTx(ctx, tx, artifactID,
				renderedTree{tree: tree, markdown: row.markdown, offsets: offsets},
				actor, &versionWrite{authors: []model.Actor{actor}})
			number = written.version.Number
			return err
		})
		if err != nil {
			t.Fatalf("write version holding %q: %v", row.markdown, err)
		}
		var record bool
		err = service.store.Pool.QueryRow(t.Context(), `
			select exists (select 1 from artifact_version_sources where artifact_id = $1 and number = $2)
		`, artifactID, number).Scan(&record)
		if err != nil || record != row.want {
			t.Errorf("version with markdown %q has live record %t (error %v), want %t", row.markdown, record, err, row.want)
		}
	}
}

func TestASettledSourceReadBackfillsItsRecordBeforeAnswering(t *testing.T) {
	// Not parallel: the document render recorder is process-wide.
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	longID := strings.Repeat("aZ9-", 50)
	markdown := ":::plan_task{#" + longID + " steps=\"implementer\"}\nCheck the shore.\n:::\n\nA regular paragraph.\n"
	seedSettledDocument(t, service, artifactID, markdown)
	version := latestVersionNumber(t, service, artifactID)
	ctx := WithTextSources(t.Context())
	if _, err := service.store.Pool.Exec(ctx, `delete from artifact_version_sources where artifact_id = $1`, artifactID); err != nil {
		t.Fatal(err)
	}
	renders := countRenders(t)
	first, err := service.KeptText(ctx, artifactID, false)
	if err != nil || first.Markdown != markdown || len(first.Sources.TopLevel) != 2 || first.Sources.TopLevel[0].ID != longID {
		t.Fatalf("first read markdown=%q sources=%#v error=%v, want the written typed ID and both ranges", first.Markdown, first.Sources, err)
	}
	var number int
	if err := service.store.Pool.QueryRow(ctx, `select number from artifact_version_sources where artifact_id = $1`, artifactID).Scan(&number); err != nil || number != version {
		t.Fatalf("after the first response, live record version=%d error=%v, want %d", number, err, version)
	}
	if got := len(renders()); got != 1 {
		t.Errorf("first read used %d renders, want 1", got)
	}
	second, err := service.KeptText(ctx, artifactID, false)
	if err != nil || second.Markdown != first.Markdown || second.Token != first.Token || !reflect.DeepEqual(second.Sources, first.Sources) {
		t.Fatalf("second read = %#v (%v), want %#v", second, err, first)
	}
	if got := len(renders()); got != 1 {
		t.Errorf("both reads used %d renders, want 1", got)
	}
}

func TestAnUnloadableAskedTextUsesOnlyProvedSources(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "fallback sources")
	logs, logger := testLogger(slog.LevelWarn)
	deps := testServiceDeps(database)
	deps.Settle, deps.Logger, deps.TestHooks = time.Hour, logger, true
	service := New(deps)
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	const seeded = "Commented words.\n\n:::ask{#ship urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n"
	seedSettledDocument(t, service, artifactID, seeded)
	actor := model.Actor{Kind: "user", ID: "alice"}
	const markID = "fallback-comment"
	anchor, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: markID, By: actor}, "Commented words", nil)
	if err != nil {
		t.Fatal(err)
	}
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		pmdoc.AskOf(tree.Children[1]).SetState(pmdoc.AskStateAnswered)
		return tree
	})
	waitForLandedAppends(t, service, artifactID)
	commitNamedVersion(t, service, artifactID, actor)
	stored := latestVersionMarkdown(t, service, artifactID)
	if !strings.Contains(stored, `state="answered"`) {
		t.Fatalf("the fixture's version did not write the answered state: %q", stored)
	}
	fallbacks, err := service.UnloadDocumentReadsForTest(artifactID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithTextSources(t.Context())
	kept, err := service.KeptText(ctx, artifactID, false)
	if err != nil || kept.Markdown != stored || kept.Sources.WrittenIDsOnly ||
		len(kept.Sources.TopLevel) != 2 || kept.Sources.TopLevel[0].ID != anchor.BlockID ||
		kept.Sources.TopLevel[1].ID != "ship" || len(kept.Sources.Anchors) != 1 ||
		kept.Sources.Anchors[0].Mark.Attrs.ID().Value() != markID {
		t.Fatalf("byte-identical fallback = %#v, error %v, want its version's real blocks and mark", kept, err)
	}
	checkUnproved := func(label string, read func() (AskedText, error), markdown string) {
		t.Helper()
		before := len(logs.String())
		text, err := read()
		if err != nil || text.Markdown != markdown || !text.Sources.WrittenIDsOnly ||
			len(text.Sources.TopLevel) != 0 || len(text.Sources.Anchors) != 0 {
			t.Errorf("%s fallback = %#v, error %v, want only IDs its Markdown writes", label, text, err)
		}
		warnings := 0
		for line := range strings.Lines(logs.String()[before:]) {
			if strings.Contains(line, "level=WARN") && strings.Contains(line, artifactID) {
				warnings++
			}
		}
		if warnings != 1 {
			t.Errorf("%s fallback logged %d warnings naming the artifact, want 1", label, warnings)
		}
	}
	checkUnproved("stripped", func() (AskedText, error) { return service.TextWithAsks(ctx, artifactID, false) }, seeded)
	if _, err := database.Pool.Exec(ctx, `delete from artifact_version_sources where artifact_id = $1`, artifactID); err != nil {
		t.Fatal(err)
	}
	checkUnproved("missing record", func() (AskedText, error) { return service.KeptText(ctx, artifactID, false) }, stored)
	if got := fallbacks(); got != 3 {
		t.Errorf("fallbacks = %d, want 3", got)
	}
}
