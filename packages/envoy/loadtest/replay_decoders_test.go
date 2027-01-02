//go:build testhooks

package main

import (
	"encoding/json"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/gosource"
	"github.com/sjawhar/envoy/internal/wirecheck"
)

var replayTransport = []string{
	"(*github.com/sjawhar/envoy/loadtest.api).call",
	"(*github.com/sjawhar/envoy/loadtest.api).callKeyed",
	"(*github.com/sjawhar/envoy/loadtest.api).callRaw",
	"(*github.com/sjawhar/envoy/loadtest.api).callRawKeyed",
	"(*github.com/sjawhar/envoy/loadtest.api).callRetry",
	"(*github.com/sjawhar/envoy/loadtest.api).callRetryKeyed",
	"(*github.com/sjawhar/envoy/loadtest.api).callRetryRawKeyed",
	"(*github.com/sjawhar/envoy/loadtest.replayFetcher).get",
	"(*github.com/sjawhar/envoy/loadtest.replayFetcher).cached",
	"(*github.com/sjawhar/envoy/loadtest.replayFetcher).kept",
	"github.com/sjawhar/envoy/loadtest.decodePayload",
	"(*github.com/sjawhar/envoy/loadtest.liveFrames).frame",
	"github.com/sjawhar/envoy/loadtest.envelopeEvent",
	"(*github.com/sjawhar/envoy/loadtest.replayRun).send",
	"github.com/sjawhar/envoy/loadtest.getJSON",
}

func replayDecoderFile(name string) bool {
	base := filepath.Base(name)
	return strings.HasPrefix(base, "replay_") && !strings.HasSuffix(base, "_test.go") ||
		slices.Contains([]string{"refs.go", "rooms.go", "live.go", "stubembed.go", "sessions.go", "listread.go"}, base)
}

var serverPackages = []string{"model", "api", "dispatchwire", "docs", "contracts", "embed", "listenerwire", "live"}

type shape map[string]shape

type decodeRecord struct {
	value  any
	what   string
	server func(t *testing.T) shape
}

