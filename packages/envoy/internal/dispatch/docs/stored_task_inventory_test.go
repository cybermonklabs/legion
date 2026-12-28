package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestStoredTaskIDsFirstSpellingRevealsOldRefusal(t *testing.T) {
	t.Parallel()
	service, artifactID := editCostCreatedRoom(t, "Intro.\n\nfoo <div>x</div> bar\n\nBody.\n")
	editLiveTree(t, service, artifactID, deleteRun("foo "))
	before := documentText(t, service, artifactID)
	version := latestVersionNumber(t, service, artifactID)
	final := strings.Replace(before, "Body.", "Body mentions plan_task.", 1)
	_, expected := pmdoc.VersionSource(final)
	if !errors.Is(expected, pmdoc.ErrBlockHTML) {
		t.Fatalf("fixture refusal = %v, want block HTML", expected)
	}
	var captured string
	err := joinedWrite(service, func(ctx context.Context) error {
		outcome, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Body.", With: "Body mentions plan_task."}}, editingSession, nil)
		if err != nil {
			return err
		}
		if !outcome.Changed {
			return fmt.Errorf("the fixture edit did not change its paragraph")
		}
		rendered, present := joinedLiveWrite(ctx, artifactID).rendering()
		if !present {
			return fmt.Errorf("the fixture edit retained no final rendering")
		}
		captured = rendered.markdown
		if captured != final {
			return fmt.Errorf("the fixture edit did not retain the exact requested final bytes")
		}
		_, err = service.SnapshotVersion(ctx, artifactID, editingSession)
		return err
	})
	if !errors.Is(err, expected) || !strings.Contains(err.Error(), "read task run starts for document") {
		t.Fatalf("first spelling returned %v, want the stored extraction refusal %v", err, expected)
	}
	if captured != final {
		t.Fatalf("the refused capture described %q, want exact final text %q", captured, final)
	}
	if got := latestVersionNumber(t, service, artifactID); got != version {
		t.Fatalf("refused extraction published version %d, want %d", got, version)
	}
	if got := documentText(t, service, artifactID); got != before {
		t.Fatal("refused extraction published changed live text")
	}
}

func TestStoredTaskIDsFinalStripMatchesStoredSource(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		"Intro.\n\n:::ask{#ask answer=\"plan_task\"}\nWhich?\n:::\n\nTail.\n",
		"Intro.\n\n:::ask{#ask answer=\"Remove me.\"}\nWhich?\n:::\n\n> :::plan_task{#nested}\n> Keep.\n> :::\n\nTail.\n",
	} {
		tree, err := pmdoc.Parse(source)
		if err != nil {
			t.Fatal(err)
		}
		markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
		if err != nil {
			t.Fatal(err)
		}
		rendered := renderedTree{tree: pmdoc.WholeDocument(tree), markdown: markdown, offsets: offsets, layout: layout, schema: pmdoc.CurrentSchemaContext()}
		service := &Service{}
		stripped, err := service.strippedAskBlocks(t.Context(), nil, "", nil, rendered, renderedAskBlocks(rendered.schema, offsets))
		if err != nil || len(stripped) == 0 {
			t.Fatalf("strip inputs: %v %v", stripped, err)
		}
		stored, err := spliceStrippedBlocks(nil, rendered, stripped, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids, err := stored.storedTasks().IDs()
		if err != nil {
			t.Fatal(err)
		}
		blocks, err := pmdoc.VersionSource(stored.markdown)
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, block := range blocks {
			if block.Type == "plan_task" && block.SavedID != "" {
				want = append(want, block.SavedID)
			}
		}
		if !slices.Equal(slices.Collect(ids), want) {
			t.Fatal("strip inventory differs from its exact final source")
		}
		if strings.Contains(stored.markdown, "answer=") {
			t.Fatal("the final stored text kept the stripped answer")
		}
	}
}

