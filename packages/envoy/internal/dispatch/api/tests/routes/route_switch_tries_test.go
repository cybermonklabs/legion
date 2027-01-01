//go:build testhooks

package routes_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

type triedPaint struct {
	Text   string `json:"text"`
	DryRun bool   `json:"dry_run"`
}

type triedPaintPost struct {
	Kind  string `json:"kind" enum:"paint"`
	Issue string `json:"issue"`
	triedPaint
}

type triedCountPost struct {
	Kind  string `json:"kind" enum:"count"`
	Issue string `json:"issue"`
	faultNote
}

func triedPosts(writes *atomic.Int32) core.RouteRowForTest {
	answers := func(writesOne bool) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			var sent triedPaint
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			tried := !writesOne || sent.DryRun
			if !tried {
				writes.Add(1)
			}
			core.WriteJSON(w, http.StatusOK, map[string]any{"entry": r.Pattern, "tried": tried})
		}
	}
	row, ofIssue := faultPosts(), map[string]string{"key": "issue"}
	row.Body.Arms["paint"], row.Body.Arms["count"] = reflect.TypeFor[triedPaintPost](), reflect.TypeFor[triedCountPost]()
	row.Cases["paint"] = core.Case{Entry: faultEntry(http.MethodPost, "/issues/{key}/made-up-paints", triedPaint{}), Path: ofIssue}
	counted := faultEntry(http.MethodPost, "/issues/{key}/made-up-counts", faultNote{})
	counted.Kind, counted.Scope = core.KindComputationForAPI, core.ScopeNoWriteForAPI
	row.DryRun["count"] = core.Case{Entry: counted, Path: ofIssue}
	for name := range row.Cases {
		changeCase(&row, name, func(held *core.Case) { held.Entry.Handler = answers(true) })
	}
	for name := range row.DryRun {
		changeDry(&row, name, func(held *core.Case) { held.Entry.Handler = answers(false) })
	}
	return row
}

func tokenForResults(t *testing.T, rig *switchRig) repeatSender {
	t.Helper()
	caller, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	rig.Broker.Says(token, apitest.ResultsOnlyToken(caller.Jkt, repeatsOpen))
	return repeatSender{"a token for results", func(t *testing.T, path string, body map[string]any, _ string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(caller.Presenting(t, http.MethodPost, path, token, body))
	}}
}

func readsAlone(says *ciphertoken.Introspection) {
	says.ProjectScope, says.Scope = cipheroauth.ProjectScopeReadPerson, cipheroauth.ScopeRead+" "+cipheroauth.ScopePerson
}

// A try writes nothing, whether the query or a case's own body asks for it. A kind that can only
// be tried is no kind without that word, and a token that only the tries admit reaches no write.
func TestATryAtASwitchNeverBecomesAWrite(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	var writes atomic.Int32
	row := triedPosts(&writes)
	for name := range row.DryRun {
		changeDry(&row, name, func(held *core.Case) { held.Entry.ResultsScope = true })
	}
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, row)
	person := agentOfThePerson(t, rig.BrokerTokenRig, "an agent of the person", repeatsOpen)
	narrow := tokenForResults(t, rig)
	for _, sent := range []struct {
		name, query, kind string
		members           map[string]any
		by                repeatSender
		status            int
		code              string
		words             []string
		writes            int32
	}{
		{name: "a note", kind: "note", by: person, status: http.StatusOK, writes: 1},
		{name: "a try of a note", kind: "note", query: "?dry_run=true", by: person, status: http.StatusOK},
		{name: "a note whose body asks for a try, which it has not", kind: "note", members: map[string]any{"dry_run": true}, by: person, status: http.StatusBadRequest, code: "INVALID_BODY", words: []string{"dry_run"}},
		{name: "a paint", kind: "paint", by: person, status: http.StatusOK, writes: 1},
		{name: "a paint whose body asks for a try", kind: "paint", members: map[string]any{"dry_run": true}, by: person, status: http.StatusOK},
		{name: "a try of a count", kind: "count", query: "?dry_run=true", by: person, status: http.StatusOK},
		{name: "a count with dry_run=false", kind: "count", query: "?dry_run=false", by: person, status: http.StatusBadRequest},
		{name: "a count", kind: "count", by: person, status: http.StatusBadRequest},
		{name: "a try of a count", kind: "count", query: "?dry_run=true", by: narrow, status: http.StatusOK},
		{name: "a try of a note", kind: "note", query: "?dry_run=true", by: narrow, status: http.StatusOK},
		{name: "a count", kind: "count", by: narrow, status: http.StatusForbidden, code: "RESULTS_ONLY_TOKEN"},
		{name: "a note", kind: "note", by: narrow, status: http.StatusForbidden, code: "RESULTS_ONLY_TOKEN"},
		{name: "a paint whose body asks for a try", kind: "paint", members: map[string]any{"dry_run": true}, by: narrow, status: http.StatusForbidden, code: "RESULTS_ONLY_TOKEN"},
	} {
		body := map[string]any{"kind": sent.kind, "issue": rig.issue, "text": "Hello."}
		maps.Copy(body, sent.members)
		before := writes.Load()
		answer := sent.by.send(t, "/api/v2/made-up-posts"+sent.query, body, uuid.NewString())
		said := sent.name + " by " + sent.by.name
		if answer.Code != sent.status || sent.code != "" && apitest.RefusalCode(answer.Body.Bytes()) != sent.code {
			t.Errorf("%s: answered %d %s, want %d %s", said, answer.Code, answer.Body.String(), sent.status, sent.code)
		}
		for _, word := range sent.words {
			if !strings.Contains(answer.Body.String(), word) {
				t.Errorf("%s: the answer does not hold %q: %s", said, word, answer.Body.String())
			}
		}
		if wrote := writes.Load() - before; wrote != sent.writes {
			t.Errorf("%s: %d writes, want %d", said, wrote, sent.writes)
		}
	}
}

