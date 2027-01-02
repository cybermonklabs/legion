//go:build testhooks

package routes_test

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type ownedNote struct {
	Key     string `json:"key"`
	ID      string `json:"id"`
	Project string `json:"project"`
}

type ownedNoteOutput struct{ Body ownedNote }

type ownedNoteRead struct {
	routing.Chain
	Issue   routing.Optional[string] `query:"issue"`
	Project routing.Optional[string] `query:"project"`
	Agent   routing.Optional[string] `query:"agent"`
	IDs     []string                 `query:"ids"`
	Slug    string                   `query:"slug"`
	Include string                   `query:"include"`
}

type ownedNoteWrite struct {
	routing.Chain
	Body ownedNoteMembers
}

type ownedNoteMembers struct {
	Issue   *string  `json:"issue"`
	Project *string  `json:"project"`
	Agent   *string  `json:"agent"`
	Lines   []string `json:"lines"`
	Text    string   `json:"text" maxLength:"9"`
}

type postNoteWrite struct {
	routing.Chain
	ID   string `path:"id"`
	Body ownedNoteMembers
}

type defaultNoteRead struct {
	routing.Chain
	Issue   string                   `query:"issue" default:"SEEN-1"`
	Project routing.Optional[string] `query:"project"`
}

type bodilessNoteWrite struct {
	routing.Chain
	Body *ownedNoteMembers
}

type issueNoteRead struct {
	routing.Chain
	Issue string `query:"issue" required:"true"`
}

type issueNoteWrite struct {
	routing.Chain
	Body issueNoteMembers
}

type issueNoteMembers struct {
	Issue string `json:"issue" required:"true" minLength:"3"`
	Text  string `json:"text" maxLength:"9"`
}

var ownersOfNotes = []routing.OwnerKey{
	{Name: "issue", Of: routing.ProjectPathIssue},
	{Name: "project", Of: routing.ProjectPathProject},
	{Name: "agent", Of: routing.ProjectPathSession},
}

func ownedNotePolicy(owner routing.OwnerKeys) routing.Policy {
	return routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightOwner, Owner: owner,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Versions: routing.OnlyV2,
	}
}

func readNotesPolicy() routing.Policy {
	keys := slices.Clone(ownersOfNotes)
	keys[0].NoneIsFilter, keys[2].FullMembersOnly = true, true
	return ownedNotePolicy(routing.OwnerKeys{In: routing.PartQuery, Keys: append(keys, routing.OwnerKey{Name: "ids", HandlerChecks: true})})
}

func writeNotesPolicy() routing.Policy {
	policy := ownedNotePolicy(routing.OwnerKeys{In: routing.PartBody, Keys: ownersOfNotes})
	policy.Read, policy.Scope = routing.Read{}, routing.ScopeOwner
	return policy
}

func ownedNotes[I any, H interface {
	*I
	Owner() routing.DecidedOwner
}](method, path string, policy routing.Policy, ran *[]ownedNote) routing.Binding {
	operation := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[I, ownedNoteOutput]{
		Huma: huma.Operation{Method: method, Path: path, Description: "Notes of one owner."}, Policy: policy,
	})
	return routing.Bind(operation, func(_ context.Context, in *I) (*ownedNoteOutput, error) {
		owner := H(in).Owner()
		note := ownedNote{Key: owner.Key, ID: owner.ID, Project: owner.Project}
		if owner.None() {
			note.Key = "no owner"
		}
		*ran = append(*ran, note)
		return &ownedNoteOutput{Body: note}, nil
	}, routing.Hooks{})
}

type ownerRig struct {
	*testserver.BrokerTokenRig
	sent   *storetest.SentStatements
	caller *testserver.BrokerCaller
	ran    []ownedNote
}

func newOwnerRig(t *testing.T) *ownerRig {
	t.Helper()
	sent := &storetest.SentStatements{}
	rig := &ownerRig{sent: sent, caller: testserver.NewBrokerCaller(t),
		BrokerTokenRig: testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)})}
	for _, key := range []string{apitest.BrokerTestProject, "SEEN", "HIDDEN"} {
		apitest.SeedExec(t, rig.Database, "the project "+key, `insert into projects (key, name, default_assignee) values ($1, $1, 'bob')`, key)
		apitest.SeedExec(t, rig.Database, "the issue of "+key, `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1::text || '-1', $1::text, 1, 'One', 'todo', '{"kind":"user","id":"bob"}', 'U')`, key)
	}
	apitest.SeedExec(t, rig.Database, "HIDDEN made private", `update projects set visibility = 'private', owner = 'bob' where key = 'HIDDEN'`)
	judge := apitest.ReadOnlyToken(rig.caller.Jkt)
	judge.Service = "dispatch-judge"
	rig.Broker.Says("judge", judge)
	rig.Broker.Says("session", apitest.LiveNamedToken(rig.caller.Jkt))
	return rig
}

func (rig *ownerRig) ask(t *testing.T, server http.Handler, caller, method, path string, body any, key string) *httptest.ResponseRecorder {
	t.Helper()
	var request *http.Request
	if caller == "judge" || caller == "session" {
		request = rig.caller.Presenting(t, method, path, caller, body)
	} else if strings.HasPrefix(caller, "Bearer ") {
		request = apitest.NewDispatchRequest(t, method, path, body, "")
		request.Header.Del("X-Dispatch-User")
		request.Header.Set("Authorization", caller)
	} else {
		request = apitest.NewDispatchRequest(t, method, path, body, caller)
	}
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	rig.ran = nil
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	return response
}

