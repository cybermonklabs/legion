package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	addTourSteps("writing-check-counts", writingCheckCountsTourSteps)
	addTourSteps("writing-check", func() []tourStep {
		return []tourStep{{
			Method: http.MethodGet, Pattern: "/writing-check", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{As: tourPerson("alice")}
			},
		}}
	})
}

func writingCheckCountsTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/writing-check/counts", Status: http.StatusOK,
		Setup: func(*testing.T, *routeTour) tourRequest {
			return tourRequest{As: tourPerson("alice")}
		},
	}}
}

func cleanCountDecisions(t *testing.T, r *recordsRig) {
	t.Helper()
	awaitBackgroundWrites(t, r.srv)
	if _, err := r.database.Pool.Exec(t.Context(), `delete from writing_check_events`); err != nil {
		t.Fatal(err)
	}
}
func insertCountDecision(t *testing.T, r *recordsRig, person, outcome string, at time.Time) {
	t.Helper()
	if err := r.database.InsertWritingCheckEvent(t.Context(), store.WritingCheckEvent{Route: "/api/v1/asks/{id}/rewrites", Method: http.MethodPost, ActorKind: "user", ActorID: person, Outcome: outcome, Reader: person, Project: "WRD", At: at}); err != nil {
		t.Fatal(err)
	}
}

func TestTheWritingCheckCountsAndStateRoutes(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	cleanCountDecisions(t, r)
	first := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	insertCountDecision(t, r, "alice", store.WritingCheckRewriteRequested, first)
	insertCountDecision(t, r, "alice", store.WritingCheckExemptPerson, first)
	if err := r.database.RecordDefineUse(t.Context(), r.database.Pool, store.DefineUse{DefinitionID: "counts-define", Person: "alice", Project: "WRD", Words: []string{"store"}, At: first.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		response := dispatchRequest(t, r.handler, http.MethodGet, version+"/writing-check/counts?first=2026-12-10&last=2026-12-12", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("counts: %d %s", response.Code, response.Body.String())
		}
		got := decodeBody[store.WritingCheckCounts](t, response)
		if got.First != "2026-12-10" || got.Last != "2026-12-12" || len(got.Days) != 3 || got.Days[0].Total != 2 || got.Days[1].Total != 0 || got.Days[0].Outcomes[store.WritingCheckRewriteRequested] != 1 || got.Days[0].Routes["POST /api/v1/asks/{id}/rewrites"] != 2 {
			t.Errorf("days = %+v", got)
		}
		if len(got.Items) != 1 || got.Items[0].RewriteUses != 1 || got.Items[0].DefineUses != 1 || got.Items[0].Texts != 0 {
			t.Errorf("metric rows = %+v", got.Items)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		if len(raw) != 7 {
			t.Errorf("response fields = %v", raw)
		}
		var items []map[string]any
		if err := json.Unmarshal(raw["items"], &items); err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"day", "project", "person", "word_questions", "texts", "texts_unread", "asks_answered", "asks_replied_before_answer", "rewrite_uses", "define_uses"} {
			if _, ok := items[0][field]; !ok {
				t.Errorf("missing metric field %s", field)
			}
		}
		if len(items[0]) != 10 {
			t.Errorf("unexpected metric fields: %+v", items[0])
		}
		defaults := dispatchRequest(t, r.handler, http.MethodGet, version+"/writing-check/counts", nil, "alice")
		if defaults.Code != http.StatusOK {
			t.Fatalf("defaults: %d %s", defaults.Code, defaults.Body.String())
		}
		counted := decodeBody[store.WritingCheckCounts](t, defaults)
		if counted.First != "2026-11-29" || counted.Last != "2026-12-12" || len(counted.Days) != 14 || counted.Limit != 50 || counted.Offset != 0 {
			t.Errorf("default range/page = %+v", counted)
		}
		state := dispatchRequest(t, r.handler, http.MethodGet, version+"/writing-check", nil, "alice")
		if state.Code != http.StatusOK || !strings.Contains(state.Body.String(), `"refuses":false`) {
			t.Errorf("state: %d %s", state.Code, state.Body.String())
		}
	}
}

func TestTheWritingCheckCountsRefuseADayOlderThanTheDecisionsTheyRead(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, query := range []string{"first=2025-12-12&last=2026-12-12", "first=2026-12-13&last=2026-12-13"} {
			answer := dispatchRequest(t, r.handler, http.MethodGet, version+"/writing-check/counts?"+query, nil, "alice")
			if answer.Code != http.StatusOK {
				t.Errorf("allowed ?%s: %d %s", query, answer.Code, answer.Body.String())
			}
		}
		for _, query := range []string{"first=2025-12-11&last=2026-12-12", "first=2026-12-12&last=2027-12-13", "first=2026-12-12&last=2026-12-11", "first=yesterday", "last=2026-02-30", "first=2026-12-10T00:00:00Z"} {
			answer := dispatchRequest(t, r.handler, http.MethodGet, version+"/writing-check/counts?"+query, nil, "alice")
			if answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), `"code":"INVALID_QUERY"`) {
				t.Errorf("invalid ?%s: %d %s", query, answer.Code, answer.Body.String())
			}
		}
		for query, code := range map[string]string{"limit=0": "INVALID_LIMIT", "limit=201": "INVALID_LIMIT", "limit=none": "INVALID_LIMIT", "offset=-1": "INVALID_OFFSET", "offset=none": "INVALID_OFFSET"} {
			answer := dispatchRequest(t, r.handler, http.MethodGet, version+"/writing-check/counts?"+query, nil, "alice")
			if answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), `"code":"`+code+`"`) {
				t.Errorf("page ?%s: %d %s", query, answer.Code, answer.Body.String())
			}
		}
	}
}

