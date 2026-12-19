package docs

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"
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

// A base without the resident cache must compile this test but cannot run its counter wait.
func requireResidentReadCounter(t *testing.T, service *Service, name string) func() int64 {
	t.Helper()
	read, ok := residentReadCounter(t, service, name)
	if !ok {
		t.Fatalf("missing %s counter on *Service", name)
	}
	return read
}
