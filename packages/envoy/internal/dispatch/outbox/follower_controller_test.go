package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/roleholder"
)

const (
	followerControllerRole      = "legion-nightshift-controller"
	followerControllerLookalike = "legion-priv-controller"
)

// The explicit role and session addresses reach the controller even though the writer cannot
// reach it as an ordinary follower. Naming a private session or a controller-shaped role that
// the daemon did not report does not grant an exemption.
func TestFollowerControllerNamedAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, address, topic string
	}{
		{"role", "dispatch://role/legion-nightshift-controller", "notifications.role.legion-nightshift-controller"},
		{"session", "dispatch://agent/role-holder", "notifications.agent.role-holder"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database, deps, publisher := followerControllerOutbox(t)
			asker := model.Actor{Kind: "user", ID: "alice"}
			const question = "Which region goes first?"
			askID := seedAsk(t, database, "T-1", asker, question)
			seedFollower(t, database, askID, roleHolder)
			seedFollower(t, database, askID, "visible-follower")
			appendEvent(t, database, deps.Broker, model.Event{
				IssueKey: new("T-1"), Type: "ask.opened", Actor: asker,
				Payload: model.NewAskEventPayload(model.Ask{
					ID: askID, IssueKey: new("T-1"), Author: asker, Question: question, State: "open",
				}, model.ReferenceChanges{}, ""),
			})
			answerAs(t, answerRoute(t, database, deps.Broker), askID, "alice", fmt.Sprintf(
				"East first. [@Controller](%s), [@Worker](dispatch://agent/worker-private), and [@Other](dispatch://role/%s).",
				tc.address, followerControllerLookalike))
			assertFollowerControllerCopies(t, deps, publisher, answeredEvent(t, database, askID),
				"notifications.agent.visible-follower", tc.topic)
		})
	}
}

// Both asks have the same followers. Only the persisted author makes a reply to one of them
// a message addressed to the controller.
func TestFollowerControllerReplyToOwnAsk(t *testing.T) {
	testFollowerControllerReplyToOwnAsk(t, false)
}

func TestFollowerUnresponsiveControllerStillReceivesRepliesToItsAsk(t *testing.T) {
	testFollowerControllerReplyToOwnAsk(t, true)
}

type unresponsiveControllerHolder struct{ heldRoles }

func (r unresponsiveControllerHolder) Holder(context.Context, string) (session.SessionEntry, error) {
	return session.SessionEntry{SelfSubscribed: true, UpdatedAt: r.Now().Add(-10 * time.Minute).UnixMilli()}, nil
}