func (rig *ownerRig) works(t *testing.T, name string, response *httptest.ResponseRecorder, want ownedNote) {
	t.Helper()
	if response.Code != http.StatusOK || len(rig.ran) != 1 || rig.ran[0] != want {
		t.Errorf("%s: answered %d %s, and the handler got %v, want 200 and the owner %v", name, response.Code, response.Body, rig.ran, want)
	}
}

func (rig *ownerRig) refuses(t *testing.T, name string, response *httptest.ResponseRecorder, status int, code, says string) {
	t.Helper()
	if refusal := apitest.GateRefusalOf(response); response.Code != status || refusal.Code != code || !strings.Contains(response.Body.String(), says) || len(rig.ran) != 0 {
		t.Errorf("%s: answered %d %s after %d runs of the handler, want %d %s with %q and no run", name, response.Code, response.Body, len(rig.ran), status, code, says)
	}
}

// TestAReadIsHeldToTheOneOwnerThatItsQueryNames: an operation that states owner keys gets the one thing
// that the query names, with its project. No key, two, a repeated or an empty one is refused. A thing
// that the caller may not see and one that is not there get one answer, and a session is never missing.
func TestAReadIsHeldToTheOneOwnerThatItsQueryNames(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	server := served(t, rig.Deps, ownedNotes[ownedNoteRead](http.MethodGet, "/scratch-notes", readNotesPolicy(), &rig.ran))
	read := func(caller, query string) *httptest.ResponseRecorder {
		return rig.ask(t, server, caller, http.MethodGet, "/api/v2/scratch-notes"+query, nil, "")
	}
	for query, want := range map[string]ownedNote{
		"?issue=SEEN-1":              {"issue", "SEEN-1", "SEEN"},
		"?project=SEEN":              {"project", "SEEN", "SEEN"},
		"?project=%20SEEN%20":        {"project", "SEEN", "SEEN"},
		"?agent=a-session-long-gone": {"agent", "a-session-long-gone", ""},
		"?ids=one,two":               {"ids", "one,two", ""},
		"?ids=one&ids=two":           {"ids", "one,two", ""},
		"?issue=none&project=SEEN":   {"project", "SEEN", "SEEN"},
		"?project=SEEN&slug=notes":   {"project", "SEEN", "SEEN"},
	} {
		rig.works(t, query, read("alice", query), want)
	}
	rig.works(t, "the owner of a private project", read("bob", "?issue=HIDDEN-1"), ownedNote{"issue", "HIDDEN-1", "HIDDEN"})

	for query, says := range map[string]string{
		"":                             "name exactly one of issue, project, agent, ids in the query",
		"?slug=notes":                  "name exactly one of",
		"?issue=none":                  "name exactly one of",
		"?issue=SEEN-1&project=SEEN":   "name exactly one of",
		"?issue=HIDDEN-1&ids=one":      "name exactly one of",
		"?issue=HIDDEN-1&issue=SEEN-1": "issue is given 2 times; it takes one value",
		"?issue=none&issue=SEEN-1":     "issue is given 2 times; it takes one value",
		"?issue=":                      "issue is given with no value",
		"?ids=":                        "ids is given with no value",
		"?agent=%20":                   "agent is given with no value",
		"?issue=%zz":                   "the query cannot be read",
		"?issue=SEEN-1;project=SEEN":   "the query cannot be read",
	} {
		rig.refuses(t, cmp.Or(query, "no query"), read("alice", query), http.StatusBadRequest, "INVALID_INPUT", says)
	}

	for _, gone := range []struct{ key, code, hidden, missing string }{
		{"issue", "ISSUE_NOT_FOUND", "HIDDEN-1", "NOBODY-1"},
		{"issue", "ISSUE_NOT_FOUND", "HIDDEN-1", "no issue key"},
		{"project", "PROJECT_NOT_FOUND", "HIDDEN", "NOBODY"},
	} {
		hidden := read("alice", "?"+url.Values{gone.key: {gone.hidden}}.Encode())
		rig.refuses(t, gone.key+" "+gone.hidden, hidden, http.StatusNotFound, gone.code, "not found")
		missing := read("alice", "?"+url.Values{gone.key: {gone.missing}}.Encode())
		rig.refuses(t, gone.key+" "+gone.missing, missing, http.StatusNotFound, gone.code, "not found")
		if hidden.Body.String() != missing.Body.String() {
			t.Errorf("a hidden %s answered %s and a missing one %s, want one answer", gone.key, hidden.Body, missing.Body)
		}
	}

	trips := func(query string) int {
		from := rig.sent.RoundTripCount()
		read("alice", query)
		return rig.sent.RoundTripCount() - from
	}
	trips("?ids=one")
	unread := trips("?ids=one")
	for query, more := range map[string]int{"?issue=SEEN-1": 1, "?project=SEEN": 1, "?agent=one": 0} {
		if got := trips(query) - unread; got != more {
			t.Errorf("%s took %d round trips more than a key that the handler checks, want %d", query, got, more)
		}
	}

	apitest.SeedExec(t, rig.Database, "alice made a restricted member", `insert into people (email, member_kind) values ('alice', 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`)
	rig.refuses(t, "a restricted member at agent", read("alice", "?agent=one"), http.StatusForbidden, "RESTRICTED_MEMBER", "with agent")
	rig.works(t, "a restricted member at ids", read("alice", "?ids=one"), ownedNote{"ids", "one", ""})
}

