package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keptCopies is every copy the stream holds on role's kept lane, in the order the drain walks
// them: from the lane's first sequence on, one NextStoredMessage per copy, which is the read the
// listener's handover makes (cmd/listener/role_keep.go, walkKeptRole). The drain reads the lane
// by stream sequence and not by who wrote it, so a copy Dispatch's outbox kept is read here
// exactly as one the listener kept.
func keptCopies(t *testing.T, client *envoybustest.Client, role string) []contracts.Envelope {
	t.Helper()
	ctx := testwait.Context(t)
	var copies []contracts.Envelope
	for seq := uint64(1); ; {
		stored, err := client.NextStoredMessage(ctx, envoybustest.KeptRoleSubject(role), seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return copies
		}
		if err != nil {
			t.Fatalf("read role %s's kept lane after %d: %v", role, seq, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil {
			t.Fatalf("decode role %s's kept copy at %d: %v", role, stored.Sequence, err)
		}
		copies = append(copies, item)
		seq = stored.Sequence + 1
	}
}

// soleHolder is a role service and a list of sessions with one holder, for a test that resolves a role
// without a NATS server: holder holds every role, and is empty where nobody holds one. Its session is gone
// unless it is running.
type soleHolder struct {
	holder  string
	running bool
}

func liveClaim(holder string) soleHolder { return soleHolder{holder: holder, running: true} }

var unclaimedRoles = soleHolder{}

func (s soleHolder) Holder(context.Context, string) (envoy.RoleHolder, error) {
	if s.holder == "" {
		return envoy.RoleHolder{}, envoy.ErrNoRoleHolder
	}
	return envoy.RoleHolder{SessionID: s.holder}, nil
}

func (s soleHolder) Session(_ context.Context, sessionID string) (envoy.Session, error) {
	if !s.running {
		return envoy.Session{}, envoy.ErrNotFound
	}
	return envoy.Session{SessionID: sessionID, State: envoy.StateLive, LastSeen: roleRigNow().UnixMilli()}, nil
}

// keptRoleEvent seeds an event of its own issue routed to role, for a test publisher with no NATS.
func keptRoleEvent(t *testing.T, key, role string) (*store.Store, *events.Broker, model.Event) {
	t.Helper()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:" + role
	seedIssue(t, database, key, &route)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "0f9c2d2b-6a16-4b2f-9b2a-7c5a1a6d4f10", IssueKey: new(key), Body: "for the role"}},
	})
	return database, broker, event
}

// A role token that nobody holds and no claim can take (roles.Keepable) is skipped as it was before
// the kept lane: the route counts as reached, the batch sends nothing for it, and nothing is kept,
// since a copy kept under such a token waits for a claim that cannot be made and expires unread. An
// issue's route takes two such tokens (model.ParseRoute): one that begins with a hyphen, and one
// longer than a new claim takes. Envoy's role service can have a holder of the second that
// Dispatch's own read does not show, so there the service is asked.
func TestARoleTokenNoClaimCanNameIsSkippedWithNothingKept(t *testing.T) {
	t.Parallel()
	t.Run("a name that no claim takes", func(t *testing.T) {
		t.Parallel()
		database, broker, event := keptRoleEvent(t, "T-1", "-reviewer")
		publisher, served := &recordingPublisher{}, &toldRoles{rest: rolesend.Answer{Outcome: rolesend.Stored}}
		deps := Deps{Store: database, Publisher: publisher, Broker: broker, RoleHolders: unclaimedRoles, Sessions: unclaimedRoles, RoleSender: served}

		holding(t, deps).scan(context.Background(), unfenced{})

		if publishedAt(t, database, event.ID) == nil {
			_, failure, _ := eventState(t, database, event.ID)
			t.Fatalf("the event of a role token no claim can name was not published: publish_error %v", failure)
		}
		if _, _, destinations := eventState(t, database, event.ID); !slices.Contains(destinations, subjectnamestest.RoleTopic("-reviewer")) {
			t.Fatalf("published_destinations %v, want the skipped role route recorded reached", destinations)
		}
		if got, want := topicsOf(publisher.all()), []string{contracts.DispatchIssueSubject("TT", "T-1", event.Type)}; !slices.Equal(got, want) {
			t.Fatalf("the batch published on %q, want %q alone", got, want)
		}
		if asked := served.requests(); len(asked) != 0 {
			t.Fatalf("the role service got %+v, want nothing for a role that no session can hold", asked)
		}
	})
	t.Run("a name longer than a new claim takes", func(t *testing.T) {
		t.Parallel()
		tooLong := strings.Repeat("r", 256)
		database, broker, event := keptRoleEvent(t, "T-1", tooLong)
		served := &toldRoles{rest: rolesend.Answer{Outcome: rolesend.Delivered}}
		deps := Deps{Store: database, Publisher: &recordingPublisher{}, Broker: broker, RoleHolders: unclaimedRoles, Sessions: unclaimedRoles, RoleSender: served}

		holding(t, deps).scan(context.Background(), unfenced{})

		if asked := served.requests(); len(asked) != 1 || asked[0].Role != tooLong {
			t.Fatalf("the role service got %d requests for event %d, want one for the role, whose holder it can know", len(asked), event.ID)
		}
	})
}

// handedNow is the forward a scan that has returned handed the holder, waited for until the test
// binary's deadline (testwait.Receive). The forward's send returns on the stream's acknowledgement
// (roleForward.forward, a request whose reply is the stream's PubAck), and the holder's own
// subscription is handed the same message on its own connection, which can arrive just after
// that acknowledgement on a busy machine. No listener runs in the tests that read it, so nothing
// but the scan's own forward can reach the holder, and the wait proves no more than that the
// scan sent it.
func handedNow(t *testing.T, recv *receiver, what string) contracts.Envelope {
	t.Helper()
	return testwait.Receive(t, what+": the holder takes the forward the scan sent", recv.arrived)
}

// eventIDs is the event id of each envelope, for a failure that reports what a holder received.
func eventIDs(received []contracts.Envelope) []string {
	ids := make([]string, 0, len(received))
	for _, item := range received {
		ids = append(ids, item.EventID)
	}
	return ids
}

// storedMsgIDs is the Nats-Msg-Id of every copy the stream holds on subject, in stream order. A
// forward's id is what collapses the copies of one message sent to one subject into the one the
// holder is delivered (bus.ForwardMsgID), so it says which message a stored copy is a forward of.
func storedMsgIDs(t *testing.T, conn *natsgo.Conn, subject string) []string {
	t.Helper()
	var ids []string
	for _, message := range streamMessages(t, conn) {
		if message.Subject == subject {
			ids = append(ids, message.Header.Get(natsgo.MsgIdHdr))
		}
	}
	return ids
}
