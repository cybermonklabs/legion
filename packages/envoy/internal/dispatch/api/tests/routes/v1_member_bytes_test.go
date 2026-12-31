//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	v1MemberQuestion    = "question_document"
	v1MemberAskQuestion = "ask_question_document"
	v1MemberProject     = "V1MEM"
	v1MemberSession     = "v1-member-session"
)

var v1MemberSearchDuration = regexp.MustCompile(`"took_ms":[0-9]+`)

type v1MemberCut struct{ start, end int }

type v1MemberParser struct {
	raw  []byte
	at   int
	cuts []v1MemberCut
}

func v1StripDocumentMembers(raw []byte) ([]byte, error) {
	if !json.Valid(raw) {
		return nil, fmt.Errorf("answer is not one JSON value")
	}
	p := v1MemberParser{raw: raw}
	p.Value()
	sort.Slice(p.cuts, func(i, j int) bool {
		if p.cuts[i].start == p.cuts[j].start {
			return p.cuts[i].end > p.cuts[j].end
		}
		return p.cuts[i].start < p.cuts[j].start
	})
	kept := make([]byte, 0, len(raw))
	at := 0
	for _, cut := range p.cuts {
		if cut.start > at {
			kept = append(kept, raw[at:cut.start]...)
		}
		if cut.end > at {
			at = cut.end
		}
	}
	return append(kept, raw[at:]...), nil
}

func (p *v1MemberParser) space() {
	for p.at < len(p.raw) && strings.ContainsRune(" \t\r\n", rune(p.raw[p.at])) {
		p.at++
	}
}

func (p *v1MemberParser) quoted() {
	p.at++
	for p.at < len(p.raw) {
		switch p.raw[p.at] {
		case '\\':
			p.at += 2
		case '"':
			p.at++
			return
		default:
			p.at++
		}
	}
}

func (p *v1MemberParser) Value() {
	p.space()
	switch p.raw[p.at] {
	case '{':
		p.object()
	case '[':
		p.at++
		p.space()
		for p.raw[p.at] != ']' {
			p.Value()
			p.space()
			if p.raw[p.at] == ',' {
				p.at++
				p.space()
			}
		}
		p.at++
	case '"':
		p.quoted()
	default:
		for p.at < len(p.raw) && !strings.ContainsRune(" \t\r\n,}]", rune(p.raw[p.at])) {
			p.at++
		}
	}
}

func (p *v1MemberParser) object() {
	type member struct {
		start, end, comma int
		drop              bool
	}
	p.at++
	p.space()
	var members []member
	for p.raw[p.at] != '}' {
		m := member{start: p.at, comma: -1}
		p.quoted()
		var name string
		_ = json.Unmarshal(p.raw[m.start:p.at], &name)
		m.drop = name == v1MemberQuestion || name == v1MemberAskQuestion
		p.space()
		p.at++
		p.Value()
		m.end = p.at
		p.space()
		if p.raw[p.at] == ',' {
			m.comma = p.at
			p.at++
			p.space()
		}
		members = append(members, m)
	}
	p.at++
	for first := 0; first < len(members); {
		if !members[first].drop {
			first++
			continue
		}
		last := first
		for last+1 < len(members) && members[last+1].drop {
			last++
		}
		cut := v1MemberCut{members[first].start, members[last].end}
		if first > 0 {
			cut.start = members[first-1].comma
		} else if members[last].comma >= 0 {
			cut.end = members[last].comma + 1
		}
		p.cuts = append(p.cuts, cut)
		first = last + 1
	}
}

func v1MemberCounts(raw []byte) (map[string]int, error) {
	var answer any
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, err
	}
	counts := map[string]int{}
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for name, child := range value {
				if name == v1MemberQuestion || name == v1MemberAskQuestion {
					counts[name]++
				}
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(answer)
	return counts, nil
}

func v1MemberNormalized(t *testing.T, norm *v1Normalizer, raw []byte) []byte {
	t.Helper()
	stripped, err := v1StripDocumentMembers(raw)
	if err != nil {
		t.Fatal(err)
	}
	counts, err := v1MemberCounts(stripped)
	if err != nil || counts[v1MemberQuestion] != 0 || counts[v1MemberAskQuestion] != 0 {
		t.Fatalf("stripped answer is invalid or retains document members: %s (%v)", stripped, err)
	}
	return norm.normalize(stripped)
}

func TestTheV1AnswersKeepEveryOtherByte(t *testing.T) {
	t.Parallel()
	t.Run("raw-member-removal", func(t *testing.T) {
		for _, row := range []struct{ name, raw, want string }{
			{"unchanged", " {\"z\" : \"\\u0061\", \"a\": [ 1, 2 ] }\n", " {\"z\" : \"\\u0061\", \"a\": [ 1, 2 ] }\n"},
			{"last", `{"z":1,"question_document":"doc"}`, `{"z":1}`},
			{"first", `{"question_document":null,"z":1}`, `{"z":1}`},
			{"middle", `{"z":1,"question_document":{"a":[1,{"b":"},\\\""}]},"a":2}`, `{"z":1,"a":2}`},
			{"only", `{"question_document":"doc"}`, `{}`},
			{"both", `{"z":1,"question_document":"doc","ask_question_document":null}`, `{"z":1}`},
			{"nested", `[{"question_document":1,"k":{"z":2,"ask_question_document":[{},3]}}]`, `[{"k":{"z":2}}]`},
			{"all", `{"question_document":{"ask_question_document":1},"ask_question_document":2}`, `{}`},
			{"duplicates", `{"question_document":1,"a":2,"question_document":3,"a":4}`, `{"a":2,"a":4}`},
			{"escaped-name", `{"question_\u0064ocument":null,"z":1}`, `{"z":1}`},
			{"strings-are-not-members", `{"body":"question_document and \"ask_question_document\":null","question_documents":1}`, `{"body":"question_document and \"ask_question_document\":null","question_documents":1}`},
			{"whitespace", "{ \"a\" : 1 , \"question_document\" : null \t, \"z\" : 2 }\n", "{ \"a\" : 1  \t, \"z\" : 2 }\n"},
		} {
			t.Run(row.name, func(t *testing.T) {
				got, err := v1StripDocumentMembers([]byte(row.raw))
				if err != nil || string(got) != row.want {
					t.Fatalf("strip %s = %s (%v), want %s", row.raw, got, err, row.want)
				}
			})
		}
		for _, invalid := range []string{"", `{"a":1,}`, `{"question_document":`, `{} {}`} {
			if _, err := v1StripDocumentMembers([]byte(invalid)); err == nil {
				t.Errorf("accepted invalid JSON %q", invalid)
			}
		}
	})
	t.Run("strip-before-uuid-numbering", func(t *testing.T) {
		norm := &v1Normalizer{}
		base := []byte(`{"left":"11111111-1111-4111-8111-111111111111","right":"22222222-2222-4222-8222-222222222222"}`)
		added := []byte(`{"question_document":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","left":"11111111-1111-4111-8111-111111111111","ask_question_document":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","right":"22222222-2222-4222-8222-222222222222"}`)
		if !bytes.Equal(v1MemberNormalized(t, norm, base), v1MemberNormalized(t, norm, added)) {
			t.Fatal("UUIDs in removed members changed retained UUID numbering")
		}
		wrong, err := v1StripDocumentMembers(norm.normalize(added))
		if err != nil || bytes.Equal(norm.normalize(base), wrong) {
			t.Fatalf("UUID-before-strip negative control did not differ: %s (%v)", wrong, err)
		}
	})
	t.Run("retained-byte-controls", func(t *testing.T) {
		norm := &v1Normalizer{}
		base := v1MemberNormalized(t, norm, []byte(`{"left":"a","right":[1,2]}`))
		for _, changed := range []string{
			`{"right":[1,2],"left":"a"}`, `{"left":"a","right":[2,1]}`,
			`{"left":"\u0061","right":[1,2]}`, `{"left": "a","right":[1,2]}`,
			`{"renamed":"a","right":[1,2]}`, `{"left":"b","right":[1,2]}`,
			`{"left":"a","right":[1,2],"other":null}`, `{"left":"a"}`,
		} {
			if bytes.Equal(base, v1MemberNormalized(t, norm, []byte(changed))) {
				t.Errorf("retained-byte change became equal: %s", changed)
			}
		}
	})
	t.Run("search-duration-controls", func(t *testing.T) {
		base := v1MemberSearchDuration.ReplaceAll([]byte(`{"results":[],"took_ms":12}`), []byte(`"took_ms":<ELAPSED_MS>`))
		same := v1MemberSearchDuration.ReplaceAll([]byte(`{"results":[],"took_ms":987}`), []byte(`"took_ms":<ELAPSED_MS>`))
		if !bytes.Equal(base, same) {
			t.Fatal("runtime search duration changed the retained answer")
		}
		for _, changed := range []string{
			`{"took_ms":12,"results":[]}`, `{"results":[],"elapsed_ms":12}`, `{"results":[]}`,
			`{"results":[], "took_ms":12}`, `{"results":[],"took_ms":null}`,
		} {
			if bytes.Equal(base, v1MemberSearchDuration.ReplaceAll([]byte(changed), []byte(`"took_ms":<ELAPSED_MS>`))) {
				t.Errorf("search duration normalization hid a retained-byte change: %s", changed)
			}
		}
	})
	strict := true
	switch mode := os.Getenv("DISPATCH_V1_MEMBER_BYTES_MODE"); mode {
	case "", "strict":
	case "baseline":
		strict = false
	default:
		t.Fatalf("DISPATCH_V1_MEMBER_BYTES_MODE=%q; want strict or baseline", mode)
	}
	t.Run("contract-coverage", func(t *testing.T) {
		v1MemberContractCoverage(t, strict, v1MemberReadOperations(), v1MemberWriteOperations())
	})
	t.Run("api", func(t *testing.T) {
		v1MemberAPIProof(t, strict)
	})
}