// TestTheInputHoldsNoOwnerBesideTheDecidedOne: the input's field for the key that a request names holds what
// its Owner says, and the fields of the other keys are empty.
func TestTheInputHoldsNoOwnerBesideTheDecidedOne(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	var owner routing.DecidedOwner
	var fields map[string]string
	operation := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[ownedNoteRead, ownedNoteOutput]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch-notes", Description: "Notes of one owner."}, Policy: readNotesPolicy(),
	})
	server := served(t, rig.Deps, routing.Bind(operation, func(_ context.Context, in *ownedNoteRead) (*ownedNoteOutput, error) {
		owner, fields = in.Owner(), map[string]string{}
		for key, field := range map[string]routing.Optional[string]{"issue": in.Issue, "project": in.Project, "agent": in.Agent} {
			if field.Set || field.Value != "" {
				fields[key] = field.Value
			}
		}
		return &ownedNoteOutput{}, nil
	}, routing.Hooks{}))
	for key, id := range map[string]string{"issue": "SEEN-1", "project": "SEEN", "agent": "one"} {
		response := rig.ask(t, server, "alice", http.MethodGet, "/api/v2/scratch-notes?"+url.Values{key: {id}}.Encode(), nil, "")
		if response.Code != http.StatusOK || owner.Key != key || owner.ID != id || !maps.Equal(fields, map[string]string{key: id}) {
			t.Errorf("%s=%s answered %d %s with the owner %v and the fields %v, want that one in both", key, id, response.Code, response.Body, owner, fields)
		}
	}
}

// TestAnOperationMayNameNoOwner: where OrNone allows it, a request with no owner key reaches the handler
// with no owner. Two keys and an empty one are refused as elsewhere.
func TestAnOperationMayNameNoOwner(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	policy := ownedNotePolicy(routing.OwnerKeys{In: routing.PartQuery, OrNone: true, Keys: ownersOfNotes})
	server := served(t, rig.Deps, ownedNotes[ownedNoteRead](http.MethodGet, "/scratch-notes", policy, &rig.ran))
	read := func(query string) *httptest.ResponseRecorder {
		return rig.ask(t, server, "alice", http.MethodGet, "/api/v2/scratch-notes"+query, nil, "")
	}
	rig.works(t, "no owner", read(""), ownedNote{Key: "no owner"})
	rig.works(t, "one owner", read("?issue=SEEN-1"), ownedNote{"issue", "SEEN-1", "SEEN"})
	rig.refuses(t, "a hidden owner", read("?issue=HIDDEN-1"), http.StatusNotFound, "ISSUE_NOT_FOUND", "not found")
	rig.refuses(t, "two owners", read("?issue=SEEN-1&project=SEEN"), http.StatusBadRequest, "INVALID_INPUT", "name at most one of")
	rig.refuses(t, "an empty owner", read("?issue="), http.StatusBadRequest, "INVALID_INPUT", "issue is given with no value")
}