func testFollowerControllerReplyToOwnAsk(t *testing.T, unresponsive bool) {
	t.Helper()
	t.Parallel()
	database, deps, publisher := followerControllerOutbox(t)
	if unresponsive {
		deps.Sessions = unresponsiveControllerHolder{deps.Sessions.(heldRoles)}
		deps = withTestControllerHolder(deps)
	}
	handler := answerRoute(t, database, deps.Broker)
	ordinary := seedAsk(t, database, "T-1", model.Actor{Kind: "user", ID: "alice"}, "Which region goes first?")
	seedFollower(t, database, ordinary, roleHolder)
	own := seedAsk(t, database, "T-1", model.Actor{
		Kind: "session", ID: roleHolder, Project: new("PRIV"), Proven: true,
	}, "Which region goes first?")
	for _, askID := range []string{ordinary, own} {
		seedFollower(t, database, askID, "visible-follower")
		seedFollower(t, database, askID, "worker-private")
	}

	for _, tc := range []struct {
		name, askID string
		want        []string
	}{
		{"ordinary follow", ordinary, []string{"notifications.agent.visible-follower"}},
		{"controller authored the ask", own, []string{"notifications.agent.visible-follower", "notifications.agent.role-holder"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"ask_id":%q,"body":"East first."}`, tc.askID)
			request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/T-1/comments", strings.NewReader(body))
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusCreated {
				t.Fatalf("reply on ask: status=%d body=%s", response.Code, response.Body.String())
			}
			var eventID int64
			var commentID string
			if err := database.Pool.QueryRow(t.Context(), `
				select id, payload->>'id' from events where type = 'comment.created' and payload->>'ask_id' = $1
			`, tc.askID).Scan(&eventID, &commentID); err != nil {
				t.Fatalf("read the reply event: %v", err)
			}
			assertFollowerControllerCopies(t, deps, publisher, eventID, tc.want...)
			ctx := poolguard.WithTransactionTracking(t.Context())
			held := fallbackCopy{commentID: commentID, eventID: eventID, destination: contracts.LegacyAgentSubject(roleHolder), key: roleHolder, kind: sessionMentions}
			fallbacks, err := loadFallbackEvents(ctx, deps, []fallbackCopy{held})
			if err != nil {
				t.Fatal(err)
			}
			want := fallbackSettles
			if tc.askID == own {
				want = fallbackPublishes
			}
			if got, _, err := decideFallbackCopy(ctx, deps, held, fallbacks[eventID]); err != nil || got != want {
				t.Errorf("fallback decision = (%d, %v), want (%d, nil)", got, err, want)
			}
		})
	}
}

func followerControllerOutbox(t *testing.T) (*store.Store, Deps, *recordingPublisher) {
	t.Helper()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	publisher := &recordingPublisher{}
	deps := withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()})
	deps.ReadControllerRoles = func(context.Context) (map[string][]string, error) {
		return map[string][]string{followerControllerRole: {"PRIV"}}, nil
	}
	deps.WriterJudge = func(_ context.Context, actor model.Actor, issue, artifact *string) func(model.Route) (bool, error) {
		return func(route model.Route) (bool, error) {
			if !actor.SameAs(model.Actor{Kind: "user", ID: "alice"}) || issue == nil || *issue != "T-1" || artifact != nil {
				return false, fmt.Errorf("wrong writer or event owner: %v, %v, %v", actor, issue, artifact)
			}
			switch route {
			case (model.Route{Kind: "session", ID: "visible-follower"}):
				return true, nil
			case (model.Route{Kind: "session", ID: roleHolder}), (model.Route{Kind: "session", ID: "worker-private"}),
				(model.Route{Kind: "role", ID: followerControllerRole}), (model.Route{Kind: "role", ID: followerControllerLookalike}):
				return false, nil
			default:
				return false, fmt.Errorf("unexpected route %v", route)
			}
		}
	}
	return database, withTestControllerHolder(deps), publisher
}

func withTestControllerHolder(deps Deps) Deps {
	deps.ReadControllerHolder = func(ctx context.Context, role string) (string, error) {
		result, err := resolveRole(ctx, deps, role)
		if err != nil || !roleholder.HoldsControllerRole(string(result.HolderState), result.HolderHandedBack) {
			return "", err
		}
		return result.Holder, nil
	}
	return deps
}

func assertFollowerControllerCopies(t *testing.T, deps Deps, publisher *recordingPublisher, eventID int64, want ...string) {
	t.Helper()
	if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	if publishedAt(t, deps.Store, eventID) == nil {
		t.Fatalf("event %d was not marked published", eventID)
	}
	topics := reachTopicsOf(publisher, eventID)
	got := slices.DeleteFunc(topics, func(topic string) bool {
		return !strings.HasPrefix(topic, contracts.AgentTopicPrefix) && !strings.HasPrefix(topic, contracts.RoleTopicPrefix)
	})
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("event %d reached direct topics %v, want %v", eventID, got, want)
	}
}

func TestFollowerControllerReceivesRepliesToItsCommentThread(t *testing.T) {
	t.Parallel()
	db, deps, publisher := followerControllerOutbox(t)
	handler := answerRoute(t, db, deps.Broker)
	controller := model.Actor{Kind: "session", ID: roleHolder, Proven: true}
	person := model.Actor{Kind: "user", ID: "alice"}
	for _, tc := range []struct {
		name   string
		root   model.Actor
		parent model.Actor
		want   []string
	}{
		{"controller owns the thread", controller, person, []string{contracts.LegacyAgentSubject(roleHolder)}},
		{"controller only joined the thread", person, controller, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := seedComment(t, db, "T-1", tc.root, "Which region goes first?", nil)
			parent := seedComment(t, db, "T-1", tc.parent, "One region first.", &root)
			body := fmt.Sprintf(`{"reply_to":%q,"body":"East first."}`, parent)
			request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/T-1/comments", strings.NewReader(body))
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusCreated {
				t.Fatalf("reply in comment thread: status=%d body=%s", response.Code, response.Body.String())
			}
			var reply model.Comment
			if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			var id int64
			if err := db.Pool.QueryRow(t.Context(), `
				select id from events where type = 'comment.created' and payload->>'id' = $1`, reply.ID).Scan(&id); err != nil {
				t.Fatal(err)
			}
			assertFollowerControllerCopies(t, deps, publisher, id, tc.want...)
		})
	}
}
