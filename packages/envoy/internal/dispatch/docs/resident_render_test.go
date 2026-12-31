//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/reearth/ygo/crdt"
)

//nolint:paralleltest // countRenders installs documentRenders
func TestAResidentRoomRendersOncePerVersion(t *testing.T) {
	prose := residentLead + proseFixture100KiB(t)

	for _, row := range []struct {
		name string
		read func(*Service, context.Context, string) ([]model.ArtifactBlock, error)
		fill bool
	}{
		{"Blocks", (*Service).Blocks, false},
		{"TextWithBlocks", residentTextBlocks, false},
		{"TextWithTokenAndBlocks", residentTextTokenBlocks, false},
		{"cold cache eviction", (*Service).Blocks, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			markdown := prose
			if row.fill {
				markdown = residentLead
			}
			service, id := newResidentReadService(t, markdown)
			var fill func()
			if row.fill {
				fill = prepareResidentColdCacheFill(t, service, id, markdown)
			}
			original := newRoomPeer(t, service, id, 1, reuseAlice, nil).room()
			builds := residentReadBuildCounter(t, service)
			renders := countRenders(t)
			first, err := row.read(service, t.Context(), id)
			if err != nil || len(first) == 0 {
				t.Fatalf("first resident read: %d blocks, error %v", len(first), err)
			}
			want := first[0]
			first[0].Token = "caller changed this block"
			built := builds()
			if fill != nil {
				fill()
			}
			before := len(renders())
			second, err := row.read(service, t.Context(), id)
			if err != nil || len(second) != len(first) {
				t.Fatalf("second resident read: %d blocks, error %v; want %d blocks", len(second), err, len(first))
			}
			if !reflect.DeepEqual(second[0], want) {
				t.Errorf("first read's block mutation leaked to the second: got %+v, want %+v", second[0], want)
			}
			if service.srv.GetDoc(id) != original {
				t.Error("the second read did not use the original resident room")
			}
			if got := len(renders()) - before; got != 0 {
				t.Errorf("second resident read rendered %d times, want 0", got)
			}
			if got := builds() - built; got != 0 {
				t.Errorf("second resident read built %d resident entries, want 0", got)
			}
		})
	}

	for _, row := range []struct {
		name, replacement string
		change            func(t *testing.T, peer *roomPeer, replacement string) (afterReads func())
		loads             bool
	}{
		{"browser edit", "The browser changed the target.", func(t *testing.T, peer *roomPeer, replacement string) func() {
			peer.editTree(replaceRun(residentTarget, replacement))
			return nil
		}, false},
		{"delete-only browser edit", "this prefix from the target.", func(t *testing.T, peer *roomPeer, _ string) func() {
			before := peer.room().StateVector()
			text := peer.text(residentTarget)
			peer.send(func(tx *crdt.Transaction) { text.Delete(tx, 0, len("Delete ")) })
			if !maps.Equal(peer.room().StateVector(), before) {
				t.Fatal("the delete-only browser edit advanced the room's state vector")
			}
			return nil
		}, false},
		{"agent edit", "The agent changed the target.", func(t *testing.T, peer *roomPeer, replacement string) func() {
			if err := joinedWrite(peer.service, applyOps(peer.service, peer.artifactID, reuseAgent,
				model.EditOp{Op: "replace", Find: residentTarget, With: replacement})); err != nil {
				t.Fatal(err)
			}
			return nil
		}, false},
		{"browser edit before the observer drains", "The observer has not drained this edit.", func(t *testing.T, peer *roomPeer, replacement string) func() {
			return holdPeerEdit(t, peer.service, peer.artifactID, &peer.service.beforeObserveUpdate, replaceRun(residentTarget, replacement))
		}, false},
		{"rolled-back joined agent edit", residentTarget, func(t *testing.T, peer *roomPeer, _ string) func() {
			rollbackResidentEdit(t, peer, residentTarget)
			return nil
		}, false},
		{"reload after failure", "The reloaded room holds the stored edit.", func(t *testing.T, peer *roomPeer, replacement string) func() {
			service, id, oldRoom := peer.service, peer.artifactID, peer.room()
			_, update := peerEdit(t, oldRoom, replaceRun(residentTarget, replacement))
			service.failRoom(id, errors.New("test: force the resident room to reload"))
			if err := service.awaitRoomRecovery(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if service.srv.GetDoc(id) != nil {
				t.Fatal("the failed room was not evicted")
			}
			appendUpdates(t, NewPgVersioned(service.store), id, update)
			reloaded := newRoomPeer(t, service, id, 2, reuseAlice, nil)
			if reloaded.room() == oldRoom {
				t.Fatal("reload reused the failed room")
			}
			return nil
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, id := newResidentReadService(t, prose)
			peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
			tree, err := treeOf(peer.doc)
			if err != nil {
				t.Fatal(err)
			}
			blockID := tree.Children[1].ID()
			if blockID == "" {
				t.Fatal("the target paragraph has no block ID")
			}
			want := residentReadOracle(t, strings.Replace(prose, residentTarget, row.replacement, 1), blockID)
			builds := residentReadBuildCounter(t, service)
			renders := countRenders(t)
			if _, err := service.Blocks(t.Context(), id); err != nil {
				t.Fatalf("read the version before the change: %v", err)
			}
			beforeBuild, beforeRender := builds(), len(renders())
			afterReads := row.change(t, peer, row.replacement)
			if row.loads {
				beforeBuild, beforeRender = builds(), len(renders())
			}
			if afterReads != nil {
				func() {
					defer afterReads()
					want.check(t, service, id)
				}()
			} else {
				waitForLandedAppends(t, service, id)
				want.check(t, service, id)
			}
			built, rendered := builds()-beforeBuild, len(renders())-beforeRender
			if built > 1 || rendered > 1 {
				t.Errorf("change and four resident reads built %d resident entries and rendered %d times, want at most 1 of each", built, rendered)
			}
		})
	}
}

