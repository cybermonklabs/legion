//go:build testhooks

package routes_test

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type lookedUpPost struct {
	ID     string `json:"id"`
	Text   string `json:"text"`
	Weight int    `json:"weight"`
}

type lookedUpComment struct {
	ID string `json:"id"`
	core.CommentInput
}

type lookedUpQuery struct {
	ID string `query:"id"`
}

type lookedUp struct{ kind, project, issue string }

type lookUpRig struct {
	*switchRig
	looked, runs atomic.Int32
	entries      []core.RouteRowForTest
	third        string
}

const (
	openNote, openVote     = "note-open", "vote-open"
	hiddenNote, hiddenVote = "note-hidden", "vote-hidden"
	otherNote              = "note-other"
	storeGone              = "store-gone"
	lookedUpThird          = "THIRD"
)

func newLookUpRig(t *testing.T) *lookUpRig {
	t.Helper()
	return newLookUpRigOn(t, newSwitchRig(t))
}

func newLookUpRigOn(t *testing.T, on *switchRig) *lookUpRig {
	t.Helper()
	rig := &lookUpRig{switchRig: on}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	rig.third = testserver.SeedProject(t, rig.BrokerTokenRig, lookedUpThird, "Third").Issue
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, lookedUpThird)
	things := map[string]lookedUp{
		otherNote: {"note", lookedUpThird, rig.third},
		openNote:  {"note", repeatsOpen, rig.issue}, openVote: {"vote", repeatsOpen, rig.issue},
		hiddenNote: {"note", repeatsHidden, rig.other}, hiddenVote: {"vote", repeatsHidden, rig.other},
	}
	ran := func(w http.ResponseWriter, r *http.Request) {
		rig.runs.Add(1)
		core.WriteJSON(w, http.StatusOK, map[string]string{"entry": r.Pattern, "issue": r.PathValue("key")})
	}
	note := faultEntry(http.MethodPost, "/issues/{key}/made-up-notes", faultNote{})
	note.ResultsScope, note.Handler = true, ran
	tried := note
	tried.Pattern, tried.Kind, tried.DelegationRead = note.Pattern+"/dry-run", core.KindComputationForAPI, true
	vote := faultEntry(http.MethodPost, "/issues/{key}/made-up-votes", faultVote{})
	vote.Handler = ran
	comment := testserver.ServedRow(t, rig.Served, http.MethodPost, "/issues/{key}/comments")
	missing := []apicode.Refusal{{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}}
	read := faultEntry(http.MethodGet, "/issues/{key}/made-up-notes", nil)
	read.Handler, read.Read.Writes = ran, core.ReadWritesNothingForTest
	rig.entries = []core.RouteRowForTest{note, tried, read}
	found := map[string]string{"key": "key"}
	lookUp := func(names ...string) core.CaseChoice {
		return core.CaseChoice{Fields: []string{"id"}, Finds: []string{"key"}, Names: names,
			Pick: func(_ *http.Request, sent *core.CaseFields, viewer func() (model.Viewer, error)) (string, error) {
				rig.looked.Add(1)
				reader, err := viewer()
				if err != nil {
					return "", err
				}
				if sent.Text("id") == storeGone {
					return "", errors.New("the store is gone")
				}
				thing, there := things[sent.Text("id")]
				if !there || !reader.Reads(thing.project) {
					return "", core.Errorf(apicode.IssueNotFound, "there is no such thing")
				}
				sent.Find("key", thing.issue)
				return thing.kind, nil
			}}
	}
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-comments", Versions: core.OnlyV2ForAPI,
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: lookedUpComment{}}, Shape: comment.Shape,
		Refusals: missing, By: lookUp("note"), Cases: core.Cases{"note": {Entry: comment, Path: found, Takes: []string{"id"}}},
	}, core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-posts", Versions: core.OnlyV2ForAPI,
		Query: switchedQuery{}, Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: lookedUpPost{}}, Shape: note.Shape,
		Refusals: missing, By: lookUp("note", "vote"),
		Cases: core.Cases{
			"note": {Entry: note, Path: found, Takes: []string{"id"}},
			"vote": {Entry: vote, Path: found, Takes: []string{"id"}},
		},
		DryRun: core.Cases{"note": {Entry: tried, Path: found, Takes: []string{"id"}}},
	}, core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/made-up-posts", Versions: core.OnlyV2ForAPI, Query: lookedUpQuery{}, Shape: read.Shape,
		Refusals: missing, By: lookUp("note"), Cases: core.Cases{"note": {Entry: read, Path: found, Takes: []string{"id"}}},
	})
	return rig
}