// TestAWriteBelongsToTheOneOwnerThatItsBodyNames: a write is held to the project of the thing that its
// body names, or to the session, and a refused write claims no Idempotency-Key.
func TestAWriteBelongsToTheOneOwnerThatItsBodyNames(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	server := served(t, rig.Deps, ownedNotes[ownedNoteWrite](http.MethodPost, "/scratch-notes", writeNotesPolicy(), &rig.ran))
	write := func(caller, body, key string) *httptest.ResponseRecorder {
		return rig.ask(t, server, caller, http.MethodPost, "/api/v2/scratch-notes", json.RawMessage(body), key)
	}
	for _, sent := range []struct {
		caller, body string
		want         ownedNote
	}{
		{"alice", `{"issue":"SEEN-1"}`, ownedNote{"issue", "SEEN-1", "SEEN"}},
		{"alice", `{"issue":"SEEN-1","Issue":"HIDDEN-1"}`, ownedNote{"issue", "SEEN-1", "SEEN"}},
		{"alice", `{"issue":null,"project":"SEEN","text":"one"}`, ownedNote{"project", "SEEN", "SEEN"}},
		{"alice", `{"agent":"a-session-long-gone"}`, ownedNote{"agent", "a-session-long-gone", ""}},
		{"bob", `{"project":"HIDDEN"}`, ownedNote{"project", "HIDDEN", "HIDDEN"}},
		{"session", `{"issue":"BRK-1"}`, ownedNote{"issue", "BRK-1", "BRK"}},
		{"session", `{"issue":"SEEN-1"}`, ownedNote{"issue", "SEEN-1", "SEEN"}},
		{"session", `{"agent":"` + apitest.BrokerTestSession + `"}`, ownedNote{"agent", apitest.BrokerTestSession, ""}},
	} {
		rig.works(t, sent.caller+" "+sent.body, write(sent.caller, sent.body, ""), sent.want)
	}
	for at, sent := range []struct {
		caller, body string
		status       int
		code, says   string
	}{
		{"alice", `{"text":"one"}`, http.StatusBadRequest, "INVALID_INPUT", "name exactly one of issue, project, agent in the body"},
		{"alice", `{"issue":"SEEN-1","agent":"one"}`, http.StatusBadRequest, "INVALID_INPUT", "name exactly one of"},
		{"alice", `{"issue":"SEEN-1","issue":"HIDDEN-1"}`, http.StatusBadRequest, "INVALID_INPUT", "duplicate"},
		{"alice", `{"Issue":"SEEN-1"}`, http.StatusBadRequest, "INVALID_INPUT", "name exactly one of"},
		{"alice", `{"issue":""}`, http.StatusBadRequest, "INVALID_INPUT", "issue is given with no value"},
		{"alice", `{"issue":1}`, http.StatusBadRequest, "INVALID_INPUT", "body.issue: expected string"},
		{"alice", `["issue"]`, http.StatusBadRequest, "INVALID_INPUT", "expected object"},
		{"alice", `{"agent":"one/two"}`, http.StatusBadRequest, "INVALID_INPUT", "is not a session id"},
		{"alice", `{"issue":"HIDDEN-1"}`, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue not found"},
		{"alice", `{"issue":"NOBODY-1"}`, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue not found"},
		{"alice", `{"issue":"SEEN-1\u0000"}`, http.StatusBadRequest, "INVALID_INPUT", "issue holds"},
		{"alice", `{"project":"HIDDEN"}`, http.StatusNotFound, "PROJECT_NOT_FOUND", "project not found"},
		{"alice", `{"issue":"HIDDEN-1","text":"a text too long"}`, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue not found"},
		{"session", `{"issue":"HIDDEN-1"}`, http.StatusForbidden, "PROJECT_SCOPE", ""},
		{"session", `{"issue":"NOBODY-1"}`, http.StatusForbidden, "PROJECT_SCOPE", ""},
		{"session", `{"project":"HIDDEN"}`, http.StatusForbidden, "PROJECT_SCOPE", ""},
		{"session", `{"agent":"another-session"}`, http.StatusForbidden, "SESSION_SCOPE", "another-session"},
	} {
		key := "refused-" + string(rune('a'+at))
		rig.refuses(t, sent.caller+" "+sent.body, write(sent.caller, sent.body, key), sent.status, sent.code, sent.says)
		rig.works(t, "the key of "+sent.body, write(sent.caller, `{"issue":"SEEN-1"}`, key), ownedNote{"issue", "SEEN-1", "SEEN"})
	}
}

// TestTheIDOfAPathDoesNotSpeakForTheOwner: an operation whose path names a post that its caller may answer
// is held to the project of the thing that its body names.
func TestTheIDOfAPathDoesNotSpeakForTheOwner(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	policy := writeNotesPolicy()
	policy.Caller = routing.Caller{Kind: routing.CallerBearer, Refusal: apicode.AcceptForbidden}
	policy.Refusals = []apicode.Refusal{{Condition: apicode.AcceptNotTheRecipient, Code: apicode.AcceptForbidden}}
	policy.IDs = &routing.IDRoute{Reason: "the id of a post"}
	server := served(t, rig.Deps, ownedNotes[postNoteWrite](http.MethodPost, "/scratch-posts/{id}/notes", policy, &rig.ran))
	const post = "0b1d6a52-6f0e-4c4b-9d43-5a3c1f8e7a10"
	apitest.SeedExec(t, rig.Database, "a post to the session", `insert into comments (id, direct_session_id, author, body)
		values ($1, $2, '{"kind":"user","id":"alice"}', 'One')`, post, apitest.BrokerTestSession)
	for _, body := range []string{`{"issue":"HIDDEN-1"}`, `{"project":"HIDDEN"}`, `{"issue":"NOBODY-1"}`} {
		rig.refuses(t, body, rig.ask(t, server, "session", http.MethodPost, "/api/v2/scratch-posts/"+post+"/notes", json.RawMessage(body), ""),
			http.StatusForbidden, "PROJECT_SCOPE", "")
	}
}

// TestAWriteToAClosedIssueThatItsRequestNamesIsRefused: an operation that refuses a closed owner reads the
// issue that the owner key names, and lets a write to any other owner pass.
func TestAWriteToAClosedIssueThatItsRequestNamesIsRefused(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	policy := writeNotesPolicy()
	policy.RefusesClosedOwner = true
	server := served(t, rig.Deps, ownedNotes[ownedNoteWrite](http.MethodPost, "/scratch-notes", policy, &rig.ran))
	write := func(body, key string) *httptest.ResponseRecorder {
		return rig.ask(t, server, "alice", http.MethodPost, "/api/v2/scratch-notes", json.RawMessage(body), key)
	}
	apitest.SeedExec(t, rig.Database, "BRK-1 closed", `update issues set status = 'done', closed_at = now() where key = 'BRK-1'`)
	rig.refuses(t, "a closed issue", write(`{"issue":"BRK-1"}`, "one-key"), http.StatusConflict, "ISSUE_CLOSED", "")
	rig.works(t, "an open issue", write(`{"issue":"SEEN-1"}`, "one-key"), ownedNote{"issue", "SEEN-1", "SEEN"})
	rig.works(t, "the project of a closed issue", write(`{"project":"BRK"}`, ""), ownedNote{"project", "BRK", "BRK"})
	rig.works(t, "an agent", write(`{"agent":"one"}`, ""), ownedNote{"agent", "one", ""})
}

// TestAWriteMayNameItsOwnerInItsQuery: a write that takes no JSON body names its owner in the query and
// is held to it as another is. One Idempotency-Key with two owners is two requests.
func TestAWriteMayNameItsOwnerInItsQuery(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	policy := writeNotesPolicy()
	policy.Owner.In = routing.PartQuery
	server := served(t, rig.Deps, ownedNotes[ownedNoteRead](http.MethodPost, "/scratch-notes", policy, &rig.ran))
	write := func(caller, query, key string) *httptest.ResponseRecorder {
		return rig.ask(t, server, caller, http.MethodPost, "/api/v2/scratch-notes"+query, nil, key)
	}
	rig.works(t, "a person's write", write("alice", "?issue=SEEN-1", "one-key"), ownedNote{"issue", "SEEN-1", "SEEN"})
	rig.refuses(t, "another owner under the key", write("alice", "?issue=BRK-1", "one-key"), http.StatusUnprocessableEntity, "KEY_REUSED", "")
	rig.refuses(t, "two owners", write("alice", "?issue=SEEN-1&project=SEEN", ""), http.StatusBadRequest, "INVALID_INPUT", "name exactly one of")
	rig.refuses(t, "a hidden owner", write("alice", "?issue=HIDDEN-1", ""), http.StatusNotFound, "ISSUE_NOT_FOUND", "issue not found")
	rig.works(t, "a session's write", write("session", "?issue=BRK-1", ""), ownedNote{"issue", "BRK-1", "BRK"})
	rig.refuses(t, "a session's write to a hidden issue", write("session", "?issue=HIDDEN-1", ""), http.StatusForbidden, "PROJECT_SCOPE", "")
	rig.refuses(t, "a session's write for another", write("session", "?agent=another-session", ""), http.StatusForbidden, "SESSION_SCOPE", "another-session")
}

// TestAWriteWithoutItsOptionalBodyNamesNoOwner: a request that leaves out a body that it may leave out
// names none of the keys that stand in it, and is refused as one whose body names none. So is a write that
// is judged before anyone sends it.
func TestAWriteWithoutItsOptionalBodyNamesNoOwner(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	policy := writeNotesPolicy()
	server := served(t, rig.Deps, ownedNotes[bodilessNoteWrite](http.MethodPost, "/scratch-notes", policy, &rig.ran))
	write := func(body any) *httptest.ResponseRecorder {
		return rig.ask(t, server, "alice", http.MethodPost, "/api/v2/scratch-notes", body, "")
	}
	const says = "name exactly one of issue, project, agent in the body"
	rig.works(t, "a body with one owner", write(map[string]any{"issue": "SEEN-1"}), ownedNote{"issue", "SEEN-1", "SEEN"})
	rig.refuses(t, "no body", write(nil), http.StatusBadRequest, "INVALID_INPUT", says)

	step := &core.RuleStep{Route: &core.ApiRoute{RouteRow: core.RouteRow{Owner: policy.Owner}}, SentPath: "/api/v2/scratch-notes"}
	judged, err := (&usecases.Server{}).JudgeOwner(t.Context(), nil, core.RuleCaller{}, step, nil)
	if err != nil || judged.Refusal == nil || !strings.Contains(judged.Refusal.Error(), says) {
		t.Errorf("the judge of a write with no body says %v, %v, want that it names no owner", judged.Refusal, err)
	}
	policy.Owner.OrNone = true
	if sent, err := policy.Owner.InMembers(nil); sent != nil || err != nil {
		t.Errorf("no members name %v, %v, want no owner and no refusal where the operation allows none", sent, err)
	}
}

// TestOneOwnerKeyAloneIsRequired: an operation with one key refuses a request without it, in the words
// for a missing input, before Huma holds the rest of the input to its tags. A caller whom the operation
// does not admit is told that and nothing of the thing.
func TestOneOwnerKeyAloneIsRequired(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	reads := ownedNotePolicy(routing.OwnerKeys{In: routing.PartQuery, Keys: ownersOfNotes[:1]})
	writes := writeNotesPolicy()
	writes.Owner.Keys = ownersOfNotes[:1]
	writes.Caller = routing.Caller{Kind: routing.CallerBearer, Refusal: apicode.HandoffForbidden}
	writes.Refusals = []apicode.Refusal{{Condition: apicode.HandoffFromCookie, Code: apicode.HandoffForbidden}}
	server := served(t, rig.Deps, ownedNotes[issueNoteRead](http.MethodGet, "/scratch-notes", reads, &rig.ran),
		ownedNotes[issueNoteWrite](http.MethodPost, "/scratch-notes", writes, &rig.ran))
	read := func(query string) *httptest.ResponseRecorder {
		return rig.ask(t, server, "alice", http.MethodGet, "/api/v2/scratch-notes"+query, nil, "")
	}
	rig.works(t, "the read of an issue", read("?issue=SEEN-1"), ownedNote{"issue", "SEEN-1", "SEEN"})
	rig.refuses(t, "the read of nothing", read(""), http.StatusBadRequest, "INVALID_INPUT", "issue is missing: give it in the query")
	rig.refuses(t, "the read of a hidden issue", read("?issue=HIDDEN-1"), http.StatusNotFound, "ISSUE_NOT_FOUND", "issue not found")

	write := func(caller, body string) *httptest.ResponseRecorder {
		return rig.ask(t, server, caller, http.MethodPost, "/api/v2/scratch-notes", json.RawMessage(body), "")
	}
	rig.works(t, "the write to an issue", write("session", `{"issue":"BRK-1"}`), ownedNote{"issue", "BRK-1", "BRK"})
	rig.refuses(t, "the write to nothing", write("session", `{"text":"one"}`), http.StatusBadRequest, "INVALID_INPUT", "issue is missing: give it in the body")
	for _, issue := range []string{"HIDDEN-1", "NOBODY-1"} {
		rig.refuses(t, "the write to "+issue, write("session", `{"issue":"`+issue+`"}`), http.StatusForbidden, "PROJECT_SCOPE", "")
		rig.refuses(t, "a person's write to "+issue, write("alice", `{"issue":"`+issue+`"}`), http.StatusForbidden, "HANDOFF_FORBIDDEN", "")
	}
	rig.refuses(t, "the write of a text too long to a hidden issue", write("session", `{"issue":"HIDDEN-1","text":"a text too long"}`), http.StatusForbidden, "PROJECT_SCOPE", "")
	rig.refuses(t, "a person's write to nothing", write("alice", `{}`), http.StatusForbidden, "HANDOFF_FORBIDDEN", "")
}

// TestAKeptAnswerIsGivenAgainToWhoStillSeesItsOwner: a repeat under an Idempotency-Key gets the answer
// that the first write got, while its sender may see the thing that it names, and the answer for a
// missing one afterwards.
func TestAKeptAnswerIsGivenAgainToWhoStillSeesItsOwner(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	server := served(t, rig.Deps, ownedNotes[ownedNoteWrite](http.MethodPost, "/scratch-notes", writeNotesPolicy(), &rig.ran))
	write := func(body string) *httptest.ResponseRecorder {
		return rig.ask(t, server, "alice", http.MethodPost, "/api/v2/scratch-notes", json.RawMessage(body), "one-key")
	}
	body := `{"issue":"SEEN-1"}`
	first := write(body)
	rig.works(t, "the first write", first, ownedNote{"issue", "SEEN-1", "SEEN"})
	repeat := write(body)
	if repeat.Code != http.StatusOK || repeat.Body.String() != first.Body.String() || len(rig.ran) != 0 || repeat.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Errorf("the repeat answered %d %s after %d runs, want the first answer %s again and no run", repeat.Code, repeat.Body, len(rig.ran), first.Body)
	}
	rig.refuses(t, "another owner under the key", write(`{"project":"SEEN"}`), http.StatusUnprocessableEntity, "KEY_REUSED", "")
	apitest.SeedExec(t, rig.Database, "SEEN made private", `update projects set visibility = 'private', owner = 'bob' where key = 'SEEN'`)
	hidden := write(body)
	rig.refuses(t, "the repeat of who sees the issue no more", hidden, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue not found")
	if hidden.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Error("the answer for a hidden owner says that it was kept")
	}
}

// TestAnotherAgentOfThePersonGetsAKeptAnswerByItsOwner: the agents of one person share their
// Idempotency-Keys. Where an operation states nothing of its kept answer, another agent gets the one of an
// issue or a project that it sees, and none of an agent. Where the operation states KeptNoProject, another
// agent gets none.
func TestAnotherAgentOfThePersonGetsAKeptAnswerByItsOwner(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name   string
		states routing.KeptAnswer
		body   string
		gets   bool
	}{
		{"an issue", routing.KeptUnstated, `{"issue":"SEEN-1"}`, true},
		{"a project", routing.KeptUnstated, `{"project":"SEEN"}`, true},
		{"an agent", routing.KeptUnstated, `{"agent":"one"}`, false},
		{"an issue, stated to name no project", routing.KeptNoProject, `{"issue":"SEEN-1"}`, false},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			rig := newOwnerRig(t)
			policy := writeNotesPolicy()
			policy.KeptAnswer = form.states
			server := served(t, rig.Deps, ownedNotes[ownedNoteWrite](http.MethodPost, "/scratch-notes", policy, &rig.ran))
			agent := func(name string) string {
				return "Bearer " + apitest.MintListingToken(t, server, "alice", name, []string{"SEEN"})
			}
			write := func(caller string) *httptest.ResponseRecorder {
				return rig.ask(t, server, caller, http.MethodPost, "/api/v2/scratch-notes", json.RawMessage(form.body), "one-key")
			}
			writer, another := agent("the writer"), agent("another agent")
			first := write(writer)
			if first.Code != http.StatusOK || len(rig.ran) != 1 {
				t.Fatalf("the write answered %d %s after %d runs, want 200 and one run", first.Code, first.Body, len(rig.ran))
			}
			again := func(name string, response *httptest.ResponseRecorder) {
				if response.Code != http.StatusOK || response.Body.String() != first.Body.String() || len(rig.ran) != 0 || response.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
					t.Errorf("the repeat of %s answered %d %s after %d runs, want the kept answer %s", name, response.Code, response.Body, len(rig.ran), first.Body)
				}
			}
			again("the writer", write(writer))
			if repeat := write(another); form.gets {
				again("another agent", repeat)
			} else {
				rig.refuses(t, "the repeat of another agent", repeat, http.StatusOK, "ANSWER_NOT_KEPT", "this agent did not write it")
			}
		})
	}
}