func TestStoredTaskIDsQueuedVersionsAndRollback(t *testing.T) {
	t.Parallel()
	service, artifactID := editCostCreatedRoom(t, "Intro.\n\n:::plan_task{#kept}\nKeep.\n:::\n\nTail.\n")
	initial := latestVersionNumber(t, service, artifactID)
	for _, commit := range []bool{false, true} {
		tx, err := service.store.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		ctx, ledger := service.Join(t.Context(), tx)
		defer ledger.Discard()
		before, legacy, err := versions.ReadTaskRunStarts(ctx, tx, artifactID, initial)
		if err != nil || legacy || before["kept"] != initial {
			t.Fatalf("seed starts %v legacy=%t err=%v", before, legacy, err)
		}
		for index, row := range []struct {
			markdown string
			starts   map[string]int
		}{
			{"Intro.\n\n:::plan_task{#kept}\nKeep.\n:::\n\n:::plan_task{#new}\nNew.\n:::\n", map[string]int{"kept": initial, "new": initial + 1}},
			{"No tasks remain.\n", map[string]int{}},
			{":::plan_task{#kept}\nReturn.\n:::\n", map[string]int{"kept": initial + 3}},
		} {
			version, err := ledger.QueueVersion(ctx, artifactID, row.markdown, nil, nil, pmdoc.SchemaVersion())
			if err != nil {
				t.Fatalf("queue %d: %v", index, err)
			}
			pending := ledger.latest[artifactID]
			if version.Number != initial+index+1 || pending.taskRunStarts == nil || !maps.Equal(pending.taskRunStarts, row.starts) {
				t.Fatalf("queued %d starts %v, want %v", version.Number, pending.taskRunStarts, row.starts)
			}
		}
		if commit {
			if err := ledger.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			starts, legacy, err := versions.ReadTaskRunStarts(t.Context(), service.store.Pool, artifactID, initial+3)
			if err != nil || legacy || !maps.Equal(starts, map[string]int{"kept": initial + 3}) {
				t.Fatalf("committed starts %v legacy=%t err=%v", starts, legacy, err)
			}
		} else {
			ledger.Discard()
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := latestVersionNumber(t, service, artifactID); got != initial {
				t.Fatalf("rollback exposed version %d, want %d", got, initial)
			}
		}
		ledger.Discard()
		_ = tx.Rollback(t.Context())
	}
}

func TestStoredTaskIDsDeleteOldRefusalThenOrdinaryEdit(t *testing.T) {
	t.Parallel()
	service, artifactID := editCostCreatedRoom(t, "Intro.\n\nfoo <div>x</div> bar\n\n:::plan_task{#kept}\nKeep.\n:::\n\nBody.\n")
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	requireIndexedEditSeed(t, service, artifactID)
	editLiveTree(t, service, artifactID, deleteRun("foo "))
	htmlBlock := liveTree(t, service, artifactID).Children[1].ID()

	outcome, err := editCostApply(service, artifactID, []model.EditOp{{Op: "delete", Block: htmlBlock}}, nil)
	if err != nil || !outcome.Changed {
		t.Fatalf("delete of old HTML block returned outcome=%+v error=%v", outcome, err)
	}
	work, held := readBlockWork(t, service)
	if !held || len(work.Whole) == 0 {
		t.Fatalf("repair delete block work: held=%t whole=%+v, want existing whole path", held, work.Whole)
	}
	repairedVersion := latestVersionNumber(t, service, artifactID)
	starts, legacy, err := versions.ReadTaskRunStarts(t.Context(), service.store.Pool, artifactID, repairedVersion)
	if err != nil || legacy || !maps.Equal(starts, map[string]int{"kept": 1}) {
		t.Fatalf("repaired version %d starts %v (legacy=%t err=%v), want kept:1", repairedVersion, starts, legacy, err)
	}

	edited := editWorkBlockHolding(t, service, artifactID, "Body.")
	outcome, err = editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Body.", With: "Body after repair."}}, nil)
	if err != nil || !outcome.Changed {
		t.Fatalf("ordinary edit after repair returned outcome=%+v error=%v", outcome, err)
	}
	work, held = readBlockWork(t, service)
	if !held {
		t.Fatal("the service has no block-work recorder")
	}
	editWorkOnlyBlocks(t, "the ordinary edit after repair reads", work.Read, edited)
	if len(work.Whole) != 0 || len(work.Loaded) != 0 {
		t.Fatalf("ordinary edit after repair recorded whole=%+v loaded=%+v, want neither", work.Whole, work.Loaded)
	}
	nextVersion := latestVersionNumber(t, service, artifactID)
	starts, legacy, err = versions.ReadTaskRunStarts(t.Context(), service.store.Pool, artifactID, nextVersion)
	if err != nil || legacy || !maps.Equal(starts, map[string]int{"kept": 1}) {
		t.Fatalf("post-repair ordinary version %d starts %v (legacy=%t err=%v), want kept:1", nextVersion, starts, legacy, err)
	}
}