func TestTheWritingCheckCountsPageTheirRows(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	cleanCountDecisions(t, r)
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for _, person := range []string{"carol", "alice", "bob"} {
		insertCountDecision(t, r, person, store.WritingCheckRewriteRequested, at)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		var whole []store.WritingCheckDay
		for _, offset := range []string{"0", "1", "2", "3", "99"} {
			answer := dispatchRequest(t, r.handler, http.MethodGet, version+"/writing-check/counts?first=2026-12-10&last=2026-12-12&limit=1&offset="+offset, nil, "alice")
			if answer.Code != http.StatusOK {
				t.Fatalf("page: %d %s", answer.Code, answer.Body.String())
			}
			got := decodeBody[store.WritingCheckCounts](t, answer)
			if got.Total != 3 || got.Limit != 1 || len(got.Days) != 3 {
				t.Errorf("page %s = %+v", offset, got)
			}
			if whole == nil {
				whole = got.Days
			} else if !reflect.DeepEqual(whole, got.Days) {
				t.Errorf("page %s changed whole Days", offset)
			}
			want := map[string]string{"0": "alice", "1": "bob", "2": "carol"}[offset]
			if want == "" {
				if len(got.Items) != 0 {
					t.Errorf("past-end page = %+v", got.Items)
				}
			} else if len(got.Items) != 1 || got.Items[0].Person != want || got.Items[0].RewriteUses != 1 {
				t.Errorf("page %s items = %+v", offset, got.Items)
			}
		}
	}
}

