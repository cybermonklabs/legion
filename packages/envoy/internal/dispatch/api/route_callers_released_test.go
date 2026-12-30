package api

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus"
)

// TestAReleasedServerAnswersEachTokenOfABrokerAsTheBase sends each mount's request with each kind of broker token to a
// server as a release leaves it. The base served that state without asking the hub or the broker for more, so nothing
// that either leaves out changes an answer. A mount whose own request makes a project private leaves that state, so it
// is not sent.
func TestAReleasedServerAnswersEachTokenOfABrokerAsTheBase(t *testing.T) {
	t.Parallel()
	mounts, requests, want := sharedCallerParts(t)
	mounts = slices.DeleteFunc(slices.Clone(mounts), func(mount callerMount) bool {
		return strings.HasSuffix(mount.pattern, preparedProjectRoute)
	})
	run := &callerRun{want: want, held: map[callerRow]bool{}, failures: map[string][]string{}, counts: map[string]map[string]int{}}
	server := callerServer{public: true, released: true}
	service, iap := newServiceTokenIssuer(t), newCallerIAP(t)
	sent := map[string]bool{}
	t.Run("worlds", func(t *testing.T) {
		for _, group := range []struct {
			name  string
			reads bool
			lanes int
			open  func(*testing.T, callerServer, *serviceTokenIssuer, *callerIAP) *callerWorld
		}{{"reads", true, 1, newCallerReads}, {"writes", false, callerWriteLanes, newCallerWrites}} {
			for lane := range group.lanes {
				dealt := callerPart{server: server, reads: group.reads, lane: lane + 1, lanes: group.lanes}.sends(mounts)
				for _, mount := range dealt {
					sent[mount.name()] = true
				}
				t.Run(fmt.Sprintf("%s, lane %d", group.name, lane+1), func(t *testing.T) {
					t.Parallel()
					world := group.open(t, server, service, iap)
					for _, mount := range dealt {
						t.Run(mount.name(), func(t *testing.T) { run.answers(t, world, mount, requests[mount.name()](t, world, mount)) })
					}
				})
			}
		}
		t.Run("the report of a listener", func(t *testing.T) {
			t.Parallel()
			world := newCallerWrites(t, server, service, iap)
			const session = "ses_caller_listener0001"
			answer, err := listenerSessionAccess(t.Context(), world.database, nil, envoybus.SessionAccessRequest{Session: session,
				Credential: &envoybus.SessionCredential{Person: "alice", Projects: []string{callerOtherProject}, Broker: true, HeldTo: callerOtherProject},
			}, world.served.deps.SessionUses)
			if err != nil || !answer.Allowed || !answer.Settled {
				t.Errorf("the report is answered %+v, %v, want the base's: recorded and allowed", answer, err)
			}
			wantSessionUse(t, world.database, session, callerOtherProject, "broker", "alice", callerOtherProject)
			if uses := ownUsesOf(t, world.database, session); len(uses) != 0 {
				t.Errorf("the report stored evidence that no broker gave: %+v", uses)
			}
		})
	})
	for _, failure := range slices.Sorted(slices.Values(run.failures[passBase])) {
		t.Error(failure)
	}
	held := map[string]bool{}
	for row := range run.held {
		held[row.method+" "+row.pattern] = true
	}
	for _, name := range slices.Sorted(maps.Keys(sent)) {
		if !held[name] {
			t.Errorf("no answer to a broker's token was held to the base's on %s", name)
		}
	}
	if len(sent) == 0 || len(run.counts[passBase]) == 0 {
		t.Error("no mount was sent a broker's token")
	}
	t.Logf("%d answers on %d mounts; by kind: %v", len(run.held), len(sent), run.counts[passBase])
}
