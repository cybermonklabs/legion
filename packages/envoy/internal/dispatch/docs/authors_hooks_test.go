//go:build testhooks

package docs

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A settlement that writes its version and deletes the pending authors it lists, and then fails
// before its own commit, takes nothing out of them: its transaction rolls back, so alice is still
// owed, and it marked no in-flight credit consumed. The next settlement lists her.
func TestASettlementThatAbandonsAfterWritingItsVersionReleasesWhatItRemembered(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, replaceRun("First.", "First, edited."))
	waitForLandedAppends(t, service, artifactID)
	owed := pendingAuthorRows(t, service.store, artifactID)
	if !slices.Equal(owed, []model.Actor{alice}) {
		t.Fatalf("pending authors before the settlement = %+v, want alice", owed)
	}

	injected := false
	service.settleSeams.afterSettleVersionWrite = func(room string) error {
		if room == artifactID && !injected {
			injected = true
			return errors.New("injected failure after the version write")
		}
		return nil
	}
	settleCurrentGeneration(t, service, artifactID)
	if !injected {
		t.Fatal("settlement never reached the window after its version write")
	}

	if after := pendingAuthorRows(t, service.store, artifactID); !slices.Equal(after, owed) {
		t.Errorf("pending authors after an abandoned settlement = %+v, want %+v unchanged", after, owed)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	for seq, record := range state.inflight {
		if record.consumed {
			t.Errorf("in-flight credit %d is consumed after an abandoned settlement, want none", seq)
		}
	}
	state.mu.Unlock()

	service.settleSeams.afterSettleVersionWrite = nil
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, "First, edited.\n\nSecond.\n")
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Contains(authors, alice) {
		t.Fatalf("the settlement's version lists %+v, want alice", authors)
	}
}
