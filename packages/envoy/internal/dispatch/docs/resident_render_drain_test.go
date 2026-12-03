package docs

import (
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAResidentReadBetweenTwoUpdatesOfOneDrainAnswersTheSecond holds both browser observers
// before they drain, then moves the replica to only the first update. All four reads must
// answer the second commit even while the replica holds a rendering of the first.
func TestAResidentReadBetweenTwoUpdatesOfOneDrainAnswersTheSecond(t *testing.T) {
	const lead = "# Café\n\nDelete this prefix from the target.\n\n"
	const target = "Delete this prefix from the target."
	const inserted = "The first commit inserted this paragraph."
	const second = "The second commit changed the target."
	prose := lead + proseFixture100KiB(t)
	service, id := newResidentReadService(t, prose)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	blockID := residentTargetBlockID(t, peer)
	room := peer.room()
	replica := service.replicaOf(room)
	if replica == nil {
		t.Fatal("the resident room has no replica")
	}
	// Start the replica from the log's base without changing the document or logging an update.
	room.Transact(func(*crdt.Transaction) {})
	replica.observe(id)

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
		case <-time.After(5 * time.Second):
			t.Fatalf("%s update never reached its observer hook", name)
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
	secondDone := apply("second", replaceRun(target, second))

	// Call takeLocked directly to split one drain between commits, which no observer does.
	// The held observers will drain an empty log when released.
	updates := func() []crdt.LoggedUpdate {
		replica.lockForUpdate()
		defer replica.mu.Unlock()
		base, updates := replica.log.Drain()
		if base != nil || len(updates) != 2 {
			t.Fatalf("the held observers left a log with %d base bytes and %d updates, want no base and two updates", len(base), len(updates))
		}
		before := service.renderPaths.observerRendered.Load()
		replica.takeLocked(id, nil, updates[:1])
		if rendered := service.renderPaths.observerRendered.Load() - before; rendered != 1 {
			t.Fatalf("the first update rendered the whole replica %d times, want one rendering with block offsets; otherwise the generation check refuses nothing", rendered)
		}
		return updates
	}()

	want := residentReadOracle(t, strings.Replace(prose, target, second+"\n\n"+inserted, 1), blockID)
	want.check(t, service, id)

	replica.lockForUpdate()
	replica.takeLocked(id, nil, updates[1:])
	replica.mu.Unlock()
	release()
	for i, done := range []<-chan error{firstDone, secondDone} {
		err, ok := testwait.Received(t, done)
		if !ok || err != nil {
			t.Fatalf("update %d did not finish applying successfully: answered=%t, error=%v", i+1, ok, err)
		}
	}
	want.check(t, service, id)
}

// TestConcurrentFirstReadsOfOneVersionShareOneBuild holds the first build inside its render
// until all eight readers have started or joined a build. All must answer the edited version,
// from one build and at most one whole render.
func TestConcurrentFirstReadsOfOneVersionShareOneBuild(t *testing.T) {
	// Not parallel: holds documentRenders, as countRenders does.
	const lead = "# Café\n\nDelete this prefix from the target.\n\n"
	const target = "Delete this prefix from the target."
	const changed = "The edit that all eight readers see."
	prose := lead + proseFixture100KiB(t)
	service, id := newResidentReadService(t, prose)
	builds := requireResidentReadCounter(t, service, "ResidentReadBuildsForTest")
	joins := requireResidentReadCounter(t, service, "ResidentReadJoinsForTest")
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	blockID := residentTargetBlockID(t, peer)
	// A text splice leaves no rendering with block offsets for the first read to reuse.
	peer.editTree(replaceRun(target, changed))
	// Wait for the room's cursor to catch up before starting any reads. A read that sees a
	// newer stored head while the append is landing bypasses the resident build.
	waitForLandedAppends(t, service, id)
	want := residentReadOracle(t, strings.Replace(prose, target, changed, 1), blockID)

	buildsBefore, joinsBefore := builds(), joins()
	record := &renderRecord{}
	if !documentRenders.CompareAndSwap(nil, record) {
		t.Fatal("another test is recording the document's renders already")
	}
	testcleanup.Add(t, func() { documentRenders.Store(nil) })
	record.mu.Lock()
	unhold := sync.OnceFunc(record.mu.Unlock)
	testcleanup.Add(t, unhold)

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
	unhold()

	for range readers {
		got, ok := testwait.Received(t, answers)
		if !ok {
			t.Fatal("a concurrent resident read did not answer")
		}
		if got.err != nil {
			t.Errorf("%s: %v", got.method, got.err)
			continue
		}
		if got.method == "BlockPath" {
			if !reflect.DeepEqual(got.path, want.path) {
				t.Errorf("BlockPath: got %+v, want %+v", got.path, want.path)
			}
			continue
		}
		index := slices.IndexFunc(got.blocks, func(block model.ArtifactBlock) bool { return block.ID == blockID })
		if index < 0 {
			t.Errorf("%s: target block %q missing from %d blocks", got.method, blockID, len(got.blocks))
		} else if block := got.blocks[index]; block.From != want.offset.From || block.To != want.offset.To || block.Token != want.blockToken {
			t.Errorf("%s: target range [%d:%d] and token %q, want [%d:%d] and %q", got.method,
				block.From, block.To, block.Token, want.offset.From, want.offset.To, want.blockToken)
		}
		if got.method != "Blocks" && got.text != want.markdown {
			t.Errorf("%s: got %d bytes, want the expected %d-byte text", got.method, len(got.text), len(want.markdown))
		}
		if got.method == "TextWithTokenAndBlocks" && got.token != want.documentToken {
			t.Errorf("%s: document token %q, want %q", got.method, got.token, want.documentToken)
		}
	}
	if built, rendered := builds()-buildsBefore, len(record.rendered()); built != 1 || rendered > 1 {
		t.Fatalf("%d concurrent first reads started %d resident builds and %d whole renders, want one build and at most one render", readers, built, rendered)
	}
}

// A base without the resident cache must compile this test but cannot run its counter wait.
func requireResidentReadCounter(t *testing.T, service *Service, name string) func() int64 {
	t.Helper()
	method := reflect.ValueOf(service).MethodByName(name)
	if !method.IsValid() {
		t.Fatalf("missing %s counter on *Service", name)
	}
	read, ok := method.Interface().(func() int64)
	if !ok {
		t.Fatalf("%s has type %v, want func() int64", name, method.Type())
	}
	return read
}
