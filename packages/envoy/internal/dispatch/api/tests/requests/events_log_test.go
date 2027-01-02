//go:build testhooks

package requests_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestEventLogPagesEveryEventAcrossOwnersInIDOrder(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Logged issue", "A spec")
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which path?",
		"actor":    apitest.SessionActor(),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", response.Code, response.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, response)
	document := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")

	owners := func(rows []apitest.EventLogRow) (sawProject, sawIssue, sawDocument bool) {
		for _, row := range rows {
			switch {
			case row.Type == "project.created" && row.IssueKey == nil && row.ArtifactID == nil && row.Project == "CORE":
				sawProject = true
			case row.IssueKey != nil && *row.IssueKey == issue.Key:
				sawIssue = true
			case row.Type == "artifact.created" && row.IssueKey == nil && row.ArtifactID != nil && *row.ArtifactID == document.ID:
				sawDocument = true
			}
		}
		return sawProject, sawIssue, sawDocument
	}
	rows, logged := apitest.ReadEventLogBehindHorizon(t, handler, database, "the event log, with the project's, the issue's and the document's events", func(rows []apitest.EventLogRow) bool {
		sawProject, sawIssue, sawDocument := owners(rows)
		return sawProject && sawIssue && sawDocument
	})
	for index, row := range rows {
		if index > 0 && row.ID <= rows[index-1].ID {
			t.Fatalf("event %d has id %d after id %d; want ascending ids", index, row.ID, rows[index-1].ID)
		}
		var fields struct {
			QuestionDocument    json.RawMessage `json:"question_document"`
			AskQuestionDocument json.RawMessage `json:"ask_question_document"`
		}
		if err := json.Unmarshal(logged[row.ID], &fields); err != nil {
			t.Fatalf("decode logged event %d: %v", row.ID, err)
		}
		if len(fields.QuestionDocument) != 0 || len(fields.AskQuestionDocument) != 0 {
			t.Fatalf("global event %d carries reader-specific fields: %s", row.ID, logged[row.ID])
		}
	}

	askDocument, err := json.Marshal(issue.PrimaryArtifactID)
	if err != nil {
		t.Fatalf("encode the spec's id: %v", err)
	}
	sawAsk := false
	for _, owner := range []string{"/api/v1/issues/" + issue.Key + "/events", "/api/v1/artifacts/" + document.ID + "/events"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, owner, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", owner, response.Code, response.Body.String())
		}
		listed := apitest.DecodeBody[[]json.RawMessage](t, response)
		if len(listed) == 0 {
			t.Fatalf("GET %s listed no events", owner)
		}
		for _, event := range listed {
			var row struct {
				apitest.EventLogRow
				Payload struct {
					ID json.RawMessage `json:"id"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(event, &row); err != nil {
				t.Fatalf("decode %s event %s: %v", owner, event, err)
			}
			got, ok := logged[row.ID]
			if !ok {
				t.Fatalf("event %d is %s on %s and not in the event log", row.ID, event, owner)
			}
			readerOnly := ""
			if row.Type == "ask.opened" && string(row.Payload.ID) == `"`+ask.ID+`"` {
				readerOnly, sawAsk = `,"question_document":`+string(askDocument), true
			}
			if want := strings.TrimSuffix(string(got), "}") + readerOnly + "}"; string(event) != want {
				t.Fatalf("event %d is %s on %s, want %s: the event log's %s with the members its reader alone is answered", row.ID, event, owner, want, got)
			}
		}
	}
	if !sawAsk {
		t.Fatalf("GET /api/v1/issues/%s/events listed no ask.opened event of ask %s", issue.Key, ask.ID)
	}
}

func TestEventLogPagesByAfterWithoutGapOrRepeat(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Paged issue", "A spec")
	for index := range 3 {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": fmt.Sprintf("comment %d", index),
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create comment: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	testserver.CreateProjectDocument(t, handler, "CORE", "Paged notes", "# Paged notes\n")

	whole, _ := apitest.ReadEventLogBehindHorizon(t, handler, database, "the event log, at least 5 events to page", func(rows []apitest.EventLogRow) bool {
		return len(rows) >= 5
	})
	var paged []apitest.EventLogRow
	after := int64(0)
	for {
		page, _ := apitest.ReadEventLogPage(t, handler, fmt.Sprintf("?after=%d&limit=2", after))
		paged = append(paged, page...)
		if len(page) < 2 {
			break
		}
		after = page[len(page)-1].ID
	}
	if len(paged) != len(whole) {
		t.Fatalf("paged %d events, one page holds %d", len(paged), len(whole))
	}
	for index := range whole {
		if paged[index].ID != whole[index].ID {
			t.Fatalf("paged event %d has id %d; one page has %d there", index, paged[index].ID, whole[index].ID)
		}
	}

	from := whole[1].ID
	rest, _ := apitest.ReadEventLogPage(t, handler, fmt.Sprintf("?after=%d", from))
	if len(rest) != len(whole)-2 || rest[0].ID != whole[2].ID {
		t.Fatalf("after=%d answered %+v; want the events after it, starting at id %d", from, rest, whole[2].ID)
	}
}

func TestEventLogAnswersAnEventThatCommitsLateOnceAndInOrder(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
		t.Run(base, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
			first := testserver.CreatePlainIssue(t, handler, "TEST")
			second := testserver.CreatePlainIssue(t, handler, "OTHER")
			low, high, commitLow := apitest.AppendOutOfOrder(t, database, deps.Events, first, second)

			apitest.RequireLateEventOnceInOrder(t, fake, handler, low, high, commitLow, func(after int64) string {
				return fmt.Sprintf("%s?after=%d&limit=1", base, after)
			}, func(response *httptest.ResponseRecorder) []int64 {
				var rows []apitest.EventLogRow
				if base == "/api/v2/events" {
					rows = apitest.DecodeBody[core.LogPageForTest[apitest.EventLogRow]](t, response).Items
				} else {
					rows = apitest.DecodeBody[[]apitest.EventLogRow](t, response)
				}
				var ids []int64
				for _, row := range rows {
					ids = append(ids, row.ID)
				}
				return ids
			})
		})
	}
}

func TestEventLogRefusesAnInvalidQuery(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	for _, query := range []string{"?after=-1", "?after=x", "?limit=0", "?limit=1001", "?limit=x"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log"+query, nil, "alice")
		if response.Code != http.StatusBadRequest {
			t.Fatalf("GET /api/v1/events/log%s: status=%d body=%s; want 400", query, response.Code, response.Body.String())
		}
		if code := apitest.DecodeBody[map[string]any](t, response)["code"]; code != "INVALID_QUERY" {
			t.Fatalf("GET /api/v1/events/log%s: code=%v; want INVALID_QUERY", query, code)
		}
	}
}

func TestEventLogRefusesAnUnauthenticatedCallerAsTheLiveSocketDoes(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	socket := apitest.DispatchRequest(t, handler, http.MethodGet, "/ws/live", nil, "")
	log := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil, "")
	if socket.Code != http.StatusUnauthorized || log.Code != socket.Code || log.Body.String() != socket.Body.String() {
		t.Fatalf("anonymous event log: %d %s; the live socket answers %d %s", log.Code, log.Body.String(), socket.Code, socket.Body.String())
	}
	if response := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil); response.Code != http.StatusOK {
		t.Fatalf("bearer event log: status=%d body=%s", response.Code, response.Body.String())
	}
}

func storeGitHubReview(t *testing.T, rig *testserver.PrivateProjectRig, issue string) (model.Event, wireevents.GitHubReviewSubmitted) {
	t.Helper()
	head := strings.Repeat("a", 40)
	at := time.Now().UTC().Truncate(time.Second)
	fact := wireevents.GitHubReviewSubmitted{Repo: "acme/widgets", Number: 7, RepositoryID: 800, PullID: 900,
		Branch: "legion/" + issue, ReviewID: 701, Author: "octocat", State: "COMMENTED", Body: "Private review body of the verified pull request.",
		ReviewedCommit: head, WebhookHead: strings.Repeat("c", 40), WebhookHeadAt: &at, CurrentHead: head, SubmittedAt: at, DeliveryID: "review-701"}
	ctx := t.Context()
	tx, err := rig.Database.Pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(issue))
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	actor := model.Actor{Kind: "system", ID: wireevents.GitHubReviewIntakeActor}
	metadata := fact
	metadata.Body = ""
	stored, err := rig.Deps.Events.Append(ctx, tx, model.GitHubReviewSubmitted.New(model.Event{IssueKey: &issue}, actor, metadata))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into github_review_intake (repository_id, pull_id, review_id, repo, number, review, event_id)
		values (800, 900, 701, 'acme/widgets', 7, $1, $2)`, fact, stored.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
			attribution_source, attribution_complete, pull_repository_id, pull_request_id, event_at,
			verified_head_repository, verified_repository_head_sha, verified_repository_event_at,
			verified_repository_pull_repository_id, verified_repository_pull_request_id)
		values ($1, 7, $2, $3, 'main', 'open', $4, 'branch', true, 800, 900, $5, $1, $2, $5, 800, 900)`,
		fact.Repo, head, fact.Branch, issue, at.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return stored, fact
}

func TestGitHubReviewReadbackIsHeldToItsIssue(t *testing.T) {
	t.Parallel()
	rig, readers := newEventLogRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.PrivateTestProject, "Pull request with a private review", nil)
	stored, fact := storeGitHubReview(t, rig, issue)
	text, head, webhookHead, at := fact.Body, fact.ReviewedCommit, fact.WebhookHead, fact.SubmittedAt
	ctx := t.Context()
	path := fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", issue, stored.ID)
	for _, reader := range readers[1:] {
		response := rig.Serve(reader.request(path))
		authorized := reader.name == "the private project's owner"
		if got := strings.Contains(response.Body.String(), text); got != authorized {
			t.Errorf("%s read review body = %t, want %t (HTTP %d)", reader.name, got, authorized, response.Code)
		}
		if authorized && (response.Code != http.StatusOK || !strings.Contains(response.Body.String(), wireevents.GitHubReviewSubmittedEvent)) {
			t.Fatalf("the issue owner did not read stored review event %d: HTTP %d %s", stored.ID, response.Code, response.Body)
		}
		if authorized && !strings.Contains(response.Body.String(), `"current_head":"`+webhookHead+`"`) {
			t.Errorf("a newer webhook head %s lost to the old head cache: %s", webhookHead, response.Body)
		}
	}
	wrongIssue := rig.Issue(t, apitest.PrivateTestProject, "Another issue in the same project", nil)
	response := rig.Serve(readers[1].request(fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", wrongIssue, stored.ID)))
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), text) {
		t.Fatalf("the wrong issue returned review %d: HTTP %d %s", stored.ID, response.Code, response.Body)
	}
	for _, path := range []string{"/api/v1/issues/" + issue + "/events", "/api/v1/events/log"} {
		response := rig.Serve(readers[1].request(path))
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), text) {
			t.Fatalf("timeline %s exposed the review body: HTTP %d %s", path, response.Code, response.Body)
		}
	}
	t.Run("current head advances without a new issue event", func(t *testing.T) {
		moved := strings.Repeat("b", 40)
		if _, err := rig.Database.Pool.Exec(ctx, `
			update pull_request_heads set head_sha = $2, event_at = $3, verified_repository_head_sha = $2,
				verified_repository_event_at = $3 where repo = $1 and number = 7`,
			fact.Repo, moved, at.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		response := rig.Serve(readers[1].request(path))
		var page []struct {
			Payload wireevents.GitHubReviewSubmitted
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page) != 1 ||
			page[0].Payload.CurrentHead != moved || page[0].Payload.ReviewedCommit != head {
			t.Fatalf("exact review readback after head advanced returned HTTP %d %s, want current head %s and reviewed commit %s",
				response.Code, response.Body, moved, head)
		}
	})
}

// TestGitHubReviewReadbackOnTheV2EventLogIsPrivateAndNeverKept: the Legion daemon reads a review
// event by its id on GET /api/v2/issues/{key}/events and takes it only with scoped_read and the
// review's body. That read answers both, with its author, state and reviewed commit, under
// Cache-Control: private, no-store, and no list answer that Dispatch keeps for its readers holds the
// body: a later read by id, by the same caller or another, is read again from the store, and the page
// without ids, which the kept answers do serve, holds the event without its body.
func TestGitHubReviewReadbackOnTheV2EventLogIsPrivateAndNeverKept(t *testing.T) {
	t.Parallel()
	rig, readers := newEventLogRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.PrivateTestProject, "Pull request with a private review", nil)
	stored, fact := storeGitHubReview(t, rig, issue)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	feed := "/api/v2/issues/" + issue + "/events"
	byID := fmt.Sprintf("%s?ids=%d", feed, stored.ID)
	kept := rig.Served.ListAnswers
	fromKept := func(read func() *httptest.ResponseRecorder) (*httptest.ResponseRecorder, uint64) {
		before := core.ListAnswerCacheAnsweredForTest(kept)
		response := read()
		return response, core.ListAnswerCacheAnsweredForTest(kept) - before
	}
	keptOfIssue := func(when string) int {
		t.Helper()
		var keys []core.ListAnswerKey
		kept.DeleteFunc(func(key core.ListAnswerKey) bool {
			keys = append(keys, key)
			return false
		})
		held := 0
		for _, key := range keys {
			body, ok := kept.Get(key)
			if !ok {
				continue
			}
			answer := []byte(body)
			if key.Gzip {
				unzipped, err := gzip.NewReader(bytes.NewReader(body))
				if err != nil {
					t.Fatalf("open the kept gzip answer of %s for %s: %v", key.Route, key.Owner, err)
				}
				if answer, err = io.ReadAll(unzipped); err != nil {
					t.Fatalf("read the kept gzip answer of %s for %s: %v", key.Route, key.Owner, err)
				}
			}
			if bytes.Contains(answer, []byte(fact.Body)) {
				t.Errorf("%s, the kept list answer of %s for %s holds the review body: %s", when, key.Route, key.Owner, answer)
			}
			if key.Owner == issue {
				held++
			}
		}
		return held
	}
	requireReview := func(who string, response *httptest.ResponseRecorder, answeredFromKept uint64) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s's read of %s: HTTP %d %s", who, byID, response.Code, response.Body)
		}
		if got := response.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Errorf("%s's read of %s answered Cache-Control %q, want %q", who, byID, got, "private, no-store")
		}
		if answeredFromKept != 0 {
			t.Errorf("%s's read of %s was answered from the kept list answers", who, byID)
		}
		page := apitest.DecodeBody[struct {
			Items []struct {
				ID      int64                            `json:"id"`
				Type    string                           `json:"type"`
				Payload wireevents.GitHubReviewSubmitted `json:"payload"`
			} `json:"items"`
		}](t, response)
		if len(page.Items) != 1 || page.Items[0].ID != stored.ID || page.Items[0].Type != wireevents.GitHubReviewSubmittedEvent {
			t.Fatalf("%s's read of %s answered %s, want review event %d alone", who, byID, response.Body, stored.ID)
		}
		review := page.Items[0].Payload
		if !review.ScopedRead || review.Body != fact.Body || review.Author != fact.Author || review.State != fact.State || review.ReviewedCommit != fact.ReviewedCommit {
			t.Errorf("%s's read of %s answered scoped_read %t, body %q, author %q, state %q and reviewed commit %q; want scoped_read true, body %q, author %q, state %q and reviewed commit %q",
				who, byID, review.ScopedRead, review.Body, review.Author, review.State, review.ReviewedCommit, fact.Body, fact.Author, fact.State, fact.ReviewedCommit)
		}
	}
	owner := func(target string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder { return rig.Serve(readers[1].request(target)) }
	}

	response, answered := fromKept(owner(byID))
	requireReview(readers[1].name, response, answered)
	if held := keptOfIssue("after the read by id"); held != 0 {
		t.Errorf("the read of %s left %d list answers of %s kept, want none", byID, held, issue)
	}

	for read, want := range []uint64{0, 1} {
		response, answered := fromKept(owner(feed))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), wireevents.GitHubReviewSubmittedEvent) ||
			strings.Contains(response.Body.String(), fact.Body) {
			t.Fatalf("read %d of %s: HTTP %d %s, want the review event without its body", read+1, feed, response.Code, response.Body)
		}
		if answered != want {
			t.Errorf("read %d of %s was answered from the kept list answers %d times, want %d", read+1, feed, answered, want)
		}
	}
	if held := keptOfIssue("after the reads without ids"); held != 1 {
		t.Errorf("after two reads of %s, %d list answers of %s are kept, want its one page", feed, held, issue)
	}

	response, answered = fromKept(owner(byID))
	requireReview(readers[1].name+", again,", response, answered)
	response, answered = fromKept(func() *httptest.ResponseRecorder {
		return rig.Send(t, apitest.NamingToken, http.MethodGet, byID, nil)
	})
	requireReview("the owner's token naming the private project", response, answered)
	if held := keptOfIssue("after the later reads by id"); held != 1 {
		t.Errorf("the later reads of %s left %d list answers of %s kept, want the page without ids alone", byID, held, issue)
	}
	for _, reader := range readers[2:] {
		response, answered := fromKept(func() *httptest.ResponseRecorder { return rig.Serve(reader.request(byID)) })
		if strings.Contains(response.Body.String(), fact.Body) || answered != 0 {
			t.Errorf("%s's read of %s answered HTTP %d %s, %d of them from the kept list answers; want no review body and none kept",
				reader.name, byID, response.Code, response.Body, answered)
		}
	}
	keptOfIssue("after the reads of callers outside the private project")
}

type eventLogReader struct {
	name    string
	request func(target string) *http.Request
	ctx     context.Context
	who     model.Actor
}

func newEventLogRig(t *testing.T, serving testserver.TestServerOptions) (*testserver.PrivateProjectRig, []eventLogReader) {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, serving)
	rig.MakePrivate(t)
	const outsider = "bob@example.com"
	apitest.SeedPeople(t, rig.Database, outsider)
	person := func(login string) func(string) *http.Request {
		return func(target string) *http.Request {
			return apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, target, nil, "", ""), login)
		}
	}
	readers := []eventLogReader{
		{name: "the server", ctx: core.WithHeldViewer(t.Context(), *model.ServerViewer)},
		{name: "the private project's owner", request: person(apitest.BrokerTestPerson)},
		{name: "a member outside the private project", request: person(outsider)},
		{name: "a token cut to one project", request: func(target string) *http.Request {
			return rig.Caller.Presenting(t, http.MethodGet, target, apitest.ScopedToken, nil)
		}},
	}
	for index := range readers {
		if readers[index].request != nil {
			readers[index].resolve(t, rig)
		}
	}
	return rig, readers
}

func (reader *eventLogReader) resolve(t *testing.T, rig *testserver.PrivateProjectRig) {
	t.Helper()
	request := testserver.WithAdmittedCaller(t, rig.Served, reader.request("/api/v1/events/log"))
	reader.who = rig.Served.RequestReader(request)
	reader.ctx = core.WithRequestViewer(request.Context(), reader.who)
	if _, err := rig.Served.RequestViewer(reader.ctx); err != nil {
		t.Fatalf("resolve what %s sees: %v", reader.name, err)
	}
}

// TestTheEventLogLeavesOutEveryControllerFeed: the commit of an issue created in a project whose
// controller a daemon published stores a controller.feed event, in a public project and in a private
// one alike, and neither version of the event log returns one to any reader: not in a page, not at a
// one event of a page that starts or ends beside it. Every page holds exactly the other events the
// reader's sight gives it: an issue's events when the reader sees its project, and an event that names
// no project, such as each github_repository.invalidated event (the one whose actor is the feed's own
// among them), when the reader sees every present project.
func TestTheEventLogLeavesOutEveryControllerFeed(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig, readers := newEventLogRig(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	public, private := apitest.BrokerTestProject, apitest.PrivateTestProject
	projects := []string{public, private}
	serviceToken := issuer.MintMethod(t, apitest.ServiceTokenAudience)
	for _, extra := range []eventLogReader{
		{name: "a token naming the private project", request: func(target string) *http.Request {
			return rig.Caller.Presenting(t, http.MethodGet, target, apitest.NamingToken, nil)
		}},
		{name: "the shared token", request: func(target string) *http.Request {
			return apitest.NewAgentRequest(t, http.MethodGet, target, nil, "agent-token")
		}},
		{name: "a service account", request: func(target string) *http.Request {
			return apitest.NewAgentRequest(t, http.MethodGet, target, nil, serviceToken)
		}},
	} {
		extra.resolve(t, rig)
		readers = append(readers, extra)
	}
	for _, project := range []string{public, private} {
		apitest.SeedExec(t, rig.Database, "publish the controller record of "+project, `
			insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
			values ($1, null, now(), 1, null)`, project)
	}
	testserver.SettleServed(t, rig.Served)
	since := apitest.EventHead(t, rig.Database)
	type stored struct{ created, feed, renamed int64 }
	file := func(project string) (string, stored) {
		t.Helper()
		before := apitest.EventHead(t, rig.Database)
		issue := rig.Issue(t, project, "An issue the controller of "+project+" hears of", nil)
		var at stored
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select c.id, coalesce((select f.id from events f where f.id > c.id and f.project_key = $3 and f.type = $4
				and f.payload->'write'->>'event_id' = c.id::text), 0)
			from events c where c.id > $1 and c.issue_key = $2 and c.type = 'issue.created'
		`, before, issue, project, model.ControllerFeedEventType).Scan(&at.created, &at.feed); err != nil {
			t.Fatalf("read the stored create of %s and its controller feed: %v", issue, err)
		}
		if at.feed == 0 {
			t.Fatalf("the create %d of %s stored no %s event that names it", at.created, issue, model.ControllerFeedEventType)
		}
		return issue, at
	}
	rename := func(issue string, at *stored) {
		t.Helper()
		apitest.RequireTaken(t, "rename "+issue, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+issue,
			map[string]any{"title": "An issue renamed after its feed"}), http.StatusOK)
		at.renamed = apitest.CountRows(t, rig.Database, `select coalesce(max(id), 0) from events where issue_key = $1 and type = 'issue.updated'`, issue)
		rows, err := rig.Database.Pool.Query(t.Context(), `select id::text || ' ' || type from events where id > $1 and id < $2 order by id`, at.created, at.renamed)
		if err != nil {
			t.Fatalf("read the events between the create %d of %s and its rename %d: %v", at.created, issue, at.renamed, err)
		}
		between, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("collect the events between the create %d of %s and its rename %d: %v", at.created, issue, at.renamed, err)
		}
		if want := fmt.Sprintf("%d %s", at.feed, model.ControllerFeedEventType); !slices.Equal(between, []string{want}) {
			t.Fatalf("the events %q stand between the create %d of %s and its rename %d, want its feed %q alone", between, at.created, issue, at.renamed, want)
		}
	}
	written, cuts := map[string]stored{}, map[string]asof.Cut{}
	for _, project := range []string{public, private} {
		issue, at := file(project)
		testserver.SettleServed(t, rig.Served)
		cut := apitest.DatabaseCut(t, rig.Database)
		apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
		rename(issue, &at)
		if made, renamed := eventMoment(t, rig.Database, at.created), eventMoment(t, rig.Database, at.renamed); made.After(cut.Time()) || !renamed.After(cut.Time()) {
			t.Fatalf("the create %d of %s was written at %s and its rename %d at %s, want the cut %s between them", at.created, issue, made, at.renamed, renamed, cut)
		}
		written[project], cuts[project] = at, cut
	}
	var system []int64
	for _, actor := range []model.Actor{{Kind: "system", ID: "github-events"}, model.ControllerFeedActor} {
		var appended model.Event
		apitest.AccessWrite(t, rig.Database, "append a repository's invalidation as "+actor.ID, func(tx pgx.Tx) (err error) {
			appended, err = rig.Deps.Events.Append(t.Context(), tx, model.Event{Type: wireevents.GitHubRepositoryInvalidatedEvent, Actor: actor,
				Payload: wireevents.GitHubRepositoryInvalidatedEventPayload{RepositoryIDs: []string{"3130"}}})
			return err
		})
		if appended.ID == 0 {
			t.Fatalf("the repository's invalidation as %s was appended with no id", actor.ID)
		}
		system = append(system, appended.ID)
	}
	t.Logf("the repository's invalidation written as %s is event %d", model.ControllerFeedActor.ID, system[1])
	testserver.SettleServed(t, rig.Served)
	head := apitest.EventHead(t, rig.Database)
	feeds := []int64{written[public].feed, written[private].feed}

	ordinary := slices.Clone(system)
	for _, project := range projects {
		ordinary = append(ordinary, written[project].created, written[project].renamed)
	}
	slices.Sort(ordinary)
	check := func(what string, events []apitest.FeedEvent, blind map[int64]string, want []int64) {
		t.Helper()
		ids := make([]int64, 0, len(events))
		for _, event := range events {
			if project, hidden := blind[event.ID]; hidden {
				t.Errorf("%s returned event %d of %s, a project it does not see", what, event.ID, project)
			}
			if slices.Contains(feeds, event.ID) || event.Type == model.ControllerFeedEventType {
				t.Errorf("%s returned a controller feed: %+v", what, event)
			}
			ids = append(ids, event.ID)
		}
		if !slices.Equal(ids, want) {
			t.Errorf("%s returned events %v, want exactly %v", what, ids, want)
		}
	}
	read := func(what string, events []model.Event, err error, blind map[int64]string, want ...int64) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		page := make([]apitest.FeedEvent, len(events))
		for index, event := range events {
			page[index] = apitest.FeedEvent{ID: event.ID, Type: event.Type}
		}
		check(what, page, blind, want)
	}
	type route struct {
		target string
		v2     bool
		cut    string
		want   []int64
	}
	rows, err := rig.Database.Pool.Query(t.Context(), `select key from projects order by key`)
	if err != nil {
		t.Fatalf("read the present projects: %v", err)
	}
	present, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect the present projects: %v", err)
	}
	projectOf := map[int64]string{}
	for _, project := range projects {
		projectOf[written[project].created], projectOf[written[project].renamed] = project, project
	}
	sight := func(ctx context.Context) ([]int64, map[int64]string) {
		viewer, held := core.ViewerFrom(ctx)
		sees := func(project string) bool {
			return !held || access.SeesEveryRow(viewer) || slices.Contains(viewer.Sees, project)
		}
		blind := map[int64]string{}
		for _, project := range projects {
			if at := written[project]; !sees(project) {
				blind[at.created], blind[at.feed], blind[at.renamed] = project, project, project
			}
		}
		every := !slices.ContainsFunc(present, func(project string) bool { return !sees(project) })
		return slices.DeleteFunc(slices.Clone(ordinary), func(id int64) bool {
			if project, owned := projectOf[id]; owned {
				return !sees(project)
			}
			return !every
		}), blind
	}
	next := func(seen []int64, id int64) []int64 {
		at, _ := slices.BinarySearch(seen, id+1)
		return seen[at:min(at+1, len(seen))]
	}
	previous := func(seen []int64, id int64) []int64 {
		at, _ := slices.BinarySearch(seen, id)
		return seen[max(at-1, 0):at]
	}
	denied := 0
	for _, reader := range readers {
		seen, blind := sight(reader.ctx)
		if _, hidden := blind[written[private].created]; hidden {
			denied++
		}
		logged, err := api.ServerReadEventsAfterIDForTest(rig.Served, reader.ctx, reader.who, since, head, core.MaxEventReplay)
		read(reader.name+" reading the log", logged, err, blind, seen...)
		for _, project := range projects {
			first, err := api.ServerReadEventsAfterIDForTest(rig.Served, reader.ctx, reader.who, written[project].created, head, 1)
			read(fmt.Sprintf("%s reading one event after %d", reader.name, written[project].created), first, err, blind, next(seen, written[project].created)...)
		}
		if reader.request == nil {
			continue
		}
		routes := []route{
			{target: fmt.Sprintf("/api/v1/events/log?after=%d", since), want: seen},
			{target: fmt.Sprintf("/api/v2/events?after=%d", since), v2: true, want: seen},
		}
		for _, project := range projects {
			at, cut := written[project], cuts[project]
			atCut := slices.DeleteFunc(slices.Clone(seen), func(id int64) bool { return id > at.created })
			routes = append(routes,
				route{target: fmt.Sprintf("/api/v1/events/log?limit=1&after=%d", at.created), want: next(seen, at.created)},
				route{target: fmt.Sprintf("/api/v2/events?limit=1&after=%d", at.created), v2: true, want: next(seen, at.created)},
				route{target: fmt.Sprintf("/api/v2/events?limit=1&before=%d", at.renamed), v2: true, want: previous(seen, at.renamed)},
				route{target: fmt.Sprintf("/api/v2/events?limit=1&after=%d&before=%d", at.created, at.renamed), v2: true, want: []int64{}},
				route{target: testserver.WithAsOf(t, fmt.Sprintf("/api/v1/events/log?after=%d", since), cut), cut: cut.String(), want: atCut},
				route{target: testserver.WithAsOf(t, fmt.Sprintf("/api/v1/events/log?after=%d", at.created), cut), cut: cut.String(), want: []int64{}},
			)
		}
		for _, route := range routes {
			response := rig.Serve(reader.request(route.target))
			apitest.RequireTaken(t, reader.name+" reads "+route.target, response, http.StatusOK)
			if named := response.Header().Get(contracts.DispatchAsOfHeader); route.cut != "" && named != route.cut {
				t.Errorf("%s reading %s answered %s %q, want the cut %s", reader.name, route.target, contracts.DispatchAsOfHeader, named, route.cut)
			}
			var page []apitest.FeedEvent
			if route.v2 {
				page = apitest.DecodeBody[core.LogPage[apitest.FeedEvent]](t, response).Items
			} else {
				page = apitest.DecodeBody[[]apitest.FeedEvent](t, response)
			}
			check(reader.name+" reading "+route.target, page, blind, route.want)
		}
	}
	if denied == 0 {
		t.Errorf("no reader here is denied %s, so no page shows that a reader gets none of its rows", private)
	}
}

