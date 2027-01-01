//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type lookedUpPost struct {
	ID     string `json:"id"`
	Text   string `json:"text"`
	Weight int    `json:"weight"`
}

type lookedUp struct{ kind, project, issue string }

type lookUpRig struct {
	*switchRig
	looked, runs atomic.Int32
}

const (
	openNote, openVote     = "note-open", "vote-open"
	hiddenNote, hiddenVote = "note-hidden", "vote-hidden"
)

func newLookUpRig(t *testing.T) *lookUpRig {
	t.Helper()
	rig := &lookUpRig{switchRig: newSwitchRig(t)}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	things := map[string]lookedUp{
		openNote: {"note", repeatsOpen, rig.issue}, openVote: {"vote", repeatsOpen, rig.issue},
		hiddenNote: {"note", repeatsHidden, rig.other}, hiddenVote: {"vote", repeatsHidden, rig.other},
	}
	ran := func(w http.ResponseWriter, r *http.Request) {
		rig.runs.Add(1)
		core.WriteJSON(w, http.StatusOK, map[string]string{"entry": r.Pattern, "issue": r.PathValue("key")})
	}
	note := faultEntry(http.MethodPost, "/issues/{key}/made-up-notes", faultNote{})
	note.ResultsScope, note.Handler = true, ran
	tried := note
	tried.Pattern, tried.Kind = note.Pattern+"/dry-run", core.KindComputationForAPI
	vote := faultEntry(http.MethodPost, "/issues/{key}/made-up-votes", faultVote{})
	vote.Handler = ran
	found := map[string]string{"key": "key"}
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-posts", Versions: core.OnlyV2ForAPI,
		Query: switchedQuery{}, Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: lookedUpPost{}}, Shape: note.Shape,
		Refusals: []apicode.Refusal{{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}},
		By: core.CaseChoice{Fields: []string{"id"}, Finds: []string{"key"}, Names: []string{"note", "vote"},
			Pick: func(_ *http.Request, sent *core.CaseFields, viewer func() (model.Viewer, error)) (string, error) {
				rig.looked.Add(1)
				reader, err := viewer()
				if err != nil {
					return "", err
				}
				thing, there := things[sent.Text("id")]
				if !there || !reader.Reads(thing.project) {
					return "", core.Errorf(apicode.IssueNotFound, "there is no such thing")
				}
				sent.Find("key", thing.issue)
				return thing.kind, nil
			}},
		Cases: core.Cases{
			"note": {Entry: note, Path: found, Takes: []string{"id"}},
			"vote": {Entry: vote, Path: found, Takes: []string{"id"}},
		},
		DryRun: core.Cases{"note": {Entry: tried, Path: found, Takes: []string{"id"}}},
	})
	return rig
}

func answerOf(answer *httptest.ResponseRecorder) string {
	return fmt.Sprintf("%d %v %s", answer.Code, withoutRequestID(answer.Header()), answer.Body.String())
}