func v1MemberReadOperations() []string {
	return []string{
		"GET /api/v1/agents/{session_id}/comments",
		"GET /api/v1/agents/{session_id}/messages",
		"GET /api/v1/artifacts/{id}/asks",
		"GET /api/v1/artifacts/{id}/comments",
		"GET /api/v1/artifacts/{id}/events",
		"GET /api/v1/asks/{id}",
		"GET /api/v1/block-links",
		"GET /api/v1/broadcasts/{id}",
		"GET /api/v1/comments/{id}",
		"GET /api/v1/comments/{id}/blocks",
		"GET /api/v1/inbox",
		"GET /api/v1/issues/{key}",
		"GET /api/v1/issues/{key}/asks",
		"GET /api/v1/issues/{key}/comments",
		"GET /api/v1/issues/{key}/decisions",
		"GET /api/v1/issues/{key}/events",
		"GET /api/v1/issues/{key}/messages",
		"GET /api/v1/issues/{key}/messages/{id}",
		"GET /api/v1/issues/{key}/proposed",
		"GET /api/v1/issues/{key}/references",
		"GET /api/v1/me/answers",
		"GET /api/v1/me/replies",
		"GET /api/v1/messages/{id}",
		"GET /api/v1/messages/{id}/blocks",
		"GET /api/v1/people/{login}/nodes",
		"GET /api/v1/reference-rows",
		"GET /api/v1/references",
		"GET /api/v1/search",
		"GET /api/v1/search/results",
	}
}

func v1MemberWriteOperations() []string {
	return []string{
		"PATCH /api/v1/asks/{id}",
		"PATCH /api/v1/comments/{id}",
		"POST /api/v1/agents/{session_id}/comments",
		"POST /api/v1/agents/{session_id}/messages",
		"POST /api/v1/artifacts/{id}/approval-requests",
		"POST /api/v1/artifacts/{id}/asks",
		"POST /api/v1/artifacts/{id}/comments",
		"POST /api/v1/asks/{id}/answer",
		"POST /api/v1/asks/{id}/decline",
		"POST /api/v1/asks/{id}/resolve",
		"POST /api/v1/broadcasts",
		"POST /api/v1/comments/{id}/accept",
		"POST /api/v1/comments/{id}/direct-replies",
		"POST /api/v1/comments/{id}/reject",
		"POST /api/v1/comments/{id}/reopen",
		"POST /api/v1/comments/{id}/reply",
		"POST /api/v1/comments/{id}/resolve",
		"POST /api/v1/issues/{key}/asks",
		"POST /api/v1/issues/{key}/comments",
		"POST /api/v1/issues/{key}/messages",
		"POST /api/v1/messages/{id}/reply",
		"PUT /api/v1/asks/{id}/asked-of",
	}
}