// TestTheJudgeChoosesOnlyTheValueThatAnOperationLeavesOpen: the judge reads an operation with the one
// query that it admits, whose Varies key names any issue that the judge may see.
func TestTheJudgeChoosesOnlyTheValueThatAnOperationLeavesOpen(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	policy := readNotesPolicy()
	policy.Judge = &routing.JudgeAdmission{Varies: "issue", Queries: []url.Values{{"slug": {"spec"}, "include": {"text"}}}}
	server := served(t, rig.Deps, ownedNotes[ownedNoteRead](http.MethodGet, "/scratch-notes", policy, &rig.ran))
	read := func(query string) *httptest.ResponseRecorder {
		return rig.ask(t, server, "judge", http.MethodGet, "/api/v2/scratch-notes?"+query, nil, "")
	}
	rig.works(t, "the judge's query", read("issue=SEEN-1&slug=spec&include=text"), ownedNote{"issue", "SEEN-1", "SEEN"})
	for _, query := range []string{
		"", "slug=spec&include=text", "issue=&slug=spec&include=text", "issue=SEEN-1&issue=SEEN-1&slug=spec&include=text",
		"project=SEEN&slug=spec&include=text", "issue=SEEN-1&project=SEEN&slug=spec&include=text", "issue=SEEN-1&slug=notes&include=text",
		"issue=SEEN-1&slug=spec", "issue=SEEN-1&slug=spec&include=text&session=one", "issue=SEEN-1&slug=spec&include=text&include=text", "issue=%zz",
		"issue=SEEN-1&slug=spec&include=text&extra=%zz",
	} {
		rig.refuses(t, "the judge with "+query, read(query), http.StatusUnauthorized, "UNAUTHORIZED", "")
	}
	hidden, missing := read("issue=HIDDEN-1&slug=spec&include=text"), read("issue=NOBODY-1&slug=spec&include=text")
	rig.refuses(t, "the judge with a hidden issue", hidden, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue not found")
	if hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Errorf("the judge got %d %s for a hidden issue and %d %s for a missing one, want one answer", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
}

// TestTheJudgeIsHeldToItsQueryAtAnOperationWithoutOwnerKeys: the judge sends one of the whole queries
// that the operation admits, and any other is refused before the handler runs.
func TestTheJudgeIsHeldToItsQueryAtAnOperationWithoutOwnerKeys(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	policy := ownedNotePolicy(routing.OwnerKeys{})
	policy.Sight, policy.Judge = routing.SightOwn, &routing.JudgeAdmission{Queries: []url.Values{{"slug": {"spec"}}}}
	operation := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[ownedNoteRead, ownedNoteOutput]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch-notes", Description: "Notes of nobody."}, Policy: policy,
	})
	server := served(t, rig.Deps, routing.Bind(operation, func(_ context.Context, in *ownedNoteRead) (*ownedNoteOutput, error) {
		rig.ran = append(rig.ran, ownedNote{Key: in.Slug})
		return &ownedNoteOutput{}, nil
	}, routing.Hooks{}))
	read := func(query string) *httptest.ResponseRecorder {
		return rig.ask(t, server, "judge", http.MethodGet, "/api/v2/scratch-notes"+query, nil, "")
	}
	rig.works(t, "the judge's query", read("?slug=spec"), ownedNote{Key: "spec"})
	for _, query := range []string{"", "?slug=notes", "?slug=spec&slug=spec", "?slug=spec&include=text", "?slug=spec&other=one", "?slug=%zz", "?slug=spec&extra=%zz"} {
		rig.refuses(t, "the judge with "+query, read(query), http.StatusUnauthorized, "UNAUTHORIZED", "")
	}
}