// A choice that looks a thing up tells nobody more than the address of the case did: who has no
// credential reaches no look-up, a hidden thing is a missing one, and a token that may write one
// kind alone reads the same refusal for every id that is not of that kind. Today such a token gets
// 403 for a missing id of the other kind; for its own kind a missing id was 404 and is that
// refusal now.
func TestALookUpOfTheCaseTellsNoCallerWhatTheAddressOfTheCaseHid(t *testing.T) {
	t.Parallel()
	rig := newLookUpRig(t)
	const address = "/api/v2/made-up-posts"

	nobody := httptest.NewRequest(http.MethodPost, address, strings.NewReader(`{"id":"`+openNote+`","text":"Hello."}`))
	nobody.Header.Set("Content-Type", "application/json")
	if answer := rig.Serve(nobody); answer.Code != http.StatusUnauthorized || rig.looked.Load() != 0 {
		t.Errorf("without a credential: answered %d %s after %d look-ups, want 401 and none", answer.Code, answer.Body.String(), rig.looked.Load())
	}

	testserver.SeedMember(t, rig.Database, rig.Deps, "stranger@example.com", "full", "")
	stranger := agentHolding(t, rig.BrokerTokenRig, "an agent of another person", func(says *ciphertoken.Introspection) {
		says.Person, says.Projects = "stranger@example.com", []string{repeatsOpen}
	})
	missing := stranger.send(t, address, map[string]any{"id": "note-missing", "text": "Hello."}, uuid.NewString())
	requireRefused(t, "a missing thing", missing, http.StatusNotFound, "ISSUE_NOT_FOUND")
	for _, id := range []string{hiddenNote, hiddenVote} {
		if hidden := stranger.send(t, address, map[string]any{"id": id, "text": "Hello."}, uuid.NewString()); answerOf(hidden) != answerOf(missing) {
			t.Errorf("the hidden %s: %s\na missing thing: %s", id, answerOf(hidden), answerOf(missing))
		}
	}
	if answer := stranger.send(t, address, map[string]any{"id": openVote, "weight": 2}, uuid.NewString()); answer.Code != http.StatusOK {
		t.Errorf("a vote in an open project: answered %d %s, want 200", answer.Code, answer.Body.String())
	}

	caller, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	rig.Broker.Says(token, apitest.ResultsOnlyToken(caller.Jkt, repeatsOpen))
	narrow := func(target string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		request := caller.Presenting(t, http.MethodPost, target, token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		return rig.Serve(request)
	}
	before := rig.runs.Load()
	one := narrow(address, map[string]any{"id": openVote})
	requireRefused(t, "a token for results at a vote", one, http.StatusForbidden, "RESULTS_ONLY_TOKEN")
	for _, id := range []string{"note-missing", hiddenNote, hiddenVote, openVote} {
		for _, sent := range []struct {
			target string
			body   map[string]any
		}{
			{address, map[string]any{"id": id}},
			{address, map[string]any{"id": id, "text": "Hello."}},
			{address, map[string]any{"id": id, "weight": 2}},
			{address + "?dry_run=true", map[string]any{"id": id, "text": "Hello."}},
		} {
			if answer := narrow(sent.target, sent.body); answerOf(answer) != answerOf(one) {
				t.Errorf("a token for results at %s with %v: %s\nwant what it gets for a vote: %s", sent.target, sent.body, answerOf(answer), answerOf(one))
			}
		}
	}
	if after := rig.runs.Load(); after != before {
		t.Errorf("%d entries ran for a token that none of them is for", after-before)
	}
	for _, target := range []string{address, address + "?dry_run=true"} {
		if answer := narrow(target, map[string]any{"id": openNote, "text": "Hello."}); answer.Code != http.StatusOK {
			t.Errorf("a token for results at a note, %s: answered %d %s, want 200", target, answer.Code, answer.Body.String())
		}
	}
	requireRefused(t, "a token for results at a note with a member of a vote",
		narrow(address, map[string]any{"id": openNote, "weight": 2}), http.StatusBadRequest, "INVALID_BODY", "weight")
}

type switchedComment struct {
	Issue string `json:"issue"`
	Body  string `json:"body"`
}

// A command of two writes whose second the switch itself refuses is told of the first, as at the
// address of the case.
func TestARefusalOfASwitchNamesTheStepsThatAreDone(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	entry := testserver.ServedRow(t, rig.Served, http.MethodPost, "/issues/{key}/comments")
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-comments", Versions: core.OnlyV2ForAPI, Shape: entry.Shape,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: switchedComment{}},
		Cases: core.Cases{"comment": {Entry: entry, Path: map[string]string{"key": "issue"}}},
	})
	caller := testserver.NewBrokerCaller(t)
	writer, reader := "token-"+uuid.NewString(), "token-"+uuid.NewString()
	says := apitest.PersonScopedTokenAnswer(caller.Jkt)
	rig.Broker.Says(writer, says)
	readsAlone(&says)
	rig.Broker.Says(reader, says)
	step := func(token, id, target string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		request := caller.Presenting(t, http.MethodPost, target, token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		request.Header.Set(contracts.DispatchInvocationIDHeader, id)
		request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
		return rig.Serve(request)
	}
	for _, refusal := range []struct {
		name, token, old, target string
		oldBody, body            map[string]any
		status                   int
	}{
		{"the gates", reader, "/api/v2/issues/" + rig.issue + "/comments", "/api/v2/made-up-comments",
			map[string]any{"body": "Hello."}, map[string]any{"issue": rig.issue, "body": "Hello."}, http.StatusForbidden},
		{"the choice of the case", writer, "", "/api/v2/results", nil, map[string]any{"kind": "poll", "issue": rig.issue}, http.StatusBadRequest},
	} {
		id := uuid.NewString()
		first := step(writer, id, "/api/v2/results", apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"kind": "check", "issue": rig.issue}))
		requireWritten(t, "the first step", first, http.StatusCreated)
		testserver.AwaitBackgroundWrites(t, rig.Served)
		refused := step(refusal.token, id, refusal.target, refusal.body)
		if refused.Code != refusal.status || !strings.Contains(refused.Body.String(), `"invocation_steps":[{`) {
			t.Errorf("a refusal of %s in the second step: answered %d %s, want %d and the first step", refusal.name, refused.Code, refused.Body.String(), refusal.status)
		}
		if refusal.old == "" {
			continue
		}
		if old := step(refusal.token, id, refusal.old, refusal.oldBody); old.Code != refused.Code || old.Body.String() != refused.Body.String() {
			t.Errorf("%s: the switch answered %d %s\nthe address of the case %d %s", refusal.name, refused.Code, refused.Body.String(), old.Code, old.Body.String())
		}
	}
}

