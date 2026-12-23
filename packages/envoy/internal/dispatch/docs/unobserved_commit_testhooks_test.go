//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A version's capture reads the room at an exact commit position and then drains the room's log
// (captureLiveTextAndAuthors, readPoint). When that drain is the first to meet a commit ygo logged
// unobserved, it marks the instance and fails the room (classifyDrained) after the state was read,
// and that state holds the commit, which no store will. The capture then versions the stored
// document, as it does for an instance marked before its read: the version holds the store's text
// and not the commit's.
//
// The test holds the update observer of a browser's commit before it drains (beforeObserveUpdate),
// so the commit is in the room's state and still in its log. It wraps the room's classifier, as
// TestARoomFailsAndRecoversWhenItsLogHoldsAnUnobservedCommit does, so the entry of that commit
// reaches classifyDrained with Unobserved set, but only from a drain that starts after a read point
// was read (beforeReadPointDrain): an observer's drain that met the entry first hands it over as it
// is, and the test fails as testing nothing. It then names a version (NamedVersion), whose capture
// is that read, and reads the version it wrote.
//
// Control: captureLiveTextAndAuthors without its check of the mark after readPoint versions the
// state the read took. The test then fails at the assertion that the version holds no text of the
// unobserved commit.
func TestAVersionWhoseReadFirstDrainsAnUnobservedCommitHoldsTheStoresText(t *testing.T) {
	t.Parallel()
	const storedText, unobservedText = "A paragraph the store holds.", "A paragraph no observer saw."
	ctx := t.Context()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, storedText+"\n")
	settleCurrentGeneration(t, service, artifactID)
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	rendering := service.renderingOf(live)
	if rendering == nil {
		t.Fatal("the resident room holds no rendering state its load made")
	}

	// The browser's commit's update observer waits here, before it drains the room's log.
	held := make(chan struct{})
	proceed := make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, release)
	var holding atomic.Bool
	holding.Store(true)
	service.beforeObserveUpdate = func(room string) {
		if room == artifactID && holding.CompareAndSwap(true, false) {
			close(held)
			<-proceed
		}
	}
	// draining is set once a read point has been read and its drain is about to run.
	var draining, marked atomic.Bool
	rendering.deliver.Lock()
	classify := rendering.classify
	rendering.classify = func(logged crdt.LoggedUpdate, seq uint64, changed bool, asks map[string]struct{}) (bool, bool, bool) {
		if draining.Load() && bytes.Contains(logged.Update, []byte(unobservedText)) && marked.CompareAndSwap(false, true) {
			logged.Unobserved = true
		}
		return classify(logged, seq, changed, asks)
	}
	rendering.deliver.Unlock()

	_, update := peerEdit(t, live, appendBlocks(t, unobservedText+"\n"))
	applied := commitAsPeer(live, update)
	testwait.Receive(t, "the browser's commit to reach its update observer", held)
	service.OnReadPointDrainForTest(func(room string) {
		if room == artifactID {
			draining.Store(true)
		}
	})
	testcleanup.Add(t, func() { service.OnReadPointDrainForTest(nil) })
	var result VersionResult
	if err := joinedWrite(service, func(ctx context.Context) error {
		var err error
		result, err = service.NamedVersion(ctx, artifactID, "Named while the room held an unobserved commit", model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatalf("name a version: %v", err)
	}
	if !marked.Load() {
		t.Fatal("no drain that started after a read point delivered the browser's commit, so this tests nothing")
	}

	var markdown string
	if err := service.store.Pool.QueryRow(ctx, `
		select markdown from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, result.Version.Number).Scan(&markdown); err != nil {
		t.Fatalf("read version %d: %v", result.Version.Number, err)
	}
	if strings.Contains(markdown, unobservedText) {
		t.Errorf("version %d holds %q, a commit no store holds: %q", result.Version.Number, unobservedText, markdown)
	}
	if !strings.Contains(markdown, storedText) {
		t.Errorf("version %d is %q, want the store's text, %q", result.Version.Number, markdown, storedText)
	}
	release()
	if err := testwait.Receive(t, "the browser's commit to finish applying", applied); err != nil {
		t.Fatalf("apply the browser's commit: %v", err)
	}
}