func answerOf(answer *httptest.ResponseRecorder) string {
	return fmt.Sprintf("%d %v %s", answer.Code, withoutRequestID(answer.Header()), answer.Body.String())
}

// A choice that looks a thing up tells nobody more than the address of the case does: who has no
// credential reaches no look-up, a hidden thing is a missing one, and a token that may write one
// kind alone reads the same refusal for every id that is not of that kind and for one that is missing.
// An id that the store can't hold is looked up for nobody.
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
	looked := rig.looked.Load()
	requireRefused(t, "an id that holds a zero byte", stranger.send(t, address, map[string]any{"id": "note\x00", "text": "Hello."}, uuid.NewString()),
		http.StatusBadRequest, "NUL_CHARACTER", "id")
	if rig.looked.Load() != looked {
		t.Error("an id that holds a zero byte was looked up")
	}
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

// The look-up of a case sees what its caller sees, and for a write by a token for results or a
// delegated one the project of that token alone, which is where the scope gate of the entry lets it
// write. A delegated token keeps its caller's view where a case that the request can reach states
// DelegationRead. What it doesn't see is a missing thing, whatever else the request says.
func TestALookUpSeesWhatItsCallerSeesAndALimitedTokenItsProjectAlone(t *testing.T) {
	t.Parallel()
	rig := newLookUpRigOn(t, newSwitchRigServing(t, testserver.TestServerOptions{Register: apptest.RegisterModules}, apitest.ServeDelegationForTest))
	const stranger, limited, third = "stranger@example.com", "limited@example.com", "third@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, stranger, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", lookedUpThird)
	testserver.SeedMember(t, rig.Database, rig.Deps, third, "full", lookedUpThird)
	plain := testserver.BesideRows(rig.Served, rig.Handler, rig.entries...)
	caller := testserver.NewBrokerCaller(t)
	token := func(says ciphertoken.Introspection, person string) string {
		name := "token-" + uuid.NewString()
		says.Person = person
		rig.Broker.Says(name, says)
		return name
	}
	named := func(project, person string) string {
		says := apitest.PersonScopedTokenAnswer(caller.Jkt)
		says.ProjectScope, says.Projects = ciphertoken.ProjectScopeNamed, []string{project}
		return token(says, person)
	}
	delegated := func(project, person string) string {
		says := apitest.PersonScopedTokenAnswer(caller.Jkt)
		says.Subject, says.Scope, says.ProjectScope, says.Projects = says.Session, "", ciphertoken.ProjectScopeDelegated, []string{project}
		says.Act = &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + project}
		return token(says, person)
	}
	results := token(apitest.ResultsOnlyToken(caller.Jkt, repeatsHidden), stranger)
	losing := apitest.ResultsOnlyToken(caller.Jkt, repeatsHidden)
	losing.Projects, losing.IssuedProjects = []string{}, []string{repeatsHidden}
	type write struct {
		old, switched string
		body          map[string]any
	}
	note := write{"/made-up-notes", "/api/v2/made-up-posts", map[string]any{"text": "Hello."}}
	ofAVote := write{note.old, note.switched, map[string]any{"text": "Hello.", "weight": 2}}
	try := write{"/made-up-notes/dry-run", note.switched + "?dry_run=true", note.body}
	comment := write{"/comments", "/api/v2/made-up-comments", map[string]any{"body": "Hello."}}
	issues := map[string]string{openNote: rig.issue, hiddenNote: rig.other, otherNote: rig.third}
	send := func(handler http.Handler, token, target string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		request := caller.Presenting(t, http.MethodPost, target, token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		return answer
	}
	atTheSwitch := func(token string, write write, id string) *httptest.ResponseRecorder {
		t.Helper()
		body := maps.Clone(write.body)
		body["id"] = id
		return send(rig.Handler, token, write.switched, body)
	}
	for _, sent := range []struct {
		name, token string
		write       write
		id          string
	}{
		{"a full member's token at a thing of an open project that it does not name", named(lookedUpThird, third), note, openNote},
		{"a token for results at a thing of its private project, which its person does not see", results, note, hiddenNote},
		{"a delegated token at a thing of its project", delegated(lookedUpThird, third), comment, otherNote},
		{"a delegated token that tries a write in another open project", delegated(lookedUpThird, third), try, openNote},
	} {
		old, switched := send(plain, sent.token, "/api/v2/issues/"+issues[sent.id]+sent.write.old, sent.write.body), atTheSwitch(sent.token, sent.write, sent.id)
		if old.Code >= http.StatusBadRequest || switched.Code != old.Code {
			t.Errorf("%s: the switch answered %d %s\nthe address of the case %d %s", sent.name, switched.Code, switched.Body.String(), old.Code, old.Body.String())
		}
	}
	for _, sent := range []struct {
		name, token string
		write       write
		id          string
		servedThere bool
	}{
		{"a token for results at a thing of another hidden project", results, note, otherNote, false},
		{"a token for results at a thing of an open project", results, note, openNote, false},
		{"a token for results at a thing of an open project, with a member of another case", results, ofAVote, openNote, false},
		{"a token for results that lost its project, at a thing of an open project", token(losing, stranger), note, openNote, false},
		{"a delegated token at a thing of another open project", delegated(lookedUpThird, third), comment, openNote, false},
		{"a delegated token whose person does not see its project", delegated(repeatsHidden, stranger), comment, hiddenNote, false},
		{"a full member's token that names a hidden project", named(repeatsHidden, stranger), note, hiddenNote, false},
		{"a limited member's token that names a hidden project", named(repeatsHidden, limited), note, hiddenNote, false},
		{"a limited member's token for an open project that the member does not see", named(repeatsOpen, limited), note, openNote, true},
	} {
		old := send(plain, sent.token, "/api/v2/issues/"+issues[sent.id]+sent.write.old, sent.write.body)
		hidden, missing := atTheSwitch(sent.token, sent.write, sent.id), atTheSwitch(sent.token, sent.write, "note-missing")
		if missing.Code < http.StatusBadRequest || missing.Code == http.StatusUnauthorized || answerOf(hidden) != answerOf(missing) || (old.Code < http.StatusBadRequest) != sent.servedThere {
			t.Errorf("%s: the switch answered %s\nfor a missing thing %s\nthe address of the case %d %s", sent.name, answerOf(hidden), answerOf(missing), old.Code, old.Body.String())
		}
	}

	reader := delegated(lookedUpThird, third)
	read := func(handler http.Handler, target string) *httptest.ResponseRecorder {
		t.Helper()
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, caller.Presenting(t, http.MethodGet, target, reader, nil))
		return answer
	}
	for id, issue := range map[string]string{openNote: rig.issue, otherNote: rig.third} {
		old, switched := read(plain, "/api/v2/issues/"+issue+note.old), read(rig.Handler, note.switched+"?id="+id)
		if old.Code != http.StatusOK || switched.Code != http.StatusOK || !strings.Contains(switched.Body.String(), `"`+issue+`"`) {
			t.Errorf("a delegated token that reads %s: the switch answered %d %s\nthe address of the case %d %s", id, switched.Code, switched.Body.String(), old.Code, old.Body.String())
		}
	}
}