func v1MemberContractCoverage(t *testing.T, strict bool, reads, writes []string) {
	t.Helper()
	if len(reads) != 29 || len(writes) != 22 {
		t.Fatalf("proof inventory has %d reads and %d writes; want 29 and 22", len(reads), len(writes))
	}
	var document struct {
		Paths      map[string]map[string]any `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(testserver.CommittedOpenAPIOf(t, core.ApiV1ForTest), &document); err != nil {
		t.Fatal(err)
	}
	covered := map[string]bool{}
	for _, operation := range append(append([]string{}, reads...), writes...) {
		if covered[operation] {
			t.Errorf("duplicate case %s", operation)
		}
		covered[operation] = true
		method, path, _ := strings.Cut(operation, " ")
		if _, ok := document.Paths[path][strings.ToLower(method)]; !ok {
			t.Errorf("case %s has no committed contract", operation)
		}
	}
	found := map[string]bool{}
	for path, item := range document.Paths {
		for method, value := range item {
			operation, ok := value.(map[string]any)
			if !ok {
				continue
			}
			responses, _ := operation["responses"].(map[string]any)
			for status, response := range responses {
				code, err := strconv.Atoi(status)
				if err != nil || code < 200 || code > 299 {
					continue
				}
				declared, _ := response.(map[string]any)
				content, _ := declared["content"].(map[string]any)
				media, _ := content["application/json"].(map[string]any)
				key := strings.ToUpper(method) + " " + path
				if v1MemberSchemaReaches(t, document.Components.Schemas, media["schema"], map[string]bool{}, key+" "+status) {
					found[key] = true
					if !covered[key] {
						t.Errorf("committed contract %s %s reaches a document member but has no proof case", key, status)
					}
				}
			}
		}
	}
	if strict {
		for key := range covered {
			if !found[key] {
				t.Errorf("committed contract %s no longer reaches either document member", key)
			}
		}
	}
}

func v1MemberSchemaReaches(t *testing.T, schemas map[string]any, value any, seen map[string]bool, answer string) bool {
	t.Helper()
	schema, ok := value.(map[string]any)
	if !ok {
		return false
	}
	reached := false
	if ref, ok := schema["$ref"].(string); ok {
		name, local := strings.CutPrefix(ref, "#/components/schemas/")
		if !local {
			t.Fatalf("%s has nonlocal schema reference %s", answer, ref)
		}
		if !seen[name] {
			target, exists := schemas[name]
			if !exists {
				t.Fatalf("%s references absent schema %s", answer, name)
			}
			seen[name] = true
			reached = v1MemberSchemaReaches(t, schemas, target, seen, answer)
			delete(seen, name)
		}
	}
	if required, ok := schema["required"].([]any); ok {
		for _, name := range required {
			if name == v1MemberQuestion || name == v1MemberAskQuestion {
				t.Errorf("%s requires reader-only member %s; it must remain optional", answer, name)
			}
		}
	}
	if properties, ok := schema["properties"].(map[string]any); ok {
		for name, child := range properties {
			if name == v1MemberQuestion || name == v1MemberAskQuestion {
				reached = true
			}
			if v1MemberSchemaReaches(t, schemas, child, seen, answer) {
				reached = true
			}
		}
	}
	for _, name := range []string{"items", "additionalProperties"} {
		if v1MemberSchemaReaches(t, schemas, schema[name], seen, answer) {
			reached = true
		}
	}
	for _, name := range []string{"allOf", "oneOf", "anyOf"} {
		arms, _ := schema[name].([]any)
		for _, arm := range arms {
			if v1MemberSchemaReaches(t, schemas, arm, seen, answer) {
				reached = true
			}
		}
	}
	return reached
}

type v1MemberCapture struct {
	name, operation string
	status          int
	body            []byte
}

type v1MemberFixture struct {
	handler                                                                http.Handler
	database                                                               *store.Store
	documents                                                              *docs.Service
	issue, spec, projectDocument, graphDocument, graphSlug, movedReference string
	ask, blockAsk, comment, commentReply, message, broadcast               string
	sessionFile                                                            string
	fixed                                                                  [][2]string
	writes                                                                 []v1MemberCapture
	writeCases                                                             map[string]bool
}

func (f *v1MemberFixture) bind(value, name string) string {
	if value != "" {
		f.fixed = append(f.fixed, [2]string{value, "<" + name + ">"})
	}
	return value
}

func v1MemberResponse(t *testing.T, operation string, response *httptest.ResponseRecorder, want int) []byte {
	t.Helper()
	if response.Code != want {
		t.Fatalf("%s: status=%d body=%s; want %d", operation, response.Code, response.Body.String(), want)
	}
	if !json.Valid(response.Body.Bytes()) {
		t.Fatalf("%s answered no JSON: %s", operation, response.Body.String())
	}
	return append([]byte(nil), response.Body.Bytes()...)
}

func (f *v1MemberFixture) Write(t *testing.T, operation, name, method, target string, body any, session bool, status int) *httptest.ResponseRecorder {
	t.Helper()
	var response *httptest.ResponseRecorder
	if session {
		response = apitest.SessionRequest(t, f.handler, method, target, body)
	} else {
		response = apitest.KeyedRequest(t, f.handler, method, target, body, "alice", "v1-member-"+name)
	}
	raw := v1MemberResponse(t, operation, response, status)
	counts, err := v1MemberCounts(raw)
	if err != nil || counts[v1MemberQuestion] != 0 || counts[v1MemberAskQuestion] != 0 {
		t.Fatalf("%s success holds reader-only members %v (%v): %s", operation, counts, err, raw)
	}
	f.writeCases[operation] = true
	f.writes = append(f.writes, v1MemberCapture{name: "write-" + name, operation: operation, status: status, body: raw})
	return response
}

func seedV1MemberFixture(t *testing.T) *v1MemberFixture {
	t.Helper()
	listener, _ := apitest.NewBroadcastListener(t, `[
		{"session_id":"v1-member-session","title":"V1 member session","capabilities":["aside","btw","steer"],"last_seen":100}
	]`)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Settle: time.Hour})
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatal("the fixture needs the real document service")
	}
	f := &v1MemberFixture{handler: handler, database: database, documents: documents, writeCases: map[string]bool{}}
	issue := apitest.CreateInteractionIssue(t, handler, v1MemberProject, "Every retained answer byte",
		"# Member proof\n\nThe quiet harbor keeps the boats.\n\n"+
			":::callout{#kept kind=\"note\" title=\"Kept\"}\nA retained block.\n:::\n\n"+
			":::ask{#member-question urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- Yes: Go.\n- No: Hold.\n:::\n")
	f.issue = f.bind(issue.Key, "ISSUE")
	f.spec = f.bind(issue.PrimaryArtifactID, "SPEC")
	documents.SettleNow(f.spec)
	apitest.AwaitIndexedAskBlock(t, handler, f.spec, "member-question", "Which transport?")
	testserver.AwaitSettled(t, database, f.spec)
	f.blockAsk = f.bind(apitest.BlockAskID(t, handler, f.issue, "member-question"), "BLOCK_ASK")
	project := testserver.CreateProjectDocument(t, handler, v1MemberProject, "Member ledger",
		"# Ledger\n\nThe ledger passage.\n\n:::ask{#ledger-question}\nWhich ledger?\n:::\n")
	f.projectDocument = f.bind(project.ID, "PROJECT_DOCUMENT")
	documents.SettleNow(project.ID)
	testserver.AwaitSettled(t, database, project.ID)

	issuePath := "/api/v1/issues/" + f.issue
	artifactPath := "/api/v1/artifacts/" + f.projectDocument
	opened := f.Write(t, "POST /api/v1/issues/{key}/asks", "issue-ask", http.MethodPost, issuePath+"/asks",
		map[string]any{"question": "Does #member-question hold?", "actor": apitest.SessionActor()}, true, http.StatusCreated)
	f.ask = f.bind(apitest.DecodeBody[model.Ask](t, opened).ID, "ASK")
	f.Write(t, "PATCH /api/v1/asks/{id}", "ask-patch", http.MethodPatch, "/api/v1/asks/"+f.ask,
		map[string]any{"question": "Does #member-question still hold?", "actor": apitest.SessionActor()}, true, http.StatusOK)
	f.Write(t, "PUT /api/v1/asks/{id}/asked-of", "asked-of", http.MethodPut, "/api/v1/asks/"+f.ask+"/asked-of",
		map[string]any{"asked_of": "bob"}, false, http.StatusOK)
	openedDocument := f.Write(t, "POST /api/v1/artifacts/{id}/asks", "document-ask", http.MethodPost, artifactPath+"/asks",
		map[string]any{"question": "Does #ledger-question hold?", "actor": apitest.SessionActor()}, true, http.StatusCreated)
	documentAsk := f.bind(apitest.DecodeBody[model.Ask](t, openedDocument).ID, "DOCUMENT_ASK")
	commented := f.Write(t, "POST /api/v1/issues/{key}/comments", "issue-comment", http.MethodPost, issuePath+"/comments",
		map[string]any{"body": "quillwortbyteproof asks about #member-question.\n\nA second paragraph."}, false, http.StatusCreated)
	f.comment = f.bind(apitest.DecodeBody[model.Comment](t, commented).ID, "COMMENT")
	f.Write(t, "PATCH /api/v1/comments/{id}", "comment-patch", http.MethodPatch, "/api/v1/comments/"+f.comment,
		map[string]any{"body": "quillwortbyteproof still asks about #member-question.\n\nA second paragraph."}, false, http.StatusOK)
	f.commentReply = f.bind(apitest.CreateThreadComment(t, handler, f.issue,
		map[string]any{"body": "The block holds.", "reply_to": f.comment, "reply_to_block": "b1"}, "bob").ID, "COMMENT_REPLY")
	documentComment := f.Write(t, "POST /api/v1/artifacts/{id}/comments", "document-comment", http.MethodPost, artifactPath+"/comments",
		map[string]any{"body": "The #ledger-question ledger holds."}, false, http.StatusCreated)
	f.bind(apitest.DecodeBody[model.Comment](t, documentComment).ID, "DOCUMENT_COMMENT")
	documentReply := apitest.DispatchRequest(t, handler, http.MethodPost, artifactPath+"/comments",
		map[string]any{"body": "An answer on #ledger-question.", "ask_id": documentAsk}, "alice")
	v1MemberResponse(t, "seed the document ask's quoted event", documentReply, http.StatusCreated)
	f.bind(apitest.DecodeBody[model.Comment](t, documentReply).ID, "DOCUMENT_ASK_REPLY")
	askReply := apitest.CreateThreadComment(t, handler, f.issue, map[string]any{"body": "A reply under #member-question.", "ask_id": f.ask}, "alice")
	f.bind(askReply.ID, "ASK_REPLY")

	messaged := f.Write(t, "POST /api/v1/issues/{key}/messages", "issue-message", http.MethodPost, issuePath+"/messages",
		map[string]any{"body": "Keep #member-question.\n\nA second message paragraph."}, false, http.StatusCreated)
	f.message = f.bind(apitest.DecodeBody[model.Message](t, messaged).ID, "MESSAGE")
	f.bind(apitest.CreateIssueMessage(t, handler, f.issue,
		map[string]any{"body": "The message's block holds.", "in_reply_to": f.message, "in_reply_to_block": "b1"}, "bob").ID, "MESSAGE_REPLY")
	direct := f.Write(t, "POST /api/v1/agents/{session_id}/messages", "agent-message", http.MethodPost,
		"/api/v1/agents/"+v1MemberSession+"/messages", map[string]any{"body": "The direct conversation.", "delivery": "btw"}, false, http.StatusCreated)
	f.bind(apitest.DecodeBody[model.Message](t, direct).ID, "DIRECT_MESSAGE")
	broadcast := f.Write(t, "POST /api/v1/broadcasts", "broadcast", http.MethodPost, "/api/v1/broadcasts",
		map[string]any{"body": "The broadcast conversation.", "delivery": "btw", "session_ids": []string{v1MemberSession}}, false, http.StatusCreated)
	f.broadcast = f.bind(apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, broadcast).ID, "BROADCAST")
	testserver.AwaitBroadcastDeliveries(t, handler, f.broadcast)

	openAsk := func(name, question string) string {
		t.Helper()
		response := apitest.SessionRequest(t, handler, http.MethodPost, issuePath+"/asks",
			map[string]any{"question": question, "actor": apitest.SessionActor()})
		v1MemberResponse(t, "seed "+name, response, http.StatusCreated)
		return f.bind(apitest.DecodeBody[model.Ask](t, response).ID, name)
	}
	answerAsk := openAsk("ANSWERED_ASK", "Which answer?")
	f.Write(t, "POST /api/v1/asks/{id}/answer", "answer", http.MethodPost, "/api/v1/asks/"+answerAsk+"/answer",
		map[string]any{"text": "The retained answer.", "expected_edited_at": testserver.ReadBlockAsk(t, handler, answerAsk).EditedAt}, false, http.StatusOK)
	resolveAsk := openAsk("RESOLVED_ASK", "Which resolution?")
	f.Write(t, "POST /api/v1/asks/{id}/resolve", "resolve", http.MethodPost, "/api/v1/asks/"+resolveAsk+"/resolve",
		map[string]any{"kind": "resolved", "reason": "Settled elsewhere.", "actor": apitest.SessionActor()}, true, http.StatusOK)
	declineAsk := openAsk("DECLINED_ASK", "Which decline?")
	f.Write(t, "POST /api/v1/asks/{id}/decline", "decline", http.MethodPost, "/api/v1/asks/"+declineAsk+"/decline",
		map[string]any{"note": "No further answer."}, false, http.StatusOK)
	stateComment := apitest.CreateThreadComment(t, handler, f.issue, map[string]any{"body": "Resolve and reopen this thread."}, "alice")
	f.bind(stateComment.ID, "STATE_COMMENT")
	f.Write(t, "POST /api/v1/comments/{id}/resolve", "comment-resolve", http.MethodPost, "/api/v1/comments/"+stateComment.ID+"/resolve",
		map[string]any{}, false, http.StatusOK)
	f.Write(t, "POST /api/v1/comments/{id}/reopen", "comment-reopen", http.MethodPost, "/api/v1/comments/"+stateComment.ID+"/reopen",
		map[string]any{}, false, http.StatusOK)
	suggest := func(name, quote, replacement string) string {
		t.Helper()
		comment := apitest.CreateThreadComment(t, handler, f.issue, map[string]any{
			"body": "Use " + replacement + ".", "anchor": map[string]string{"artifact": "spec", "quote": quote},
			"suggestion": map[string]string{"replace_with": replacement},
		}, "alice")
		return f.bind(comment.ID, name)
	}
	rejected := suggest("REJECTED_SUGGESTION", "boats", "ships")
	f.Write(t, "POST /api/v1/comments/{id}/reject", "suggestion-reject", http.MethodPost, "/api/v1/comments/"+rejected+"/reject",
		map[string]any{}, false, http.StatusOK)
	accepted := suggest("ACCEPTED_SUGGESTION", "harbor", "port")
	f.Write(t, "POST /api/v1/comments/{id}/accept", "suggestion-accept", http.MethodPost, "/api/v1/comments/"+accepted+"/accept",
		map[string]any{}, false, http.StatusOK)
	documents.SettleNow(f.spec)
	testserver.AwaitSettled(t, database, f.spec)
	approval := "/api/v1/artifacts/" + f.projectDocument + "/approval-requests"
	approved := f.Write(t, "POST /api/v1/artifacts/{id}/approval-requests", "approval-create", http.MethodPost, approval,
		map[string]any{"actor": apitest.SessionActor()}, true, http.StatusCreated)
	f.bind(apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, approved).Ask.ID, "APPROVAL_ASK")
	f.Write(t, "POST /api/v1/artifacts/{id}/approval-requests", "approval-existing", http.MethodPost, approval,
		map[string]any{"actor": apitest.SessionActor()}, true, http.StatusOK)

	callbackComment := apitest.CreateThreadComment(t, handler, f.issue, map[string]any{"body": "A delivery callback question."}, "alice")
	f.bind(callbackComment.ID, "CALLBACK_COMMENT")
	apitest.SeedExec(t, database, "the callback's comment delivery", `
		with mention as (
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
			values ($1, 'session:' || $2, 'steer', $2)
		)
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		values ($1, 'session:' || $2, 1, 'steer', $2, 'pending')
	`, callbackComment.ID, v1MemberSession)
	callback := map[string]any{"actor": map[string]string{"kind": "session", "id": v1MemberSession}, "attempt": 1,
		"body": "The comment callback answer.", "reply_to_block": "b1"}
	reply := f.Write(t, "POST /api/v1/comments/{id}/reply", "comment-reply", http.MethodPost, "/api/v1/comments/"+callbackComment.ID+"/reply",
		callback, true, http.StatusCreated)
	f.bind(apitest.DecodeBody[model.Comment](t, reply).ID, "CALLBACK_COMMENT_REPLY")
	callbackMessage := apitest.CreateIssueMessage(t, handler, f.issue, map[string]any{"body": "A message callback question."}, "alice")
	f.bind(callbackMessage.ID, "CALLBACK_MESSAGE")
	apitest.SeedExec(t, database, "the callback's message delivery", `
		with mention as (
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
			values ($1, 'session:' || $2, 'steer', $2)
		)
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		values ($1, 'session:' || $2, 1, 'steer', $2, 'pending')
	`, callbackMessage.ID, v1MemberSession)
	messageCallback := map[string]any{"actor": map[string]string{"kind": "session", "id": v1MemberSession}, "attempt": 1,
		"body": "The message callback answer.", "in_reply_to_block": "b1"}
	replied := f.Write(t, "POST /api/v1/messages/{id}/reply", "message-reply", http.MethodPost, "/api/v1/messages/"+callbackMessage.ID+"/reply",
		messageCallback, true, http.StatusCreated)
	f.bind(apitest.DecodeBody[model.Message](t, replied).ID, "CALLBACK_MESSAGE_REPLY")
	f.Write(t, "POST /api/v1/messages/{id}/reply", "message-reply-duplicate", http.MethodPost, "/api/v1/messages/"+callbackMessage.ID+"/reply",
		messageCallback, true, http.StatusOK)
	apitest.SeedExec(t, database, "the messages of the message lists", `
		update comments set moved = true where id = any($1::uuid[])
	`, []string{f.message, callbackMessage.ID})
	commentedDirect := f.Write(t, "POST /api/v1/agents/{session_id}/comments", "agent-comment", http.MethodPost,
		"/api/v1/agents/"+v1MemberSession+"/comments", map[string]any{"body": "The direct comment.", "delivery": "btw"}, false, http.StatusCreated)
	directComment := f.bind(apitest.DecodeBody[model.Comment](t, commentedDirect).ID, "DIRECT_COMMENT")
	v1MemberAwaitDeliveries(t, f)
	answeredDirect := f.Write(t, "POST /api/v1/comments/{id}/direct-replies", "direct-reply", http.MethodPost,
		"/api/v1/comments/"+directComment+"/direct-replies", map[string]any{"actor": callback["actor"], "attempt": 1, "body": "The direct answer."},
		true, http.StatusCreated)
	f.bind(apitest.DecodeBody[model.Comment](t, answeredDirect).ID, "DIRECT_COMMENT_REPLY")
	if len(f.writeCases) != 22 {
		t.Fatalf("seed exercised %d distinct write operations, want 22", len(f.writeCases))
	}
	for _, operation := range v1MemberWriteOperations() {
		if !f.writeCases[operation] {
			t.Errorf("no successful write case for %s", operation)
		}
	}
	v1MemberSeedGraph(t, f)
	citer := f.bind(testserver.CreateProjectIssue(t, handler, v1MemberProject, "The citing issue", "A separate spec.\n"), "CITER_ISSUE")
	f.bind(apitest.CreateThreadComment(t, handler, citer, map[string]any{"body": "See dispatch://" + f.issue + " for the answer."}, "alice").ID, "CITER_COMMENT")
	return f
}

func v1MemberSeedGraph(t *testing.T, f *v1MemberFixture) {
	t.Helper()
	notes := testserver.UploadIssueDocument(t, f.handler, f.issue, "member-moves.md", "The source of a moved address.\n")
	f.bind(notes.ID, "MOVE_DOCUMENT")
	apitest.PlantMovedToAsk(t, f.database, notes.RefKey+"#old-question", f.blockAsk)
	f.movedReference = "dispatch://" + f.issue + "/artifact/" + notes.Slug + "#b-old-question"
	citing := testserver.UploadIssueDocument(t, f.handler, f.issue, "member-graph.md",
		"See dispatch://"+f.issue+"/spec#b-kept.\n")
	f.graphDocument, f.graphSlug = f.bind(citing.ID, "GRAPH_DOCUMENT"), citing.Slug
	f.documents.SettleNow(notes.ID)
	f.documents.SettleNow(citing.ID)
	testserver.AwaitSettled(t, f.database, notes.ID, citing.ID)
	updated := apitest.UploadDocument(t, f.handler, "/api/v1/issues/"+f.issue, "member-graph.md",
		"See dispatch://"+f.issue+"/spec#b-kept.\n\nFollow "+f.movedReference+".\n")
	if updated.Artifact.ID != f.graphDocument {
		t.Fatalf("graph update changed document id: %s, want %s", updated.Artifact.ID, f.graphDocument)
	}
	f.documents.SettleNow(f.graphDocument)
	testserver.AwaitSettled(t, f.database, f.graphDocument)
	apitest.SeedExec(t, f.database, "architecture source for the component parent", `
		insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
		values ($1, 1, 'example/member-proof', 'main', 1, '{"kind":"system","id":"test"}')
	`, v1MemberProject)
	apitest.SeedExec(t, f.database, "architecture snapshot for the component parent", `
		insert into architecture_snapshots (id, project_key, commit, files) values (7292, $1, 'member-proof', '{}')
	`, v1MemberProject)
	apitest.SeedExec(t, f.database, "the component and its actual parent", `
		insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
		values ($1, 'parent', 'Parent component', '', null, 7292, 1),
		       ($1, 'child', 'Child component', '', 'parent', 7292, 1)
	`, v1MemberProject)
	f.sessionFile = f.bind(apitest.ChosenID("f7292001", 1), "SESSION_FILE")
	apitest.SeedExec(t, f.database, "the session-owned artifact", `
		insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1::uuid, $2, 'member-photo-png', 'member-photo.png', 'image',
		        jsonb_build_object('kind', 'session', 'id', $2::text))
	`, f.sessionFile, v1MemberSession)
	apitest.SeedExec(t, f.database, "the session-owned artifact version", `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1::uuid, 1, '\x89504e47'::bytea, 'image/png', 4, repeat('0', 64),
		        jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $2::text)))
	`, f.sessionFile, v1MemberSession)
	proposed := apitest.WriteStateAs(t, f.handler, f.issue, "dispatch://"+f.issue+"/ask/"+f.ask, "proposed", "alice")
	v1MemberResponse(t, "seed a real proposed ask", proposed, http.StatusOK)
}

func v1MemberSeedPrefixes(t *testing.T, f *v1MemberFixture) {
	t.Helper()
	for nth := 1; nth <= 2; nth++ {
		comment := f.bind(apitest.ChosenID("c7292001", nth), fmt.Sprintf("PREFIX_COMMENT_%d", nth))
		apitest.SeedExec(t, f.database, "an ambiguous comment", `
			insert into comments (id, issue_key, author, body)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}', $3)
		`, comment, f.issue, fmt.Sprintf("Comment candidate %d.", nth))
		ask := f.bind(apitest.ChosenID("a7292001", nth), fmt.Sprintf("PREFIX_ASK_%d", nth))
		apitest.SeedExec(t, f.database, "an ambiguous ask", `
			insert into asks (id, issue_key, author, question)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}', $3)
		`, ask, f.issue, fmt.Sprintf("Ask candidate %d?", nth))
		apitest.SeedAskOpenedEvent(t, f.database, f.issue, ask)
		message := f.bind(apitest.ChosenID("d7292001", nth), fmt.Sprintf("PREFIX_MESSAGE_%d", nth))
		apitest.SeedExec(t, f.database, "an ambiguous message", `
			insert into messages (id, issue_key, author, body)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}', $3)
		`, message, f.issue, fmt.Sprintf("Message candidate %d.", nth))
		document := f.bind(apitest.ChosenID("f7292002", nth), fmt.Sprintf("PREFIX_DOCUMENT_%d", nth))
		apitest.SeedExec(t, f.database, "an ambiguous document", `
			insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ($1::uuid, $2, $3, $4, 'doc', '{"kind":"user","id":"alice"}')
		`, document, v1MemberProject, fmt.Sprintf("member-prefix-%d-md", nth), fmt.Sprintf("member-prefix-%d.md", nth))
		apitest.SeedExec(t, f.database, "the ambiguous document's version", `
			insert into artifact_versions (artifact_id, number, markdown)
			values ($1::uuid, 1, $2)
		`, document, fmt.Sprintf("# Prefix document %d\n", nth))
		apitest.SeedExec(t, f.database, "an ambiguous document block", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select id, $2, ref_key || '#' || $2, 'paragraph', '', $3, 1, now()
			from artifacts where id = $1::uuid
		`, f.projectDocument, fmt.Sprintf("ab7292f0%d", nth), fmt.Sprintf("Block candidate %d.", nth))
	}
}

