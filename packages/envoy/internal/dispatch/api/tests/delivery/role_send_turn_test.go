//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
)

// atListener is rig's Dispatch after DISPATCH_ROLE_DELIVERY has gone to listener, with the listener at url.
func (rig *roleSendRig) atListener(t *testing.T, url string) *api.ServerForTest {
	t.Helper()
	deps := *api.ServerDepsForTest(rig.server)
	deps.Envoy = envoy.New(url, envoy.WithTimeout(apitest.PastAnyRun), envoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, url)))
	deps.RoleSender = nil
	return testserver.DirectServer(deps)
}

// stopDuringASend relays post at the role service, and stops Dispatch while the send is on its way.
func (rig *roleSendRig) stopDuringASend(t *testing.T, post listenerwire.DispatchPost) {
	t.Helper()
	running, stop := context.WithCancel(t.Context())
	defer stop()
	rig.sender.tell(rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored})
	rig.sender.during = func(rolesend.Request) { stop() }
	defer func() { rig.sender.during = nil }()
	intent := testserver.IntentOfPost(t, rig.database, post.ID)
	if _, err := api.ServerBackgroundForTest(rig.server).RelayIntent(running, intent, nil, model.Fence{}); err == nil {
		t.Fatal("the relay that stopped during its send recorded an answer, want none")
	}
	if sends := len(rig.sender.requests()); sends != 1 {
		t.Fatalf("the relay made %d sends before it stopped, want 1", sends)
	}
}

func TestATurnToTheListenerJudgesNoReadThatTheRoleServiceOverruled(t *testing.T) {
	t.Parallel()
	const left, next = "s-role-holder", "s-role-next"
	t.Run("a send whose answer was lost", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name           string
			read           http.HandlerFunc
			listenerBefore bool
		}{
			{name: "after a read that failed", read: readFails},
			{name: "after a read that found nobody", read: nobodyHolds},
			{name: "after a try of the listener that found nobody to send to", read: readFails, listenerBefore: true},
		} {
			for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
				t.Run(row.name+", "+kind, func(t *testing.T) {
					t.Parallel()
					rig, keeps := newRoleSendRig(t), newPostRig(t)
					post := rig.seed(t, kind)
					if row.listenerBefore {
						rig.reads.set(readGetsNoAnswer)
						requireRelayed(t, rig.atListener(t, rig.reads.url), post.ID)
						if intent := testserver.IntentOfPost(t, rig.database, post.ID); intent.AttemptCount != 1 || intent.State != model.IntentPending {
							t.Fatalf("after the listener's try the intent is %+v, want it pending with one try", intent)
						}
					}
					rig.reads.set(row.read)
					rig.stopDuringASend(t, post)

					keeps.database = rig.database
					keeps.during = func() { keeps.endKept(t, post, false) }
					requireRelayed(t, rig.atListener(t, keeps.listener), post.ID)
					comments := apitest.UndeliveredComments(t, rig.database)
					if len(comments) != 1 || !strings.Contains(comments[0], "Dispatch does not know whether the "+kind) || !strings.Contains(comments[0], rolesend.MayHaveArrivedAdvice) {
						t.Errorf("the undelivered comments are\n%q, want one that says that Dispatch does not know", comments)
					}
				})
			}
		}
	})

	t.Run("a message that waits for another holder", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name  string
			read  http.HandlerFunc
			after readAsBeforeSession
		}{
			{"the first one lacks its mode", holds(left, "aside"), readAsBeforeSession{title: "Holder", capabilities: []string{"aside"}}},
			{"the first one is gone", holdsNoLonger(left), readAsBeforeSession{registry: readAsBeforeGone}},
		} {
			for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
				t.Run(row.name+", "+kind, func(t *testing.T) {
					t.Parallel()
					rig := newRoleSendRig(t)
					post := rig.seed(t, kind)
					rig.reads.set(row.read)
					rig.sender.tell(rolesend.Answer{Outcome: rolesend.Unavailable})
					requireRelayed(t, rig.server, post.ID)
					if got := attemptOfPost(t, rig.database, post, 1); got != (recordedAttempt{state: "pending"}) {
						t.Errorf("the attempt that waits is %+v, want it to name no session and no failed read", got)
					}

					listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
						left: row.after, next: {title: "Next", capabilities: []string{"steer"}},
					}, map[string]string{servedRole: next})
					requireRelayed(t, rig.atListener(t, listener.url), post.ID)
					if got := attemptOfPost(t, rig.database, post, 1); got.state != model.DeliveryStateSent || got.session != next {
						t.Errorf("the attempt is %+v, want it sent to %s, which holds the role now", got, next)
					}
					if failure := core.DerefForTest(testserver.IntentOfPost(t, rig.database, post.ID).LastError); failure != "" {
						t.Errorf("the intent keeps the error %q, want none", failure)
					}
				})
			}
		}
	})
}