func TestTheWritingCheckCountsAnswerNoCallerWhoCannotReadEveryProject(t *testing.T) {
	t.Parallel()
	const (
		bob   = "bob@example.com"
		carol = "carol@example.com"
	)
	r := newRecordsRig(t)
	createInteractionIssue(t, r.handler, "OTH", "Other counts project", "Other paragraph.\n")
	seedMember(t, r.database, r.srv.deps, bob, "full", "")
	seedMember(t, r.database, r.srv.deps, carol, "restricted", "WRD")
	writer := mintPersonalToken(t, r.handler, "alice", "counts writer", []string{model.ScopePerson})
	reader := mintPersonalToken(t, r.handler, "alice", "counts reader", []string{model.ScopeRead})
	for _, version := range []string{"/api/v1", "/api/v2"} {
		target := version + "/writing-check/counts?first=2026-12-10&last=2026-12-12"
		for _, who := range []string{"alice", bob} {
			if answer := dispatchRequest(t, r.handler, http.MethodGet, target, nil, who); answer.Code != http.StatusOK {
				t.Errorf("public %s: %d %s", who, answer.Code, answer.Body.String())
			}
		}
		for _, token := range []string{"agent-token", writer.Token, reader.Token} {
			if answer := agentRequest(t, r.handler, http.MethodGet, target, nil, token); answer.Code != http.StatusOK {
				t.Errorf("public bearer: %d %s", answer.Code, answer.Body.String())
			}
		}
		if answer := dispatchRequest(t, r.handler, http.MethodGet, target, nil, carol); answer.Code != http.StatusNotFound || !strings.Contains(answer.Body.String(), writingCheckCountsUnreadable) {
			t.Errorf("restricted public reader: %d %s", answer.Code, answer.Body.String())
		}
		for _, answer := range []*httptest.ResponseRecorder{personPageRequest(t, r.handler, target, ""), agentRequest(t, r.handler, http.MethodGet, target, nil, "invalid-token")} {
			if answer.Code != http.StatusUnauthorized {
				t.Errorf("unauthenticated: %d %s", answer.Code, answer.Body.String())
			}
		}
	}
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, r.database, "make the other counts project private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, r.srv.deps.Events, "OTH", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, r.srv.deps.Events, "OTH", model.ProjectPrivate, by)
		return err
	})
	if err := r.database.RecordDefineUse(t.Context(), r.database.Pool, store.DefineUse{DefinitionID: "private-count", Person: "alice", Project: "OTH", Words: []string{"private fixture word"}, At: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	// If any count runs before refusal, its read queues behind these table locks.
	locked, err := r.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Rollback(context.Background())
	if _, err := locked.Exec(t.Context(), `lock table word_questions,writing_check_events in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		target := version + "/writing-check/counts?first=2026-12-10&last=2026-12-12"
		for _, credential := range []struct{ login, token string }{
			{login: bob}, {login: carol}, {token: "agent-token"}, {token: writer.Token}, {token: reader.Token},
		} {
			response := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				if credential.token != "" {
					response <- agentRequest(t, r.handler, http.MethodGet, target, nil, credential.token)
				} else {
					response <- dispatchRequest(t, r.handler, http.MethodGet, target, nil, credential.login)
				}
			}()
			answer := testwait.Receive(t, "the every-project refusal before any count", response)
			if answer.Code != http.StatusNotFound || !strings.Contains(answer.Body.String(), `"code":"NOT_FOUND"`) || !strings.Contains(answer.Body.String(), writingCheckCountsUnreadable) || strings.Contains(answer.Body.String(), "private fixture word") {
				t.Errorf("private credential: %d %s", answer.Code, answer.Body.String())
			}
		}
	}
	if err := locked.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		target := version + "/writing-check/counts?first=2026-12-10&last=2026-12-12"
		answer := dispatchRequest(t, r.handler, http.MethodGet, target, nil, "alice")
		if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), `"project":"OTH"`) {
			t.Errorf("every-project owner: %d %s", answer.Code, answer.Body.String())
		}
	}
	seedMember(t, r.database, r.srv.deps, bob, "full", "OTH")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		if answer := dispatchRequest(t, r.handler, http.MethodGet, version+"/writing-check/counts", nil, bob); answer.Code != http.StatusOK {
			t.Errorf("newly granted reader: %d %s", answer.Code, answer.Body.String())
		}
	}
}