func decodeRecords() map[string]decodeRecord {
	answer := func(routes ...string) func(t *testing.T) shape {
		return func(t *testing.T) shape { return openAPIAnswers(t, routes...) }
	}
	rows := func(routes ...string) func(t *testing.T) shape {
		return func(t *testing.T) shape { return openAPIAnswers(t, routes...)["items"] }
	}
	goType := func(v any) func(*testing.T) shape {
		return func(*testing.T) shape { return goShape(reflect.TypeOf(v), map[reflect.Type]bool{}) }
	}
	return map[string]decodeRecord{
		"main.replayEvent":   {replayEvent{}, "a served event (GET /api/v2/issues/{key}/events, window.jsonl)", goType(model.Event{})},
		"main.framedEvent":   {framedEvent{}, "the event of a live socket's frame or of a bus envelope", goType(model.Event{})},
		"main.versionText":   {versionText{}, "GET /api/v2/artifacts/{id}/versions/{number}", answer("GET /api/v2/artifacts/{id}/versions/{number}")},
		"main.documentText":  {documentText{}, "GET /api/v2/artifacts/{id}?include=text", answer("GET /api/v2/artifacts/{id}")},
		"main.askReadAnswer": {askReadAnswer{}, "GET /api/v1/asks/{id}", answer("GET /api/v1/asks/{id}")},
		"main.observedAnswer": {observedAnswer{}, "the reads and writes an action observes",
			answer("GET /api/v2/issues/{key}", "GET /api/v2/artifacts/{id}", "GET /api/v2/asks/{id}", "POST /api/v2/issues/{key}/asks")},
		"main.createdAnswer": {createdAnswer{}, "the answers of the writes that create an object",
			answer("POST /api/v1/issues/{key}/comments", "POST /api/v1/issues/{key}/messages", "POST /api/v1/issues/{key}/asks",
				"POST /api/v1/issues/{key}/artifacts", "POST /api/v1/artifacts/{id}/approval-requests", "POST /api/v1/issues")},
		"main.artifactCreatedPayload":       {artifactCreatedPayload{}, "artifact.created's payload", goType(model.ArtifactCreatedEventPayload{})},
		"main.artifactVersionPayload":       {artifactVersionPayload{}, "artifact.version's payload", goType(model.ArtifactVersionEventPayload{})},
		"main.servedIssueEventPayload":      {servedIssueEventPayload{}, "issue.created's, issue.updated's and issue.closed's payload", goType(model.IssueEventPayload{})},
		"main.servedIssueClaimEventPayload": {servedIssueClaimEventPayload{}, "issue.claimed's and issue.released's payload", goType(model.IssueClaimEventPayload{})},
		"main.servedCommentEventPayload":    {servedCommentEventPayload{}, "a comment.* event's payload", goType(model.CommentEventPayload{})},
		"main.servedAskEventPayload":        {servedAskEventPayload{}, "an ask.* event's payload", goType(model.AskEventPayload{})},
		"main.servedIssue":                  {servedIssue{}, "an issue (POST /api/v1/issues, GET /api/v1/issues/{key})", goType(model.Issue{})},
		"main.listedRow": {listedRow{}, "a row of a list that the replay's fetch reads to its end",
			rows("GET /api/v2/issues", "GET /api/v2/issues/{key}/artifacts", "GET /api/v2/artifacts/{id}/versions")},
		"main.servedArtifact": {servedArtifact{}, "a row of GET /api/v2/issues/{key}/artifacts, given its GET /api/v2/artifacts/{id}/versions",
			func(t *testing.T) shape {
				row := shape{"versions": rows("GET /api/v2/artifacts/{id}/versions")(t)}
				merge(row, rows("GET /api/v2/issues/{key}/artifacts")(t))
				return row
			}},
		"main.servedVersion":         {servedVersion{}, "a row of GET /api/v2/artifacts/{id}/versions", rows("GET /api/v2/artifacts/{id}/versions")},
		"main.servedDocument":        {servedDocument{}, "GET /api/v2/artifacts/{id}?include=blocks", answer("GET /api/v2/artifacts/{id}")},
		"main.refDocumentRow":        {refDocumentRow{}, "a row of GET /api/v2/issues/{key}/artifacts", rows("GET /api/v2/issues/{key}/artifacts")},
		"main.refMemberRow":          {refMemberRow{}, "a row of GET /api/v2/issues/{key}/references", rows("GET /api/v2/issues/{key}/references")},
		"main.servedArtifactBlock":   {servedArtifactBlock{}, "a block of GET /api/v1/artifacts/{id}/blocks", goType(model.ArtifactBlock{})},
		"main.servedDashboardBuilds": {servedDashboardBuilds{}, "GET /api/v1/dashboard/builds", answer("GET /api/v1/dashboard/builds")},
		"main.servedAsk":             {servedAsk{}, "an ask", goType(model.Ask{})},
		"main.servedSubscriber":      {servedSubscriber{}, "a row of a document's or an issue's subscribers", goType(conversationkit.Subscriber{})},
		"main.stubEmbedRequest":      {stubEmbedRequest{}, "the body Dispatch's Azure client sends (Azure's embeddings request)", goType(embed.AzureEmbedRequestForTest{})},
	}
}