func TestStoredTaskIDsDocsPayloadAndSharing(t *testing.T) {
	t.Parallel()
	const taskID = "shared-task-identity"
	padding := strings.Repeat("Untouched prose paragraph keeps its own bytes.\n\n", 16)
	service, artifactID := editCostCreatedRoom(t, fmt.Sprintf("Intro.\n\n:::plan_task{#%s}\nKeep.\n:::\n\n%sEditable tail.\n", taskID, padding))
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	requireIndexedEditSeed(t, service, artifactID)

	var added struct {
		Blocks int            `json:"blocks"`
		Bytes  int            `json:"bytes"`
		Parts  map[string]int `json:"parts"`
	}
	if err := json.Unmarshal(service.LayoutAddedBytesForTest(artifactID), &added); err != nil {
		t.Fatalf("decode added bytes: %v", err)
	}
	total := 0
	for _, size := range added.Parts {
		total += size
	}
	if total != added.Bytes || added.Parts["stored task identities"] <= len(taskID) {
		t.Fatalf("task-bearing layout accounting = %+v, want positive stored task identities including payload and matching sum", added)
	}
	currentTasks := func() pmdoc.StoredTaskIDs {
		t.Helper()
		live := service.srv.GetDoc(artifactID)
		room := service.renderingOf(live)
		if live == nil || room == nil {
			t.Fatal("warm room missing rendering")
		}
		var tasks pmdoc.StoredTaskIDs
		live.View(func(*crdt.ApplyView) {
			if room.rendering != nil {
				tasks = room.rendering.layout.StoredTaskIDs()
			}
		})
		return tasks
	}
	beforeTasks := currentTasks()

	outcome, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Editable tail.", With: "Changed tail."}}, nil)
	if err != nil || !outcome.Changed {
		t.Fatalf("warm edit returned outcome=%+v error=%v", outcome, err)
	}
	work, held := readBlockWork(t, service)
	if !held || len(work.Whole) != 0 || len(work.Loaded) != 0 {
		t.Fatalf("warm edit block work: held=%t whole=%+v loaded=%+v, want no whole work", held, work.Whole, work.Loaded)
	}
	afterTasks := currentTasks()
	totalAfter := afterTasks.AddedBytesForTest()
	uniqueAfter := afterTasks.AddedBytesExceptForTest(beforeTasks)
	if shared := totalAfter - uniqueAfter; shared < len(taskID) {
		t.Fatalf("post-edit inventory shared %d bytes (total=%d unique=%d), want untouched task payload shared across edits", shared, totalAfter, uniqueAfter)
	}
	starts, legacy, err := versions.ReadTaskRunStarts(t.Context(), service.store.Pool, artifactID, latestVersionNumber(t, service, artifactID))
	if err != nil || legacy || !maps.Equal(starts, map[string]int{taskID: 1}) {
		t.Fatalf("post-edit starts %v (legacy=%t err=%v), want %s:1", starts, legacy, err, taskID)
	}
}

