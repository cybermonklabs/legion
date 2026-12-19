package deliveryrank_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestEveryRankInputAdvancesItsRevision walks every column of the tables the load reads
// (deliveryrank.WalkRankColumns), then makes the writes that change no rank input through
// Dispatch's own writers: a title, a claim, a comment and a task. Each must move none of the
// load's inputs and advance no revision. A board rank written through the same writer must move
// the inputs and advance one, so the second half can see a revision move.
func TestEveryRankInputAdvancesItsRevision(t *testing.T) {
	t.Run("columns", func(t *testing.T) { deliveryrank.WalkRankColumns(t, storetest.Open(t)) })
	t.Run("statuses", func(t *testing.T) { deliveryrank.WalkStatuses(t, storetest.Open(t)) })
	t.Run("dispatch writers", func(t *testing.T) {
		db := storetest.Open(t)
		handler := serveDispatch(t, db)
		ctx := t.Context()
		created := func(response *httptest.ResponseRecorder) map[string]any {
			t.Helper()
			if response.Code != http.StatusCreated {
				t.Fatalf("create: %d %s", response.Code, response.Body.String())
			}
			var answer map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			return answer
		}
		created(send(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "REV", "name": "Revision"}, false))
		subject := created(send(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "REV", "title": "Subject", "spec": "- [ ] one\n"}, false))
		other := created(send(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "REV", "title": "Other"}, false))
		key, _ := subject["key"].(string)
		document, _ := subject["primary_artifact_id"].(string)
		otherKey, _ := other["key"].(string)
		if key == "" || document == "" || otherKey == "" {
			t.Fatalf("issue fixture: %v %v", subject, other)
		}
		starting := []string{key, otherKey}
		read := func() (deliveryrank.Loaded, map[string]int64) {
			t.Helper()
			tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			return deliveryrank.ReadRankInputs(t, tx, "REV", starting)
		}
		for _, write := range []struct {
			name string
			send func() *httptest.ResponseRecorder
		}{
			{"title", func() *httptest.ResponseRecorder {
				return send(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": "A new title"}, false)
			}},
			{"claim", func() *httptest.ResponseRecorder {
				return send(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim",
					map[string]any{"actor": map[string]any{"kind": "session", "id": "session-0123456789abcdef"}}, true)
			}},
			{"comment", func() *httptest.ResponseRecorder {
				return send(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "A comment."}, false)
			}},
			{"task", func() *httptest.ResponseRecorder {
				return send(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]any{
					"name": "spec.md", "content": "- [x] one\n", "precondition": map[string]any{"document": documentToken(t, handler, document)},
				}, false)
			}},
		} {
			before, beforeRevisions := read()
			if response := write.send(); response.Code >= http.StatusBadRequest {
				t.Fatalf("%s: %d %s", write.name, response.Code, response.Body.String())
			}
			after, afterRevisions := read()
			if !reflect.DeepEqual(before, after) {
				t.Errorf("the %s write through Dispatch's writer moved the load's inputs", write.name)
			}
			if advanced := deliveryrank.AdvancedKeys(beforeRevisions, afterRevisions); len(advanced) != 0 {
				t.Errorf("unrelated write assertion: the %s write through Dispatch's writer advanced the revisions of %v", write.name, advanced)
			}
		}
		// Each write took: a test whose writes were refused or lost would pass the loop above.
		var title string
		var claimed bool
		var tasksDone *int
		var comments int
		if err := db.Pool.QueryRow(ctx, `select title, claimed_by is not null, tasks_done,
			(select count(*) from comments where issue_key = $1) from issues where key = $1`, key).Scan(&title, &claimed, &tasksDone, &comments); err != nil {
			t.Fatal(err)
		}
		if title != "A new title" || !claimed || tasksDone == nil || *tasksDone != 1 || comments != 1 {
			t.Fatalf("the writes did not all take: title %q, claimed %t, tasks done %v, comments %d", title, claimed, tasksDone, comments)
		}
		before, beforeRevisions := read()
		if response := send(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"rank": map[string]any{"after": otherKey}}, false); response.Code != http.StatusOK {
			t.Fatalf("rank: %d %s", response.Code, response.Body.String())
		}
		after, afterRevisions := read()
		if advanced := deliveryrank.AdvancedKeys(beforeRevisions, afterRevisions); reflect.DeepEqual(before, after) || !slices.Equal(advanced, []string{"issue " + key}) {
			t.Fatalf("a board rank write through Dispatch's writer: inputs moved %t, the revisions of %v advanced; want both, the revision of %s alone",
				!reflect.DeepEqual(before, after), advanced, key)
		}
	})
}

// serveDispatch is Dispatch's API on db, as a deployment registers it, for alice and the shared
// agent token.
func serveDispatch(t *testing.T, db *store.Store) http.Handler {
	t.Helper()
	people := peoplestore.NewPgPeopleStore(db.Pool, auth.SingleSigningKey("delivery-rank-tests"), nil)
	if err := people.Record(t.Context(), "alice"); err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: db, Dedicated: storetest.Dedicated(t, db.Pool), Events: broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatal(err)
	}
	deps, err := api.NewDeps(api.DepsInput{
		Store: db, Listen: storetest.ListenerPool(t, db.Pool), Docs: documents, Events: broker, Identity: identity.HeaderIdentity{People: people},
		AgentTokens: tokens, ServerURL: "https://dispatch.example",
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, api.Register(mux, t.Context(), deps).Wait)
	return mux
}

// send serves one JSON request: from the shared agent token when agent, else from alice.
func send(t *testing.T, handler http.Handler, method, target string, body any, agent bool) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	if agent {
		request.Header.Set("Authorization", "Bearer agent-token")
	} else {
		request.Header.Set("X-Dispatch-User", "alice")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// documentToken is the token a document's text read carries, which an upload replacing it names.
func documentToken(t *testing.T, handler http.Handler, document string) string {
	t.Helper()
	response := send(t, handler, http.MethodGet, "/api/v1/artifacts/"+document+"/text", nil, false)
	var read struct {
		Token string `json:"token"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &read) != nil || read.Token == "" {
		t.Fatalf("read the document's token: %d %s", response.Code, response.Body.String())
	}
	return read.Token
}