// A look-up that fails for no reason of the caller's is an error of the server for every caller,
// written once, and never the refusal of what a narrow token may not do.
func TestALookUpThatFailsIsAnErrorAndNoRefusal(t *testing.T) {
	t.Parallel()
	logged := &apitest.LogBuffer{}
	rig := newLookUpRigOn(t, newSwitchRigServing(t, testserver.TestServerOptions{
		Register: apptest.RegisterModules, Logger: slog.New(slog.NewTextHandler(logged, nil)),
	}))
	for _, by := range []repeatSender{tokenForResults(t, rig.switchRig), agentOfThePerson(t, rig.BrokerTokenRig, "an agent of the person", repeatsOpen)} {
		before := len(apitest.ErrorLines(logged))
		answer := by.send(t, "/api/v2/made-up-posts", map[string]any{"id": storeGone, "text": "Hello."}, uuid.NewString())
		if faults := apitest.ErrorLines(logged)[before:]; answer.Code != http.StatusInternalServerError || len(faults) != 1 || rig.runs.Load() != 0 {
			t.Errorf("%s: answered %d %s with %d ERROR lines after %d runs, want 500, one line and no run:\n%s",
				by.name, answer.Code, answer.Body.String(), len(faults), rig.runs.Load(), strings.Join(faults, "\n"))
		}
	}
}

type switchedComment struct {
	Issue string `json:"issue"`
	core.CommentInput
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

// The address of the next page and the page's own filters are those of the request as it was sent,
// with what the switch took out of the query to choose the case.
func TestAListBehindASwitchGoesOnAtTheAddressThatWasSent(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	testserver.SeedProject(t, rig.BrokerTokenRig, lookedUpThird, "Third")
	for _, title := range []string{"One", "Two", "Three"} {
		apitest.CreateIssue(t, rig.Handler, map[string]any{"project": repeatsOpen, "title": title}, apitest.BrokerTestPerson)
	}
	entry := testserver.ServedRow(t, rig.Served, http.MethodGet, "/issues")
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/made-up-work", Versions: core.OnlyV2ForAPI, Shape: entry.Shape, List: entry.List,
		Query: testserver.WithKinds(entry.Query, "issue"), By: core.CaseChoice{Value: "kind"},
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
