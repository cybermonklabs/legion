//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	placesOfLinks = regexp.MustCompile(`\b(refs|block_refs|comment_block_refs|ask_block_refs|message_block_refs|graph_edges|text_links|graph_ties)\b`)
	placesOfParts = regexp.MustCompile(`\b(post_body_history|comment_blocks|comment_block_texts|comment_block_state|ask_blocks|ask_block_texts|ask_block_state|text_editions|text_edition_[a-z_]+)\b`)
	sqlComment    = regexp.MustCompile(`/\*.*?\*/|--[^\n]*`)
)

type sentStatement struct {
	sql     string
	args    []any
	generic bool
}

type linkReadTracer struct {
	mu      sync.Mutex
	places  *regexp.Regexp
	sent    []sentStatement
	generic bool
}

func (l *linkReadTracer) record(ctx context.Context, sql string, args []any) {
	if ctx.Value(apitest.CountedRead{}) == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if setting := fmt.Sprint(sql, args); strings.Contains(setting, "plan_cache_mode") {
		l.generic = strings.Contains(setting, "force_generic_plan")
	}
	if l.places == nil || !l.places.MatchString(sqlComment.ReplaceAllString(sql, "")) {
		return
	}
	l.sent = append(l.sent, sentStatement{sql: sql, generic: l.generic, args: slices.DeleteFunc(slices.Clone(args), func(arg any) bool {
		switch arg.(type) {
		case pgx.QueryExecMode, pgx.QueryRewriter, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
			return true
		}
		return false
	})})
}

// take is what was sent since the last call. Only statements that name one of places are kept from here on.
func (l *linkReadTracer) take(places *regexp.Regexp) []sentStatement {
	l.mu.Lock()
	defer l.mu.Unlock()
	sent := l.sent
	l.sent, l.generic, l.places = nil, false, places
	return sent
}

func (l *linkReadTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.record(ctx, data.SQL, data.Args)
	return ctx
}

