//go:build testhooks

package docs

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/reearth/ygo/crdt"
)

//nolint:paralleltest // countRenders installs documentRenders.
func TestAResidentReadAfterTwoUndrainedCommitsAnswersTheSecond(t *testing.T) {
	const inserted = "The first commit inserted this paragraph."
	const second = "The second commit changed the target."
	prose := residentLead + proseFixture100KiB(t)
	service, id := newResidentReadService(t, prose)
	builds := requireResidentReadCounter(t, service, "ResidentReadBuildsForTest")
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	blockID := residentTargetBlockID(t, peer)
	room := peer.room()
	rendering := service.renderingOf(room)
	if rendering == nil {
		t.Fatal("the resident room has no rendering state")
	}
	firstSeq := rendering.position(room) + 1
	secondSeq := firstSeq + 1
	renders := countRenders(t)
	buildsBefore, rendersBefore := builds(), len(renders())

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
	if seq, pending := rendering.position(room), rendering.log.Pending(); seq != firstSeq || pending != 1 {
		t.Fatalf("after the first read the room is at position %d with %d undrained entries, want position %d and one entry", seq, pending, firstSeq)
	}
	if built, rendered := builds()-buildsBefore, len(renders())-rendersBefore; built != 1 || rendered > 1 {
		t.Errorf("the first commit and four resident reads built %d entries and rendered %d times, want one build and at most one render", built, rendered)
	}

	buildsBefore, rendersBefore = builds(), len(renders())
	secondDone := apply("second", replaceRun(residentTarget, second))
	wantSecond := residentReadOracle(t, strings.Replace(prose, residentTarget, second+"\n\n"+inserted, 1), blockID)
	if seq, pending := rendering.position(room), rendering.log.Pending(); seq != secondSeq || pending != 2 {
		t.Fatalf("before the drain the room is at position %d with %d undrained entries, want position %d and two entries", seq, pending, secondSeq)
	}

	delivered := make(chan uint64, 2)
	drainProceed := make(chan struct{})
	releaseDrain := sync.OnceFunc(func() { close(drainProceed) })
	testcleanup.Add(t, func() { service.commitHooks.afterClassDelivered.Store(nil) })
	testcleanup.Add(t, releaseDrain)
	afterDelivered := func(name string, _ *roomCursor, seq uint64, _ crdt.LoggedUpdate, _ *commitNote) {
		if name != id {
			return
		}
		delivered <- seq
		if seq == firstSeq {
			<-drainProceed
		}
	}
	service.commitHooks.afterClassDelivered.Store(&afterDelivered)

	release()
	if seq := testwait.Receive(t, "the drain to deliver its first entry", delivered); seq != firstSeq {
		t.Fatalf("the drain first delivered position %d, want %d", seq, firstSeq)
	}
	if pending := rendering.log.Pending(); pending != 0 {
		t.Fatalf("the held drain left %d entries in the log, want both entries in its drained slice", pending)
	}
	if rendering.allClassified() {
		t.Fatal("the held drain reports every entry classified before its second delivery")
	}
	testwait.Returns(t, "all four resident APIs to answer before the drain's second delivery", func() {
		wantSecond.check(t, service, id)
	})
	select {
	case seq := <-delivered:
		t.Fatalf("the drain delivered position %d before the middle-of-drain reads finished", seq)
	default:
	}
	if built, rendered := builds()-buildsBefore, len(renders())-rendersBefore; built != 1 || rendered > 1 {
		t.Errorf("the second commit and four middle-of-drain resident reads built %d entries and rendered %d times, want one build and at most one render", built, rendered)
	}

	buildsBefore, rendersBefore = builds(), len(renders())
	releaseDrain()
	for i, done := range []<-chan error{firstDone, secondDone} {
		err := testwait.Receive(t, fmt.Sprintf("update %d to finish applying", i+1), done)
		if err != nil {
			t.Fatalf("update %d did not finish applying successfully: %v", i+1, err)
		}
	}
	if seq := testwait.Receive(t, "the same drain to deliver its second entry", delivered); seq != secondSeq {
		t.Fatalf("the drain next delivered position %d, want %d", seq, secondSeq)
	}
	wantSecond.check(t, service, id)
	if built, rendered := builds()-buildsBefore, len(renders())-rendersBefore; built != 0 || rendered != 0 {
		t.Errorf("finishing the drain and rereading the second state built %d entries and rendered %d times, want neither", built, rendered)
	}
}

//nolint:paralleltest // countRenders installs documentRenders.
func TestConcurrentFirstReadsOfOneVersionShareOneBuild(t *testing.T) {
	const changed = "The edit that all eight readers see."
	prose := residentLead + proseFixture100KiB(t)
	service, id := newResidentReadService(t, prose)
	builds := requireResidentReadCounter(t, service, "ResidentReadBuildsForTest")
	joins := requireResidentReadCounter(t, service, "ResidentReadJoinsForTest")
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	blockID := residentTargetBlockID(t, peer)
	peer.editTree(replaceRun(residentTarget, changed))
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

func requireResidentReadCounter(t *testing.T, service *Service, name string) func() int64 {
	t.Helper()
	read, ok := residentReadCounter(t, service, name)
	if !ok {
		t.Fatalf("missing %s counter on *Service", name)
	}
	return read
}
