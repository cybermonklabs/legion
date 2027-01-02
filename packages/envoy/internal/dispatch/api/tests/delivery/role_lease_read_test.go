//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var servedLease = native.RoleLeaseRead{
	Result: native.LeaseResultLease, HolderEpoch: 7, Holder: &native.RoleLeaseHolder{Session: roleHolder, HolderState: native.HolderLive},
}

func readsRolesFrom(t *testing.T, answer func() (native.RoleLeaseRead, error)) *envoy.RoleReader {
	t.Helper()
	caller, err := envoy.NewRoleCaller("test-machine")
	if err != nil {
		t.Fatal(err)
	}
	return envoy.NewRoleReader(caller, apitest.EnvoyRoles(func(role string) (native.RoleLeaseRead, error) {
		if role != servedRole {
			return native.RoleLeaseRead{}, fmt.Errorf("the role service was asked about %q, want %q", role, servedRole)
		}
		return answer()
	}), clock.Real(), slog.New(slog.DiscardHandler))
}

type directoryOver func(sessions *apitest.EnvoySessions, roles *envoy.RoleReader) func(*envoy.Client) envoy.Directory

// servedDirectories are how a Dispatch whose roles go to the role service reaches sessions.
var servedDirectories = map[string]directoryOver{
	"sessions at the listener": func(_ *apitest.EnvoySessions, roles *envoy.RoleReader) func(*envoy.Client) envoy.Directory {
		return func(client *envoy.Client) envoy.Directory { return envoy.HolderClient{Client: client, Holders: roles} }
	},
	"sessions at Envoy's interfaces": func(sessions *apitest.EnvoySessions, roles *envoy.RoleReader) func(*envoy.Client) envoy.Directory {
		return testserver.Direct(sessions, &apitest.EnvoyPublisher{}, roles)
	},
}

// servesNoRole answers as a listener does that the role service has taken the roles from: it knows its
// sessions, as found says, and says of each role that Dispatch has to ask again.
func servesNoRole(found func() (listenerwire.ResolvedSession, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, registry := strings.CutPrefix(r.URL.Path, "/v1/registry/")
		session, err := found()
		switch {
		case !registry || err != nil:
			readUnavailable(w, r)
		case session.State == listenerwire.ResolvedGone:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session"}`))
		default:
			_ = json.NewEncoder(w).Encode(apitest.ReadAsBeforeLiveRow(id, session.Title, session.Capabilities))
		}
	}
}

func TestARolesPostIsJudgedByTheHolderThatTheRoleServiceNames(t *testing.T) {
	t.Parallel()
	forbidden := rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.ForbiddenMode}
	lost := rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	delivered := rolesend.Answer{Outcome: rolesend.Delivered, Holder: roleHolder}
	stopped := func() (listenerwire.ResolvedSession, error) {
		return listenerwire.ResolvedSession{SessionID: roleHolder, State: listenerwire.ResolvedGone}, nil
	}
	takes := func(modes ...string) func() (listenerwire.ResolvedSession, error) {
		return func() (listenerwire.ResolvedSession, error) {
			return listenerwire.ResolvedSession{SessionID: roleHolder, State: listenerwire.ResolvedLive, Title: "Holder", Capabilities: modes}, nil
		}
	}
	unread := func() (listenerwire.ResolvedSession, error) {
		return listenerwire.ResolvedSession{}, &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: io.ErrUnexpectedEOF}
	}
	type try struct {
		holder func() (listenerwire.ResolvedSession, error)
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
		{"the holder lacks the mode", []try{{takes("aside"), forbidden}}, model.DeliveryStateFailed, "session " + roleHolder + " (Holder) does not advertise steer",
			": the session that holds this role does not take this kind of message (`forbidden_mode`). ", roleHolder, 7},
		{"the holder has stopped, so Envoy keeps it", []try{{stopped, rolesend.Answer{Outcome: rolesend.Stored}}}, model.DeliveryStateQueued, "", "", roleHolder, 7},
		{"what the holder takes cannot be read", []try{{unread, delivered}}, model.DeliveryStateSent, "", "", "", 0},
		{"the holder lacks the mode since the answer of a stored post was lost", []try{{takes("steer"), lost}, {takes("aside"), delivered}}, model.DeliveryStateSent, "", "", roleHolder, 7},
	} {
		for way, directory := range servedDirectories {
			for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
				t.Run(way+", "+row.name+", "+kind, func(t *testing.T) {
					t.Parallel()
					var holder atomic.Pointer[func() (listenerwire.ResolvedSession, error)]
					sessions := &apitest.EnvoySessions{Found: func(string) (listenerwire.ResolvedSession, error) { return (*holder.Load())() }}
					roles := readsRolesFrom(t, func() (native.RoleLeaseRead, error) { return servedLease, nil })
					rig := newRoleSendRig(t, func(input *testserver.TestServerOptions) { input.EnvoyDirectory = directory(sessions, roles) })
					rig.reads.set(servesNoRole(func() (listenerwire.ResolvedSession, error) { return (*holder.Load())() }))
					post := rig.seed(t, kind)
					for _, one := range row.tries {
						holder.Store(&one.holder)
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
}

func TestAReplyToARolesPostIsTheHoldersThatTheRoleServiceNames(t *testing.T) {
	t.Parallel()
	const earlierHolder, other = "s-earlier-holder", "s-other"
	live := func(session string) (listenerwire.ResolvedSession, error) {
		return listenerwire.ResolvedSession{SessionID: session, State: listenerwire.ResolvedLive, Capabilities: []string{"steer"}}, nil
	}
	for _, arrival := range []struct {
		name   string
		answer rolesend.Answer
		state  string
	}{
		{"an earlier holder got it", rolesend.Answer{Outcome: rolesend.Delivered, Holder: earlierHolder}, model.DeliveryStateSent},
		{"Envoy keeps it, and names nobody", rolesend.Answer{Outcome: rolesend.Stored, EventID: keptEnvelope}, model.DeliveryStateQueued},
	} {
		for way, directory := range servedDirectories {
			for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
				t.Run(way+", "+arrival.name+", "+kind, func(t *testing.T) {
					t.Parallel()
					var silent atomic.Bool
					roles := readsRolesFrom(t, func() (native.RoleLeaseRead, error) {
						if silent.Load() {
							return native.RoleLeaseRead{}, envoybus.ErrNobodyListens
						}
						return servedLease, nil
					})
					rig := newRoleSendRig(t, func(input *testserver.TestServerOptions) {
						input.EnvoyDirectory = directory(&apitest.EnvoySessions{Found: live}, roles)
					})
					rig.reads.set(servesNoRole(func() (listenerwire.ResolvedSession, error) { return live("") }))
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
}