func residentTextBlocks(service *Service, ctx context.Context, id string) ([]model.ArtifactBlock, error) {
	_, blocks, err := service.TextWithBlocks(ctx, id)
	return blocks, err
}

func residentTextTokenBlocks(service *Service, ctx context.Context, id string) ([]model.ArtifactBlock, error) {
	_, _, blocks, err := service.TextWithTokenAndBlocks(ctx, id)
	return blocks, err
}

func residentReadBuildCounter(t *testing.T, service *Service) func() int64 {
	t.Helper()
	const name = "ResidentReadBuildsForTest"
	read, ok := residentReadCounter(t, service, name)
	if !ok {
		t.Errorf("missing %s counter on *Service", name)
		return func() int64 { return 0 }
	}
	return read
}

func residentReadCounter(t *testing.T, service *Service, name string) (func() int64, bool) {
	t.Helper()
	method := reflect.ValueOf(service).MethodByName(name)
	if !method.IsValid() {
		return nil, false
	}
	read, ok := method.Interface().(func() int64)
	if !ok {
		t.Fatalf("%s has type %v, want func() int64", name, method.Type())
	}
	return read, true
}

func prepareResidentColdCacheFill(t *testing.T, service *Service, id, markdown string) func() {
	t.Helper()
	readColdEntry := func(id string) *documentRead {
		t.Helper()
		if service.srv.GetDoc(id) != nil {
			t.Fatalf("%s is resident before its cold read", id)
		}
		if _, err := service.Blocks(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		entry := cacheEntry(t, service, id)
		if entry == nil {
			t.Fatalf("the cold read of %s stored no cache entry", id)
		}
		return entry
	}
	budget := 8 * (readColdEntry(id).weight + 16)
	service.reads = newDocumentReads(budget)
	seed := readColdEntry(id)
	return func() {
		t.Helper()
		if got := service.reads.get(id, seed.stamp, seed.schema); got == nil {
			t.Fatal("the original cold cache entry was gone before filling the cache")
		}
		var fillWeight int64
		for index := range 9 {
			other := createIssueDocument(t, service.store, index+2, markdown)
			seedServiceText(t, service, other, markdown)
			fillWeight += readColdEntry(other).weight
		}
		if fillWeight <= budget || service.reads.get(id, seed.stamp, seed.schema) != nil {
			t.Fatalf("cold reads of other documents weighed %d against budget %d; original cold entry present: %t, want eviction", fillWeight, budget, cacheHas(service, id))
		}
	}
}

func rollbackResidentEdit(t *testing.T, peer *roomPeer, target string) {
	t.Helper()
	ctx := t.Context()
	tx, err := peer.service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := peer.service.Join(ctx, tx)
	defer ledger.Discard()
	outcome, err := peer.service.ApplyOps(joined, peer.artifactID,
		[]model.EditOp{{Op: "replace", Find: target, With: "The reader must not see this rolled-back change."}}, reuseAgent, nil)
	if err != nil || outcome.Applied != 1 || !outcome.Changed {
		t.Fatalf("the edit inside the joined transaction did not change the target: applied=%d, changed=%t, error=%v", outcome.Applied, outcome.Changed, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back the joined edit: %v", err)
	}
}

const (
	residentLead   = "# Café\n\n" + residentTarget + "\n\n"
	residentTarget = "Delete this prefix from the target."
)

func residentTargetBlockID(t *testing.T, peer *roomPeer) string {
	t.Helper()
	tree, err := treeOf(peer.doc)
	if err != nil {
		t.Fatal(err)
	}
	blockID := tree.Children[1].ID()
	if blockID == "" {
		t.Fatal("the target paragraph has no block ID")
	}
	return blockID
}

type residentReadExpected struct {
	markdown, documentToken, blockToken string
	offset                              pmdoc.BlockOffset
	path                                model.BlockPath
}

func residentReadOracle(t *testing.T, markdown, blockID string) residentReadExpected {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatal(err)
	}
	target := tree.Children[1]
	target.Attrs = pmdoc.Attrs{BlockID: pmdoc.Some(blockID)}
	text, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(offsets, func(offset pmdoc.BlockOffset) bool { return offset.ID == blockID })
	if index < 0 {
		t.Fatal("the independent render did not return the target's offsets")
	}
	docToken, err := nodeToken(tree)
	if err != nil {
		t.Fatal(err)
	}
	blockToken, err := nodeToken(target)
	if err != nil {
		t.Fatal(err)
	}
	path, err := pmdoc.BlockPathOf(tree, blockID)
	if err != nil {
		t.Fatal(err)
	}
	return residentReadExpected{text, docToken, blockToken, offsets[index], modelBlockPath(path)}
}

func (want residentReadExpected) checkBlock(t *testing.T, read string, blocks []model.ArtifactBlock, err error) (int, bool) {
	t.Helper()
	if err != nil {
		t.Errorf("%s: %v", read, err)
		return 0, false
	}
	index := slices.IndexFunc(blocks, func(block model.ArtifactBlock) bool { return block.ID == want.offset.ID })
	if index < 0 {
		t.Errorf("%s: target block %q missing from %d blocks", read, want.offset.ID, len(blocks))
		return 0, false
	}
	block := blocks[index]
	if block.From != want.offset.From || block.To != want.offset.To || block.Token != want.blockToken {
		t.Errorf("%s: target range [%d:%d] and token %q, want [%d:%d] and %q", read,
			block.From, block.To, block.Token, want.offset.From, want.offset.To, want.blockToken)
	}
	return index, true
}

func (want residentReadExpected) checkText(t *testing.T, read, text string, err error) {
	t.Helper()
	if err == nil && text != want.markdown {
		t.Errorf("%s: got %d bytes, want the expected %d-byte text", read, len(text), len(want.markdown))
	}
}

func (want residentReadExpected) checkDocumentToken(t *testing.T, token string, err error) {
	t.Helper()
	if err == nil && token != want.documentToken {
		t.Errorf("TextWithTokenAndBlocks: document token %q, want %q", token, want.documentToken)
	}
}

func (want residentReadExpected) check(t *testing.T, service *Service, id string) {
	t.Helper()
	checkBlocks := func(read string, blocks []model.ArtifactBlock, err error) {
		t.Helper()
		if index, ok := want.checkBlock(t, read, blocks, err); ok {
			blocks[index].Token = "caller changed this block"
		}
	}
	ctx := t.Context()
	blocks, err := service.Blocks(ctx, id)
	checkBlocks("Blocks", blocks, err)
	text, blocks, err := service.TextWithBlocks(ctx, id)
	checkBlocks("TextWithBlocks", blocks, err)
	want.checkText(t, "TextWithBlocks", text, err)
	text, token, blocks, err := service.TextWithTokenAndBlocks(ctx, id)
	checkBlocks("TextWithTokenAndBlocks", blocks, err)
	want.checkText(t, "TextWithTokenAndBlocks", text, err)
	want.checkDocumentToken(t, token, err)
	path, err := service.BlockPath(ctx, id, want.offset.ID)
	if err != nil || !reflect.DeepEqual(path, want.path) {
		t.Errorf("BlockPath: got %+v (%v), want %+v", path, err, want.path)
	}
}

//nolint:paralleltest // It installs block schemas for the whole process and records every document render (countRenders).
func TestAfterASchemaInstallTheResidentReadsRenderOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	const markdown = "Lead paragraph.\n\nTarget paragraph.\n\n:::plan_task{#task size=\"30\"}\nWork.\n:::\n"
	service, artifactID := newResidentReadService(t, markdown)
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Blocks(t.Context(), artifactID); err != nil {
		t.Fatalf("read the version before the install: %v", err)
	}
	tree := liveTree(t, service, artifactID)
	blockID := tree.Children[1].ID()
	spelled, err := documentMarkdown(tree)
	if err != nil {
		t.Fatal(err)
	}
	installNow(t, service, sizeSchema(t, false))
	respelled := strings.Replace(markdown, `size="30"`, `size="30m"`, 1)
	if after, err := documentMarkdown(tree); err != nil || after == spelled || after != respelled {
		t.Fatalf("the install renders the document whole as %q (%v), before it %q; want %q", after, err, spelled, respelled)
	}
	want := residentReadOracle(t, respelled, blockID)
	builds := residentReadBuildCounter(t, service)
	renders := countRenders(t)
	before := builds()
	want.check(t, service, artifactID)
	built, rendered := builds()-before, len(renders())
	if built > 1 || rendered > 1 {
		t.Errorf("the four reads after the install built %d resident entries and rendered %d times, want at most 1 of each", built, rendered)
	}
	if service.srv.GetDoc(artifactID) == nil {
		t.Fatal("the reads left no resident room, so they measured a cold read")
	}
	built, rendered = builds(), len(renders())
	want.check(t, service, artifactID)
	if more, again := builds()-built, len(renders())-rendered; more != 0 || again != 0 {
		t.Errorf("the second four reads built %d resident entries and rendered %d times, want none", more, again)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv), and it records the whole process's document renders (countRenders).
func TestAMarginCommitAfterAnInstallChangesNoContentAndRendersNothing(t *testing.T) {
	for _, row := range []struct {
		name  string
		steps []string
	}{
		{"the margin commit comes before the first read", []string{"margin", "read", "margin", "read"}},
		{"the margin commit follows the first read", []string{"read", "margin", "read"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			service, id := newResidentReadService(t, calloutsDocument)
			peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
			waitForLandedAppends(t, service, id)
			installNow(t, service, pmdoctest.CalloutKindCreatableSince(t, 1))
			notes := make(chan []byte, 8)
			service.OnCommitNoteForTest(func(room string, note []byte) {
				if room == id {
					notes <- bytes.Clone(note)
				}
			})
			testcleanup.Add(t, func() { service.OnCommitNoteForTest(nil) })
			renders := countRenders(t)
			read := false
			for index, step := range row.steps {
				switch step {
				case "margin":
					peer.sync()
					marks := peer.doc.GetMap(marksMapName)
					peer.send(func(tx *crdt.Transaction) {
						marks.Set(tx, fmt.Sprintf("c-margin-%d", index), map[string]any{"kind": "comment", "by": "user:alice", "text": "a margin note"})
					})
					note, err := decodeCommitNote(testwait.Receive(t, "the note of the margin commit", notes))
					if err != nil {
						t.Fatal(err)
					}
					if note.ContentChanged {
						t.Errorf("step %d: the margin commit after the install changed content: %+v", index, note)
					}
				case "read":
					read = true
					if markdown, _, err := service.TextWithBlocks(context.Background(), id); err != nil || strings.Count(markdown, calloutKindDefault) != 2 {
						t.Fatalf("step %d: the read answered %q (%v), want the installed schema's spelling", index, markdown, err)
					}
				}
				want := 0
				if read {
					want = 1
				}
				if got := len(renders()); got != want {
					t.Fatalf("after step %d (%s) the unchanged document was rendered whole %d times, want %d: the first read after the install renders it once", index, step, got, want)
				}
			}
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv), and it records the whole process's document renders (countRenders).
func TestAReadThatTookTheEarlierSchemaLeavesTheInstalledSchemasReadingHeld(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	room := newRoomPeer(t, service, id, 1, reuseAlice, nil).room()
	waitForLandedAppends(t, service, id)
	rendering, earlier := service.renderingOf(room), pmdoc.ServedSchema()
	installNow(t, service, pmdoctest.CalloutKindCreatableSince(t, 1))
	renders := countRenders(t)
	read := func(when string) {
		t.Helper()
		if markdown, _, err := service.TextWithBlocks(context.Background(), id); err != nil || strings.Count(markdown, calloutKindDefault) != 2 {
			t.Fatalf("the read %s answered %q (%v), want the installed schema's spelling", when, markdown, err)
		}
	}
	read("before the late one")
	if _, _, err := rendering.residentReadUnder(context.Background(), room, false, earlier); !errors.Is(err, errSchemaMoved) {
		t.Fatalf("the read that took the earlier schema answered %v, want %v", err, errSchemaMoved)
	}
	if schema, held := residentEntrySchema(t, service, room); !held || schema != pmdoc.ServedSchema() {
		t.Errorf("after the late read the room holds a reading = %t under the served schema = %t, want the installed schema's reading held", held, schema == pmdoc.ServedSchema())
	}
	read("after the late one")
	if got := len(renders()); got != 1 {
		t.Errorf("the three reads rendered the unchanged document whole %d times, want once", got)
	}
}

//nolint:paralleltest // It installs block schemas for the whole process and records every document render (countRenders).
func TestAnInstallOfTheServedSchemaKeepsTheResidentRendering(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	const markdown = "Lead paragraph.\n\nTarget paragraph.\n\n:::plan_task{#task size=\"30\"}\nWork.\n:::\n"
	service, artifactID := newResidentReadService(t, markdown)
	installNow(t, service, sizeSchema(t, true))
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	want := residentReadOracle(t, markdown, liveTree(t, service, artifactID).Children[1].ID())
	want.check(t, service, artifactID)
	installNow(t, service, sizeSchema(t, true))
	builds := residentReadBuildCounter(t, service)
	renders := countRenders(t)
	before := builds()
	want.check(t, service, artifactID)
	if built, rendered := builds()-before, len(renders()); built != 0 || rendered != 0 {
		t.Errorf("the four reads after an install of the served schema built %d resident entries and rendered %d times, want none", built, rendered)
	}
}
