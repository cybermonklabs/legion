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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	handler, pid := oneConnectionHandler(t, r.srv.deps)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		target := version + "/writing-check/counts?first=2026-12-10&last=2026-12-12"
		for _, credential := range []struct{ login, token string }{
			{login: bob}, {login: carol}, {token: "agent-token"}, {token: writer.Token}, {token: reader.Token},
		} {
			func() {
				locked, err := r.database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				response := make(chan *httptest.ResponseRecorder, 1)
				sent, drained := false, false
				defer func() {
					_ = locked.Rollback(context.Background())
					if sent && !drained {
						testwait.Receive(t, "the counts request to answer once its lock is released", response)
					}
				}()
				// If any count runs before the refusal, its read queues behind these table locks.
				if _, err := locked.Exec(t.Context(), `lock table word_questions,writing_check_events in access exclusive mode`); err != nil {
					t.Fatal(err)
				}
				go func() {
					if credential.token != "" {
						response <- agentRequest(t, handler, http.MethodGet, target, nil, credential.token)
					} else {
						response <- dispatchRequest(t, handler, http.MethodGet, target, nil, credential.login)
					}
				}()
				sent = true
				answer, answered := storetest.WaitForQueuedBehind(t, locked, pid, response)
				if !answered {
					if err := locked.Rollback(t.Context()); err != nil {
						t.Fatal(err)
					}
					answer = testwait.Receive(t, "the counts answer once its queued backend is released", response)
				}
				drained = true
				if answer.Code != http.StatusNotFound || !strings.Contains(answer.Body.String(), `"code":"NOT_FOUND"`) || !strings.Contains(answer.Body.String(), writingCheckCountsUnreadable) || strings.Contains(answer.Body.String(), "private fixture word") {
					t.Errorf("private credential: %d %s", answer.Code, answer.Body.String())
				}
			}()
		}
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

func TestTheWritingCheckCountsRefuseAnUnavailableDatabase(t *testing.T) {
	t.Parallel()
	for _, database := range []*store.Store{nil, {}} {
		mux := http.NewServeMux()
		testcleanup.Add(t, Register(mux, t.Context(), Deps{
			Store: database, AgentTokens: sharedAgentTokens(t, "agent-token"),
		}).Wait)
		for _, version := range []string{"/api/v1", "/api/v2"} {
			answer := agentRequest(t, mux, http.MethodGet, version+"/writing-check/counts", nil, "agent-token")
			requireRefused(t, answer, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
		}
	}
}

func TestTheWritingCheckCountsBoundEveryCountStatement(t *testing.T) {
	t.Parallel()
	statements := &backendStatements{}
	handler, _, _ := newTestServer(t, testServerOptions{tracer: statements})
	for _, offset := range []string{"0", "1"} {
		answer := agentRequest(t, handler, http.MethodGet, "/api/v2/writing-check/counts?offset="+offset, nil, "agent-token")
		if answer.Code != http.StatusOK {
			t.Fatalf("counts: %d %s", answer.Code, answer.Body.String())
		}
	}
	seen := statements.statements()
	counted := 0
	for at, statement := range seen {
		if !strings.Contains(statement.sql, "from writing_check_events where") && !strings.Contains(statement.sql, "from word_questions") {
			continue
		}
		counted++
		if why := unboundedBecause(seen, at, false, store.StatementTimeoutSetting(10*time.Second)); why != "" {
			t.Errorf("counts statement %.80q is unbounded: %s", statement.sql, why)
		}
	}
	if counted != 5 {
		t.Errorf("saw %d count statements, want both daily reads, both pages and the past-end total", counted)
	}
}

// A count that Postgres ends at its statement bound answers 503 WRITING_CHECK_COUNTS_TIMEOUT, not
// a 500 and not an empty count; the same read answers once nothing holds its tables. The short
// 200 ms bound is the timed-out reads' alone: the read after the lock is gone runs under the
// server's own bound (store.WritingCheckCountsStatementTimeout), since it checks that counts answer
// again, not how fast a loaded machine answers them.
func TestTheWritingCheckCountsAnswerTheirTimeoutWhenACountRunsPastItsBound(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	served.writingCheckCountsBound = 200 * time.Millisecond
	locked, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locked.Rollback(context.Background()) }()
	if _, err := locked.Exec(t.Context(), `lock table word_questions,writing_check_events in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		answer := agentRequest(t, handler, http.MethodGet, version+"/writing-check/counts", nil, "agent-token")
		requireRefused(t, answer, http.StatusServiceUnavailable, "WRITING_CHECK_COUNTS_TIMEOUT")
		if !strings.Contains(answer.Body.String(), "not a count of zero") {
			t.Errorf("%s timeout body: %s", version, answer.Body.String())
		}
	}
	if err := locked.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	served.writingCheckCountsBound = 0
	if answer := agentRequest(t, handler, http.MethodGet, "/api/v2/writing-check/counts", nil, "agent-token"); answer.Code != http.StatusOK {
		t.Errorf("counts once the lock is gone: %d %s", answer.Code, answer.Body.String())
	}
}

func TestTheWritingCheckEventSweepRunsAtStartupAndOnItsClock(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	cleanCountDecisions(t, r)
	clk := clocktest.New(time.Now())
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	insertOld := func() {
		t.Helper()
		insertCountDecision(t, r, "alice", store.WritingCheckClean, time.Now().Add(-91*24*time.Hour))
	}
	assertEmpty := func() {
		t.Helper()
		var n int
		if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from writing_check_events`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("the sweep left %d expired rows", n)
		}
	}
	insertOld()
	go func() {
		defer close(done)
		RunWritingCheckEventSweep(ctx, r.database, clk)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the writing-check sweep to stop", done)
	}()
	clk.AwaitArmedAt(t, "the sweep after its startup pass", clk.Now().Add(24*time.Hour))
	assertEmpty()
	insertOld()
	clk.Advance(24 * time.Hour)
	clk.AwaitArmedAt(t, "the sweep after its daily pass", clk.Now().Add(24*time.Hour))
	assertEmpty()
}