type worklistQuery struct {
	Kind string `query:"kind" enum:"issue,document"`
}

// The address of the next page and the page's own filters are those of the request as it was sent,
// with what the switch took out of the query to choose the case.
func TestAListBehindASwitchGoesOnAtTheAddressThatWasSent(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	testserver.SeedProject(t, rig.BrokerTokenRig, "THIRD", "Third")
	for _, title := range []string{"One", "Two", "Three"} {
		apitest.CreateIssue(t, rig.Handler, map[string]any{"project": repeatsOpen, "title": title}, apitest.BrokerTestPerson)
	}
	entry := testserver.ServedRow(t, rig.Served, http.MethodGet, "/issues")
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/made-up-work", Versions: core.OnlyV2ForAPI, Shape: entry.Shape, List: entry.List,
		Query: testserver.WithParameters(entry.Query, "kind"), By: core.CaseBy("kind"),
		Cases: core.Cases{"issue": {Entry: entry}},
	})
	read := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		answer := rig.Serve(apitest.WithPerson(httptest.NewRequest(http.MethodGet, target, nil), apitest.BrokerTestPerson))
		if answer.Code != http.StatusOK {
			t.Fatalf("GET %s: answered %d %s", target, answer.Code, answer.Body.String())
		}
		return answer
	}
	for _, way := range []string{"limit=2&continuation=true", "limit=2&changed_after=0"} {
		target := "/api/v2/made-up-work?kind=issue&project=" + repeatsOpen + "&" + way
		page := read(target)
		next := nextLink(page)
		if !strings.HasPrefix(next, "/api/v2/made-up-work?") || !strings.Contains(next, "kind=issue") || !strings.Contains(next, "project="+repeatsOpen) {
			t.Errorf("GET %s names its next page %q", target, next)
			continue
		}
		if again := read(next); again.Body.String() == page.Body.String() {
			t.Errorf("GET %s: the next page is the same one: %s", next, again.Body.String())
		}
	}
}

func nextLink(answer *httptest.ResponseRecorder) string {
	for _, link := range answer.Header().Values("Link") {
		if strings.Contains(link, `rel="next"`) {
			return apitest.LinkTarget(link)
		}
	}
	return ""
}