// TestAHandlerThatAsksForAnOwnerNeedsOwnerKeys: the owner of a request is there only where the policy
// states what names it, so a handler that asks for one elsewhere fails at its first request.
func TestAHandlerThatAsksForAnOwnerNeedsOwnerKeys(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	policy := ownedNotePolicy(routing.OwnerKeys{})
	policy.Sight = routing.SightOwn
	operation := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[ownedNoteRead, ownedNoteOutput]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch-notes", Description: "Notes of one owner."}, Policy: policy,
	})
	var failure any
	server := served(t, rig.Deps, routing.Bind(operation, func(_ context.Context, in *ownedNoteRead) (*ownedNoteOutput, error) {
		defer func() { failure = recover() }()
		return &ownedNoteOutput{Body: ownedNote{ID: in.Owner().ID}}, nil
	}, routing.Hooks{}))
	rig.ask(t, server, "alice", http.MethodGet, "/api/v2/scratch-notes?issue=SEEN-1", nil, "")
	if said, _ := failure.(string); !strings.Contains(said, "states no owner keys") {
		t.Errorf("the handler got %v, want a panic that names the missing owner keys", failure)
	}
}

// TestTheServerRefusesOwnerKeysThatItCannotHold: a server does not start with an operation whose owner
// keys it could not hold a request to, and its refusal says why.
func TestTheServerRefusesOwnerKeysThatItCannotHold(t *testing.T) {
	t.Parallel()
	start := func(method string, policy routing.Policy) string {
		var ran []ownedNote
		binding := ownedNotes[ownedNoteRead](method, "/scratch-notes", policy, &ran)
		if method != http.MethodGet {
			binding = ownedNotes[ownedNoteWrite](method, "/scratch-notes", policy, &ran)
		}
		return apptest.StartRefusal(t, append(app.Modules(), apptest.Serving("scratch", binding)), core.Deps{})
	}
	for _, sound := range []struct {
		method string
		policy routing.Policy
	}{{http.MethodGet, readNotesPolicy()}, {http.MethodPost, writeNotesPolicy()}} {
		if refusal := start(sound.method, sound.policy); refusal != "" {
			t.Errorf("the server refused the sound operation %s: %s", sound.method, refusal)
		}
	}
	for says, fault := range map[string]struct {
		method string
		breaks func(*routing.Policy)
	}{
		"it states an owner and names no key":                      {http.MethodGet, func(policy *routing.Policy) { policy.Owner.Keys = nil }},
		`its owner keys stand in "", not in the query or the body`: {http.MethodGet, func(policy *routing.Policy) { policy.Owner.In = "" }},
		"agent names a kind of thing that the server finds by no":  {http.MethodGet, func(policy *routing.Policy) { policy.Owner.Keys[2].Of = routing.ProjectPathMessage }},
		"the sight class sightOwner go together":                   {http.MethodGet, func(policy *routing.Policy) { policy.Sight = routing.SightFiltered }},
		"its owner keys stand in a JSON body, which it does not":   {http.MethodGet, func(policy *routing.Policy) { policy.Owner.In = routing.PartBody }},
		"its owner key issu is no field of its query":              {http.MethodGet, func(policy *routing.Policy) { policy.Owner.Keys[0].Name = "issu" }},
		"its owner key slug is no field of its body":               {http.MethodPost, func(policy *routing.Policy) { policy.Owner.Keys[0].Name = "slug" }},
		"its owner key ids holds no single text in its query": {http.MethodGet, func(policy *routing.Policy) {
			policy.Owner.Keys[0].Name = "ids"
			policy.Owner.Keys = policy.Owner.Keys[:1]
		}},
		"its owner key lines holds no single text in its body":  {http.MethodPost, func(policy *routing.Policy) { policy.Owner.Keys[0].Name = "lines" }},
		"its write scope is not owner":                          {http.MethodPost, func(policy *routing.Policy) { policy.Scope = routing.ScopeSession }},
		"the write scope owner needs a write that always names": {http.MethodPost, func(policy *routing.Policy) { policy.Owner.OrNone = true }},
		"its judge chooses the value of a key (Varies) by": {http.MethodGet, func(policy *routing.Policy) {
			policy.Judge = &routing.JudgeAdmission{Varies: "agent", Queries: []url.Values{{}}}
		}},
	} {
		policy := readNotesPolicy()
		if fault.method == http.MethodPost {
			policy = writeNotesPolicy()
		}
		policy.Owner.Keys = slices.Clone(policy.Owner.Keys)
		fault.breaks(&policy)
		if refusal := start(fault.method, policy); !strings.Contains(refusal, says) {
			t.Errorf("the server's start refused %q, want it to say %q", refusal, says)
		}
	}
	var ran []ownedNote
	secret := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[ownedNoteWrite, ownedNoteOutput]{
		Huma:   huma.Operation{Method: http.MethodPost, Path: "/scratch-notes", Description: "Notes of one owner."},
		Policy: writeNotesPolicy(), Body: routing.BodyForm{Sensitive: true},
	})
	for says, binding := range map[string]routing.Binding{
		"its owner key issue has a default": ownedNotes[defaultNoteRead](http.MethodGet, "/scratch-notes",
			ownedNotePolicy(routing.OwnerKeys{In: routing.PartQuery, Keys: ownersOfNotes[:2]}), &ran),
		"Huma does not read its request": ownedNotes[ownedNoteRead](http.MethodGet, "/scratch-notes", readNotesPolicy(), &ran).AtServedAddress(),
		"no layer looks into that": routing.Bind(secret, func(context.Context, *ownedNoteWrite) (*ownedNoteOutput, error) {
			return nil, nil
		}, routing.Hooks{}),
	} {
		if refusal := apptest.StartRefusal(t, append(app.Modules(), apptest.Serving("scratch", binding)), core.Deps{}); !strings.Contains(refusal, says) {
			t.Errorf("the server's start refused %q, want it to say %q", refusal, says)
		}
	}
}

