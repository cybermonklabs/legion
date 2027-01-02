//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestARolesPostIsJudgedByTheHolderThatTheRoleServiceNames(t *testing.T) {
	t.Parallel()
	forbidden := rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.ForbiddenMode}
	lost := rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	delivered := rolesend.Answer{Outcome: rolesend.Delivered, Holder: roleHolder}
	type try struct {
		takes  []string
		unread bool
		answer rolesend.Answer
	}
	for _, row := range []struct {
		name           string
		tries          []try
		state, failure string
		told           string
		held           string
		epoch          int64
	}{
		{"the holder lacks the mode", []try{{takes: []string{"aside"}, answer: forbidden}}, model.DeliveryStateFailed, "session " + roleHolder + " (Holder) does not advertise steer",
			": the session that holds this role does not take this kind of message (`forbidden_mode`). ", roleHolder, 7},
		{"what the holder takes cannot be read", []try{{unread: true, answer: delivered}}, model.DeliveryStateSent, "", "", "", 0},
		{"the holder lacks the mode since the answer of a stored post was lost", []try{{takes: []string{"steer"}, answer: lost}, {takes: []string{"aside"}, answer: delivered}}, model.DeliveryStateSent, "", "", roleHolder, 7},
	} {
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(row.name+", "+kind, func(t *testing.T) {
				t.Parallel()
				stand := envoytest.New(t)
				stand.HoldAt(servedRole, roleHolder, 7)
				var unread atomic.Bool
				stand.Before(func(_ context.Context, call envoytest.Call) error {
					if unread.Load() && call.LooksUp(roleHolder) {
						return envoytest.Unavailable("no answer")
					}
					return nil
				})
				rig := newRoleSendRig(t, func(input *testserver.TestServerOptions) {
					input.EnvoyDirectory = stand.Directory(nil, stand.Roles(nil))
				})
				post := rig.seed(t, kind)
				for _, one := range row.tries {
					stand.Set(envoytest.Live(roleHolder, "Holder", one.takes...))
					unread.Store(one.unread)
					rig.sender.tell(one.answer)
					requireRelayed(t, rig.server, post.ID)
					if sends := len(rig.sender.requests()); sends != 1 {
						t.Fatalf("the relay made %d sends in one try, want one", sends)
					}
				}
				if got := attemptOfPost(t, rig.database, post, 1); got.state != row.state || got.failure != row.failure {
					t.Errorf("the attempt is %s with the failure %q, want %s with %q", got.state, got.failure, row.state, row.failure)
				}
				told := strings.Join(apitest.UndeliveredComments(t, rig.database), "\n")
				if (told == "") != (row.told == "") || !strings.Contains(told, row.told) || strings.Contains(told, roleHolder) || strings.Contains(told, "Holder") {
					t.Errorf("the undelivered comments are %q, want %q (empty for none), and neither the holder's id nor its title", told, row.told)
				}
				var held string
				var epoch int64
				if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(holder_at_send, ''), coalesce(holder_epoch_at_send, 0) from delivery_intents where post_id = $1`, post.ID).Scan(&held, &epoch); err != nil {
					t.Fatalf("read who held the role at the send: %v", err)
				}
				if held != row.held || epoch != row.epoch {
					t.Errorf("the intent says that %q held the role under the epoch %d, want %q under %d (empty for not known)", held, epoch, row.held, row.epoch)
				}
			})
		}
	}
}

func TestAReplyToARolesPostIsTheHoldersThatTheRoleServiceNames(t *testing.T) {
	t.Parallel()
	const earlierHolder, other = "s-earlier-holder", "s-other"
	for _, arrival := range []struct {
		name   string
		answer rolesend.Answer
		state  string
	}{
		{"an earlier holder got it", rolesend.Answer{Outcome: rolesend.Delivered, Holder: earlierHolder}, model.DeliveryStateSent},
		{"Envoy keeps it, and names nobody", rolesend.Answer{Outcome: rolesend.Stored, EventID: keptEnvelope}, model.DeliveryStateQueued},
	} {
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(arrival.name+", "+kind, func(t *testing.T) {
				t.Parallel()
				var silent atomic.Bool
				stand := envoytest.New(t)
				stand.Anyone(func(session string) envoytest.Session { return envoytest.Live(session, "", "steer") })
				stand.HoldAt(servedRole, roleHolder, 7)
				stand.Before(func(_ context.Context, call envoytest.Call) error {
					if silent.Load() && call.Ask == envoytest.AskRole {
						return envoytest.Unavailable("no responders")
					}
					return nil
				})
				rig := newRoleSendRig(t, func(input *testserver.TestServerOptions) {
					input.EnvoyDirectory = stand.Directory(nil, stand.Roles(nil))
				})
				post := rig.seed(t, kind)
				rig.sender.tell(arrival.answer)
				requireRelayed(t, rig.server, post.ID)
				if got := attemptOfPost(t, rig.database, post, 1); got.state != arrival.state || got.session == roleHolder {
					t.Fatalf("the attempt is %+v, want it %s and not naming the holder, whose reply then needs no read", got, arrival.state)
				}
				reply := func(session string) *httptest.ResponseRecorder {
					return apitest.BearerRequest(t, rig.handler, http.MethodPost, "/api/v1/"+kind+"s/"+post.ID+"/reply", map[string]any{
						"attempt": 1, "body": "Done.", "actor": map[string]any{"kind": "session", "id": session},
					})
				}

				silent.Store(true)
				if got := reply(roleHolder); got.Code != http.StatusServiceUnavailable || apitest.ResponseCode(t, got) != "ENVOY_UNAVAILABLE" {
					t.Errorf("the holder's reply while the role service does not answer: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", got.Code, got.Body.String())
				}
				silent.Store(false)
				apitest.ReplyRefused(t, "the reply of a live session that does not hold the role", reply(other))
				if got := reply(roleHolder); got.Code != http.StatusCreated {
					t.Errorf("the live holder's reply: status=%d body=%s, want 201", got.Code, got.Body.String())
				}
			})
		}
	}
}
