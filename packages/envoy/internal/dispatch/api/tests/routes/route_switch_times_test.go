//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var lookUps = map[string]func(id string) string{
	"by the path":     func(id string) string { return "/api/v2/made-up-artifacts/" + id },
	"by a sent field": func(id string) string { return "/api/v2/made-up-artifact?artifact=" + id },
}

func artifactsOfSwitch(t *testing.T, rig *switchRig, removed *sync.Map) {
	t.Helper()
	list := testserver.ServedRow(t, rig.Served, http.MethodGet, "/issues/{key}/artifacts")
	one := testserver.ServedRow(t, rig.Served, http.MethodGet, "/artifacts/{id}")
	none := faultEntry(http.MethodGet, "/made-up-none", nil)
	none.Handler, none.List, none.Shape.NoETag = echoed, list.List, list.Shape.NoETag
	lookedUpFrom := func(field string) core.CaseChoice {
		return core.CaseChoice{Fields: []string{field}, Names: []string{"artifact"}, Pick: func(r *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
			id, err := uuid.Parse(sent.Text(field))
			if err != nil {
				return "", core.Errorf(apicode.ArtifactNotFound, "there is no such artifact")
			}
			cut, past := asof.CutFrom(r.Context())
			var at *time.Time
			if past {
				then := cut.Time()
				at = &then
			}
			var there bool
			if err := rig.Database.Pool.QueryRow(r.Context(), `select exists (select 1 from artifacts where id = $1
				and created_at <= coalesce($2::timestamptz, now()))`, id, at).Scan(&there); err != nil {
				return "", fmt.Errorf("look the artifact up: %w", err)
			}
			if _, gone := removed.Load(id.String()); !there || gone && !past {
				return "", core.Errorf(apicode.ArtifactNotFound, "there is no such artifact")
			}
			return "artifact", nil
		}}
	}
	refusals := []apicode.Refusal{core.DocumentMissingRefusal}
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/made-up-artifacts", Versions: core.OnlyV2ForAPI, Shape: list.Shape, List: list.List,
		Query: testserver.WithParameters(list.Query, "issue"), By: core.CaseChoice{Sent: []string{"issue"}, None: "none"},
		Cases: core.Cases{"issue": {Entry: list, Path: map[string]string{"key": "issue"}}, "none": {Entry: none}},
	}, core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/made-up-artifacts/{id}", Versions: core.OnlyV2ForAPI, Shape: one.Shape, List: one.List, Query: one.Query,
		Refusals: refusals, By: lookedUpFrom("id"), Cases: core.Cases{"artifact": {Entry: one}},
	}, core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/made-up-artifact", Versions: core.OnlyV2ForAPI, Shape: one.Shape, List: one.List,
		Query: testserver.WithParameters(one.Query, "artifact"), Refusals: refusals, By: lookedUpFrom("artifact"),
		Cases: core.Cases{"artifact": {Entry: one, Path: map[string]string{"id": "artifact"}}},
	})
}