type v1MemberReadCase struct {
	name, operation, target string
	status                  int
	ambiguousKind           string
	events                  bool
}

func v1MemberReads(f *v1MemberFixture) []v1MemberReadCase {
	issue := "/api/v1/issues/" + f.issue
	artifact := "/api/v1/artifacts/" + f.projectDocument
	specRef := "dispatch://" + f.issue + "/spec"
	graphRef := "dispatch://" + f.issue + "/artifact/" + f.graphSlug
	refs := func(ref string) string {
		return "/api/v1/references?" + url.Values{"to": {ref}, "kind": {"mentions"}}.Encode()
	}
	referenceRows := func(surface string) string {
		return "/api/v1/reference-rows?" + url.Values{"to": {"dispatch://" + f.issue}, "surface": {surface},
			"kind": {"attached_to,mentions"}, "node_kind": {"artifact,block"}}.Encode()
	}
	return []v1MemberReadCase{
		{name: "agent-comments", operation: "GET /api/v1/agents/{session_id}/comments", target: "/api/v1/agents/" + v1MemberSession + "/comments"},
		{name: "agent-messages", operation: "GET /api/v1/agents/{session_id}/messages", target: "/api/v1/agents/" + v1MemberSession + "/messages"},
		{name: "artifact-asks", operation: "GET /api/v1/artifacts/{id}/asks", target: artifact + "/asks?state=all"},
		{name: "artifact-comments", operation: "GET /api/v1/artifacts/{id}/comments", target: artifact + "/comments"},
		{name: "artifact-events", operation: "GET /api/v1/artifacts/{id}/events", target: artifact + "/events?limit=200", events: true},
		{name: "ask", operation: "GET /api/v1/asks/{id}", target: "/api/v1/asks/" + f.ask},
		{name: "block-links", operation: "GET /api/v1/block-links",
			target: "/api/v1/block-links?" + url.Values{"from": {graphRef}, "to": {specRef}}.Encode()},
		{name: "broadcast", operation: "GET /api/v1/broadcasts/{id}", target: "/api/v1/broadcasts/" + f.broadcast},
		{name: "comment", operation: "GET /api/v1/comments/{id}", target: "/api/v1/comments/" + f.comment},
		{name: "comment-blocks", operation: "GET /api/v1/comments/{id}/blocks", target: "/api/v1/comments/" + f.comment + "/blocks"},
		{name: "inbox", operation: "GET /api/v1/inbox", target: "/api/v1/inbox?project=" + v1MemberProject},
		{name: "issue", operation: "GET /api/v1/issues/{key}", target: issue},
		{name: "issue-asks", operation: "GET /api/v1/issues/{key}/asks", target: issue + "/asks?state=all&thread=1"},
		{name: "issue-comments", operation: "GET /api/v1/issues/{key}/comments", target: issue + "/comments"},
		{name: "issue-decisions", operation: "GET /api/v1/issues/{key}/decisions", target: issue + "/decisions"},
		{name: "issue-events", operation: "GET /api/v1/issues/{key}/events", target: issue + "/events?limit=200", events: true},
		{name: "issue-messages", operation: "GET /api/v1/issues/{key}/messages", target: issue + "/messages"},
		{name: "issue-message", operation: "GET /api/v1/issues/{key}/messages/{id}", target: issue + "/messages/" + f.message},
		{name: "issue-proposed", operation: "GET /api/v1/issues/{key}/proposed", target: issue + "/proposed"},
		{name: "issue-references", operation: "GET /api/v1/issues/{key}/references", target: issue + "/references"},
		{name: "my-answers", operation: "GET /api/v1/me/answers", target: "/api/v1/me/answers"},
		{name: "my-replies", operation: "GET /api/v1/me/replies", target: "/api/v1/me/replies"},
		{name: "message", operation: "GET /api/v1/messages/{id}", target: "/api/v1/messages/" + f.message},
		{name: "message-blocks", operation: "GET /api/v1/messages/{id}/blocks", target: "/api/v1/messages/" + f.message + "/blocks"},
		{name: "person-nodes", operation: "GET /api/v1/people/{login}/nodes", target: "/api/v1/people/alice/nodes?limit=100"},
		{name: "reference-rows-header", operation: "GET /api/v1/reference-rows", target: referenceRows("header")},
		{name: "references", operation: "GET /api/v1/references", target: refs(graphRef)},
		{name: "search", operation: "GET /api/v1/search", target: "/api/v1/search?q=quillwortbyteproof&kind=comment&limit=50"},
		{name: "search-results", operation: "GET /api/v1/search/results", target: "/api/v1/search/results?q=quillwortbyteproof&kind=comment&limit=50"},
		{name: "ambiguous-artifact", operation: "GET /api/v1/artifacts/{id}", target: "/api/v1/artifacts/f7292002", status: http.StatusConflict, ambiguousKind: "artifact"},
		{name: "ambiguous-ask", operation: "GET /api/v1/asks/{id}", target: "/api/v1/asks/a7292001", status: http.StatusConflict, ambiguousKind: "ask"},
		{name: "ambiguous-comment", operation: "GET /api/v1/comments/{id}", target: "/api/v1/comments/c7292001", status: http.StatusConflict, ambiguousKind: "comment"},
		{name: "ambiguous-message", operation: "GET /api/v1/messages/{id}", target: "/api/v1/messages/d7292001", status: http.StatusConflict, ambiguousKind: "comment"},
		{name: "ambiguous-block", operation: "GET /api/v1/artifacts/{id}/blocks/{block_id}", target: artifact + "/blocks/ab7292f0", status: http.StatusConflict, ambiguousKind: "block"},
		{name: "ambiguous-question-source", operation: "GET /api/v1/references/questions", target: "/api/v1/references/questions?kind=comment&id=c7292001", status: http.StatusConflict, ambiguousKind: "comment"},
		{name: "references-issue-parent", operation: "GET /api/v1/references", target: refs(specRef)},
		{name: "references-session-parent", operation: "GET /api/v1/references", target: refs("dispatch://agent/" + v1MemberSession + "/artifact/member-photo-png")},
		{name: "references-component-parent", operation: "GET /api/v1/references", target: refs("dispatch://" + v1MemberProject + "/component/child")},
		{name: "references-document-parent", operation: "GET /api/v1/references", target: refs(specRef + "#b-kept")},
		{name: "references-block-parent", operation: "GET /api/v1/references", target: refs("dispatch://" + f.issue + "/comment/" + f.commentReply)},
		{name: "references-moved-ask", operation: "GET /api/v1/references", target: refs(f.movedReference)},
		{name: "reference-rows-details", operation: "GET /api/v1/reference-rows", target: referenceRows("details")},
	}
}