// The document of the API says who may send a try where that is not who may send the write.
func TestTheDocumentOfTheAPINamesEachTryWithARuleOfItsOwn(t *testing.T) {
	t.Parallel()
	row := triedPosts(new(atomic.Int32))
	row.DryRun["vote"] = row.Cases["vote"]
	route := requestkit.MountRowForTest(row)[0]
	cases, _ := api.CaseExtensionsForTest(route, map[string]any{})["x-cases"].(map[string]map[string]any)
	if names, want := slices.Sorted(maps.Keys(cases)), []string{"count (dry_run)", "note", "note (dry_run)", "paint", "vote"}; !slices.Equal(names, want) {
		t.Fatalf("x-cases names %q, want %q", names, want)
	}
	if reflect.DeepEqual(cases["note"], cases["note (dry_run)"]) || !reflect.DeepEqual(cases["count (dry_run)"], cases["note (dry_run)"]) {
		t.Errorf("x-cases gives a note %v, its try %v and the try of a count %v, want the two tries alike and not as the write", cases["note"], cases["note (dry_run)"], cases["count (dry_run)"])
	}
}

// Each case holds a body to its own limit, also for a caller whom another case with a larger one
// takes, with the refusal that the address of the case gives.
func TestASwitchHoldsABodyToTheLimitOfItsCase(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	row := triedPosts(new(atomic.Int32))
	changeCase(&row, "note", func(held *core.Case) {
		held.Entry.BodyLimit, held.Entry.ResultsScope = core.BodyLimitOf(300, core.ErrJSONTooLarge), true
	})
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, row, row.Cases["note"].Entry)
	narrow := tokenForResults(t, rig)
	text := strings.Repeat("a", 600)
	for _, by := range []repeatSender{narrow, agentOfThePerson(t, rig.BrokerTokenRig, "an agent of the person", repeatsOpen)} {
		old := by.send(t, "/api/v2/issues/"+rig.issue+"/made-up-notes", map[string]any{"text": text}, uuid.NewString())
		switched := by.send(t, "/api/v2/made-up-posts", map[string]any{"kind": "note", "issue": rig.issue, "text": text}, uuid.NewString())
		if old.Code != http.StatusRequestEntityTooLarge || answerOf(switched) != answerOf(old) {
			t.Errorf("a note over its limit by %s: %s\nwant what the address of the case answers: %s", by.name, answerOf(switched), answerOf(old))
		}
		if short := by.send(t, "/api/v2/made-up-posts", map[string]any{"kind": "note", "issue": rig.issue, "text": "Hello."}, uuid.NewString()); short.Code != http.StatusOK {
			t.Errorf("a short note by %s: answered %d %s, want 200", by.name, short.Code, short.Body.String())
		}
	}
	paint := agentOfThePerson(t, rig.BrokerTokenRig, "an agent of the person", repeatsOpen)
	if answer := paint.send(t, "/api/v2/made-up-posts", map[string]any{"kind": "paint", "issue": rig.issue, "text": text}, uuid.NewString()); answer.Code != http.StatusOK {
		t.Errorf("a paint as long: answered %d %s, want 200", answer.Code, answer.Body.String())
	}
}

// A list that shows a limited member nothing says so at a route with cases too, and names the
// address that the member called.
func TestALimitedMemberIsToldAtASwitchThatTheListIsNotForThem(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	entry := testserver.ServedRow(t, rig.Served, http.MethodGet, "/broadcasts")
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/made-up-broadcasts", Versions: core.OnlyV2ForAPI, Query: entry.Query, Shape: entry.Shape, List: entry.List,
		Cases: core.Cases{"broadcast": {Entry: entry}},
	})
	const limited = "limited@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", repeatsOpen)
	read := func(target, person string) *httptest.ResponseRecorder {
		return rig.Serve(apitest.WithPerson(httptest.NewRequest(http.MethodGet, target, nil), person))
	}
	for person, status := range map[string]int{limited: http.StatusForbidden, apitest.BrokerTestPerson: http.StatusOK} {
		old, switched := read("/api/v2/broadcasts", person), read("/api/v2/made-up-broadcasts", person)
		if old.Code != status || switched.Code != old.Code || switched.Body.String() != strings.ReplaceAll(old.Body.String(), "/api/v2/broadcasts", "/api/v2/made-up-broadcasts") {
			t.Errorf("%s: the switch answered %d %s\nthe address of the case %d %s\nwant %d", person, switched.Code, switched.Body.String(), old.Code, old.Body.String(), status)
		}
	}
	caller, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	rig.Broker.Says(token, apitest.ResultsOnlyToken(caller.Jkt, repeatsOpen))
	long := map[string]any{"text": strings.Repeat("a", int(core.MaxJSONRequestBytesForTest))}
	old := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/broadcasts", token, long))
	if switched := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/made-up-broadcasts", token, long)); old.Code != http.StatusForbidden || answerOf(switched) != answerOf(old) {
		t.Errorf("a token for results with a long body at a read: the switch answered %s\nthe address of the case %s", answerOf(switched), answerOf(old))
	}
}