func (*linkReadTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*linkReadTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (l *linkReadTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	l.record(ctx, data.SQL, data.Args)
}

func (*linkReadTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

type linkRead struct {
	Read      string             `json:"read"`
	Target    string             `json:"target"`
	Generic   bool               `json:"generic"`
	Sql       string             `json:"sql"`
	Columns   []string           `json:"columns"`
	Arguments []linkReadArgument `json:"arguments"`
}

type linkReadArgument struct {
	Type  string  `json:"type"`
	Item  string  `json:"item,omitempty"`
	Value *string `json:"value"`
}

// linkReadRoutes are the routes of the reads of links and of those of parts, over an issue, a document, a comment and a
// question that it makes. of names the values of each target, and ofDecision those of the decisions.
type linkReadRoutes struct {
	links, parts []linkReadRoute
	of           map[string]map[string]string
	ofDecision   map[string]string
}

type linkReadRoute struct{ read, target, route string }

func newLinkReadRoutes(t *testing.T, handler http.Handler, database *store.Store, deps core.Deps, embedder *apitest.FakeEmbedder) linkReadRoutes {
	t.Helper()
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", ":::requirement{#r1}\nShip one list.\n:::\n")
	target := "dispatch://" + issue.Key
	apitest.UploadAs(t, handler, issue.Key, "choice.md", ":::decision{#d1 shaped=\""+target+"/spec#b-r1\"}\nWe keep one list, as "+target+" asks.\n:::\n", "alice")
	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nDoes "+target+"/spec#b-r1 hold?\n\n- Yes: It holds\n- No: It does not\n:::\n", "alice")
	apitest.UploadAs(t, handler, issue.Key, "plan.md", ":::plan_task{#t1 serves=\""+target+"/spec#b-r1\"}\nBuild the list of "+target+"/spec.\n:::\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	question := apitest.BlockAskID(t, handler, issue.Key, "a1")
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "See " + target + ", " + target + "/spec and " + target + "/ask/" + question + ".",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("comment on %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
	}
	post := func(method, path string, body map[string]any) string {
		response := apitest.DispatchRequest(t, handler, method, path, body, "alice")
		var made struct {
			ID string `json:"id"`
		}
		if response.Code/100 != 2 || json.Unmarshal(response.Body.Bytes(), &made) != nil {
			t.Fatalf("%s %s: status=%d body=%s", method, path, response.Code, response.Body.String())
		}
		return made.ID
	}
	comment := post(http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Alpha.\n\nBeta.\n\nGamma."})
	reply := post(http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "On beta.", "reply_to": comment, "reply_to_block": "b2"})
	post(http.MethodPatch, "/api/v2/comments/"+comment, map[string]any{"body": "Alpha.\n\nBeta, and more."})
	asked := post(http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Which way?", "options": []map[string]any{{"label": "Left"}, {"label": "Right"}}})
	underAsk := post(http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Left it is.", "ask_id": asked, "reply_to_block": "b2"})
	testserver.WindowOwedOwners(t, deps)
	apitest.DrainSearchItems(t, t.Context(), database)
	apitest.ProcessAllPending(t, database, embedder)
	spec, choice := apitest.ReadDecisionDocument(t, database, issue.Key, "spec"), apitest.ReadDecisionDocument(t, database, issue.Key, "choice-md")

	kinds := "&kind=mentions,shaped,serves,anchored_to,attached_to,child_of,blocked_by&node_kind=artifact,ask,ask_block,block,comment,comment_block,issue,message,message_block"
	ofDecision := map[string]string{
		"{block}": "decision_kinds", "{" + choice.Address("d1") + "}": "decision_ids", "{0}": "decision_numbers", "{" + choice.Id + "}": "decision_documents", "{d1}": "decision_blocks",
	}
	of := map[string]map[string]string{
		"issue":              {issue.Key: "issue", spec.Id: "spec_id", spec.RefKey: "spec_ref"},
		"document":           {choice.Id: "document_id", choice.RefKey: "document_ref", spec.Id: "other_id", spec.RefKey: "other_ref"},
		"block":              {spec.Address("r1"): "block"},
		"question":           {question: "question"},
		"comment":            {comment: "comment"},
		"reply":              {reply: "reply", underAsk: "reply"},
		"part of a comment":  {comment: "item", "comment/" + comment + "#b2": "node", "b2": "part", "comment/" + comment + "#b3": "node", "b3": "part"},
		"search":             {"alpha": "word"},
		"part":               {"ask/" + asked + "#b1": "part"},
		"part of a question": {asked: "item", "ask/" + asked + "#b1": "node", "b1": "part"},
	}
	partOfComment, partOfQuestion := target+"/comment/"+comment+"#b-b2", target+"/ask/"+asked+"#b-b1"
	links := []linkReadRoute{
		{"what refers to an issue", "issue", "/api/v1/references?to=" + url.QueryEscape(target)},
		{"the first page of what refers to an issue, in the header", "issue", "/api/v2/reference-rows?to=" + url.QueryEscape(target) + "&surface=header&limit=5" + kinds},
		{"the first page of what refers to an issue, in the details", "issue", "/api/v2/reference-rows?to=" + url.QueryEscape(target) + "&surface=details&limit=5" + kinds},
		{"the count of what refers to an issue, in the header", "issue", "/api/v2/reference-row-count?to=" + url.QueryEscape(target) + "&surface=header" + kinds},
		{"the count of what refers to an issue", "issue", "/api/v2/issues/" + issue.Key + "?include=referenced_by_count"},
		{"the references of an issue", "issue", "/api/v1/issues/" + issue.Key + "/references"},
		{"the summary of an issue's references", "issue", "/api/v2/issues/" + issue.Key + "/reference-summary"},
		{"the summary of an issue's references without mentions", "issue", "/api/v2/issues/" + issue.Key + "/reference-summary?mentions=false"},
		{"the mentions of an issue", "issue", "/api/v2/issues/" + issue.Key + "/references?relation=mentions_in&limit=50"},
		{"the mentions that an issue makes", "issue", "/api/v2/issues/" + issue.Key + "/references?relation=mentions_out&limit=50"},
		{"the decisions of an issue", "issue", "/api/v1/issues/" + issue.Key + "/decisions"},
		{"the decisions of a spec's margin", "issue", "/api/v1/issues/" + issue.Key + "/decisions?view=spec-marks"},
		{"the coverage of an issue", "issue", "/api/v1/issues/" + issue.Key + "/coverage"},
		{"the tree of an issue", "issue", "/api/v2/issues/" + issue.Key + "/tree"},
		{"the plan of an issue", "issue", "/api/v2/issues/" + issue.Key + "/tree?view=plan"},
		{"what refers to a document", "document", "/api/v1/references?to=" + url.QueryEscape(target+"/artifact/choice-md")},
		{"the links out of a document", "document", "/api/v2/artifacts/" + choice.Id + "/references?direction=out"},
		{"the documents and items that refer to a document", "document", "/api/v2/artifacts/" + choice.Id + "/references?direction=in"},
		{"the links from a document to another", "document", "/api/v1/block-links?from=" + url.QueryEscape(target+"/artifact/choice-md") + "&to=" + url.QueryEscape(target+"/spec")},
		{"what refers to a block", "block", "/api/v1/references?to=" + url.QueryEscape(target+"/spec#b-r1")},
		{"what refers to a question", "question", "/api/v1/references?to=" + url.QueryEscape(target+"/ask/"+question)},
		{"what refers to a part of a question", "part", "/api/v1/references?to=" + url.QueryEscape(partOfQuestion)},
		{"the count of what refers to a question", "question", "/api/v1/asks/" + question},
	}
	parts := []linkReadRoute{
		{"the parts of a comment", "comment", "/api/v2/comments/" + comment + "?include=blocks"},
		{"the earlier words of a comment", "comment", "/api/v1/comments/" + comment + "/history"},
		{"the corrections of a comment", "comment", "/api/v2/comments/" + comment + "/corrections"},
		{"the parts that replies answer", "reply", "/api/v1/issues/" + issue.Key + "/comments"},
		{"a part of a comment", "part of a comment", "/api/v1/references?to=" + url.QueryEscape(partOfComment)},
		{"a part of a comment at its first edition", "part of a comment", "/api/v1/references?to=" + url.QueryEscape(partOfComment+"@v1")},
		{"a part of a comment at its second edition", "part of a comment", "/api/v1/references?to=" + url.QueryEscape(partOfComment+"@v2")},
		{"a removed part of a comment", "part of a comment", "/api/v1/references?to=" + url.QueryEscape(target+"/comment/"+comment+"#b-b3@v1")},
		{"a part of a question", "part of a question", "/api/v1/references?to=" + url.QueryEscape(partOfQuestion)},
		{"a search", "search", "/api/v1/search?limit=50&q=alpha"},
		{"a search of the comments", "search", "/api/v1/search?limit=50&kind=comment&q=alpha"},
		{"a search of the questions", "search", "/api/v1/search?limit=50&kind=ask&q=alpha"},
		{"a part of a question at its first edition", "part of a question", "/api/v1/references?to=" + url.QueryEscape(partOfQuestion+"@v1")},
	}
	return linkReadRoutes{links: links, parts: parts, of: of, ofDecision: ofDecision}
}

// TestTheReadsOfLinksSendTheirStatements holds that each read of a list or a count of links sends a
// statement over the places of links. With LINK_READS_OUT set, it writes those statements to that file,
// where scripts/e2e/dispatch-link-reads.ts takes them: the same test in two builds gives the two
// statements of each read, as the code sends them.
func TestTheReadsOfLinksSendTheirStatements(t *testing.T) {
	t.Parallel()
	tracer, embedder := &linkReadTracer{}, &apitest.FakeEmbedder{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: tracer, Embedder: embedder})
	routes := newLinkReadRoutes(t, handler, database, deps, embedder)
	var reads []linkRead
	for index, row := range slices.Concat(routes.links, routes.parts) {
		places := placesOfLinks
		if index >= len(routes.links) {
			places = placesOfParts
		}
		tracer.take(places)
		request := httptest.NewRequest(http.MethodGet, row.route, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		request = request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET %s: status=%d body=%s", row.read, row.route, response.Code, response.Body.String())
		}
		sent := tracer.take(nil)
		if len(sent) == 0 {
			t.Errorf("%s: GET %s sends no statement over the places of links or parts", row.read, row.route)
		}
		for _, statement := range sent {
			values := []map[string]string{routes.of[row.target]}
			if strings.HasPrefix(row.read, "the decisions of") {
				values = append(values, routes.ofDecision)
			}
			read := describeLinkRead(t, database, linkRead{Read: row.read, Target: row.target, Generic: statement.generic, Sql: statement.sql}, statement.args, values)
			if index >= len(routes.links) && slices.ContainsFunc(reads, func(sent linkRead) bool {
				return sent.Target == read.Target && sent.Sql == read.Sql && reflect.DeepEqual(sent.Arguments, read.Arguments)
			}) {
				continue
			}
			reads = append(reads, read)
		}
	}
	out := os.Getenv("LINK_READS_OUT")
	if out == "" || t.Failed() {
		return
	}
	encoded, err := json.MarshalIndent(reads, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, append(encoded, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func describeLinkRead(t *testing.T, database *store.Store, read linkRead, args []any, values []map[string]string) linkRead {
	t.Helper()
	ctx := t.Context()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	described, err := connection.Conn().Prepare(ctx, "", read.Sql)
	if err != nil {
		t.Fatalf("%s: describe the statement\n%s: %v", read.Read, read.Sql, err)
	}
	for _, field := range described.Fields {
		read.Columns = append(read.Columns, field.Name)
	}
	for index, oid := range described.ParamOIDs {
		text, err := connection.Conn().TypeMap().Encode(oid, pgx.TextFormatCode, args[index], nil)
		if err != nil {
			t.Fatalf("%s: the text of argument %d: %v", read.Read, index+1, err)
		}
		argument := linkReadArgument{}
		if text != nil {
			value := string(text)
			argument.Value = &value
			bare := strings.ReplaceAll(value, `"`, "")
			for _, named := range values {
				if name, ok := named[bare]; ok {
					argument.Item = name
				} else if name, ok := named[strings.Trim(bare, "{}")]; ok {
					argument.Item = name + "[]"
				}
			}
		}
		if err := connection.QueryRow(ctx, `select format_type($1, null)`, oid).Scan(&argument.Type); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(argument.Type, "vec") && argument.Value != nil {
			argument.Item = "meaning"
		}
		read.Arguments = append(read.Arguments, argument)
	}
	return read
}