func v1MemberRead(t *testing.T, handler http.Handler, target string, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func v1MemberAPIProof(t *testing.T, strict bool) {
	t.Helper()
	captureDir := os.Getenv("DISPATCH_V1_MEMBER_BYTES_CAPTURE_DIR")
	compareDir := os.Getenv("DISPATCH_V1_MEMBER_BYTES_COMPARE_DIR")
	if captureDir == "" && compareDir == "" {
		if !strict {
			t.Fatal("baseline mode asserts no members, so it needs DISPATCH_V1_MEMBER_BYTES_CAPTURE_DIR or DISPATCH_V1_MEMBER_BYTES_COMPARE_DIR")
		}
		compareDir = filepath.Join("../../testdata", "v1-member-bytes")
	}
	if captureDir != "" && compareDir != "" {
		captureAbs, captureErr := filepath.Abs(captureDir)
		compareAbs, compareErr := filepath.Abs(compareDir)
		if captureErr != nil || compareErr != nil || captureAbs == compareAbs {
			t.Fatal("capture and comparison directories must be different")
		}
	}
	if captureDir != "" {
		if err := os.MkdirAll(captureDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f := seedV1MemberFixture(t)
	reads := v1MemberReads(f)
	driven := map[string]bool{}
	conflicts := 0
	for _, read := range reads {
		if read.status == http.StatusConflict {
			conflicts++
		} else {
			driven[read.operation] = true
		}
	}
	if len(driven) != 29 || conflicts != 6 {
		t.Fatalf("API cases cover %d reads and %d ambiguous refusals; want 29 and 6", len(driven), conflicts)
	}
	for _, operation := range v1MemberReadOperations() {
		if !driven[operation] {
			t.Errorf("no API case for %s", operation)
		}
	}
	f.documents.SettleNow(f.spec)
	f.documents.SettleNow(f.projectDocument)
	f.documents.SettleNow(f.graphDocument)
	testserver.AwaitSettled(t, f.database, f.spec, f.projectDocument, f.graphDocument)
	v1MemberStabilizeFixture(t, f)
	v1MemberSeedPrefixes(t, f)
	v1MemberBindEventIDs(t, f)
	norm := &v1Normalizer{fixed: f.fixed}
	var manifest []string
	keep := func(t *testing.T, captured v1MemberCapture, strip bool) {
		t.Helper()
		body := captured.body
		if strip {
			body = v1MemberNormalized(t, norm, body)
		} else {
			body = norm.normalize(body)
		}
		if captured.operation == "GET /api/v1/search" || captured.operation == "GET /api/v1/search/results" {
			body = v1MemberSearchDuration.ReplaceAll(body, []byte(`"took_ms":<ELAPSED_MS>`))
		}
		manifest = append(manifest, fmt.Sprintf("%s\t%d\t%s\n", captured.name, captured.status, captured.operation))
		v1MemberCompare(t, captureDir, compareDir, captured.name+".json", body)
	}
	for _, write := range f.writes {
		t.Run(write.name, func(t *testing.T) { keep(t, write, false) })
	}
	graphKinds := map[string]map[string]bool{"block-links": {}, "references": {}}
	for _, read := range reads {
		for _, trees := range []bool{false, true} {
			name := "read-" + read.name
			if trees {
				name += "-trees"
			}
			t.Run(name, func(t *testing.T) {
				response := v1MemberRead(t, f.handler, read.target, trees)
				status := read.status
				if status == 0 {
					status = http.StatusOK
				}
				raw := v1MemberResponse(t, read.operation, response, status)
				counts, err := v1MemberCounts(raw)
				if err != nil {
					t.Fatal(err)
				}
				if strict && counts[v1MemberQuestion] == 0 {
					t.Fatalf("%s contains no %s: %s", read.operation, v1MemberQuestion, raw)
				}
				if strict && read.events && counts[v1MemberAskQuestion] == 0 {
					t.Fatalf("%s contains no %s: %s", read.operation, v1MemberAskQuestion, raw)
				}
				if read.ambiguousKind != "" {
					v1MemberRequireCandidates(t, read.ambiguousKind, strict, raw)
				}
				switch read.name {
				case "block-links":
					v1MemberRequireBlockLinks(t, f, strict, raw, graphKinds["block-links"])
				case "comment-blocks":
					v1MemberRequireItem(t, f, "comment", f.comment, strict, raw)
				case "message-blocks":
					v1MemberRequireItem(t, f, "comment", f.message, strict, raw)
				case "issue-proposed":
					v1MemberRequireProposed(t, f, strict, raw)
				}
				if read.operation == "GET /api/v1/references" {
					v1MemberGraphKinds(t, raw, graphKinds["references"])
					v1MemberRequireReference(t, f, read.name, strict, raw)
				}
				if read.operation == "GET /api/v1/reference-rows" {
					v1MemberRequireReferenceRows(t, f, strict, raw)
				}
				keep(t, v1MemberCapture{name: name, operation: read.operation, status: status, body: raw}, true)
			})
		}
	}
	t.Run("graph-surface-coverage", func(t *testing.T) {
		for surface, expected := range map[string][]string{
			"block-links": {"node:artifact", "node:block", "node:ask", "parent:issue", "parent:artifact"},
			"references": {"node:artifact", "node:block", "node:ask", "node:component", "parent:issue",
				"parent:session", "parent:component", "parent:artifact", "parent:block"},
		} {
			for _, kind := range expected {
				if !graphKinds[surface][kind] {
					t.Errorf("%s fixture exercised no %s; observed %v", surface, kind, graphKinds[surface])
				}
			}
		}
	})
	if t.Failed() {
		return
	}
	sort.Strings(manifest)
	v1MemberCompare(t, captureDir, compareDir, "MANIFEST", []byte(strings.Join(manifest, "")))
}

func v1MemberCompare(t *testing.T, captureDir, compareDir, name string, got []byte) {
	t.Helper()
	if compareDir != "" {
		path := filepath.Join(compareDir, name)
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read independent baseline %s: %v", path, err)
		}
		if !bytes.Equal(got, want) {
			first := 0
			for first < len(got) && first < len(want) && got[first] == want[first] {
				first++
			}
			t.Errorf("%s differs from independent baseline at byte %d:\ngot:\n%s\nwant:\n%s", name, first, got, want)
		}
	}
	if captureDir != "" {
		path := filepath.Join(captureDir, name)
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			t.Fatalf("create fresh capture %s: %v", path, err)
		}
		_, writeErr := file.Write(got)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("write capture %s: %v (close %v)", path, writeErr, closeErr)
		}
	}
}

