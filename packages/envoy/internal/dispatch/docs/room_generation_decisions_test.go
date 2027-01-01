package docs

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
)

func requireSocketEndedAndReloadsNewHistory(t *testing.T, pair processPair, alice *docstest.Peer, what, wantMarkdown, oldMarkdown string) {
	t.Helper()
	requireSocketEndedAndReloads(t, pair.taskA, pair.serverA.URL, pair.artifactID, alice, what, wantMarkdown, oldMarkdown)
}

func requireSocketEndedAndReloads(t *testing.T, service *Service, serverURL, artifactID string, alice *docstest.Peer, what, wantMarkdown, oldMarkdown string) {
	t.Helper()
	awaitCatchUpLane(t, service)
	requireEnds(t, alice, fmt.Sprintf(
		"%s: alice's browser socket stayed open after its history was replaced (old room still resident)", what))
	reconnected := connectPeer(t, serverURL, artifactID, "alice")
	if err := reconnected.WaitForText(peerMarkdown, wantMarkdown, roomWait(t)); err != nil {
		t.Fatalf("%s: reconnected browser did not load new history %q (got %q): %v",
			what, wantMarkdown, peerMarkdown(reconnected), err)
	}
	if got := peerMarkdown(reconnected); strings.Contains(got, oldMarkdown) {
		t.Fatalf("%s: reconnected browser still holds old branch text %q in %q", what, oldMarkdown, got)
	}
}
