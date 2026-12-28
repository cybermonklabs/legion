package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestThreeBrowsersAndTheAPIEditOneRoomAtOnce(t *testing.T) {
	t.Parallel()
	seeded := rules(2_000) + "# Heading\n\nbefore\n\nafter\n"
	service, artifactID, serverURL := newPeeredService(t, seeded)
	browsers := make([]crdt.ClientID, 3)
	for index := range browsers {
		browsers[index] = typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
	}
	typed := func() uint64 {
		var total uint64
		for _, browser := range browsers {
			total += peerApplied(service, artifactID, browser)
		}
		return total
	}
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	words := [2]string{"before", "during"}
	edits := 0
	overlapping(t, func() bool {
		before := typed()
		from, to := words[edits%2], words[(edits+1)%2]
		edits++
		if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: from, With: to}}, agent, nil); err != nil {
			t.Fatalf("edit %d through the API: %v", edits, err)
		}
		return typed() > before
	})
	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	if want := words[edits%2]; !strings.Contains(text, want) {
		t.Fatalf("the document after %d API edits beside the browsers = %q, want the last edit's %q", edits, text, want)
	}
}
