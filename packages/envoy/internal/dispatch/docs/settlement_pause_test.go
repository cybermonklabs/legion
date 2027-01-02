//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADocumentTypedInWithoutAPauseGetsAVersionEachMinute(t *testing.T) {
	t.Parallel()
	const between, typedFor = 1500 * time.Millisecond, 65 * time.Second
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	deps := testServiceDeps(database)
	deps.Clock = fake
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	service.compactions.pause(context.Background())
	room := newClassifiedRoomOn(t, service, database, artifactID, identifiedFixture(t, "start\n"))
	service.settle = DefaultSettle
	alice := room.connect(t, "alice")
	block := topBlockIDs(identifiedFixture(t, "start\n"))[0]
	waitForLandedAppends(t, service, artifactID)
	fake.Advance(DefaultSettle)
	before, _, _ := latestDocumentVersion(t, database, artifactID)

	var typing atomic.Bool
	var midway atomic.Int32
	var words []string
	holds := func(word string) bool {
		tree, err := service.liveTree(service.srv.GetDoc(artifactID))
		if err != nil {
			return false
		}
		markdown, _, err := renderTreeWithOffsets(tree)
		return err == nil && strings.Contains(markdown, word)
	}
	service.afterSettleRead = func(settled string) {
		if settled != artifactID || !typing.Load() {
			return
		}
		word := fmt.Sprintf("midway%02d", midway.Add(1))
		fragment := alice.Doc.GetXmlFragment(fragmentName)
		var editErr error
		if _, err := alice.Send(func(txn *crdt.Transaction) { editErr = typeInto(word+" ", block)(txn, fragment) }); err != nil || editErr != nil {
			t.Errorf("type during a settlement: %v, %v", err, editErr)
			return
		}
		if err := testwait.InHelper("the settlement's hook", "the word typed during it to reach the document", func() bool { return holds(word) }); err != nil {
			t.Error(err)
		}
	}

	typing.Store(true)
	for typed := time.Duration(0); typed < typedFor; typed += between {
		word := fmt.Sprintf("word%02d", len(words))
		typeAsPeer(t, alice, typeInto(word+" ", block))
		testwait.Until(t, word+" to reach the document and arm its settlement", func() (string, bool) {
			return word, holds(word) && settlementUnderway(service, artifactID)
		})
		waitForLandedAppends(t, service, artifactID)
		words = append(words, word)
		fake.Advance(between)
	}
	typing.Store(false)
	during, markdown, _ := latestDocumentVersion(t, database, artifactID)
	if during == before {
		t.Fatalf("the document's latest version is still %d after %v of typing with no pause", before, typedFor)
	}
	if !strings.Contains(markdown, words[0]) || strings.Contains(markdown, "midway01") {
		t.Fatalf("the version stored during the typing reads %q, want the text its settlement read: %s and not midway01", markdown, words[0])
	}

	waitForLandedAppends(t, service, artifactID)
	fake.Advance(DefaultSettle)
	_, markdown, _ = latestDocumentVersion(t, database, artifactID)
	for index := range midway.Load() {
		words = append(words, fmt.Sprintf("midway%02d", index+1))
	}
	stored := storedMarkdown(t, database, artifactID)
	for _, word := range words {
		if inVersion, inStore := strings.Count(markdown, word), strings.Count(stored, word); inVersion != 1 || inStore != 1 {
			t.Errorf("%s is %d times in the last version and %d times in the stored document, want once in each", word, inVersion, inStore)
		}
	}
}