//nolint:paralleltest // pmdoc.ScanWork counts the whole process.
func TestStoredTaskIDsFinalStripShippedRefusalControls(t *testing.T) {
	makeCode := func() *pmdoc.Node {
		return &pmdoc.Node{
			Type:     "code_block",
			Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("code"), Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Some("&amp;")}},
			Children: []*pmdoc.Node{{Type: "text", Text: "x"}},
		}
	}
	makeAsk := func(answer string) *pmdoc.Node {
		return &pmdoc.Node{
			Type: "ask",
			Attrs: pmdoc.Attrs{
				BlockID: pmdoc.Some("a"),
				Block:   pmdoc.BlockValues{"urgency": "med", "multiple": false, "answer": answer},
			},
			Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Which?"}}}},
		}
	}
	for _, row := range []struct {
		name       string
		tree       *pmdoc.Node
		wantRefuse bool
	}{
		{
			name: "strip removes sole plan_task spelling and suppresses refusal",
			tree: &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{makeAsk("plan_task"), makeCode()}},
		},
		{
			name: "strip keeps separate plan_task spelling and preserves refusal",
			tree: &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
				makeAsk("Remove me."),
				makeCode(),
				{Type: "plan_task", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("kept")}, Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Keep."}}}}},
			}},
			wantRefuse: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			for index := range 32 {
				row.tree.Children = append(row.tree.Children, &pmdoc.Node{
					Type:     "paragraph",
					Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some(fmt.Sprintf("p%d", index))},
					Children: []*pmdoc.Node{{Type: "text", Text: "An untouched paragraph keeps all of its ordinary words in place."}},
				})
			}
			markdown, offsets, layout, err := pmdoc.RenderWithLayout(row.tree)
			if err != nil {
				t.Fatal(err)
			}
			_, preErr := pmdoc.VersionSource(markdown)
			if preErr == nil || !strings.Contains(preErr.Error(), "backslash escape or a character reference") {
				t.Fatalf("pre-strip VersionSource error = %v, want languageDecodes refusal", preErr)
			}
			if _, err := layout.StoredTaskIDs().IDs(); fmt.Sprint(err) != fmt.Sprint(preErr) {
				t.Fatalf("pre-strip retained error = %v, want %v", err, preErr)
			}
			rendered := renderedTree{tree: pmdoc.WholeDocument(row.tree), markdown: markdown, offsets: offsets, layout: layout, schema: pmdoc.CurrentSchemaContext()}
			service := &Service{}
			stripped, err := service.strippedAskBlocks(t.Context(), nil, "", nil, rendered, renderedAskBlocks(rendered.schema, offsets))
			if err != nil || len(stripped) != 1 {
				t.Fatalf("strippedAskBlocks = %v (%v), want block 0 stripped", stripped, err)
			}
			scanned := pmdoc.ScanWork()
			stored, err := spliceStrippedBlocks(nil, rendered, stripped, nil)
			scanned = pmdoc.ScanWork() - scanned
			if err != nil {
				t.Fatal(err)
			}
			if stored.layout == nil || strings.Contains(stored.markdown, "answer=") {
				t.Fatalf("expected successful strip splice without answer attribute, layout=%v markdown=%q", stored.layout != nil, stored.markdown)
			}
			if scanned >= uint64(len(stored.markdown)) {
				t.Errorf("successful strip scanned %d bytes for a %d-byte document; want less than one whole stored parse", scanned, len(stored.markdown))
			}
			t.Logf("shipped-refusal strip scanned %d bytes beside %d stored bytes", scanned, len(stored.markdown))
			ids, gotErr := stored.storedTasks().IDs()
			_, postErr := pmdoc.VersionSource(stored.markdown)
			if row.wantRefuse {
				if fmt.Sprint(gotErr) != fmt.Sprint(postErr) || postErr == nil {
					t.Fatalf("post-strip error = %v, want exact VersionSource refusal %v", gotErr, postErr)
				}
				return
			}
			if strings.Contains(stored.markdown, "plan_task") {
				t.Fatalf("post-strip markdown unexpectedly retains plan_task: %q", stored.markdown)
			}
			if gotErr != nil || len(slices.Collect(ids)) != 0 {
				t.Fatalf("gate-absent post-strip returned err=%v, want suppressed refusal and empty IDs", gotErr)
			}
		})
	}
}

