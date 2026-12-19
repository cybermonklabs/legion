package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The reviewer of PRIV-1, a private project's role, and the live session that holds it.
const (
	privateReviewer    = "legion-priv-priv-1-reviewer"
	privateHeldSession = "priv-held-session"
	restrictedWriter   = "carol@example.com"
)

// privateAgentListener is a stand-in Envoy listener whose registry holds priv-held-session, live
// and holding the reviewer of PRIV-1, and no other session: the read a session route's judgment
// makes of the session's roles (SessionIncludingStopped).
func privateAgentListener(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+privateHeldSession {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session","state":"gone"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id": privateHeldSession, "title": "reviewer of PRIV-1", "machine_id": "m1", "host": "m1",
			"capabilities": []string{"aside", "btw", "steer"}, "topics": []string{}, "roles": []string{privateReviewer},
			"last_seen": time.Now().UnixMilli(), "state": "live",
		})
	}))
	testcleanup.Add(t, server.Close)
	return server.URL
}

// reachJudgment is the judgment cmd/dispatch hands the outbox (api.Background.WriterReaches), of a
// Dispatch API server of its own on database and broker whose listener is listenerURL.
func reachJudgment(t *testing.T, database *store.Store, broker *events.Broker, listenerURL string) func(context.Context, model.Actor, *string, *string, model.Route) (bool, error) {
	t.Helper()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatalf("parse agent token: %v", err)
	}
	accountToken := filepath.Join(t.TempDir(), "envoy-account-token")
	if err := os.WriteFile(accountToken, []byte("dispatch-account-token"), 0o600); err != nil {
		t.Fatalf("write the listener account token: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	apiDeps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: identity.HeaderIdentity{People: people},
		AgentTokens: tokens, ServerURL: "https://dispatch.example", Docs: documents, Events: broker,
		EnvoyURL: listenerURL, EnvoyAccountTokenFile: accountToken,
	})
	if err != nil {
		t.Fatalf("API dependencies: %v", err)
	}
	background := api.Register(http.NewServeMux(), t.Context(), apiDeps)
	t.Cleanup(background.Wait)
	return background.WriterReaches
}

// seedPrivateProject makes PRIV, a private project bob owns, beside the issue's project TT, and
// lists carol, a restricted member, on TT alone: she sees TT and not PRIV.
func seedPrivateProject(t *testing.T, database *store.Store, broker *events.Broker) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('PRIV', 'Private', 'alice')`); err != nil {
		t.Fatalf("create PRIV: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into people (email, member_kind) values ('bob', 'full'), ($1, 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`, restrictedWriter); err != nil {
		t.Fatalf("seed bob and carol: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, broker, "PRIV", "bob", by); err != nil {
		t.Fatalf("give PRIV to bob: %v", err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, broker, "PRIV", model.ProjectPrivate, by); err != nil {
		t.Fatalf("make PRIV private: %v", err)
	}
	if _, _, err := access.AddPrincipal(ctx, tx, broker, "TT", access.PrincipalPerson, restrictedWriter, by); err != nil {
		t.Fatalf("list carol on TT: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}
}

// The outbox sends an event's copy through the issue's route and an ask's follower only where the
// event's writer may reach that route, judged when it publishes by the API server's own rule
// (Deps.WriterReaches, which cmd/dispatch passes as api.Background.WriterReaches). T-1 is routed
// to the reviewer of PRIV-1, a role of a private project bob owns, and priv-held-session, the live
// session that holds that role, follows an ask of T-1. Carol, a restricted member listed on T-1's
// project alone, and bob each reply in the ask's thread; the outbox publishes both replies. Carol's
// reply goes to neither the role's topic nor the session's; bob's, the control, goes to both. With
// the judgment taken out of the send (eventDestinations' copyReach), carol's reply reaches both.
func TestThePublishedCopiesOfAWritersEventGoToNoRouteTheWriterMayNotReach(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:" + privateReviewer
	seedIssue(t, database, "T-1", &route)
	seedPrivateProject(t, database, broker)
	askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, "Which region goes first?")
	seedFollower(t, database, askID, privateHeldSession)
	judgment := reachJudgment(t, database, broker, privateAgentListener(t))
	reply := func(writer string) int64 {
		t.Helper()
		commentID := fmt.Sprintf("00000000-0000-4000-8000-%012d", len(writer))
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "comment.created", Notify: true, Actor: model.Actor{Kind: "user", ID: writer},
			Payload: map[string]any{"id": commentID, "ask_id": askID, "body": writer + "'s words."},
		}).ID
	}
	carols, bobs := reply(restrictedWriter), reply("bob")
	publisher := &recordingPublisher{}
	stop := runDeps(t, withHeldRoles(Deps{
		Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener, WriterReaches: judgment,
	}))
	defer stop()
	waitFor(t, "both replies' publication", func() bool {
		return publishedAt(t, database, carols) != nil && publishedAt(t, database, bobs) != nil
	})
	topicsOfEvent := func(eventID int64) []string {
		var topics []string
		for _, item := range publisher.all() {
			var published struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal([]byte(item.Payload), &published); err == nil && published.ID == eventID {
				topics = append(topics, item.Topic)
			}
		}
		return topics
	}
	roleTopic, sessionTopic := "notifications.role."+privateReviewer, "notifications.agent."+privateHeldSession
	if topics := topicsOfEvent(bobs); !slices.Contains(topics, roleTopic) || !slices.Contains(topics, sessionTopic) {
		t.Fatalf("bob's reply went to %v, want %s and %s among them", topics, roleTopic, sessionTopic)
	}
	if topics := topicsOfEvent(carols); slices.ContainsFunc(topics, func(topic string) bool {
		return topic == roleTopic || topic == sessionTopic || strings.HasSuffix(topic, privateHeldSession)
	}) {
		t.Fatalf("carol's reply went to %v, want neither %s nor %s", topics, roleTopic, sessionTopic)
	}
}
