//go:build testhooks

package routes_test

import (
	"cmp"
	"context"
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	seenDocument, hiddenDocument = "a1000000-0000-4000-8000-000000000001", "a2000000-0000-4000-8000-000000000002"
	seenAsk, hiddenAsk           = "b1000000-0000-4000-8000-000000000001", "b2000000-0000-4000-8000-000000000002"
	nobodysID                    = "c3000000-0000-4000-8000-000000000003"
)

type ownedNote struct {
	Key     string `json:"key"`
	ID      string `json:"id"`
	Project string `json:"project"`
}

type ownedNoteOutput struct {
	Status int
	Body   ownedNote
}

type ownedNoteQuery struct {
	Issue    string   `query:"issue"`
	Project  string   `query:"project"`
	Artifact string   `query:"artifact"`
	Ask      string   `query:"ask"`
	Agent    string   `query:"agent"`
	IDs      []string `query:"ids"`
	Slug     string   `query:"slug"`
	Include  string   `query:"include"`
}

type ownedNoteBody struct {
	RawBody []byte
}

type ownedNoteMembers struct {
	Issue    *string  `json:"issue"`
	Project  *string  `json:"project"`
	Artifact *string  `json:"artifact"`
	Ask      *string  `json:"ask"`
	Agent    *string  `json:"agent"`
	Lines    []string `json:"lines"`
	Text     string   `json:"text"`
}

var ownersOfNotes = []routing.OwnerKey{
	{Name: "issue", Of: routing.ProjectPathIssue},
	{Name: "project", Of: routing.ProjectPathProject},
	{Name: "artifact", Of: routing.ProjectPathArtifact},
	{Name: "ask", Of: routing.ProjectPathAsk},
	{Name: "agent", Of: routing.ProjectPathSession},
}

func ownedNotePolicy(owner routing.OwnerKeys) routing.Policy {
	return routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightOwner, Scope: routing.ScopeNoWrite, Owner: owner,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Versions: routing.OnlyV2, Undecoded: true,
	}
}

func readNotesPolicy() routing.Policy {
	keys := slices.Clone(ownersOfNotes)
	keys[0].NoneIsFilter, keys[4].FullMembersOnly = true, true
	return ownedNotePolicy(routing.OwnerKeys{In: routing.PartQuery, Keys: append(keys, routing.OwnerKey{Name: "ids", HandlerChecks: true})})
}

func writeNotesPolicy() routing.Policy {
	policy := ownedNotePolicy(routing.OwnerKeys{In: routing.PartBody, Keys: ownersOfNotes})
	policy.Read, policy.Scope, policy.KeptAnswer = routing.Read{}, routing.ScopeOwner, routing.KeptNoProject
	return policy
}