// A read at a past time chooses its case at that time, whether the query or the token names it. So a
// document that the look-up finds no more today is found, and one that was not there yet is missing.
// A time that does not fit is refused in the words of the case's own address, and in the codes of the
// address called.
func TestASwitchReadsAtThePastTimeOfTheRequest(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	var removed sync.Map
	artifactsOfSwitch(t, rig, &removed)
	artifact := func(name string) string {
		t.Helper()
		id := apitest.EmptyDocument(t, rig.Handler, rig.issue, name).ID
		testserver.AwaitSettled(t, rig.Database, id)
		return id
	}
	gone := artifact("Here at the cut, and removed since")
	cut := apitest.DatabaseCut(t, rig.Database)
	later := artifact("Written after the cut")
	removed.Store(gone, true)
	read := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(apitest.WithPerson(httptest.NewRequest(http.MethodGet, target, nil), apitest.BrokerTestPerson))
	}
	same := func(t *testing.T, what string, old, switched *httptest.ResponseRecorder) {
		t.Helper()
		if old.Code != http.StatusOK || answerOf(switched) != answerOf(old) || switched.Header().Get("Dispatch-As-Of") != old.Header().Get("Dispatch-As-Of") {
			t.Errorf("%s: the switch answered %s\nthe address of the case %s", what, answerOf(switched), answerOf(old))
		}
	}
	caller, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	testserver.SayCutToken(t, rig.BrokerTokenRig, caller, token, cut)
	byToken := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(caller.Presenting(t, http.MethodGet, target, token, nil))
	}
	ending := testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.BrokerTestPerson)
	apitest.SeedExec(t, rig.Database, "give the token an end", `update agent_tokens set expires_at = now() + interval '1 day' where owner = $1`, apitest.BrokerTestPerson)
	type refusal struct{ Code, Error, Input string }
	refusedAlike := func(t *testing.T, what string, theirs, ours *httptest.ResponseRecorder, code, input string) {
		t.Helper()
		want := apitest.DecodeBody[refusal](t, ours)
		want.Code, want.Input = code, input
		if got := apitest.DecodeBody[refusal](t, theirs); theirs.Code != ours.Code || got != want {
			t.Errorf("%s: the switch answered %s\nthe address of the case %s\nwant there the same refusal with the code %s and the input %q", what, answerOf(ours), answerOf(theirs), code, input)
		}
	}
	undecodable := func(t *testing.T, old, here, code, input string) {
		t.Helper()
		for _, pair := range []string{"as_of=%zz", "as_of=" + cut.String() + ";x", "as_of=%00", "as_of=%ff"} {
			with := func(target string) string {
				if strings.Contains(target, "?") {
					return target + "&" + pair
				}
				return target + "?" + pair
			}
			requireRefused(t, pair+" of a person", read(with(here)), http.StatusBadRequest, "INVALID_INPUT")
			refusedAlike(t, pair+" of a person", read(with(old)), read(with(here)), code, input)
			if theirs, ours := byToken(with(old)), byToken(with(here)); theirs.Code != http.StatusOK || answerOf(ours) != answerOf(theirs) {
				t.Errorf("%s of a token with a cut: the switch answered %s\nthe address of the case %s", pair, answerOf(ours), answerOf(theirs))
			}
		}
	}
	const old = "/api/v2/artifacts/"
	for way, here := range lookUps {
		t.Run(way, func(t *testing.T) {
			same(t, "a document today", read(old+later), read(here(later)))
			requireRefused(t, "the removed document today", read(here(gone)), http.StatusNotFound, "ARTIFACT_NOT_FOUND")
			same(t, "the removed document at the cut", read(testserver.WithAsOf(t, old+gone, cut)), read(testserver.WithAsOf(t, here(gone), cut)))
			requireRefused(t, "a document written after the cut", read(testserver.WithAsOf(t, here(later), cut)), http.StatusNotFound, "ARTIFACT_NOT_FOUND")
			requireRefused(t, "a time that is none", read(testserver.WithAsOfValue(t, here(later), "yesterday")), http.StatusBadRequest, "INVALID_INPUT")
			yesterday := func(target string) *httptest.ResponseRecorder {
				t.Helper()
				return apitest.TokenRequest(t, rig.Handler, http.MethodGet, testserver.WithAsOfValue(t, target, "yesterday"), nil, ending, "")
			}
			if theirs, ours := yesterday(old+later), yesterday(here(later)); ours.Code != http.StatusBadRequest || ours.Header().Get(core.TokenExpiresHeaderForTest) != theirs.Header().Get(core.TokenExpiresHeaderForTest) || ours.Header().Get(core.TokenExpiresHeaderForTest) == "" {
				t.Errorf("a time that is none, by a token that ends: the switch answered %s\nthe address of the case %s", answerOf(ours), answerOf(theirs))
			} else {
				refusedAlike(t, "a time that is none, by a token that ends", theirs, ours, "INVALID_INPUT", "as_of")
			}
			head := httptest.NewRequest(http.MethodHead, here(later), strings.NewReader(`{"dry_run":true}`))
			if answer := rig.Serve(apitest.WithPerson(head, apitest.BrokerTestPerson)); answer.Code != http.StatusOK {
				t.Errorf("HEAD with a body: answered %d %s, want 200", answer.Code, answer.Body.String())
			}
			same(t, "a token with a cut at the removed document", byToken(old+gone), byToken(here(gone)))
			undecodable(t, old+gone, here(gone), "INVALID_INPUT", "as_of")
			if after, missing := answerOf(byToken(here(later))), answerOf(byToken(here(uuid.NewString()))); after != missing || !strings.HasPrefix(after, "404 ") {
				t.Errorf("a token with a cut at a document written after it: %s\nat an id that is none: %s", after, missing)
			}
		})
	}
	t.Run("by what is sent, with no look-up", func(t *testing.T) {
		list, here := "/api/v2/issues/"+rig.issue+"/artifacts", "/api/v2/made-up-artifacts?issue="+rig.issue
		same(t, "the list today", read(list), read(here))
		undecodable(t, list, here, "INVALID_AS_OF", "")
		same(t, "the list at the cut", read(testserver.WithAsOf(t, list, cut)), read(testserver.WithAsOf(t, here, cut)))
		requireRefused(t, "two issues for the list", read(here+"&issue="+rig.other), http.StatusBadRequest, "INVALID_INPUT", "issue is given 2 times")
		requireRefused(t, "a past time for the case that has none", read("/api/v2/made-up-artifacts?as_of="+cut.String()), http.StatusBadRequest, "INVALID_INPUT", "as_of is taken with issue, and not with none")
	})
}