func v1MemberBindEventIDs(t *testing.T, f *v1MemberFixture) {
	t.Helper()
	rows, err := f.database.Pool.Query(context.Background(), `select id from events order by id`)
	if err != nil {
		t.Fatalf("read generated event ids: %v", err)
	}
	defer rows.Close()
	index := 0
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		index++
		for _, field := range []string{"id", "event_id", "opened_event_id", "source_seq"} {
			for _, end := range []string{",", "}"} {
				f.fixed = append(f.fixed, [2]string{
					fmt.Sprintf("%q:%d%s", field, id, end),
					fmt.Sprintf("%q:\"<EVENT:%d>\"%s", field, index, end),
				})
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func v1MemberRequireCandidates(t *testing.T, kind string, strict bool, raw []byte) {
	t.Helper()
	var answer struct {
		Code       string                       `json:"code"`
		Candidates []map[string]json.RawMessage `json:"candidates"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Code != "ID_AMBIGUOUS" || len(answer.Candidates) != 2 {
		t.Fatalf("ambiguous %s has code %q and %d candidates; want ID_AMBIGUOUS and two: %s",
			kind, answer.Code, len(answer.Candidates), raw)
	}
	seen := map[string]bool{}
	for _, candidate := range answer.Candidates {
		var gotKind, id, firstLine string
		if err := json.Unmarshal(candidate["kind"], &gotKind); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(candidate["id"], &id); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(candidate["first_line"], &firstLine); err != nil {
			t.Fatal(err)
		}
		if gotKind != kind || id == "" || firstLine == "" || seen[id] {
			t.Fatalf("ambiguous %s has an empty, duplicate or wrong-kind candidate: %s", kind, raw)
		}
		seen[id] = true
		if _, present := candidate[v1MemberQuestion]; strict && !present {
			t.Fatalf("ambiguous %s candidate %s has no %s: %s", kind, id, v1MemberQuestion, raw)
		}
	}
}

func v1MemberGraphKinds(t *testing.T, raw []byte, seen map[string]bool) {
	t.Helper()
	var answer any
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			if kind, ok := value["kind"].(string); ok {
				if _, node := value["parent"]; node {
					seen["node:"+kind] = true
					if parent, ok := value["parent"].(map[string]any); ok {
						if kind, ok := parent["kind"].(string); ok {
							seen["parent:"+kind] = true
						}
					}
				}
			}
			for _, child := range value {
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(answer)
}

func v1MemberNodeDocument(f *v1MemberFixture, kind, id string) string {
	switch kind {
	case "artifact":
		return strconv.Quote(id)
	case "ask", "block", "comment":
		return strconv.Quote(f.spec)
	default:
		return "null"
	}
}

func v1MemberRequireNode(t *testing.T, f *v1MemberFixture, raw json.RawMessage, kind, id, parentKind, parentID string, strict bool) {
	t.Helper()
	var node struct {
		Kind   string `json:"kind"`
		ID     string `json:"id"`
		Parent *struct {
			Kind             string          `json:"kind"`
			ID               string          `json:"id"`
			QuestionDocument json.RawMessage `json:"question_document"`
		} `json:"parent"`
		QuestionDocument json.RawMessage `json:"question_document"`
	}
	if err := json.Unmarshal(raw, &node); err != nil {
		t.Fatal(err)
	}
	if node.Kind != kind || node.ID != id || node.Parent == nil || node.Parent.Kind != parentKind || node.Parent.ID != parentID {
		t.Fatalf("graph node = %s; want %s %s with %s parent %s", raw, kind, id, parentKind, parentID)
	}
	if !strict {
		return
	}
	nodeNamesDocument := kind == "artifact" || kind == "ask" || kind == "comment"
	if want := v1MemberNodeDocument(f, kind, id); nodeNamesDocument && string(node.QuestionDocument) != want {
		t.Fatalf("graph node %s %s has %s %q; want %s: %s", kind, id, v1MemberQuestion, string(node.QuestionDocument), want, raw)
	}
	if want := v1MemberNodeDocument(f, parentKind, parentID); string(node.Parent.QuestionDocument) != want {
		t.Fatalf("parent %s %s of graph node %s %s has %s %q; want %s: %s",
			parentKind, parentID, kind, id, v1MemberQuestion, string(node.Parent.QuestionDocument), want, raw)
	}
}

func v1MemberRequireItem(t *testing.T, f *v1MemberFixture, kind, id string, strict bool, raw []byte) {
	t.Helper()
	var answer struct {
		Item json.RawMessage `json:"item"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	v1MemberRequireNode(t, f, answer.Item, kind, id, "issue", f.issue, strict)
}

func v1MemberRequireProposed(t *testing.T, f *v1MemberFixture, strict bool, raw []byte) {
	t.Helper()
	var answer struct {
		Nodes []struct {
			Node struct {
				ID     string `json:"id"`
				Parent struct {
					ID               string          `json:"id"`
					QuestionDocument json.RawMessage `json:"question_document"`
				} `json:"parent"`
			} `json:"node"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Nodes) != 1 || answer.Nodes[0].Node.ID != f.ask || answer.Nodes[0].Node.Parent.ID != f.issue {
		t.Fatalf("the issue's proposed nodes are not its proposed ask alone: %s", raw)
	}
	parent := answer.Nodes[0].Node.Parent
	if want := v1MemberNodeDocument(f, "issue", f.issue); strict && string(parent.QuestionDocument) != want {
		t.Fatalf("the proposed ask's issue has %s %q; want %s: %s", v1MemberQuestion, string(parent.QuestionDocument), want, raw)
	}
}

func v1MemberRequireBlockLinks(t *testing.T, f *v1MemberFixture, strict bool, raw []byte, seen map[string]bool) {
	t.Helper()
	v1MemberGraphKinds(t, raw, seen)
	var answer struct {
		From  json.RawMessage `json:"from"`
		To    json.RawMessage `json:"to"`
		Links []struct {
			From json.RawMessage `json:"from"`
			To   json.RawMessage `json:"to"`
		} `json:"links"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	v1MemberRequireNode(t, f, answer.From, "artifact", f.graphDocument, "issue", f.issue, strict)
	v1MemberRequireNode(t, f, answer.To, "artifact", f.spec, "issue", f.issue, strict)
	if len(answer.Links) != 2 {
		t.Fatalf("block-links holds %d links, want the block and moved-target ask: %s", len(answer.Links), raw)
	}
	reachedBlock, reachedAsk := false, false
	for _, link := range answer.Links {
		var from struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(link.From, &from); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(from.ID, f.issue+"/"+f.graphSlug+"#") {
			t.Fatalf("block-links source is not a block of the graph document: %s", link.From)
		}
		v1MemberRequireNode(t, f, link.From, "block", from.ID, "artifact", f.graphDocument, strict)
		var to struct{ Kind, ID string }
		if err := json.Unmarshal(link.To, &to); err != nil {
			t.Fatal(err)
		}
		switch to.Kind {
		case "block":
			v1MemberRequireNode(t, f, link.To, "block", f.issue+"/spec#kept", "artifact", f.spec, strict)
			reachedBlock = true
		case "ask":
			v1MemberRequireNode(t, f, link.To, "ask", f.blockAsk, "artifact", f.spec, strict)
			reachedAsk = true
		default:
			t.Fatalf("unexpected block-links target: %s", link.To)
		}
	}
	if !reachedBlock || !reachedAsk {
		t.Fatalf("block-links omits its block or moved-target ask: %s", raw)
	}
}

func v1MemberRequireReference(t *testing.T, f *v1MemberFixture, name string, strict bool, raw []byte) {
	t.Helper()
	var answer struct {
		Node json.RawMessage `json:"node"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	switch name {
	case "references":
		v1MemberRequireNode(t, f, answer.Node, "artifact", f.graphDocument, "issue", f.issue, strict)
	case "references-issue-parent":
		v1MemberRequireNode(t, f, answer.Node, "artifact", f.spec, "issue", f.issue, strict)
	case "references-session-parent":
		v1MemberRequireNode(t, f, answer.Node, "artifact", f.sessionFile, "session", v1MemberSession, strict)
	case "references-component-parent":
		v1MemberRequireNode(t, f, answer.Node, "component", v1MemberProject+"/child", "component", v1MemberProject+"/parent", strict)
	case "references-document-parent":
		v1MemberRequireNode(t, f, answer.Node, "block", f.issue+"/spec#kept", "artifact", f.spec, strict)
	case "references-block-parent":
		v1MemberRequireNode(t, f, answer.Node, "comment", f.commentReply, "block", "comment/"+f.comment+"#b1", strict)
	case "references-moved-ask":
		v1MemberRequireNode(t, f, answer.Node, "ask", f.blockAsk, "artifact", f.spec, strict)
	default:
		t.Fatalf("no graph assertion for %s", name)
	}
}

func v1MemberRequireReferenceRows(t *testing.T, f *v1MemberFixture, strict bool, raw []byte) {
	t.Helper()
	var answer struct {
		Node  struct{ Kind, ID string } `json:"node"`
		Items []struct {
			Kind string          `json:"kind"`
			Node json.RawMessage `json:"node"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Node.Kind != "issue" || answer.Node.ID != f.issue {
		t.Fatalf("reference-rows node is not the fixture's issue %s: %s", f.issue, raw)
	}
	for _, item := range answer.Items {
		var node struct{ Kind, ID string }
		if err := json.Unmarshal(item.Node, &node); err != nil {
			t.Fatal(err)
		}
		if item.Kind == "attached_to" && node.Kind == "artifact" && node.ID == f.spec {
			v1MemberRequireNode(t, f, item.Node, "artifact", f.spec, "issue", f.issue, strict)
			return
		}
	}
	t.Fatalf("reference-rows holds no attached_to row of the issue's spec %s: %s", f.spec, raw)
}

func v1MemberStabilizeFixture(t *testing.T, f *v1MemberFixture) {
	t.Helper()
	v1MemberAwaitDeliveries(t, f)
	testserver.RefreshTermStats(t, f.database, v1MemberProject)
}

func v1MemberAwaitDeliveries(t *testing.T, f *v1MemberFixture) {
	t.Helper()
	testwait.Until(t, "the proof's pending deliveries to settle", func() (int, bool) {
		var pending int
		if err := f.database.Pool.QueryRow(context.Background(), `
			select count(*) from comment_deliveries where state = 'pending'
		`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return pending, pending == 0
	})
}