func TestStoredTaskIDsFinalStripCustomServerEnumNULChangesOutcome(t *testing.T) {
	// Not parallel: swaps process-wide pmdoc schema and reads pmdoc.ScanWork.
	t.Setenv("PMDOC_TEST_SWAPS_THE_BLOCK_SCHEMA", "1")
	original := installedSchema(t)
	testcleanup.Add(t, func() {
		if err := pmdoc.Install(original); err != nil {
			t.Errorf("restore block schema: %v", err)
		}
	})
	modified := installedSchema(t)
	foundAsk := false
	for index := range modified.Types {
		if modified.Types[index].Name != "ask" {
			continue
		}
		modified.Types[index].Attributes = append(slices.Clone(modified.Types[index].Attributes), pmdoc.BlockAttribute{
			Name: "transient",
			BlockAttributeSchema: pmdoc.BlockAttributeSchema{
				Kind:           pmdoc.BlockAttributeEnum,
				Choices:        []string{"\x00"},
				Server:         true,
				Since:          1,
				CreatableSince: 1,
			},
		})
		foundAsk = true
	}
	if !foundAsk {
		t.Fatal("installed schema declares no ask block")
	}
	if err := pmdoc.Install(modified); err != nil {
		t.Fatalf("install custom server-enum schema: %v", err)
	}

	ask := &pmdoc.Node{
		Type: "ask",
		Attrs: pmdoc.Attrs{
			BlockID: pmdoc.Some("a"),
			Block:   pmdoc.BlockValues{"urgency": "med", "multiple": false, "transient": "\x00"},
		},
		Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Which?"}}}},
	}
	task := &pmdoc.Node{
		Type:     "plan_task",
		Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("t")},
		Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Keep."}}}},
	}
	children := []*pmdoc.Node{ask, task}
	for index := range 32 {
		children = append(children, &pmdoc.Node{
			Type:     "paragraph",
			Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some(fmt.Sprintf("p%d", index))},
			Children: []*pmdoc.Node{{Type: "text", Text: "An untouched paragraph keeps all of its ordinary words in place."}},
		})
	}
	tree := &pmdoc.Node{Type: "doc", Children: children}
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatalf("render raw tree with NUL enum: %v", err)
	}
	if _, preErr := pmdoc.VersionSource(markdown); !errors.Is(preErr, pmdoc.ErrSchema) {
		t.Fatalf("pre-strip VersionSource error = %v, want schema enum refusal after NUL replacement", preErr)
	}
	if _, retainedErr := layout.StoredTaskIDs().IDs(); !errors.Is(retainedErr, pmdoc.ErrSchema) {
		t.Fatalf("pre-strip retained error = %v, want schema refusal", retainedErr)
	}

	strippedAsk := *ask
	strippedAsk.Attrs = attributesOf(ask).Attrs
	if !withoutStoredAskAttributes(pmdoc.CurrentSchemaContext())(&strippedAsk) {
		t.Fatal("withoutStoredAskAttributes did not strip custom server attribute")
	}
	rendered := renderedTree{tree: pmdoc.WholeDocument(tree), markdown: markdown, offsets: offsets, layout: layout}
	scanned := pmdoc.ScanWork()
	stored, err := spliceStrippedBlocks(nil, rendered, map[int]*pmdoc.Node{0: &strippedAsk}, nil)
	scanned = pmdoc.ScanWork() - scanned
	if err != nil {
		t.Fatalf("spliceStrippedBlocks: %v", err)
	}
	if stored.layout == nil || strings.Contains(stored.markdown, "transient=") {
		t.Fatalf("expected successful strip splice without transient attribute, layout=%v markdown=%q", stored.layout != nil, stored.markdown)
	}
	blocks, postErr := pmdoc.VersionSource(stored.markdown)
	if postErr != nil {
		t.Fatalf("post-strip VersionSource error = %v, want admitted document", postErr)
	}
	var want []string
	for _, block := range blocks {
		if block.Type == "plan_task" && block.SavedID != "" {
			want = append(want, block.SavedID)
		}
	}
	ids, gotErr := stored.storedTasks().IDs()
	if gotErr != nil {
		t.Fatalf("post-strip retained error = %v, want admitted task t", gotErr)
	}
	gotIDs := slices.Collect(ids)
	if !slices.Equal(gotIDs, want) || !slices.Equal(want, []string{"t"}) {
		t.Fatalf("post-strip retained IDs=%v, want %v", gotIDs, want)
	}
	if scanned >= uint64(len(stored.markdown)) {
		t.Errorf("successful custom-enum strip scanned %d bytes for a %d-byte document; want less than one whole stored parse", scanned, len(stored.markdown))
	}
	t.Logf("custom server-enum NUL strip scanned %d bytes beside %d stored bytes", scanned, len(stored.markdown))
}