func eventMoment(t *testing.T, database *store.Store, id int64) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `select created_at from events where id = $1`, id).Scan(&at); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read when event %d was written: %v", id, err)
	}
	return at
}

func TestTheRunOfAStepEventIsReadOnlyWhileAProjectIsHiddenFromTheReader(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementArgsRecorder{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: recorder})
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue with a run", nil)
	apitest.PutStepOK(t, rig.Handler, issue, uuid.NewString(), apitest.ImplementerStart(apitest.DaemonSessionOf(apitest.BrokerTestProject)))
	head := apitest.EventHead(t, rig.Database)
	const member = "bob@example.com"
	apitest.SeedPeople(t, rig.Database, member)

	requireRuns := func(when string, want float64) {
		t.Helper()
		reader := eventLogReader{name: "a member " + when, request: func(target string) *http.Request {
			return apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, target, nil, "", ""), member)
		}}
		reader.resolve(t, rig)
		before := len(recorder.Matching(core.EventFromForTest))
		page, err := api.ServerReadEventsAfterIDForTest(rig.Served, reader.ctx, reader.who, head-1, head, core.MaxEventReplay)
		if err != nil || len(page) != 1 || page[0].Type != model.StepRecordedEventType {
			t.Fatalf("%s reads %+v, want the step's event: %v", reader.name, page, err)
		}
		sent := recorder.Matching(core.EventFromForTest)[before:]
		if len(sent) != 1 {
			t.Fatalf("%s sent %d reads of the log, want 1", reader.name, len(sent))
		}
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, t.Context(), rig.Database.Pool, explaintest.Statement(sent[0]), mode, "json")
			runs := 0.0
			for _, scan := range explaintest.ScanReads(t, plan) {
				if scan.Relation == "workflow_nodes" {
					runs += scan.RowsRead
				}
			}
			if runs != want {
				t.Errorf("%s under %s reads %.0f runs, want %.0f:\n%s", reader.name, mode, runs, want, explaintest.Outline(t, plan))
			}
		}
	}
	requireRuns("while every project is public", 0)
	rig.MakePrivate(t)
	requireRuns("from whom a project is hidden", 1)
}