// A read whose case is looked up in the path tells nobody what the address of the case hid, and
// looks up nothing for a name that the store can't hold.
func TestALookUpByThePathTellsNothingThatIsHidden(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	const stranger = "stranger@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, stranger, "full", "")
	things := map[string]lookedUp{openNote: {"note", repeatsOpen, rig.issue}, hiddenNote: {"note", repeatsHidden, rig.other}, hiddenVote: {"vote", repeatsHidden, rig.other}}
	var looked atomic.Int32
	note, vote := faultEntry(http.MethodGet, "/issues/{key}/made-up-note", nil), faultEntry(http.MethodGet, "/issues/{key}/made-up-vote", nil)
	note.Handler, vote.Handler = echoed, echoed
	found := map[string]string{"key": "key"}
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/made-up-things/{id}", Versions: core.OnlyV2ForAPI, Shape: note.Shape,
		Refusals: []apicode.Refusal{{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}},
		By: core.CaseChoice{Fields: []string{"id"}, Finds: []string{"key"}, Names: []string{"note", "vote"},
			Pick: func(_ *http.Request, sent *core.CaseFields, viewer func() (model.Viewer, error)) (string, error) {
				looked.Add(1)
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
	})
	const address = "/api/v2/made-up-things/"
	if answer := rig.Serve(httptest.NewRequest(http.MethodGet, address+openNote, nil)); answer.Code != http.StatusUnauthorized || looked.Load() != 0 {
		t.Errorf("without a credential: answered %d %s after %d look-ups, want 401 and none", answer.Code, answer.Body.String(), looked.Load())
	}
	read := func(id string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(apitest.WithPerson(httptest.NewRequest(http.MethodGet, address+id, nil), stranger))
	}
	requireRefused(t, "a name that holds a zero byte", read("note%00"), http.StatusBadRequest, "INVALID_INPUT")
	if looked.Load() != 0 {
		t.Errorf("a name that holds a zero byte was looked up")
	}
	missing := read("note-missing")
	requireRefused(t, "a missing thing", missing, http.StatusNotFound, "ISSUE_NOT_FOUND")
	for _, id := range []string{hiddenNote, hiddenVote} {
		if hidden := read(id); answerOf(hidden) != answerOf(missing) {
			t.Errorf("the hidden %s: %s\na missing thing: %s", id, answerOf(hidden), answerOf(missing))
		}
	}
	if answer := read(openNote); answer.Code != http.StatusOK {
		t.Errorf("a note in an open project: answered %d %s, want 200", answer.Code, answer.Body.String())
	}
}