func ownedNotes[I any](method, path string, policy routing.Policy, ran *[]ownedNote) routing.Binding {
	operation := routing.Operation[I, ownedNoteOutput]{
		Huma: huma.Operation{Method: method, Path: path, Description: "Notes of one owner."}, Policy: policy,
		Answers: routing.AnswerSet{Status: http.StatusOK, Response: ownedNote{}},
	}
	if method == http.MethodGet {
		operation.Query = ownedNoteQuery{}
	} else {
		operation.Body = routing.RequestBody{Kind: routing.BodyJSON, Type: ownedNoteMembers{}}
	}
	return routing.BindInputForTest(routing.Declare(routing.NewSet("scratch", routing.Policy{}), operation),
		func(ctx context.Context, _ *I) (*ownedNoteOutput, error) {
			request, _ := routing.RequestOf(ctx)
			note := ownedNote{Key: request.Owner.Key, ID: request.Owner.ID, Project: request.Owner.Project}
			if request.Owner.None() {
				note.Key = "no owner"
			}
			*ran = append(*ran, note)
			return &ownedNoteOutput{Status: http.StatusOK, Body: note}, nil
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
	for _, owned := range []struct{ issue, document, ask string }{{"SEEN", seenDocument, seenAsk}, {"HIDDEN", hiddenDocument, hiddenAsk}} {
		apitest.SeedExec(t, rig.Database, "the document of "+owned.issue, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ($1::uuid, $2::text || '-1', $2::text, 'notes', 'Notes', 'doc', '{"kind":"user","id":"bob"}')`, owned.document, owned.issue)
		apitest.SeedAsk(t, rig.Database, owned.issue+"-1", owned.ask, "Which one?")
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
	server := served(t, rig.Deps, ownedNotes[ownedNoteQuery](http.MethodGet, "/scratch-notes", readNotesPolicy(), &rig.ran))
	read := func(caller, query string) *httptest.ResponseRecorder {
		return rig.ask(t, server, caller, http.MethodGet, "/api/v2/scratch-notes"+query, nil, "")
	}
	for query, want := range map[string]ownedNote{
		"?issue=SEEN-1":              {"issue", "SEEN-1", "SEEN"},
		"?project=SEEN":              {"project", "SEEN", "SEEN"},
		"?artifact=" + seenDocument:  {"artifact", seenDocument, "SEEN"},
		"?ask=" + seenAsk:            {"ask", seenAsk, "SEEN"},
		"?ask=" + seenAsk[:8]:        {"ask", seenAsk, "SEEN"},
		"?agent=a-session-long-gone": {"agent", "a-session-long-gone", ""},
		"?ids=one,two":               {"ids", "one,two", ""},
		"?issue=none&project=SEEN":   {"project", "SEEN", "SEEN"},
		"?project=SEEN&slug=notes":   {"project", "SEEN", "SEEN"},
	} {
		rig.works(t, query, read("alice", query), want)
	}
	rig.works(t, "the owner of a private project", read("bob", "?issue=HIDDEN-1"), ownedNote{"issue", "HIDDEN-1", "HIDDEN"})

	for query, says := range map[string]string{
		"":                           "name exactly one of issue, project, artifact, ask, agent, ids in the query",
		"?slug=notes":                "name exactly one of",
		"?issue=none":                "name exactly one of",
		"?issue=SEEN-1&project=SEEN": "name exactly one of",
		"?issue=HIDDEN-1&ids=one":    "name exactly one of",
		"?issue=SEEN-1&issue=SEEN-1": "issue is given more than once",
		"?issue=none&issue=SEEN-1":   "issue is given more than once",
		"?issue=":                    "issue is empty",
		"?ids=":                      "ids is empty",
		"?agent=%20":                 "agent is empty",
		"?issue=%zz":                 "the query cannot be read",
		"?issue=SEEN-1;project=SEEN": "the query cannot be read",
	} {
		rig.refuses(t, cmp.Or(query, "no query"), read("alice", query), http.StatusBadRequest, "INVALID_INPUT", says)
	}

	for _, gone := range []struct{ key, code, hidden, missing string }{
		{"issue", "ISSUE_NOT_FOUND", "HIDDEN-1", "NOBODY-1"},
		{"issue", "ISSUE_NOT_FOUND", "HIDDEN-1", "no issue key"},
		{"project", "PROJECT_NOT_FOUND", "HIDDEN", "NOBODY"},
		{"artifact", "ARTIFACT_NOT_FOUND", hiddenDocument, nobodysID},
		{"artifact", "ARTIFACT_NOT_FOUND", hiddenDocument[:8], "no id"},
		{"ask", "ASK_NOT_FOUND", hiddenAsk, nobodysID},
		{"ask", "ASK_NOT_FOUND", hiddenAsk[:8], nobodysID[:8]},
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
	for query, more := range map[string]int{"?issue=SEEN-1": 2, "?project=SEEN": 2, "?artifact=" + seenDocument: 2, "?ask=" + seenAsk: 2, "?ask=" + seenAsk[:8]: 3, "?agent=one": 1} {
		if got := trips(query) - unread; got != more {
			t.Errorf("%s took %d round trips more than a key that the handler checks, want %d", query, got, more)
		}
	}

	apitest.SeedExec(t, rig.Database, "alice made a restricted member", `insert into people (email, member_kind) values ('alice', 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`)
	rig.refuses(t, "a restricted member at agent", read("alice", "?agent=one"), http.StatusForbidden, "RESTRICTED_MEMBER", "with agent")
	rig.works(t, "a restricted member at ids", read("alice", "?ids=one"), ownedNote{"ids", "one", ""})
}

// TestAnOperationMayNameNoOwner: where OrNone allows it, a request with no owner key reaches the handler
// with no owner. Two keys and an empty one are refused as elsewhere.
func TestAnOperationMayNameNoOwner(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	policy := ownedNotePolicy(routing.OwnerKeys{In: routing.PartQuery, OrNone: true, Keys: ownersOfNotes})
	server := served(t, rig.Deps, ownedNotes[ownedNoteQuery](http.MethodGet, "/scratch-notes", policy, &rig.ran))
	read := func(query string) *httptest.ResponseRecorder {
		return rig.ask(t, server, "alice", http.MethodGet, "/api/v2/scratch-notes"+query, nil, "")
	}
	rig.works(t, "no owner", read(""), ownedNote{Key: "no owner"})
	rig.works(t, "one owner", read("?issue=SEEN-1"), ownedNote{"issue", "SEEN-1", "SEEN"})
	rig.refuses(t, "a hidden owner", read("?issue=HIDDEN-1"), http.StatusNotFound, "ISSUE_NOT_FOUND", "not found")
	rig.refuses(t, "two owners", read("?issue=SEEN-1&project=SEEN"), http.StatusBadRequest, "INVALID_INPUT", "name at most one of")
	rig.refuses(t, "an empty owner", read("?issue="), http.StatusBadRequest, "INVALID_INPUT", "issue is empty")
}

// TestAWriteBelongsToTheOneOwnerThatItsBodyNames: a write is held to the project of the thing that its
// body names, or to the session, and a refused write claims no Idempotency-Key.
func TestAWriteBelongsToTheOneOwnerThatItsBodyNames(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	server := served(t, rig.Deps, ownedNotes[ownedNoteBody](http.MethodPost, "/scratch-notes", writeNotesPolicy(), &rig.ran))
	write := func(caller, body, key string) *httptest.ResponseRecorder {
		return rig.ask(t, server, caller, http.MethodPost, "/api/v2/scratch-notes", json.RawMessage(body), key)
	}
	for _, sent := range []struct {
		caller, body string
		want         ownedNote
	}{
		{"alice", `{"issue":"SEEN-1"}`, ownedNote{"issue", "SEEN-1", "SEEN"}},
		{"alice", `{"Artifact":"` + seenDocument + `"}`, ownedNote{"artifact", seenDocument, "SEEN"}},
		{"alice", `{"issue":null,"ask":"` + seenAsk + `","text":"one"}`, ownedNote{"ask", seenAsk, "SEEN"}},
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
		{"alice", `{"text":"one"}`, http.StatusBadRequest, "INVALID_INPUT", "name exactly one of issue, project, artifact, ask, agent in the body"},
		{"alice", `{"issue":"SEEN-1","agent":"one"}`, http.StatusBadRequest, "INVALID_INPUT", "name exactly one of"},
		{"alice", `{"issue":"SEEN-1","Issue":"HIDDEN-1"}`, http.StatusBadRequest, "INVALID_INPUT", "issue is given more than once"},
		{"alice", `{"issue":""}`, http.StatusBadRequest, "INVALID_INPUT", "issue is empty"},
		{"alice", `{"issue":1}`, http.StatusBadRequest, "INVALID_INPUT", "issue is not a string"},
		{"alice", `["issue"]`, http.StatusBadRequest, "INVALID_JSON", "it is no JSON object"},
		{"alice", `{"agent":"one/two"}`, http.StatusBadRequest, "INVALID_INPUT", "is not a session id"},
		{"alice", `{"issue":"HIDDEN-1"}`, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue not found"},
		{"alice", `{"issue":"NOBODY-1"}`, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue not found"},
		{"alice", `{"issue":"SEEN-1\u0000"}`, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue not found"},
		{"alice", `{"artifact":"` + hiddenDocument + `"}`, http.StatusNotFound, "ARTIFACT_NOT_FOUND", "document not found"},
		{"session", `{"issue":"HIDDEN-1"}`, http.StatusForbidden, "PROJECT_SCOPE", ""},
		{"session", `{"issue":"NOBODY-1"}`, http.StatusForbidden, "PROJECT_SCOPE", ""},
		{"session", `{"artifact":"` + hiddenDocument + `"}`, http.StatusForbidden, "PROJECT_SCOPE", ""},
		{"session", `{"agent":"another-session"}`, http.StatusForbidden, "SESSION_SCOPE", "another-session"},
	} {
		key := "refused-" + string(rune('a'+at))
		rig.refuses(t, sent.caller+" "+sent.body, write(sent.caller, sent.body, key), sent.status, sent.code, sent.says)
		rig.works(t, "the key of "+sent.body, write(sent.caller, `{"issue":"SEEN-1"}`, key), ownedNote{"issue", "SEEN-1", "SEEN"})
	}
}

// TestOneOwnerKeyAloneIsRequired: an operation with one key refuses a request without it, in the words
// for a missing input. A caller whom the operation does not admit is told that and nothing of the thing.
func TestOneOwnerKeyAloneIsRequired(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	reads := ownedNotePolicy(routing.OwnerKeys{In: routing.PartQuery, Keys: ownersOfNotes[:1]})
	writes := writeNotesPolicy()
	writes.Owner.Keys = ownersOfNotes[:1]
	writes.Caller = routing.Caller{Kind: routing.CallerBearer, Refusal: apicode.HandoffForbidden}
	server := served(t, rig.Deps, ownedNotes[ownedNoteQuery](http.MethodGet, "/scratch-notes", reads, &rig.ran),
		ownedNotes[ownedNoteBody](http.MethodPost, "/scratch-notes", writes, &rig.ran))
	read := func(query string) *httptest.ResponseRecorder {
		return rig.ask(t, server, "alice", http.MethodGet, "/api/v2/scratch-notes"+query, nil, "")
	}
	rig.works(t, "the read of an issue", read("?issue=SEEN-1"), ownedNote{"issue", "SEEN-1", "SEEN"})
	rig.refuses(t, "the read of nothing", read("?project=SEEN"), http.StatusBadRequest, "INVALID_INPUT", "issue is missing: give it in the query")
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
	rig.refuses(t, "a person's write to nothing", write("alice", `{}`), http.StatusForbidden, "HANDOFF_FORBIDDEN", "")
}

// TestAKeptAnswerIsGivenAgainToWhoStillSeesItsOwner: a repeat under an Idempotency-Key gets the answer
// that the first write got, while its sender may see the thing that it names, and the answer for a
// missing one afterwards.
func TestAKeptAnswerIsGivenAgainToWhoStillSeesItsOwner(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	server := served(t, rig.Deps, ownedNotes[ownedNoteBody](http.MethodPost, "/scratch-notes", writeNotesPolicy(), &rig.ran))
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

// TestTheJudgeChoosesOnlyTheValueThatAnOperationLeavesOpen: the judge reads an operation with the one
// query that it admits, whose Varies key names any issue that the judge may see.
func TestTheJudgeChoosesOnlyTheValueThatAnOperationLeavesOpen(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	policy := readNotesPolicy()
	policy.Judge = &routing.JudgeAdmission{Varies: []string{"issue"}, Queries: []url.Values{{"slug": {"spec"}, "include": {"text"}}}}
	server := served(t, rig.Deps, ownedNotes[ownedNoteQuery](http.MethodGet, "/scratch-notes", policy, &rig.ran))
	read := func(query string) *httptest.ResponseRecorder {
		return rig.ask(t, server, "judge", http.MethodGet, "/api/v2/scratch-notes?"+query, nil, "")
	}
	rig.works(t, "the judge's query", read("issue=SEEN-1&slug=spec&include=text"), ownedNote{"issue", "SEEN-1", "SEEN"})
	for _, query := range []string{
		"", "slug=spec&include=text", "issue=&slug=spec&include=text", "issue=SEEN-1&issue=SEEN-1&slug=spec&include=text",
		"project=SEEN&slug=spec&include=text", "issue=SEEN-1&project=SEEN&slug=spec&include=text", "issue=SEEN-1&slug=notes&include=text",
		"issue=SEEN-1&slug=spec", "issue=SEEN-1&slug=spec&include=text&session=one", "issue=SEEN-1&slug=spec&include=text&include=text", "issue=%zz",
	} {
		rig.refuses(t, "the judge with "+query, read(query), http.StatusUnauthorized, "UNAUTHORIZED", "")
	}
	hidden, missing := read("issue=HIDDEN-1&slug=spec&include=text"), read("issue=NOBODY-1&slug=spec&include=text")
	rig.refuses(t, "the judge with a hidden issue", hidden, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue not found")
	if hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Errorf("the judge got %d %s for a hidden issue and %d %s for a missing one, want one answer", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
}

const resolvedHeader = "Scratch-Resolved"

// FirstResolver is a type with a resolver of its own that an input embeds.
type FirstResolver struct{}

// Resolve says that Huma called it.
func (*FirstResolver) Resolve(ctx huma.Context) []error {
	ctx.AppendHeader(resolvedHeader, "first")
	return nil
}

// SecondResolver is another such type.
type SecondResolver struct{}

// Resolve says that Huma called it.
func (*SecondResolver) Resolve(ctx huma.Context) []error {
	ctx.AppendHeader(resolvedHeader, "second")
	return nil
}

// DeeperResolver embeds a type with a resolver and has none itself.
type DeeperResolver struct{ SecondResolver }

type besideEachOther struct {
	FirstResolver
	SecondResolver
	Issue string `query:"issue"`
}

type atTwoDepths struct {
	FirstResolver
	DeeperResolver
	Issue string `query:"issue"`
}

type resolvesItself struct {
	FirstResolver
	SecondResolver
	Issue string `query:"issue"`
}

func (*resolvesItself) Resolve(ctx huma.Context) []error {
	ctx.AppendHeader(resolvedHeader, "itself")
	return nil
}

// TestAHandlerGetsItsOwnerWhateverResolversItsInputHas: Huma calls the resolver of each type that an
// input embeds at one depth, the shallower alone of two at different depths, and none of them where
// the input has its own. The handler gets the owner in each case, so an owner hangs on no resolver.
func TestAHandlerGetsItsOwnerWhateverResolversItsInputHas(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t)
	policy := ownedNotePolicy(routing.OwnerKeys{In: routing.PartQuery, Keys: ownersOfNotes[:1]})
	server := served(t, rig.Deps,
		ownedNotes[besideEachOther](http.MethodGet, "/scratch-notes-beside", policy, &rig.ran),
		ownedNotes[atTwoDepths](http.MethodGet, "/scratch-notes-deeper", policy, &rig.ran),
		ownedNotes[resolvesItself](http.MethodGet, "/scratch-notes-itself", policy, &rig.ran))
	for path, resolved := range map[string][]string{"beside": {"first", "second"}, "deeper": {"first"}, "itself": {"itself"}} {
		response := rig.ask(t, server, "alice", http.MethodGet, "/api/v2/scratch-notes-"+path+"?issue=SEEN-1", nil, "")
		rig.works(t, path, response, ownedNote{"issue", "SEEN-1", "SEEN"})
		if got := response.Header().Values(resolvedHeader); !slices.Equal(got, resolved) {
			t.Errorf("%s: Huma called the resolvers %q, want %q", path, got, resolved)
		}
		rig.refuses(t, path+" with no owner", rig.ask(t, server, "alice", http.MethodGet, "/api/v2/scratch-notes-"+path, nil, ""),
			http.StatusBadRequest, "INVALID_INPUT", "issue is missing: give it in the query")
	}
}

// TestTheServerRefusesOwnerKeysThatItCannotHold: a server does not start with an operation whose owner
// keys it could not hold a request to, and its refusal says why.
func TestTheServerRefusesOwnerKeysThatItCannotHold(t *testing.T) {
	t.Parallel()
	start := func(method string, policy routing.Policy) string {
		var ran []ownedNote
		binding := ownedNotes[ownedNoteQuery](method, "/scratch-notes", policy, &ran)
		if method != http.MethodGet {
			binding = ownedNotes[ownedNoteBody](method, "/scratch-notes", policy, &ran)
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
		"ask names a kind of thing that the server finds by no":    {http.MethodGet, func(policy *routing.Policy) { policy.Owner.Keys[3].Of = routing.ProjectPathMessage }},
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
		"doesn't say what its kept answer names":                {http.MethodPost, func(policy *routing.Policy) { policy.KeptAnswer = routing.KeptUnstated }},
		"the server's own decoder reads its request":            {http.MethodGet, func(policy *routing.Policy) { policy.Undecoded = false }},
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
}