func TestTheCountsExcludeTheAnswerAnApprovalCarryWrites(t *testing.T) {
	t.Parallel()
	handler, _, _ := settlingCarryDocuments(t, 20*time.Millisecond)
	document := approveThenChange(t, handler, "A carry is not a person's answer", "", nil)
	request := requestApproval(t, handler, document.artifactID)
	if open := readBlockAsk(t, handler, request.ID); open.State != "open" {
		t.Fatalf("approval request before the carry = %q, want open", open.State)
	}
	agentEdit(t, handler, document.artifactID, 3, replaceOp("behind a flag and a canary.", "behind a flag."))
	requireReviewCarriedWith(t, handler, document.artifactID, 3, 1, restoreSentence(1), &request.ID)
	if closed := readBlockAsk(t, handler, request.ID); closed.State != "answered" {
		t.Fatalf("approval request after the carry = %q, want answered", closed.State)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		answer := dispatchRequest(t, handler, http.MethodGet, version+"/writing-check/counts", nil, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("counts: %d %s", answer.Code, answer.Body.String())
		}
		counts := decodeBody[store.WritingCheckCounts](t, answer)
		for _, row := range counts.Items {
			if row.Person == "alice" && (row.AsksAnswered != 0 || row.AsksRepliedBeforeAnswer != 0) {
				t.Errorf("a carry answered an ask for alice: %+v", row)
			}
		}
	}
}

func TestTheCountsIncludeTheAskAPersonReviews(t *testing.T) {
	t.Parallel()
	handler, _, _ := settlingCarryDocuments(t, 20*time.Millisecond)
	issue := createInteractionIssue(t, handler, "TEST", "A person's review answers one ask", "A paragraph to review.\n")
	request := requestApproval(t, handler, issue.PrimaryArtifactID)
	reviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "The retry is bounded.")
	if closed := readBlockAsk(t, handler, request.ID); closed.State != "answered" {
		t.Fatalf("approval request after the review = %q, want answered", closed.State)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		answer := dispatchRequest(t, handler, http.MethodGet, version+"/writing-check/counts", nil, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("counts: %d %s", answer.Code, answer.Body.String())
		}
		counts := decodeBody[store.WritingCheckCounts](t, answer)
		answered := 0
		for _, row := range counts.Items {
			if row.Project == "TEST" && row.Person == "alice" {
				answered += row.AsksAnswered
			}
		}
		if answered != 1 {
			t.Errorf("%s counts %d answered asks, want one", version, answered)
		}
	}
}