func TestStoredTaskIDsColdWholeBatchCarriesInventory(t *testing.T) {
	t.Parallel()
	for _, cold := range []bool{false, true} {
		t.Run(fmt.Sprintf("cold=%t", cold), func(t *testing.T) {
			service, artifactID := editCostCreatedRoom(t, ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n")
			if cold {
				closeDocumentRoom(t, service, artifactID)
			} else if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
				t.Fatal(err)
			}
			var snapshot VersionResult
			err := joinedWrite(service, func(ctx context.Context) error {
				outcome, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Review the change.", With: "Review both changes."}}, editCostActor, nil)
				if err != nil {
					return err
				}
				if !outcome.Changed {
					return fmt.Errorf("the single-task edit did not change its text")
				}
				write := joinedLiveWrite(ctx, artifactID)
				rendered, present := write.rendering()
				if !present {
					return fmt.Errorf("the operation retained no final rendering")
				}
				if cold && (!write.cold || rendered.layout != nil) {
					return fmt.Errorf("cold fixture used cold=%t layout=%t, want the layoutless whole-batch path", write.cold, rendered.layout != nil)
				}
				ids, err := rendered.storedTasks().IDs()
				if err != nil {
					return fmt.Errorf("read the operation's retained task inventory: %w", err)
				}
				if got := slices.Collect(ids); !slices.Equal(got, []string{"review"}) {
					return fmt.Errorf("operation retained IDs %v, want review", got)
				}
				snapshot, err = service.SnapshotVersion(ctx, artifactID, editCostActor)
				return err
			})
			if err != nil {
				t.Fatalf("single-task edit and snapshot: %v", err)
			}
			if !snapshot.Wrote || snapshot.Version.Number != 2 {
				t.Fatalf("single-task snapshot = %+v, want newly written version 2", snapshot)
			}
			starts, legacy, err := versions.ReadTaskRunStarts(t.Context(), service.store.Pool, artifactID, snapshot.Version.Number)
			if err != nil || legacy || !maps.Equal(starts, map[string]int{"review": 1}) {
				t.Fatalf("snapshot starts=%v legacy=%t error=%v, want review:1", starts, legacy, err)
			}
			var stored string
			if err := service.store.Pool.QueryRow(t.Context(), `select `+versions.TextOf("v")+` from artifact_versions v where v.artifact_id = $1 and v.number = $2`, artifactID, snapshot.Version.Number).Scan(&stored); err != nil {
				t.Fatalf("read exact snapshot text: %v", err)
			}
			if stored != ":::plan_task{#review steps=\"tester\"}\nReview both changes.\n:::\n" {
				t.Fatalf("snapshot stored %q, want the exact edited plan", stored)
			}
		})
	}
}

