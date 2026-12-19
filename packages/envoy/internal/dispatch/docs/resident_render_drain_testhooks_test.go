//go:build testhooks

package docs

import (
	"reflect"
	"strings"
	"sync"
	"testing"

	"fmt"
	"slices"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAResidentReadAfterTwoUndrainedCommitsAnswersTheSecond commits two browser edits while both
// update observers are held before they drain. Each commit's note sets the room's resident
// rendering under the live document's write lock at its own generation, so a read after the first
// commit answers the first and a read after the second answers the second, never serving the older
// commit's rendering at the newer generation.
func TestAResidentReadAfterTwoUndrainedCommitsAnswersTheSecond(t *testing.T) {
	t.Parallel()
	const inserted = "The first commit inserted this paragraph."
	const second = "The second commit changed the target."
	prose := residentLead + proseFixture100KiB(t)
	service, id := newResidentReadService(t, prose)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	blockID := residentTargetBlockID(t, peer)
	room := peer.room()
	if service.renderingOf(room) == nil {
		t.Fatal("the resident room has no rendering state")
	}

	held := make(chan struct{}, 2)
	proceed := make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, release)
	service.beforeObserveUpdate = func(room string) {
		if room != id {
			return
		}
		select {
		case held <- struct{}{}:
		case <-proceed:
			return
		}
		<-proceed
	}
	apply := func(name string, edit func(*pmdoc.Node) *pmdoc.Node) <-chan error {
		t.Helper()
		_, update := peerEdit(t, room, edit)
		done := make(chan error, 1)
		go func() { done <- crdt.ApplyUpdateV1(room, update, "peer") }()
		select {
		case <-held:
		case err := <-done:
			t.Fatalf("%s update returned before its observer was held: %v", name, err)
		case <-testwait.Context(t).Done():
			t.Fatalf("%s update never reached its observer hook by the test's give-up", name)
		}
		return done
	}
	firstDone := apply("first", func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = slices.Insert(tree.Children, 2, &pmdoc.Node{
			Type:     "paragraph",
			Children: []*pmdoc.Node{{Type: "text", Text: inserted}},
		})
		pmdoc.EnsureBlockIDs(tree)
		return tree
	})
	wantFirst := residentReadOracle(t, strings.Replace(prose, residentTarget, residentTarget+"\n\n"+inserted, 1), blockID)
	wantFirst.check(t, service, id)

	secondDone := apply("second", replaceRun(residentTarget, second))
	wantSecond := residentReadOracle(t, strings.Replace(prose, residentTarget, second+"\n\n"+inserted, 1), blockID)
	wantSecond.check(t, service, id)

	release()
	for i, done := range []<-chan error{firstDone, secondDone} {
		err := testwait.Receive(t, fmt.Sprintf("update %d to finish applying", i+1), done)
		if err != nil {
			t.Fatalf("update %d did not finish applying successfully: %v", i+1, err)
		}
	}
	wantSecond.check(t, service, id)
}

// TestConcurrentFirstReadsOfOneVersionShareOneBuild holds the first build after it has taken its
// snapshot and before it installs its entry until all eight readers have started or joined a build.
// All must answer the edited version, from one build and at most one whole render.
func TestConcurrentFirstReadsOfOneVersionShareOneBuild(t *testing.T) {
	// Not parallel: countRenders installs documentRenders.
	const changed = "The edit that all eight readers see."
	prose := residentLead + proseFixture100KiB(t)
	service, id := newResidentReadService(t, prose)
	builds := requireResidentReadCounter(t, service, "ResidentReadBuildsForTest")
	joins := requireResidentReadCounter(t, service, "ResidentReadJoinsForTest")
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	blockID := residentTargetBlockID(t, peer)
	peer.editTree(replaceRun(residentTarget, changed))
	// Wait for the room's cursor to catch up before starting any reads. A read that sees a
	// newer stored head while the append is landing bypasses the resident build.
	waitForLandedAppends(t, service, id)
	want := residentReadOracle(t, strings.Replace(prose, residentTarget, changed, 1), blockID)

	renders := countRenders(t)
	buildsBefore, joinsBefore, rendersBefore := builds(), joins(), len(renders())
	proceed := make(chan struct{})
	unhold := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, unhold)
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	service.OnResidentBuildForTest(func(room string) {
		if room != id {
			return
		}
		<-proceed
	})

	type answer struct {
		method      string
		blocks      []model.ArtifactBlock
		text, token string
		path        model.BlockPath
		err         error
	}
	const readers = 8
	ctx := t.Context()
	start := make(chan struct{})
	answers := make(chan answer, readers)
	for range 2 {
		for _, method := range []string{"Blocks", "TextWithBlocks", "TextWithTokenAndBlocks", "BlockPath"} {
			go func() {
				<-start
				got := answer{method: method}
				switch method {
				case "Blocks":
					got.blocks, got.err = service.Blocks(ctx, id)
				case "TextWithBlocks":
					got.text, got.blocks, got.err = service.TextWithBlocks(ctx, id)
				case "TextWithTokenAndBlocks":
					got.text, got.token, got.blocks, got.err = service.TextWithTokenAndBlocks(ctx, id)
				case "BlockPath":
					got.path, got.err = service.BlockPath(ctx, id, blockID)
				}
				answers <- got
			}()
		}
	}
	close(start)
	testwait.Until(t, "every reader to lead or join the build", func() (int64, bool) {
		entered := builds() - buildsBefore + joins() - joinsBefore
		return entered, entered >= readers
	})
	service.OnResidentBuildForTest(nil)
	unhold()

	for range readers {
		got := testwait.Receive(t, "a concurrent resident read to answer", answers)
		if got.method == "BlockPath" {
			if got.err != nil {
				t.Errorf("%s: %v", got.method, got.err)
				continue
			}
			if !reflect.DeepEqual(got.path, want.path) {
				t.Errorf("BlockPath: got %+v, want %+v", got.path, want.path)
			}
			continue
		}
		want.checkBlock(t, got.method, got.blocks, got.err)
		if got.method != "Blocks" {
			want.checkText(t, got.method, got.text, got.err)
		}
		if got.method == "TextWithTokenAndBlocks" {
			want.checkDocumentToken(t, got.token, got.err)
		}
	}
	if built, rendered := builds()-buildsBefore, len(renders())-rendersBefore; built != 1 || rendered > 1 {
		t.Fatalf("%d concurrent first reads started %d resident builds and %d whole renders, want one build and at most one render", readers, built, rendered)
	}
}