// Every decode of the replay, and of the harness's other readers of Dispatch, of an answer, an
// event payload or a frame is into a type of the server, or into a record of the load test that
// reads only fields the server's shape carries: wirecheck finds each value decoded where the
// replay reads Dispatch, also where a function returns what a transport call answered it, as
// replaySeeder.write returns POST /api/v1/issues's answer to createIssue, and each record's fields
// are held to the server's answer (the OpenAPI document the server renders), the server's type or
// the keys its payload builder writes. A decode into a type the list does not name, or a record
// field the server does not carry, fails by name. wirecheck sees a list's rows only as the type
// parameter of the function that reads them, so each type that a call gives to readList, fetchList
// or decodeList is read from the source and held to the same list. The replay reads the id of what
// it creates by a path of names, and the server's answers to its creates carry each path that
// replay_plan.go gives.
func TestTheReplayDecodesOnlyFieldsOfTheServersShapes(t *testing.T) {
	t.Parallel()
	records := decodeRecords()
	seen := map[string]bool{}
	decodedIn := map[string]bool{}
	for _, f := range wirecheck.Check(t, "..", []string{"./loadtest"}, "github.com/sjawhar/envoy/internal/dispatch/model", replayTransport) {
		decode := f.Call == "encoding/json.Unmarshal" || f.Call == "(*encoding/json.Decoder).Decode" ||
			f.Call == "github.com/sjawhar/envoy/loadtest.decodePayload" || f.Call == "github.com/sjawhar/envoy/loadtest.getJSON"
		if !decode || !replayDecoderFile(f.Pos.Filename) {
			continue
		}
		t.Logf("%s decodes into %s", f.Pos, f.Type)
		decodedIn[filepath.Base(f.Pos.Filename)+": "+f.Type] = true
		pkg, _, _ := strings.Cut(f.Type, ".")
		typ := strings.ReplaceAll(f.Type, "jsontext.Value", "json.RawMessage")
		switch {
		case slices.Contains(serverPackages, pkg):
		case typ == "json.RawMessage" && filepath.Base(f.Pos.Filename) == "replay_fetch.go":
		case records[f.Type].value != nil:
			seen[f.Type] = true
		case typ == "map[string]json.RawMessage" && filepath.Base(f.Pos.Filename) == "replay_plan.go":
			payload := goShape(reflect.TypeOf(model.IssueEventPayload{}), map[reflect.Type]bool{})
			for _, field := range replayPatchFields {
				if _, ok := payload[field]; !ok {
					t.Errorf("%s: the issue.updated snapshot is read for %s, which model.IssueEventPayload does not carry", f.Pos, field)
				}
			}
		case typ == "map[string]json.RawMessage" && filepath.Base(f.Pos.Filename) == "rooms.go":
		case (typ == "map[string]json.RawMessage" || typ == "string") && filepath.Base(f.Pos.Filename) == "replay_run.go":
		case f.Type == "main.listPage[T]" && filepath.Base(f.Pos.Filename) == "listread.go":
		case f.Type == "main.proxyStats":
		default:
			t.Errorf("%s: %s decodes into %s, which is no type of the server and no record of decodeRecords", f.Pos, f.Call, f.Type)
		}
	}
	fset := token.NewFileSet()
	files, err := gosource.ParseDir(fset, ".", gosource.BuildSelected)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range listRowTypes(fset, files) {
		t.Logf("%s reads rows of %s", row.pos, row.typ)
		pkg, _, qualified := strings.Cut(row.typ, ".")
		switch {
		case row.typ == "json.RawMessage":
		case qualified && slices.Contains(serverPackages, pkg):
		case records["main."+row.typ].value != nil:
			seen["main."+row.typ] = true
		default:
			t.Errorf("%s: a list's rows are read as %s, which is no type of the server and no record of decodeRecords", row.pos, row.typ)
		}
	}
	made := openAPIAnswers(t, "POST /api/v2/issues", "POST /api/v2/issues/{key}/comments", "POST /api/v2/issues/{key}/asks",
		"POST /api/v2/issues/{key}/messages", "POST /api/v2/issues/{key}/artifacts")
	produced := producedFields(fset, files)
	if len(produced) == 0 {
		t.Error("replay_plan.go names no Field, so the paths that the replay reads from its creates' answers go unchecked")
	}
	for _, path := range produced {
		if !answerCarries(made, path) {
			t.Errorf("the replay reads %s from the answer of a create, which no create's answer carries", path)
		}
	}
	for name, r := range records {
		if !seen[name] {
			t.Errorf("decodeRecords names %s, which no decoder of the replay decodes into", name)
		}
		server := r.server(t)
		for _, miss := range readsBeyond(reflect.TypeOf(r.value), server, "") {
			t.Errorf("%s (%s) reads %s, which the server's shape does not carry", name, r.what, miss)
		}
	}
	if !decodedIn["replay_seed.go: main.servedIssue"] {
		t.Error("wirecheck finds no decode into main.servedIssue in replay_seed.go: the answer of POST /api/v1/issues that replaySeeder.write returns to createIssue goes unchecked")
	}
}