func TestEventLogReadsOnlyItsPage(t *testing.T) {
	t.Parallel()
	const newer, hiddenEach = 40_000, 40
	recorder := &storetest.StatementArgsRecorder{}
	rig, readers := newEventLogRig(t, testserver.TestServerOptions{Tracer: recorder})
	private := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil)
	apitest.SeedExec(t, rig.Database, "no work of the triggers for 2,000 issues", `alter table issues disable trigger user`)
	apitest.SeedExec(t, rig.Database, "2,000 issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select $1 || '-' || n, $1, n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1001, 3000) n
	`, apitest.BrokerTestProject)
	apitest.SeedExec(t, rig.Database, "no autovacuum of the events", `alter table events set (autovacuum_enabled = false)`)
	seed := func(from, through int) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, fmt.Sprintf("events %d to %d", from, through), `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select case when n % $5 = 1 then $2 else $1 || '-' || (1001 + n % 2000) end, 1000 + n,
				case when n % $5 = 1 then $6 else 'seeded' end, '{"kind":"user","id":"alice"}', '{}', false
			from generate_series($3::int, $4) n
		`, apitest.BrokerTestProject, private, from, through, hiddenEach, model.StepRecordedEventType)
	}
	seed(1, 4_000)
	apitest.SeedExec(t, rig.Database, "statistics", `analyze events, issues, artifacts`)
	after := apitest.EventHead(t, rig.Database)
	seed(4_001, 4_000+newer)
	head := apitest.EventHead(t, rig.Database)
	if head != after+newer {
		t.Fatalf("the log holds %d events after event %d, want %d", head-after, after, newer)
	}

	requireRead := func(what string, most, mostIssues float64, read func() error) {
		t.Helper()
		before := len(recorder.Matching(core.EventFromForTest))
		err := read()
		sent := recorder.Matching(core.EventFromForTest)[before:]
		if err != nil || len(sent) != 1 {
			t.Fatalf("%s sent %d reads of the log, want 1: %v", what, len(sent), err)
		}
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, t.Context(), rig.Database.Pool, explaintest.Statement(sent[0]), mode, "json")
			rows := map[string]float64{}
			for _, scan := range explaintest.ScanReads(t, plan) {
				rows[scan.Relation] += scan.RowsRead
			}
			t.Logf("%s under %s reads %.0f rows of events, %.0f of issues and %.0f of artifacts",
				what, mode, rows["events"], rows["issues"], rows["artifacts"])
			if rows["events"] == 0 || rows["events"] > most {
				t.Errorf("%s under %s reads %.0f rows of events, want 1 to %.0f:\n%s", what, mode, rows["events"], most, explaintest.Outline(t, plan))
			}
			if rows["issues"] > mostIssues {
				t.Errorf("%s under %s reads %.0f rows of issues, want at most %.0f:\n%s", what, mode, rows["issues"], mostIssues, explaintest.Outline(t, plan))
			}
		}
	}
	for _, statistics := range []string{"aged", "fresh"} {
		if statistics == "fresh" {
			apitest.SeedExec(t, rig.Database, "fresh statistics", `analyze events, issues, artifacts`)
		}
		for _, page := range []struct {
			name             string
			after            int64
			most, mostIssues float64
		}{
			{"a whole page", after, 2*core.MaxEventReplay + 2*core.MaxEventReplay/hiddenEach, core.MaxEventReplay + 2*core.MaxEventReplay/hiddenEach},
			{"one event", head - 1, 5, 2},
		} {
			what := fmt.Sprintf("%s of %d newer events with %s statistics", page.name, newer, statistics)
			for _, reader := range readers {
				requireRead(reader.name+" at "+what, page.most, page.mostIssues, func() error {
					_, err := api.ServerReadEventsAfterIDForTest(rig.Served, reader.ctx, reader.who, page.after, head, core.MaxEventReplay)
					return err
				})
			}
			requireRead("the relay at "+what, page.most, page.mostIssues, func() error {
				_, _, _, err := core.ServerReadEventsAfterIDOnLogForTest(rig.Served.Server, t.Context(), model.Actor{}, page.after, head, core.MaxEventReplay)
				return err
			})
		}
	}
}

func TestEventLogAnswersAsOneJoinedStatement(t *testing.T) {
	t.Parallel()
	rig, readers := newEventLogRig(t, testserver.TestServerOptions{})
	private := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil)
	public := rig.Issue(t, apitest.BrokerTestProject, "A seen issue", nil)
	testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "Seen notes", "# Seen notes\n")
	apitest.SeedExec(t, rig.Database, "the run of the step events", `
		insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('step', 'a-seeded-run', 'step', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0)
	`)
	first := apitest.EventHead(t, rig.Database) + 1
	allReaders := []string{"the server", "the private project's owner", "a member outside the private project", "a token cut to one project"}
	everyProjectReaders := []string{"the server", "the private project's owner"}
	directReaders := []string{"the server", "the private project's owner", "a member outside the private project"}
	records := []struct {
		owner, named string
		readers      []string
	}{
		{private, "", everyProjectReaders},
		{public, "", allReaders},
		{"", private, everyProjectReaders},
		{"", public, allReaders},
		{"", "", []string{"the server"}},
		{public, private, allReaders},
		{private, public, everyProjectReaders},
	}
	recordReaders := map[int64][]string{}
	for index, record := range records {
		rows, err := rig.Database.Pool.Query(t.Context(), `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select nullif($1, ''), 1000 + $3 * 3 + n, kind, '{"kind":"user","id":"alice"}', jsonb_strip_nulls(jsonb_build_object('id', 'a-seeded-run', 'issue', nullif($2, ''))), false
			from unnest($4::text[]) with ordinality as written(kind, n) order by n
			returning id
		`, record.owner, record.named, index, []string{model.StepRecordedEventType, model.PlanRecordedEventType, "seeded"})
		if err != nil {
			t.Fatalf("seed a record of each kind and an event after them: %v", err)
		}
		written, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil || len(written) != 3 {
			t.Fatalf("seed a record of each kind and an event after them: events %v, %v; want 3", written, err)
		}
		slices.Sort(written)
		for _, id := range written[:2] {
			recordReaders[id] = record.readers
		}
	}
	const directSession = "ses_event_log_other_person"
	apitest.SeedExec(t, rig.Database, "the direct conversation's session owner",
		`insert into session_owners (session_id, login) values ($1, 'bob@example.com')`, directSession)
	apitest.SeedExec(t, rig.Database, "every session's projects are recorded", `insert into session_projects_filled default values`)
	direct := apitest.SeedConversationMessage(t, rig.Database, model.Actor{Kind: "user", ID: "bob@example.com"},
		"A direct conversation with another person's session.", "session:"+directSession)
	apitest.SeedExec(t, rig.Database, "the direct conversation's session is of the seen project",
		`insert into session_projects (session_id, project_key) values ($1, $2)`, directSession, apitest.BrokerTestProject)
	apitest.SeedExec(t, rig.Database, "the direct conversation's event", `
		insert into events (seq, type, actor, payload, notify)
		select 1000, 'message.created', author, jsonb_build_object('id', id, 'target', target, 'body', body), false
		from messages where id = $1
	`, direct)
	testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "Later notes", "# Later notes\n")
	testserver.SettleServed(t, rig.Served)
	head := apitest.EventHead(t, rig.Database)
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	rig.Issue(t, apitest.BrokerTestProject, "An issue after the cut", nil)
	testserver.SettleServed(t, rig.Served)

	stored, err := rig.Database.Pool.Query(t.Context(), `
		select e.id, e.type, coalesce(e.project_key, a.project_key, i.project_key, '') as project
		from events e
		left join artifacts a on a.id = e.artifact_id
		left join issues i on i.key = coalesce(e.issue_key, a.issue_key)
		where e.id <= $1 order by e.id
	`, head)
	if err != nil {
		t.Fatalf("list the stored events: %v", err)
	}
	logged, err := pgx.CollectRows(stored, pgx.RowToStructByName[struct {
		ID            int64
		Type, Project string
	}])
	if err != nil {
		t.Fatalf("list the stored events: %v", err)
	}
	type typedEvent struct {
		ID   int64
		Type string
	}
	eventsIn := func(answer string) []typedEvent {
		t.Helper()
		var rows []apitest.EventLogRow
		if err := json.Unmarshal([]byte(answer), &rows); err != nil {
			t.Fatalf("decode the event log: %v", err)
		}
		events := make([]typedEvent, len(rows))
		for index, row := range rows {
			events[index] = typedEvent{row.ID, row.Type}
		}
		return events
	}

	encode := func(events []model.Event, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("read the event log: %v", err)
		}
		encoded, err := json.Marshal(events)
		if err != nil {
			t.Fatalf("encode the event log: %v", err)
		}
		return string(encoded)
	}
	joined := func(ctx context.Context, who model.Actor, prefix, condition string, arguments ...any) string {
		t.Helper()
		return encode(rig.Served.ReadEventLog(ctx, who, prefix+core.EventLogSelect+`
			where e.id > $1 and e.id <= $2`+condition+`
			order by e.id asc limit $3
		`, arguments...))
	}
	joinedLog := func(ctx context.Context, who model.Actor, after, through int64, limit int) string {
		t.Helper()
		prefix, visible, arguments, err := apiaccess.EventLogRecordVisibilityForTest(ctx, who, []any{after, through, limit})
		if err != nil {
			t.Fatalf("read what the reader may see: %v", err)
		}
		if prefix != core.NoRecordVisibility {
			joined := `(e.type not in ` + apiaccess.WorkflowRecordTypesSQLForTest + ` or ` + access.ProjectClause(`(case when e.issue_key is null then
				(select project_key from issues where key = e.payload->>'issue')
				else i.project_key end)`, `(select arg from record_visibility)`) + ` and ` + apiaccess.StepWriterVisibleSQLForTest + `)`
			replaced := strings.Replace(visible, apiaccess.WorkflowRecordVisibleSQLForTest, joined, 1)
			if replaced == visible {
				t.Fatal("the joined query did not replace workflow record visibility")
			}
			visible = replaced
		}
		return joined(ctx, who, prefix, visible, arguments...)
	}
	pages := func(check func(after, through int64, limit int)) {
		for _, after := range []int64{0, first - 1, first, first + 7, head - 1, head, head + 1} {
			for _, through := range []int64{first, first + 9, head} {
				for _, limit := range []int{1, 4, core.MaxEventReplay} {
					check(after, through, limit)
				}
			}
		}
	}

	for _, reader := range readers {
		pages(func(after, through int64, limit int) {
			got := encode(api.ServerReadEventsAfterIDForTest(rig.Served, reader.ctx, reader.who, after, through, limit))
			if want := joinedLog(reader.ctx, reader.who, after, through, limit); got != want {
				t.Errorf("%s after %d through %d limit %d reads %s, want %s", reader.name, after, through, limit, got, want)
			}
		})
		answers := map[string]string{"now": encode(api.ServerReadEventsAfterIDForTest(rig.Served, reader.ctx, reader.who, 0, head, core.MaxEventReplay))}
		if reader.request != nil {
			target := testserver.WithAsOf(t, "/api/v1/events/log?after=0", cut)
			response := rig.Serve(reader.request(target))
			apitest.RequireTaken(t, reader.name+" reads the log at the cut", response, http.StatusOK)
			answers["at the cut"] = strings.TrimSpace(response.Body.String())
			withoutEligibility := strings.NewReplacer(`"eligible":true,`, "", `"unmet_blockers":[],`, "")
			if want := withoutEligibility.Replace(joinedLog(asof.WithCut(reader.ctx, cut), reader.who, 0, head, core.MaxEventReplay)); answers["at the cut"] != want {
				t.Errorf("%s at the cut is answered %s, want %s", reader.name, answers["at the cut"], want)
			}
		}
		var visible []typedEvent
		for _, event := range logged {
			eventReaders := everyProjectReaders
			switch {
			case event.Type == model.StepRecordedEventType || event.Type == model.PlanRecordedEventType:
				eventReaders = recordReaders[event.ID]
			case event.Type == "message.created":
				eventReaders = directReaders
			case event.Project == apitest.BrokerTestProject:
				eventReaders = allReaders
			}
			if slices.Contains(eventReaders, reader.name) {
				visible = append(visible, typedEvent{event.ID, event.Type})
			}
		}
		for when, answer := range answers {
			if got := eventsIn(answer); !slices.Equal(got, visible) {
				t.Errorf("%s %s reads the events %v, want those it may see, %v, of the stored %v", reader.name, when, got, visible, logged)
			}
		}
	}

	every := make([]typedEvent, len(logged))
	for index, event := range logged {
		every[index] = typedEvent{event.ID, event.Type}
	}
	relayed, _, _, err := core.ServerReadEventsAfterIDOnLogForTest(rig.Served.Server, t.Context(), model.Actor{}, 0, head, core.MaxEventReplay)
	if got := eventsIn(encode(relayed, err)); !slices.Equal(got, every) {
		t.Errorf("the relay reads the events %v, want every stored event, %v", got, every)
	}
	pages(func(after, through int64, limit int) {
		page, _, _, err := core.ServerReadEventsAfterIDOnLogForTest(rig.Served.Server, t.Context(), model.Actor{}, after, through, limit)
		if got, want := encode(page, err), joined(t.Context(), model.Actor{}, core.NoRecordVisibility, "", after, through, limit); got != want {
			t.Errorf("the relay after %d through %d limit %d reads %s, want %s", after, through, limit, got, want)
		}
	})
}

func TestTheRelayReadsAheadTheStoredEventsInOneStatement(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "An issue with an ask", "A spec")
	for _, ask := range []map[string]any{
		{"question": "Which path?", "actor": apitest.SessionActor()},
		{"question": "Which spec?", "anchor": map[string]string{"artifact": "spec", "quote": "A spec"}, "actor": apitest.SessionActor()},
	} {
		if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", ask); response.Code != http.StatusCreated {
			t.Fatalf("create ask: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Before the edit."}, "alice")
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]any{"body": "After the edit."}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("edit comment: status=%d body=%s", response.Code, response.Body.String())
	}
	testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	apitest.SeedExec(t, database, "an event with no owner", `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'seeded', '{"kind":"user","id":"alice"}', '{}', false)
	`)
	testserver.SettleServed(t, served)
	head := apitest.EventHead(t, database)
	page, relayed, log, err := core.ServerReadEventsAfterIDOnLogForTest(served.Server, t.Context(), model.Actor{}, 0, head, core.MaxEventReplay)
	if err != nil {
		t.Fatalf("read the relay's page: %v", err)
	}
	encode := func(value any) string {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode what a read answered: %v", err)
		}
		return string(encoded)
	}
	fields := func(payload any) map[string]any {
		t.Helper()
		decoded := map[string]any{}
		if err := json.Unmarshal([]byte(encode(payload)), &decoded); err != nil {
			t.Fatalf("decode an event's payload: %v", err)
		}
		return decoded
	}
	types, filled := map[string]bool{}, map[string]bool{}
	for index, event := range page {
		types[event.Type] = true
		var stored []byte
		if err := database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, event.ID).Scan(&stored); err != nil {
			t.Fatalf("read the stored payload of event %d: %v", event.ID, err)
		}
		page[index].Payload = json.RawMessage(stored)
		written := fields(page[index].Payload)
		for field, value := range fields(event.Payload) {
			if value != nil && written[field] == nil {
				filled[event.Type+" "+field] = true
			}
		}
		if _, anchored := written["anchor"].(map[string]any); anchored && event.Type == "ask.opened" {
			types["an anchored ask"] = true
		}
	}
	for _, kind := range []string{"an anchored ask", "artifact.created", "seeded"} {
		if !types[kind] {
			t.Fatalf("the log holds %d events of types %v, want %s among them", len(page), types, kind)
		}
	}
	if got, want := encode(relayed), encode(page); got != want {
		t.Errorf("beside its page the relay reads %s as stored, want %s", got, want)
	}
	for _, field := range []string{"ask.opened referenced_by_count", "comment.created edited_at"} {
		if !filled[field] {
			t.Fatalf("the ordered page fills in %v, want %s among them: only a page that reads other rows shows that the read ahead reads none", filled, field)
		}
	}

	recorder := &storetest.StatementRecorder{}
	reader := &core.Server{Deps: core.Deps{Store: &store.Store{Pool: storetest.Traced(t, database.Pool, recorder, nil)}}}
	if _, err := reader.Deps.Store.Pool.Exec(t.Context(), `select 1`); err != nil {
		t.Fatalf("connect the traced pool: %v", err)
	}
	for _, row := range []struct {
		name  string
		after int64
		ids   []int64
		limit int
		want  []model.Event
	}{
		{"the whole log", 0, []int64{0}, core.MaxEventReplay, page},
		{"one new event and two ids that committed, of three", page[3].ID, []int64{0, page[0].ID, page[2].ID}, 1, []model.Event{page[0], page[2], page[4]}},
		{"an id with no room for a new event", page[3].ID, []int64{page[1].ID}, 0, []model.Event{page[1]}},
		{"an id that no event has", head, []int64{head + 1}, core.MaxEventReplay, []model.Event{}},
	} {
		before := len(recorder.Statements())
		ahead, aheadLog, err := core.ServerReadEventsAheadForTest(reader, t.Context(), t.Context(), row.after, row.ids, row.limit)
		if err != nil {
			t.Errorf("read %s ahead: %v", row.name, err)
			continue
		}
		if sent := recorder.Statements()[before:]; len(sent) != 1 {
			t.Errorf("the read of %s sent PostgreSQL %d statements, want 1: %q", row.name, len(sent), sent)
		}
		if got, want := encode(ahead), encode(row.want); got != want {
			t.Errorf("%s reads ahead as %s, want the stored %s", row.name, got, want)
		}
		if log == "" || aheadLog != log {
			t.Errorf("%s reads ahead with the log's identity %q, want the ordered page's %q", row.name, aheadLog, log)
		}
	}
}