// TestAResidentReadAfterTwoUndrainedCommitsAnswersTheSecond commits two browser edits while both
// update observers are held before they drain. Each commit's note sets the room's resident
// rendering under the live document's write lock at its own generation, so a read after the first
// commit answers the first and a read after the second answers the second, never serving the older
// commit's rendering at the newer generation.
func TestAResidentReadAfterTwoUndrainedCommitsAnswersTheSecond(t *testing.T) {
	t.Parallel()
	const inserted = "The first commit inserted this paragraph."
	const second = "The second commit changed the target."
	prose := residentLead + proseFixture100KiB(t)
	service, id := newResidentReadService(t, prose)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	blockID := residentTargetBlockID(t, peer)
	room := peer.room()
	if service.renderingOf(room) == nil {
		t.Fatal("the resident room has no rendering state")
	}

	held := make(chan struct{}, 2)
	proceed := make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, release)
	service.beforeObserveUpdate = func(room string) {
		if room != id {
			return
		}
		select {
		case held <- struct{}{}:
		case <-proceed:
			return
		}
		<-proceed
	}
	apply := func(name string, edit func(*pmdoc.Node) *pmdoc.Node) <-chan error {
		t.Helper()
		_, update := peerEdit(t, room, edit)
		done := make(chan error, 1)
		go func() { done <- crdt.ApplyUpdateV1(room, update, "peer") }()
		select {
		case <-held:
		case err := <-done:
			t.Fatalf("%s update returned before its observer was held: %v", name, err)
		case <-testwait.Context(t).Done():
			t.Fatalf("%s update never reached its observer hook by the test's give-up", name)
		}
		return done
	}
	firstDone := apply("first", func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = slices.Insert(tree.Children, 2, &pmdoc.Node{
			Type:     "paragraph",
			Children: []*pmdoc.Node{{Type: "text", Text: inserted}},
		})
		pmdoc.EnsureBlockIDs(tree)
		return tree
	})
	wantFirst := residentReadOracle(t, strings.Replace(prose, residentTarget, residentTarget+"\n\n"+inserted, 1), blockID)
	wantFirst.check(t, service, id)

	secondDone := apply("second", replaceRun(residentTarget, second))
	wantSecond := residentReadOracle(t, strings.Replace(prose, residentTarget, second+"\n\n"+inserted, 1), blockID)
	wantSecond.check(t, service, id)

	release()
	for i, done := range []<-chan error{firstDone, secondDone} {
		err := testwait.Receive(t, fmt.Sprintf("update %d to finish applying", i+1), done)
		if err != nil {
			t.Fatalf("update %d did not finish applying successfully: %v", i+1, err)
		}
	}
	wantSecond.check(t, service, id)
}

// A base without the resident cache must compile this test but cannot run its counter wait.
func requireResidentReadCounter(t *testing.T, service *Service, name string) func() int64 {
	t.Helper()
	read, ok := residentReadCounter(t, service, name)
	if !ok {
		t.Fatalf("missing %s counter on *Service", name)
	}
	return read
}