type listRowType struct {
	pos token.Position
	typ string
}

func listRowTypes(fset *token.FileSet, files []*ast.File) []listRowType {
	var found []listRowType
	for _, file := range files {
		if !replayDecoderFile(fset.Position(file.Package).Filename) {
			continue
		}
		ast.Inspect(file, func(node ast.Node) bool {
			index, ok := node.(*ast.IndexExpr)
			if !ok {
				return true
			}
			reader, ok := index.X.(*ast.Ident)
			if !ok || !slices.Contains([]string{"readList", "fetchList", "decodeList"}, reader.Name) {
				return true
			}
			if typ := types.ExprString(index.Index); typ != "T" {
				found = append(found, listRowType{fset.Position(index.Pos()), typ})
			}
			return true
		})
	}
	return found
}

func producedFields(fset *token.FileSet, files []*ast.File) []string {
	var paths []string
	for _, file := range files {
		if filepath.Base(fset.Position(file.Package).Filename) != "replay_plan.go" {
			continue
		}
		ast.Inspect(file, func(node ast.Node) bool {
			pair, ok := node.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			key, isName := pair.Key.(*ast.Ident)
			value, isLiteral := pair.Value.(*ast.BasicLit)
			if !isName || key.Name != "Field" || !isLiteral || value.Kind != token.STRING {
				return true
			}
			if path, err := strconv.Unquote(value.Value); err == nil {
				paths = append(paths, path)
			}
			return true
		})
	}
	return paths
}

func answerCarries(answer shape, path string) bool {
	for name := range strings.SplitSeq(path, ".") {
		field, ok := answer[name]
		if !ok {
			return false
		}
		answer = field
	}
	return true
}

func TestReadsBeyondNamesAFieldTheServerDoesNotCarry(t *testing.T) {
	t.Parallel()
	type reply struct {
		ID     string `json:"id"`
		Thread string `json:"thread_root_id"`
	}
	type record struct {
		Reply  *reply        `json:"reply"`
		Anchor *model.Anchor `json:"anchor"`
	}
	server := shape{"reply": goShape(reflect.TypeOf(model.Comment{}), map[reflect.Type]bool{}), "anchor": nil}
	if got := readsBeyond(reflect.TypeOf(record{}), server, ""); !slices.Equal(got, []string{"reply.thread_root_id"}) {
		t.Errorf("readsBeyond = %v, want [reply.thread_root_id]", got)
	}
	payload := goShape(reflect.TypeOf(model.CommentEventPayload{}), map[reflect.Type]bool{})
	if got := readsBeyond(reflect.TypeOf(reply{}), payload, ""); len(got) != 0 {
		t.Errorf("a comment.* payload carries thread_root_id, and readsBeyond names %v", got)
	}
}

func readsBeyond(t reflect.Type, server shape, path string) []string {
	t = derefType(t)
	if t.Kind() != reflect.Struct {
		return nil
	}
	var misses []string
	for _, f := range structJSONFields(t) {
		at := path + f.name
		sub, ok := server[f.name]
		if !ok {
			misses = append(misses, at)
			continue
		}
		if ft := derefType(f.typ); ft.Kind() == reflect.Struct && !fromServer(ft) {
			misses = append(misses, readsBeyond(ft, sub, at+".")...)
		}
	}
	return misses
}

type jsonField struct {
	name string
	typ  reflect.Type
}