// A client that leaves while its sign-in is read stands in the log as one that left, with no
// error of the server.
func TestAClientThatLeavesASwitchIsNoErrorOfTheServer(t *testing.T) {
	t.Parallel()
	logged := &apitest.LogBuffer{}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Register: apptest.RegisterModules, Logger: slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	issue := testserver.SeedProject(t, rig, repeatsOpen, repeatsOpen).Issue
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, switchedResultsRow(t, rig.Served))
	for route, stated := range map[string]struct {
		target string
		body   map[string]any
	}{
		"/api/v2/issues/{key}/results": {"/api/v2/issues/" + issue + "/results", nil},
		"/api/v2/results":              {"/api/v2/results", map[string]any{"kind": "check", "issue": issue}},
	} {
		left, leave := context.WithCancel(t.Context())
		leave()
		request := apitest.NewDispatchRequest(t, http.MethodPost, stated.target, apitest.ResultBody("k1", "pass", apitest.HeadCommit, stated.body), apitest.BrokerTestPerson)
		rig.Serve(request.WithContext(left))
		if lines := apitest.RouteLines(t, logged, http.MethodPost, route); !apitest.OneLineReads(lines, accesslog.StatusClientClosed) {
			t.Errorf("%s: the request lines are %q, want one with status %d", route, lines, accesslog.StatusClientClosed)
		}
		if faults := apitest.ErrorLines(logged); len(faults) != 0 {
			t.Errorf("%s: a request whose client left wrote level=ERROR lines:\n%s", route, strings.Join(faults, "\n"))
		}
	}
}

type signInAway struct{}

func (signInAway) Login(*http.Request) (string, error) {
	return "", errors.New("the sign-in store is away")
}

// A server that can't read who is calling says so once, however many cases the address has.
func TestAFailureToReadTheCallerIsLoggedOnceAtASwitch(t *testing.T) {
	t.Parallel()
	logged := &apitest.LogBuffer{}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Register: apptest.RegisterModules, Identity: signInAway{}, Logger: slog.New(slog.NewTextHandler(logged, nil)),
	})
	handler := testserver.BesideRows(rig.Served, rig.Handler, switchedResultsRow(t, rig.Served))
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/api/v2/results", strings.NewReader(`{"kind":"check"}`)))
	if faults := apitest.ErrorLines(logged); answer.Code != http.StatusInternalServerError || len(faults) != 1 {
		t.Errorf("answered %d %s with %d ERROR lines, want 500 and one:\n%s", answer.Code, answer.Body.String(), len(faults), strings.Join(faults, "\n"))
	}
}

// The address under /api/v2 of a try can go while its route at /api/v1 stays: the try lives on as a
// case, and the server starts.
func TestTheServerStartsWithATryThatOnlyACaseServes(t *testing.T) {
	t.Parallel()
	registries := testserver.RegistriesInPlaceOf([]string{"POST /issues/{key}/results/dry-run"}, func(s *core.Server) core.RouteRow {
		return resultsRowOf(func(pattern string) core.RouteRowForTest {
			return testserver.RegisteredRow(s, http.MethodPost, pattern)
		})
	})
	rig := newSwitchRigOn(t, registering(registries))
	before := rig.written(t)
	for _, tried := range []struct {
		target, body string
		status       int
	}{
		{"/api/v2/issues/" + rig.issue + "/results/dry-run", `{` + switchedRest + `}`, http.StatusNotFound},
		{"/api/v1/issues/" + rig.issue + "/results/dry-run", `{` + switchedRest + `}`, http.StatusOK},
		{"/api/v2/results?dry_run=true", rig.check(""), http.StatusOK},
	} {
		if answer := rig.post(t, tried.target, tried.body, ""); answer.Code != tried.status {
			t.Errorf("POST %s: answered %d %s, want %d", tried.target, answer.Code, answer.Body.String(), tried.status)
		}
	}
	if after := rig.written(t); after != before {
		t.Errorf("the tries wrote: %s before, %s after", before, after)
	}
}