// TestTheDocumentListsTheOwnerKeysOfAnOperation: the API document states as x-owner which keys name what an
// operation works on.
func TestTheDocumentListsTheOwnerKeysOfAnOperation(t *testing.T) {
	t.Parallel()
	for method, form := range map[string]struct {
		facts routing.OperationFacts
		want  string
	}{
		http.MethodGet: {routing.Operation[ownedNoteRead, ownedNoteOutput]{
			Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch-notes", Description: "Notes of one owner."}, Policy: readNotesPolicy(),
		}.Facts(), `{"in":"query","one_of":["issue","project","agent","ids"],"required":true}`},
		http.MethodPost: {routing.Operation[ownedNoteWrite, ownedNoteOutput]{
			Huma: huma.Operation{Method: http.MethodPost, Path: "/scratch-notes", Description: "A note of one owner."}, Policy: writeNotesPolicy(),
		}.Facts(), `{"in":"body","one_of":["issue","project","agent"],"required":true}`},
	} {
		part := humaPartOf(t, 2, []humaserve.StampedOperation{{Version: core.ApiV2, Facts: form.facts}})
		var stated struct {
			Owner json.RawMessage `json:"x-owner"`
		}
		if err := json.Unmarshal(part.Paths["/api/v2/scratch-notes"][strings.ToLower(method)], &stated); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(strings.Fields(string(stated.Owner)), ""); got != form.want {
			t.Errorf("%s states the owner keys %s, want %s", method, got, form.want)
		}
	}
}