func structJSONFields(t reflect.Type) []jsonField {
	var out []jsonField
	names := map[string]bool{}
	for level := []reflect.Type{t}; len(level) > 0; {
		var deeper []reflect.Type
		for _, s := range level {
			for i := range s.NumField() {
				f := s.Field(i)
				tag := f.Tag.Get("json")
				if tag == "-" || (!f.IsExported() && !f.Anonymous) {
					continue
				}
				name, _, _ := strings.Cut(tag, ",")
				if f.Anonymous && name == "" && derefType(f.Type).Kind() == reflect.Struct {
					deeper = append(deeper, derefType(f.Type))
					continue
				}
				if name == "" {
					name = f.Name
				}
				if !names[name] {
					names[name] = true
					out = append(out, jsonField{name: name, typ: f.Type})
				}
			}
		}
		level = deeper
	}
	return out
}

func derefType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	return t
}

func fromServer(t reflect.Type) bool {
	return strings.HasPrefix(t.PkgPath(), "github.com/sjawhar/envoy/internal/") ||
		strings.HasPrefix(t.PkgPath(), "github.com/sjawhar/envoy/dispatchwire/")
}

func goShape(t reflect.Type, visiting map[reflect.Type]bool) shape {
	t = derefType(t)
	if t.Kind() != reflect.Struct || visiting[t] {
		return nil
	}
	visiting[t] = true
	defer delete(visiting, t)
	out := shape{}
	for _, f := range structJSONFields(t) {
		out[f.name] = goShape(f.typ, visiting)
	}
	return out
}

var renderOpenAPIOnce = sync.OnceValues(dispatchapi.RenderOpenAPI)

func openAPIAnswers(t *testing.T, routes ...string) shape {
	t.Helper()
	files, err := renderOpenAPIOnce()
	if err != nil {
		t.Fatalf("render the OpenAPI documents: %v", err)
	}
	docs := map[int]map[string]any{}
	for _, f := range files {
		if f.Version != 1 && f.Version != 2 {
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal(f.Bytes, &doc); err != nil {
			t.Fatal(err)
		}
		docs[f.Version] = doc
	}
	out := shape{}
	for _, route := range routes {
		method, pattern, _ := strings.Cut(route, " ")
		doc := docs[1]
		if strings.HasPrefix(pattern, "/api/v2/") {
			doc = docs[2]
		}
		op, _ := dig(doc, "paths", pattern, strings.ToLower(method)).(map[string]any)
		if op == nil {
			t.Fatalf("the OpenAPI document has no %s", route)
		}
		responses, _ := op["responses"].(map[string]any)
		found := false
		for status, r := range responses {
			if !strings.HasPrefix(status, "2") {
				continue
			}
			if schema := dig(r, "content", "application/json", "schema"); schema != nil {
				merge(out, schemaShape(doc, schema, 0))
				found = true
			}
		}
		if !found {
			t.Fatalf("the OpenAPI document gives %s no JSON answer", route)
		}
	}
	return out
}

func schemaShape(doc map[string]any, schema any, depth int) shape {
	s, _ := schema.(map[string]any)
	if s == nil || depth > 12 {
		return nil
	}
	if ref, ok := s["$ref"].(string); ok {
		return schemaShape(doc, dig(doc, strings.Split(strings.TrimPrefix(ref, "#/"), "/")...), depth+1)
	}
	if items, ok := s["items"]; ok {
		return schemaShape(doc, items, depth+1)
	}
	var out shape
	for _, union := range []string{"allOf", "oneOf", "anyOf"} {
		parts, _ := s[union].([]any)
		for _, part := range parts {
			if sub := schemaShape(doc, part, depth+1); sub != nil {
				if out == nil {
					out = shape{}
				}
				merge(out, sub)
			}
		}
	}
	props, _ := s["properties"].(map[string]any)
	for name, p := range props {
		if out == nil {
			out = shape{}
		}
		out[name] = schemaShape(doc, p, depth+1)
	}
	return out
}

func merge(into, from shape) {
	for k, v := range from {
		if cur, ok := into[k]; ok && cur != nil && v != nil {
			merge(cur, v)
			continue
		}
		if into[k] == nil {
			into[k] = v
		}
	}
}

func dig(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}
