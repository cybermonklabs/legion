//go:build testhooks

package graph_test

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type likeIssue struct {
	key   string
	nodes map[string]string
	alike []string
}

func (l *likeIssue) holds(name, address string) {
	l.nodes[name] = address
	if id := anyUUID.FindString(address); id != "" {
		l.alike = append(l.alike, id, "<"+name+">")
	}
}

func (l *likeIssue) read(text string) string {
	text = strings.NewReplacer(append(slices.Clone(l.alike), l.key, "<issue>")...).Replace(text)
	return anyTime.ReplaceAllString(text, "<time>")
}

var (
	anyUUID   = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	anyTime   = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d[0-9.]*(Z|[+-]\d\d(:?\d\d)?)?`)
	opWords   = regexp.MustCompile(`^op 1 \((state|pointers)\): `)
	opMember  = strings.NewReplacer("ops[0].node holds", "path parameter id holds", "ops[0].", "", "ops.0.", "")
	lensKinds = [...]string{"trade-off", "conway", "botec"}
)

type likeAnswer struct {
	status                      int
	code, words, address, state string
	rows                        []string
	led                         bool
}

type likeRig struct {
	testserver.WriteRig
	t      *testing.T
	people http.Handler
	pair   [2]*likeIssue
	seen   map[string]bool
}

func newLikeRig(t *testing.T) *likeRig {
	t.Helper()
	rig := &likeRig{WriteRig: testserver.NewWriteRig(t, testserver.TestServerOptions{}), t: t, seen: map[string]bool{}}
	rig.people, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Store: rig.Database})
	for index := range rig.pair {
		rig.pair[index] = rig.seed()
	}
	token := testserver.PersonalTokenOwnedBy(t, rig.Database, "alice", model.ScopePerson)
	request := func(t *testing.T, method, path string, body any) *http.Request {
		return apitest.BrokerRequest(t, method, path, body, "Bearer "+token, "")
	}
	rig.Classes = append(rig.Classes,
		apitest.CredentialClass{Name: "a person's own token", Request: request},
		apitest.CredentialClass{Name: "a person's own token that names a session", Acting: true, Request: request})
	return rig
}

func (r *likeRig) as(class apitest.CredentialClass, method, path string, body map[string]any) *httptest.ResponseRecorder {
	r.t.Helper()
	body = maps.Clone(body)
	if actor := class.Actor(); actor != nil {
		body["actor"] = actor
	}
	return r.Serve(class.Request(r.t, method, path, body))
}

func (r *likeRig) created(what, login, path string, body map[string]any) string {
	r.t.Helper()
	response := apitest.DispatchRequest(r.t, r.people, http.MethodPost, path, body, login)
	apitest.RequireTaken(r.t, what, response, http.StatusCreated)
	written := apitest.DecodeBody[struct {
		Address string `json:"address"`
		ID      string `json:"id"`
	}](r.t, response)
	return cmp.Or(written.Address, written.ID)
}

func (r *likeRig) lens(issue, on, kind, login string, more map[string]any) issues.LensInvokedForTest {
	r.t.Helper()
	body := map[string]any{"on": on, "kind": kind}
	maps.Copy(body, more)
	response := apitest.DispatchRequest(r.t, r.people, http.MethodPost, "/api/v2/issues/"+issue+"/lenses", body, login)
	apitest.RequireTaken(r.t, login+"'s "+kind+" lens", response, http.StatusCreated)
	return apitest.DecodeBody[issues.LensInvokedForTest](r.t, response)
}

func (r *likeRig) seed() *likeIssue {
	r.t.Helper()
	const question = "Ship the cache this week?"
	filed := apitest.DispatchRequest(r.t, r.people, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": apitest.BrokerTestProject, "title": "One of two like issues", "force": true,
		"spec": "An opening paragraph.\n\n:::requirement{#r1}\nEvery write is idempotent.\n:::\n\n" +
			":::ask{#q1 urgency=\"med\" multiple=\"false\"}\n" + question + "\n\n- Ship: Now.\n- Hold: Later.\n:::\n",
	}, "alice")
	issue := apitest.CreatedIssue(r.t, "file a like issue", filed)
	apitest.AwaitIndexedAskBlock(r.t, r.people, issue.PrimaryArtifactID, "q1", question)
	like := &likeIssue{key: issue.Key, nodes: map[string]string{}}
	under, v2, spec := "/api/v1/issues/"+issue.Key, "/api/v2/issues/"+issue.Key, "dispatch://"+issue.Key+"/spec"
	like.alike = append(like.alike, issue.PrimaryArtifactID, "<the spec>", apitest.BlockAskID(r.t, r.people, issue.Key, "q1"), "<the block's ask>")
	like.nodes["the issue"], like.nodes["the spec"] = "dispatch://"+issue.Key, spec
	like.nodes["a requirement block"], like.nodes["an ask block"] = refs.BlockRef(spec, "r1"), refs.BlockRef(spec, "q1")

	checks := apitest.UploadDocument(r.t, r.people, under, "verification.md", apitest.TwoChecks).Artifact
	like.alike = append(like.alike, checks.ID, "<the checks>")
	document := "dispatch://" + issue.Key + "/artifact/" + checks.Slug
	like.nodes["a check block"], like.nodes["another check block"] = refs.BlockRef(document, "k1"), refs.BlockRef(document, "k2")
	like.holds("a result", refs.StoreRef(refs.ResultNodeKind, apitest.RecordResultAsSession(r.t, r.people, issue.Key, apitest.BrokerTestSession,
		apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{})).ID))

	earlier := r.lens(issue.Key, spec, "trade-off", "alice", nil)
	like.holds("an earlier lens", earlier.Address)
	like.holds("a lens", r.lens(issue.Key, spec, "conway", "alice", nil).Address)
	premortem := r.lens(issue.Key, spec, graphstore.LensKindPreMortem, "alice", map[string]any{"findings": []string{"The cache fills the disk."}})
	like.holds("a pre-mortem", premortem.Address)
	like.nodes["a finding"] = premortem.Findings[0].Address
	like.alike = append(like.alike, premortem.Findings[0].BlockID, "<the finding's block>")
	like.holds("a risk", r.created("a risk", "alice", v2+"/risks", map[string]any{
		"lens": premortem.Address, "heading": "The cache fills the disk.", "early_warning": "The disk alarm fires.", "prevention": "Cap the cache.",
	}))
	whole := r.lens(issue.Key, spec, graphstore.LensKindPreMortem, "alice", map[string]any{"findings": []string{"The queue backs up."}})
	like.holds("a pre-mortem whose nodes are live", whole.Address)
	like.alike = append(like.alike, whole.Findings[0].BlockID, "<the live finding's block>")
	like.holds("a live risk", r.created("a live risk", "alice", v2+"/risks", map[string]any{
		"lens": whole.Address, "heading": "The queue backs up.", "early_warning": "The depth grows.", "prevention": "Bound the queue.",
	}))
	for _, name := range []string{"a constraint", "another constraint"} {
		like.holds(name, r.created(name, "alice", v2+"/constraints", map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}))
	}
	like.holds("an ask", "dispatch://"+issue.Key+"/ask/"+apitest.CreateIssueAsk(r.t, r.people, issue.Key, "Is the cache on?"))
	comment := apitest.CreateThreadComment(r.t, r.people, issue.Key, map[string]any{"body": "The first remark.\n\nThe second remark."}, "alice").ID
	like.holds("a comment", "dispatch://"+issue.Key+"/comment/"+comment)
	like.nodes["a comment's block"] = like.nodes["a comment"] + "#b-b1"
	like.holds("a message", "dispatch://"+issue.Key+"/message/"+r.created("a message", "alice", under+"/messages", map[string]any{"body": "Every write keeps its order."}))

	written := apitest.DispatchRequest(r.t, r.people, http.MethodPost, "/api/v2/issues/"+issue.Key+"/node-operations", map[string]any{"ops": []map[string]any{
		{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": like.nodes["a message"]},
		{"op": "create", "kind": "check", "text": "Two writes read back in order.", "serves": []string{"op:1"}, "fields": map[string]string{"when": "after_merge"}},
		{"op": "create", "kind": "supersession", "under": like.nodes["a comment"]},
	}}, "alice")
	apitest.RequireTaken(r.t, "the nodes of a conversation", written, http.StatusOK)
	for index, name := range []string{"a conversation's requirement", "a conversation's check", "a supersession"} {
		like.holds(name, apitest.DecodeBody[nodeOperationsAnswer](r.t, written).Nodes[index].Address)
	}

	like.holds("a hidden lens", r.lens(issue.Key, spec, "trade-off", "bob", map[string]any{"visibility": graphstore.VisibilityAuthor}).Address)
	like.holds("a lens nobody wrote", "dispatch://lens/"+uuid.NewString())
	like.nodes["an address of nothing"] = "nothing"
	like.nodes["another issue's lens"] = r.othersLens()

	gone := r.lens(issue.Key, spec, "trade-off", "alice", nil).Address
	like.holds("a gone lens", gone)
	apitest.RequireTaken(r.t, "take a lens to gone", apitest.WriteStateAs(r.t, r.people, issue.Key, gone, graphstore.StateGone, "alice"), http.StatusOK)
	deleted := apitest.UploadDocument(r.t, r.people, under, "notes.md", "The notes of the cache.\n").Artifact
	like.alike = append(like.alike, deleted.ID, "<the notes>")
	like.holds("a lens on a deleted document", r.lens(issue.Key, "dispatch://"+issue.Key+"/artifact/"+deleted.Slug, "trade-off", "alice", nil).Address)
	apitest.MarkDeleted(r.t, r.Database, deleted.ID, 1)
	return like
}

func (r *likeRig) othersLens() string {
	r.t.Helper()
	if r.pair[0] != nil {
		return r.pair[0].nodes["another issue's lens"]
	}
	return r.lens(apitest.WriteIssueTitled, "dispatch://"+apitest.WriteIssueTitled, "trade-off", "alice", nil).Address
}

func (r *likeRig) marks() (tuples, events int64) {
	r.t.Helper()
	return apitest.CountRows(r.t, r.Database, `select coalesce(max(seq), 0) from graph_tuples`),
		apitest.CountRows(r.t, r.Database, `select coalesce(max(id), 0) from events`)
}

func (r *likeRig) answer(like *likeIssue, send func() *httptest.ResponseRecorder) likeAnswer {
	r.t.Helper()
	tuples, events := r.marks()
	response := send()
	answer := likeAnswer{status: response.Code}
	if response.Code == http.StatusOK {
		written := apitest.DecodeBody[struct {
			Node  *nodeOperationAnswer  `json:"node"`
			Nodes []nodeOperationAnswer `json:"nodes"`
		}](r.t, response)
		if written.Node == nil {
			written.Node = &written.Nodes[0]
		}
		answer.address, answer.state = like.read(written.Node.Address), written.Node.State
	} else {
		refusal := apitest.DecodeBody[apitest.RefusalAnswer](r.t, response)
		answer.led = opWords.MatchString(refusal.Error)
		answer.code, answer.words = refusal.Code, like.read(opMember.Replace(opWords.ReplaceAllString(refusal.Error, "")))
	}
	rows, err := r.Database.Pool.Query(r.t.Context(), `
		select 'tuple ' || (to_jsonb(written) - 'seq' - 'at')::text from graph_tuples written where written.seq > $1
		union all
		select distinct 'node ' || concat_ws(' ', held.kind, held.id, held.state, held.visibility, held.made_by::text)
		from graph_nodes held join graph_tuples written on written.from_kind = held.kind and written.from_id = held.id
		where written.seq > $1
		union all
		select 'event ' || concat_ws(' ', e.type, e.issue_key, e.actor::text, e.payload::text) from events e where e.id > $2
	`, tuples, events)
	if err != nil {
		r.t.Fatalf("read the rows of a write: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			r.t.Fatalf("read a row of a write: %v", err)
		}
		answer.rows = append(answer.rows, like.read(row))
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the rows of a write: %v", err)
	}
	slices.Sort(answer.rows)
	return answer
}

var ofTheWholeRequest = []string{
	apicode.NULCharacter.Name(), apicode.ActorKind.Name(), apicode.InvalidJSON.Name(),
	apicode.SignInRequired.Name(), apicode.ReadOnlyToken.Name(), apicode.ApproveOnlyToken.Name(),
	apicode.ResultsOnlyToken.Name(), apicode.DelegationOnlyToken.Name(),
}

func (r *likeRig) compare(class apitest.CredentialClass, what string, old func(like *likeIssue) (method, path string, body map[string]any), op func(like *likeIssue) map[string]any) likeAnswer {
	r.t.Helper()
	method, path, body := old(r.pair[0])
	routed := r.answer(r.pair[0], func() *httptest.ResponseRecorder { return r.as(class, method, path, body) })
	operated := r.answer(r.pair[1], func() *httptest.ResponseRecorder {
		return r.as(class, http.MethodPost, "/api/v2/issues/"+r.pair[1].key+"/node-operations", map[string]any{"ops": []map[string]any{op(r.pair[1])}})
	})
	if routed.status != operated.status || routed.code != operated.code || routed.words != operated.words ||
		routed.address != operated.address || routed.state != operated.state || !slices.Equal(routed.rows, operated.rows) {
		r.t.Errorf("%s, %s:\nthe route answers     %+v\nthe operation answers %+v", class.Name, what, routed, operated)
	}
	if routed.status >= http.StatusBadRequest && len(operated.rows) > 0 {
		r.t.Errorf("%s, %s: the refused operation wrote %v", class.Name, what, operated.rows)
	}
	if operated.status >= http.StatusBadRequest && operated.led == slices.Contains(ofTheWholeRequest, operated.code) {
		r.t.Errorf("%s, %s: the refusal %s names its operation: %t, want it of each refusal but one of the whole request", class.Name, what, operated.code, operated.led)
	}
	r.seen[routed.code] = true
	return routed
}

func (r *likeRig) sawRefused(codes ...apicode.Code) {
	r.t.Helper()
	for _, code := range codes {
		if !r.seen[code.Name()] {
			r.t.Errorf("no request of this test is refused %s, so it compares no such refusal", code.Name())
		}
	}
}

func (r *likeRig) state(class apitest.CredentialClass, name, asked string) likeAnswer {
	r.t.Helper()
	return r.compare(class, asked+" on "+name, func(like *likeIssue) (string, string, map[string]any) {
		return apitest.NodeRoutes{Version: "v2"}.State(like.key, like.nodes[name], asked)
	}, func(like *likeIssue) map[string]any {
		return map[string]any{"op": conversationnodes.OpState, "node": like.nodes[name], "state": asked}
	})
}

type likePointer struct{ kind, action, to, from string }

func (p likePointer) body(like *likeIssue) map[string]any {
	end := func(name string) string {
		if address, ok := like.nodes[name]; ok {
			return address
		}
		return name
	}
	body := map[string]any{"kind": p.kind, "action": p.action, "to": end(p.to)}
	if p.from != "" {
		body["from"] = end(p.from)
	}
	return body
}

func (r *likeRig) pointer(class apitest.CredentialClass, name string, pointer likePointer) likeAnswer {
	r.t.Helper()
	return r.compare(class, strings.Join([]string{pointer.action, pointer.kind, "of", name, "to", pointer.to, "from", pointer.from}, " "),
		func(like *likeIssue) (string, string, map[string]any) {
			return http.MethodPost, "/api/v2/issues/" + like.key + apitest.NodePath(like.nodes[name], "pointers"), pointer.body(like)
		}, func(like *likeIssue) map[string]any {
			body := pointer.body(like)
			body["op"], body["node"] = conversationnodes.OpPointers, like.nodes[name]
			return body
		})
}

// TestAStateOrPointersOperationDoesWhatItsRouteDoes sends each request to the state route and the
// pointers route of one issue, and as an operation of node-operations to the same node of an issue
// seeded alike: both give one status, code and wording, and write the same tuples, node rows and
// events, for each kind of node.
func TestAStateOrPointersOperationDoesWhatItsRouteDoes(t *testing.T) {
	t.Parallel()
	rig := newLikeRig(t)
	browser := rig.Class(t, "browser")
	const has, triggered, constrained, prevented = graphstore.TupleHasKind, graphstore.TupleTriggeredBy, graphstore.TupleConstrainedBy, graphstore.TuplePreventedBy
	const appends, retracts, retargets = issuekit.PointerAppend, issuekit.PointerRetract, issuekit.PointerRetarget

	for _, row := range []struct {
		node    string
		pointer likePointer
		want    int
	}{
		{"a lens", likePointer{has, appends, "botec", ""}, http.StatusConflict},
		{"a lens", likePointer{has, retargets, "botec", "conway"}, http.StatusOK},
		{"a lens", likePointer{has, retargets, "botec", "conway"}, http.StatusNotFound},
		{"a lens", likePointer{has, retargets, "no-such-kind", "botec"}, http.StatusBadRequest},
		{"a lens", likePointer{has, retracts, "botec", ""}, http.StatusBadRequest},
		{"a pre-mortem", likePointer{has, retargets, "botec", graphstore.LensKindPreMortem}, http.StatusConflict},
		{"a lens", likePointer{triggered, appends, "an earlier lens", ""}, http.StatusOK},
		{"a lens", likePointer{triggered, appends, "an earlier lens", ""}, http.StatusOK},
		{"a lens", likePointer{triggered, retracts, "an earlier lens", ""}, http.StatusOK},
		{"a lens", likePointer{triggered, retracts, "an earlier lens", ""}, http.StatusNotFound},
		{"a lens", likePointer{triggered, appends, "a lens", ""}, http.StatusBadRequest},
		{"an earlier lens", likePointer{triggered, appends, "a lens", ""}, http.StatusBadRequest},
		{"a lens", likePointer{triggered, appends, "a hidden lens", ""}, http.StatusNotFound},
		{"a lens", likePointer{triggered, appends, "a gone lens", ""}, http.StatusNotFound},
		{"a lens", likePointer{triggered, appends, "a lens nobody wrote", ""}, http.StatusNotFound},
		{"a lens", likePointer{triggered, appends, "another issue's lens", ""}, http.StatusNotFound},
		{"a requirement block", likePointer{constrained, appends, "a constraint", ""}, http.StatusOK},
		{"a requirement block", likePointer{constrained, retargets, "another constraint", "a constraint"}, http.StatusOK},
		{"a requirement block", likePointer{constrained, appends, "a check block", ""}, http.StatusBadRequest},
		{"a lens", likePointer{constrained, appends, "a constraint", ""}, http.StatusBadRequest},
		{"a risk", likePointer{prevented, appends, "a check block", ""}, http.StatusOK},
		{"a risk", likePointer{prevented, retargets, "another check block", "a check block"}, http.StatusOK},
		{"a risk", likePointer{prevented, retracts, "another check block", ""}, http.StatusOK},
		{"a risk", likePointer{prevented, appends, "a requirement block", ""}, http.StatusBadRequest},
		{"a risk", likePointer{prevented, appends, "dispatch://NOPE-404/spec#b-k1", ""}, http.StatusNotFound},
		{"a lens", likePointer{graphstore.TuplePartOf, appends, "a requirement block", ""}, http.StatusBadRequest},
		{"a lens", likePointer{"covers", appends, "an earlier lens", ""}, http.StatusBadRequest},
		{"a lens", likePointer{triggered, "replace", "an earlier lens", ""}, http.StatusBadRequest},
		{"a lens", likePointer{triggered, appends, " ", ""}, http.StatusBadRequest},
		{"a lens", likePointer{triggered, appends, "an earlier lens", "a gone lens"}, http.StatusBadRequest},
		{"a lens", likePointer{triggered, retargets, "an earlier lens", ""}, http.StatusBadRequest},
		{"a gone lens", likePointer{triggered, appends, "an earlier lens", ""}, http.StatusConflict},
		{"a lens on a deleted document", likePointer{triggered, appends, "an earlier lens", ""}, http.StatusGone},
		{"a hidden lens", likePointer{triggered, appends, "an earlier lens", ""}, http.StatusNotFound},
		{"a lens nobody wrote", likePointer{triggered, appends, "an earlier lens", ""}, http.StatusNotFound},
		{"another issue's lens", likePointer{triggered, appends, "an earlier lens", ""}, http.StatusNotFound},
		{"a conversation's requirement", likePointer{constrained, appends, "a constraint", ""}, http.StatusNotFound},
	} {
		if got := rig.pointer(browser, row.node, row.pointer); got.status != row.want {
			t.Errorf("the pointers route answers %+v to %+v of %s, want %d", got, row.pointer, row.node, row.want)
		}
	}

	for _, name := range []string{
		"a requirement block", "a check block", "an ask block", "a comment's block", "an ask", "a comment", "a message", "a result",
		"a finding", "a risk", "a constraint", "a lens", "a pre-mortem", "the issue", "the spec", "a conversation's requirement",
		"a conversation's check", "a supersession", "a hidden lens", "a gone lens", "a lens on a deleted document", "a lens nobody wrote",
		"another issue's lens", "an address of nothing", "a pre-mortem whose nodes are live",
	} {
		for _, asked := range []string{
			graphstore.StateSettled, graphstore.StateProposed, graphstore.StateProposed, graphstore.StateSettled, graphstore.StateSettled,
			graphstore.StateOvertaken, graphstore.StateLive, "misspelled", "", graphstore.StateGone, graphstore.StateLive,
		} {
			answer := rig.state(browser, name, asked)
			if asked != graphstore.StateGone || name != "a pre-mortem whose nodes are live" {
				continue
			}
			gone := 0
			for _, row := range answer.rows {
				if strings.HasPrefix(row, "node ") && strings.Contains(row, " "+graphstore.StateGone+" ") {
					gone++
				}
			}
			if gone != 3 {
				t.Errorf("gone on a pre-mortem with a finding and a risk writes %v, want three nodes gone", answer.rows)
			}
		}
	}

	rig.sawRefused(apicode.NotFound, apicode.NodeGone, apicode.ArtifactDeleted, apicode.InvalidAttributeValue, apicode.NodeNotProposed,
		apicode.NodeStateNotWritable, apicode.AskHoldsState, apicode.PointerInput, apicode.InvalidPointer, apicode.PointerAlreadyAsserted)
}

func (l *likeIssue) misspells() []string {
	var names []string
	add := func(name, address string) {
		l.nodes[name] = address
		names = append(names, name)
	}
	for _, held := range []string{
		"an ask", "a comment", "a message", "a comment's block", "a lens", "a finding", "a risk", "a constraint", "a result",
		"a conversation's requirement", "a conversation's check", "a supersession",
	} {
		id := anyUUID.FindString(l.nodes[held])
		capitals, bare, short := strings.ToUpper(id), strings.ReplaceAll(id, "-", ""), id[:8]
		l.alike = append(l.alike, capitals, "<"+held+" in capitals>", bare, "<"+held+" without hyphens>", short, "<the start of "+held+">")
		for index, spelling := range []struct{ name, id string }{
			{"whose id is no uuid", "not-a-uuid"}, {"as a URN", "urn:uuid:" + id}, {"in capitals", capitals}, {"without hyphens", bare},
			{"in braces", "{" + id + "}"}, {"cut short", short}, {"a digit too long", id + "0"}, {"with a NUL", id + "\x00"}, {"with no id", ""},
		} {
			if index < 2 || held == "a comment" || held == "a lens" {
				add(held+" "+spelling.name, strings.Replace(l.nodes[held], id, spelling.id, 1))
			}
		}
	}
	issue, lens := "dispatch://"+l.key, l.nodes["a lens"]
	l.alike = append(l.alike, strings.ToLower(l.key), "<the issue in small letters>")
	add("the scheme alone", "dispatch://")
	add("a kind with no id", issue+"/comment")
	add("a kind nobody knows", issue+"/thought/"+anyUUID.FindString(lens))
	add("an empty block", issue+"/spec#b-")
	add("a block nobody wrote", issue+"/spec#b-nope")
	add("a block of a document nobody wrote", issue+"/artifact/nope#b-k1")
	add("an issue nobody filed", "dispatch://NOPE-404/comment/"+anyUUID.FindString(l.nodes["a comment"]))
	add("an issue key in small letters", strings.ToLower(issue)+"/comment/"+anyUUID.FindString(l.nodes["a comment"]))
	add("a node of an earlier op", "op:1")
	add("a web page", "https://example.com/spec")
	add("a store address", strings.TrimPrefix(lens, "dispatch://"))
	add("a store address whose id is no uuid", "comment/not-a-uuid")
	add("a lens after a space", " "+lens)
	add("a lens before a space", lens+" ")
	add("a NUL", "\x00")
	add("a long word", strings.Repeat("x", 5000))
	return names
}

func (r *likeRig) raw(class apitest.CredentialClass, name, op string, body map[string]any) likeAnswer {
	r.t.Helper()
	return r.compare(class, fmt.Sprintf("%s %v of %s", op, body, name), func(like *likeIssue) (string, string, map[string]any) {
		method, route := http.MethodPut, "state"
		if op == conversationnodes.OpPointers {
			method, route = http.MethodPost, "pointers"
		}
		return method, "/api/v2/issues/" + like.key + apitest.NodePath(like.nodes[name], route), body
	}, func(like *likeIssue) map[string]any {
		sent := map[string]any{"op": op, "node": like.nodes[name]}
		maps.Copy(sent, body)
		return sent
	})
}

// TestAStateOrPointersOperationRefusesAMisspelledNodeAsItsRouteDoes compares the same two ways for a
// node whose address is misspelled.
func TestAStateOrPointersOperationRefusesAMisspelledNodeAsItsRouteDoes(t *testing.T) {
	t.Parallel()
	rig := newLikeRig(t)
	browser := rig.Class(t, "browser")
	rig.pair[0].misspells()
	for _, name := range rig.pair[1].misspells() {
		rig.state(browser, name, graphstore.StateOvertaken)
		rig.pointer(browser, name, likePointer{graphstore.TupleHasKind, issuekit.PointerRetarget, "botec", "conway"})
	}
	rig.sawRefused(apicode.NotFound, apicode.NULCharacter)
}

// TestAPointersOperationRefusesAMisspelledEndAsItsRouteDoes compares the same two ways for each end of
// a pointer whose address is misspelled.
func TestAPointersOperationRefusesAMisspelledEndAsItsRouteDoes(t *testing.T) {
	t.Parallel()
	rig := newLikeRig(t)
	browser := rig.Class(t, "browser")
	const triggered, constrained, prevented = graphstore.TupleTriggeredBy, graphstore.TupleConstrainedBy, graphstore.TuplePreventedBy
	const appends, retargets = issuekit.PointerAppend, issuekit.PointerRetarget

	rig.pair[0].misspells()
	for _, name := range rig.pair[1].misspells() {
		switch {
		case strings.HasPrefix(name, "a constraint"):
			rig.pointer(browser, "a requirement block", likePointer{constrained, appends, name, ""})
		case strings.HasPrefix(name, "a comment"), strings.HasPrefix(name, "an ask"), strings.HasPrefix(name, "a message"):
			rig.pointer(browser, "a risk", likePointer{prevented, appends, name, ""})
		default:
			rig.pointer(browser, "a lens", likePointer{triggered, appends, name, ""})
			rig.pointer(browser, "a lens", likePointer{triggered, retargets, "an earlier lens", name})
		}
	}
	rig.sawRefused(apicode.NotFound, apicode.InvalidPointer, apicode.NULCharacter)
}

// TestAStateOrPointersOperationRefusesAMisspelledMemberAsItsRouteDoes compares the same two ways for a
// state and for each member of a pointer. A revision, which no old route takes, is refused as one that
// is not current.
func TestAStateOrPointersOperationRefusesAMisspelledMemberAsItsRouteDoes(t *testing.T) {
	t.Parallel()
	rig := newLikeRig(t)
	browser := rig.Class(t, "browser")
	const has, triggered, prevented = graphstore.TupleHasKind, graphstore.TupleTriggeredBy, graphstore.TuplePreventedBy
	const appends, retargets = issuekit.PointerAppend, issuekit.PointerRetarget

	long := strings.Repeat("x", 5000)
	for _, name := range []string{"a lens", "a comment", "a requirement block"} {
		for _, asked := range []string{"LIVE", " live", "live ", "\x00", "live\x00", "live,gone", long} {
			rig.state(browser, name, asked)
		}
	}
	for _, pointer := range []likePointer{
		{"", appends, "an earlier lens", ""}, {" ", appends, "an earlier lens", ""}, {"HAS_KIND", appends, "botec", ""}, {"\x00", appends, "an earlier lens", ""},
		{triggered, "", "an earlier lens", ""}, {triggered, "APPEND", "an earlier lens", ""}, {triggered, "\x00", "an earlier lens", ""},
		{triggered, appends, "", ""}, {has, retargets, "\x00", "conway"}, {has, retargets, "botec", "\x00"}, {has, retargets, long, "conway"},
	} {
		rig.pointer(browser, "a lens", pointer)
	}
	for _, row := range []struct {
		op   string
		body map[string]any
	}{
		{conversationnodes.OpState, map[string]any{}},
		{conversationnodes.OpState, map[string]any{"state": nil}},
		{conversationnodes.OpState, map[string]any{"state": 5}},
		{conversationnodes.OpState, map[string]any{"state": []string{"live"}}},
		{conversationnodes.OpState, map[string]any{"state": "live", "colour": "red"}},
		{conversationnodes.OpPointers, map[string]any{}},
		{conversationnodes.OpPointers, map[string]any{"kind": 5, "action": appends, "to": "botec"}},
		{conversationnodes.OpPointers, map[string]any{"kind": triggered, "action": appends, "to": 5}},
		{conversationnodes.OpPointers, map[string]any{"kind": has, "action": retargets, "to": "botec", "from": 5}},
		{conversationnodes.OpPointers, map[string]any{"kind": has, "action": retargets, "to": "botec", "from": ""}},
		{conversationnodes.OpPointers, map[string]any{"kind": has, "action": appends, "to": "botec", "from": ""}},
		{conversationnodes.OpPointers, map[string]any{"kind": has, "action": retargets, "to": "botec", "from": nil}},
	} {
		rig.raw(browser, "a lens", row.op, row.body)
	}
	for _, revision := range []string{"x", " ", "-1", "0x10", "99999999999999999999999", long} {
		for name, op := range map[string]map[string]any{
			"a lens":    {"op": conversationnodes.OpState, "state": graphstore.StateOvertaken},
			"a comment": {"op": conversationnodes.OpState, "state": graphstore.StateOvertaken},
			"a risk":    {"op": conversationnodes.OpPointers, "kind": prevented, "action": appends, "to": rig.pair[1].nodes["a check block"]},
		} {
			op["node"], op["revision"] = rig.pair[1].nodes[name], revision
			answer := rig.answer(rig.pair[1], func() *httptest.ResponseRecorder {
				return rig.as(browser, http.MethodPost, "/api/v2/issues/"+rig.pair[1].key+"/node-operations", map[string]any{"ops": []map[string]any{op}})
			})
			if answer.status != http.StatusConflict || answer.code != apicode.NodeChanged.Name() || len(answer.rows) > 0 {
				t.Errorf("%v of %s at the revision %.30q answers %+v, want 409 NODE_CHANGED and nothing written", op["op"], name, revision, answer)
			}
		}
	}

	rig.sawRefused(apicode.NULCharacter, apicode.InvalidJSON, apicode.InvalidAttributeValue, apicode.PointerInput, apicode.InvalidPointer)
}

// TestAStateOrPointersOperationAnswersEachCredentialAsItsRouteDoes compares the same two ways for
// each class of credential, on a person's lens and on the lens that the credential invoked.
func TestAStateOrPointersOperationAnswersEachCredentialAsItsRouteDoes(t *testing.T) {
	t.Parallel()
	rig := newLikeRig(t)
	browser := rig.Class(t, "browser")
	const has, triggered = graphstore.TupleHasKind, graphstore.TupleTriggeredBy

	for _, class := range rig.Classes {
		own := 0
		for _, like := range rig.pair {
			spec := like.nodes["the spec"]
			like.holds("a person's lens for "+class.Name, rig.lens(like.key, spec, lensKinds[0], "alice", nil).Address)
			invoked := rig.as(class, http.MethodPost, "/api/v2/issues/"+like.key+"/lenses", map[string]any{"on": spec, "kind": lensKinds[0]})
			if invoked.Code == http.StatusCreated {
				like.holds("the own lens of "+class.Name, apitest.DecodeBody[issues.LensInvokedForTest](t, invoked).Address)
				own++
			}
		}
		for _, name := range []string{"a person's lens for " + class.Name, "the own lens of " + class.Name} {
			if own != len(rig.pair) && strings.HasPrefix(name, "the own") {
				continue
			}
			rig.pointer(class, name, likePointer{has, issuekit.PointerRetarget, lensKinds[2], lensKinds[0]})
			rig.pointer(class, name, likePointer{triggered, issuekit.PointerAppend, "an earlier lens", ""})
			for _, asked := range []string{
				graphstore.StateOvertaken, graphstore.StateProposed, graphstore.StateSettled, graphstore.StateLive, graphstore.StateGone, graphstore.StateLive,
			} {
				rig.state(class, name, asked)
			}
			rig.state(browser, name, graphstore.StateProposed)
			rig.state(class, name, graphstore.StateSettled)
			rig.state(class, name, graphstore.StateOvertaken)
		}
	}

	rig.sawRefused(apicode.SettleNotPermitted, apicode.StateNotPermitted, apicode.ActorKind)
}

// TestAnOperationOnABlockWhoseIndexIsOwedIsRefusedAsItsRouteRefusesIt: the refusal keeps its words and
// its Retry-After.
func TestAnOperationOnABlockWhoseIndexIsOwedIsRefusedAsItsRouteRefusesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOwedSpecRig(t)
	block := rig.Address("r1")
	rig.Routes = apitest.NodeRoutes{Version: "v2"}
	method, path, body := rig.Routes.State(rig.Issue, block, graphstore.StateProposed)
	for name, sent := range map[string]struct {
		routed *httptest.ResponseRecorder
		op     map[string]any
	}{
		"state": {
			apitest.DispatchRequest(t, rig.Handler, method, path, body, "alice"),
			map[string]any{"op": conversationnodes.OpState, "node": block, "state": graphstore.StateProposed},
		},
		"pointers": {
			rig.Post(apitest.NodePath(block, "pointers"), map[string]any{
				"kind": graphstore.TupleConstrainedBy, "action": issuekit.PointerAppend, "to": block,
			}, "alice"),
			map[string]any{"op": conversationnodes.OpPointers, "node": block, "kind": graphstore.TupleConstrainedBy, "action": issuekit.PointerAppend, "to": block},
		},
	} {
		want := rig.RequireOwed("the "+name+" route", sent.routed).Error
		got := rig.RequireOwed("the "+name+" operation", rig.Post("/node-operations", map[string]any{"ops": []map[string]any{sent.op}}, "alice")).Error
		if got != "op 1 ("+name+"): "+want {
			t.Errorf("the %s operation is refused %q, want the words of its route, %q", name, got, want)
		}
	}
}
