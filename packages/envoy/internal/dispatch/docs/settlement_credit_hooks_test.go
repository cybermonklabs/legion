//go:build testhooks

package docs

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

type dialedBrowser struct {
	peer *docspeer.Peer
	err  error
}

func connectBrowserAsync(serverURL, artifactID, login string) chan dialedBrowser {
	dialed := make(chan dialedBrowser, 1)
	go func() {
		peer, err := docspeer.DialContext(context.Background(), socketURL(serverURL, artifactID),
			http.Header{"X-Dispatch-User": []string{login}}, artifactID, crdt.New())
		dialed <- dialedBrowser{peer: peer, err: err}
	}()
	return dialed
}

func TestABrowserEditAnotherTransactionsObserverReachesFirstIsCreditedExactly(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		seed        string
		edit        func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node
		afterCommit bool
		places      int
	}{
		{
			name:   "a paragraph added before the write forks the room",
			seed:   "# Decision\n\nContext.\n",
			edit:   func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node { return appendBlocks(t, "Bob's paragraph.\n") },
			places: 1,
		},
		{
			name:        "a paragraph added after the write commits",
			seed:        "# Decision\n\nContext.\n",
			edit:        func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node { return appendBlocks(t, "Bob's paragraph.\n") },
			afterCommit: true,
			places:      1,
		},
		{
			name:   "a paragraph deleted",
			seed:   "# Decision\n\nContext.\n\nGone soon.\n",
			edit:   func(*testing.T) func(*pmdoc.Node) *pmdoc.Node { return withoutTopLevelBlock("Gone soon.") },
			places: 1,
		},
		{
			name:   "a heading id the editor derives",
			seed:   "# Decision\n\nContext.\n",
			edit:   func(*testing.T) func(*pmdoc.Node) *pmdoc.Node { return setHeadingID("decision") },
			places: 0,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.seed)
			settleCurrentGeneration(t, service, artifactID)
			bob := model.Actor{Kind: "user", ID: "bob"}
			agent := model.Actor{Kind: "session", ID: "agent"}
			service.addConnection(artifactID, 1, bob)

			var release func()
			hold := func() {
				release = holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, test.edit(t))
			}
			if test.afterCommit {
				service.afterLiveCommit = func(room string) {
					if room == artifactID && release == nil {
						hold()
					}
				}
			} else {
				hold()
			}
			writeThroughLedger(t, service, artifactID, agent, "Agent's paragraph.\n", withSnapshotVersion)
			service.afterLiveCommit = nil
			if release == nil {
				t.Fatal("bob's edit never reached the room, so nothing here is tested")
			}
			credited := countVersionAuthor(t, service.store, artifactID, bob) > 0 || slices.Contains(pendingAuthors(t, service, artifactID), bob)
			if credited != (test.places == 1) {
				t.Fatalf("with bob's own observer held, bob is credited = %t, want %t: the drainer that reached the room's update log first classifies his edit", credited, test.places == 1)
			}
			release()
			waitForLandedAppends(t, service, artifactID)

			listed := countVersionAuthor(t, service.store, artifactID, bob)
			owed := slices.Contains(pendingAuthors(t, service, artifactID), bob)
			if places := listed + map[bool]int{true: 1}[owed]; places != test.places {
				t.Fatalf("bob is listed on %d versions and owed %t, want %d place(s)", listed, owed, test.places)
			}
			if listed := countVersionAuthor(t, service.store, artifactID, agent); listed != 1 {
				t.Fatalf("the agent is listed on %d versions, want the one its write committed", listed)
			}
		})
	}
}