func TestStoredTaskIDsIdenticalUploadUsesItsWholeRendering(t *testing.T) {
	t.Parallel()
	const source = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	service, artifactID := editCostCreatedRoom(t, source)
	err := joinedWrite(service, func(ctx context.Context) error {
		written, err := WriteDocumentText(ctx, service, artifactID, source, editCostActor, nil, false, nil)
		if err != nil {
			return err
		}
		if written.Markdown != source || written.Version.Number != 2 {
			return fmt.Errorf("identical upload stored version %d text %q, want version 2 of the original bytes", written.Version.Number, written.Markdown)
		}
		starts := ledgerFrom(ctx).latest[artifactID].taskRunStarts
		if !maps.Equal(starts, map[string]int{"review": 1}) {
			return fmt.Errorf("identical upload queued starts %v, want review:1", starts)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("identical whole upload: %v", err)
	}
	starts, legacy, err := versions.ReadTaskRunStarts(t.Context(), service.store.Pool, artifactID, 2)
	if err != nil || legacy || !maps.Equal(starts, map[string]int{"review": 1}) {
		t.Fatalf("identical upload starts=%v legacy=%t error=%v, want review:1", starts, legacy, err)
	}
}

func TestStoredTaskIDsWrittenQueueRequiresMatchedInventory(t *testing.T) {
	t.Parallel()
	const source = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	service, artifactID := editCostCreatedRoom(t, source)
	tx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	ctx, ledger := service.Join(t.Context(), tx)
	defer ledger.Discard()
	if _, err := ledger.queueWrittenVersion(ctx, artifactID, source, nil, nil, pmdoc.SchemaVersion()); !errors.Is(err, ErrDocSchema) {
		t.Fatalf("queue without a transaction-owned rendering returned %v, want missing-rendering refusal", err)
	}
	stored, err := service.ReplaceText(ctx, artifactID, source, editCostActor, nil)
	if err != nil {
		t.Fatalf("establish the identical upload's whole rendering: %v", err)
	}
	if _, err := ledger.queueWrittenVersion(ctx, artifactID, stored.Markdown+"\nDifferent text.\n", nil, nil, pmdoc.SchemaVersion()); !errors.Is(err, ErrDocSchema) {
		t.Fatalf("queue of unmatched bytes returned %v, want mismatched-rendering refusal", err)
	}
	if len(ledger.latest) != 0 {
		t.Fatalf("missing or mismatched rendering queued versions: %+v", ledger.latest)
	}
}

func TestStoredTaskIDsFinalStripRepairedRefusalRevealsUnaffectedHolder(t *testing.T) {
	// Not parallel: swaps process-wide schema and reads pmdoc.ScanWork.
	t.Setenv("PMDOC_TEST_SWAPS_THE_BLOCK_SCHEMA", "1")
	original := installedSchema(t)
	testcleanup.Add(t, func() {
		if err := pmdoc.Install(original); err != nil {
			t.Errorf("restore block schema: %v", err)
		}
	})
	modified := installedSchema(t)
	for index := range modified.Types {
		if modified.Types[index].Name == "ask" {
			modified.Types[index].Attributes = append(slices.Clone(modified.Types[index].Attributes), pmdoc.BlockAttribute{Name: "transient", BlockAttributeSchema: pmdoc.BlockAttributeSchema{Kind: pmdoc.BlockAttributeEnum, Choices: []string{"\x00"}, Server: true, Since: 1, CreatableSince: 1}})
		}
	}
	if err := pmdoc.Install(modified); err != nil {
		t.Fatal(err)
	}
	ask := &pmdoc.Node{Type: "ask", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("a"), Block: pmdoc.BlockValues{"urgency": "med", "multiple": false, "transient": "\x00"}}, Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Which?"}}}}}
	code := &pmdoc.Node{Type: "code_block", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("code"), Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Some("&amp;")}}, Children: []*pmdoc.Node{{Type: "text", Text: "x"}}}
	task := &pmdoc.Node{Type: "plan_task", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("kept")}, Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Keep."}}}}}
	tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{ask, code, task}}
	for index := range 32 {
		tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(fmt.Sprintf("p%d", index))}, Children: []*pmdoc.Node{{Type: "text", Text: "An untouched paragraph keeps all of its ordinary words in place."}}})
	}
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	_, preErr := pmdoc.VersionSource(markdown)
	if !errors.Is(preErr, pmdoc.ErrSchema) || !strings.Contains(preErr.Error(), `attribute "transient"`) {
		t.Fatalf("pre-strip error=%v, want the removable server-enum refusal", preErr)
	}
	stripped := *ask
	stripped.Attrs = attributesOf(ask).Attrs
	if !withoutStoredAskAttributes(pmdoc.CurrentSchemaContext())(&stripped) {
		t.Fatal("the server attribute was not stripped")
	}
	rendered := renderedTree{tree: pmdoc.WholeDocument(tree), markdown: markdown, offsets: offsets, layout: layout}
	scanned := pmdoc.ScanWork()
	stored, err := spliceStrippedBlocks(nil, rendered, map[int]*pmdoc.Node{0: &stripped}, nil)
	scanned = pmdoc.ScanWork() - scanned
	if err != nil || stored.layout == nil {
		t.Fatalf("attribute strip error=%v, layout present=%t", err, stored.layout != nil)
	}
	if scanned >= uint64(len(stored.markdown)) {
		t.Fatalf("successful strip scanned %d of %d bytes", scanned, len(stored.markdown))
	}
	_, postErr := pmdoc.VersionSource(stored.markdown)
	_, gotErr := stored.storedTasks().IDs()
	if postErr == nil || !strings.Contains(postErr.Error(), "backslash escape or a character reference") || fmt.Sprint(gotErr) != fmt.Sprint(postErr) {
		t.Fatalf("post-strip retained error=%v, exact VersionSource=%v; want the unaffected code holder's refusal", gotErr, postErr)
	}
	if _, err := layout.StoredTaskIDs().IDs(); fmt.Sprint(err) != fmt.Sprint(preErr) {
		t.Fatalf("strip mutated predecessor error=%v, want %v", err, preErr)
	}
}
