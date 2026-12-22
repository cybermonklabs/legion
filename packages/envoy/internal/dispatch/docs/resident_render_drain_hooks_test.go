//go:build testhooks

package docs

import (
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestConcurrentFirstReadsOfOneVersionShareOneBuild holds the first build after it has taken its
// snapshot and before it installs its entry until all eight readers have started or joined a build.
// All must answer the edited version, from one build and at most one whole render.
//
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
