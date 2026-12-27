package main

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	"(*github.com/sjawhar/envoy/loadtest.replayFetcher).cachedOrUnavailable",
	"github.com/sjawhar/envoy/loadtest.decodePayload",
	"(*github.com/sjawhar/envoy/loadtest.liveFrames).frame",
	"github.com/sjawhar/envoy/loadtest.envelopeEvent",
	"(*github.com/sjawhar/envoy/loadtest.replayRun).send",
	"github.com/sjawhar/envoy/loadtest.getJSON",
}

func replayDecoderFile(name string) bool {
	base := filepath.Base(name)
	return strings.HasPrefix(base, "replay_") && !strings.HasSuffix(base, "_test.go") ||
		slices.Contains([]string{"refs.go", "rooms.go", "live.go", "stubembed.go", "sessions.go"}, base)
}

var serverPackages = []string{"model", "api", "docs", "contracts", "embed", "listenerwire", "live"}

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
	goType := func(v any) func(*testing.T) shape {
		return func(*testing.T) shape { return goShape(reflect.TypeOf(v), map[reflect.Type]bool{}) }
	}
	return map[string]decodeRecord{
		"main.replayEvent":   {replayEvent{}, "a served event (GET /api/v1/issues/{key}/events, window.jsonl)", goType(model.Event{})},
		"main.framedEvent":   {framedEvent{}, "the event of a live socket's frame or of a bus envelope", goType(model.Event{})},
		"main.versionText":   {versionText{}, "GET /api/v1/artifacts/{id}/versions/{number}", answer("GET /api/v1/artifacts/{id}/versions/{number}")},
		"main.documentText":  {documentText{}, "GET /api/v1/artifacts/{id}/text", answer("GET /api/v1/artifacts/{id}/text")},
		"main.askReadAnswer": {askReadAnswer{}, "GET /api/v1/asks/{id}", answer("GET /api/v1/asks/{id}")},
		"main.observedAnswer": {observedAnswer{}, "the reads and writes an action observes",
			answer("GET /api/v1/issues/{key}", "GET /api/v1/artifacts/{id}/text", "GET /api/v1/asks/{id}", "POST /api/v1/issues/{key}/asks")},
		"main.createdAnswer": {createdAnswer{}, "the answers of the writes that create an object",
			answer("POST /api/v1/issues/{key}/comments", "POST /api/v1/issues/{key}/messages", "POST /api/v1/issues/{key}/asks",
				"POST /api/v1/issues/{key}/artifacts", "POST /api/v1/artifacts/{id}/approval-requests", "POST /api/v1/issues")},
		"main.artifactCreatedPayload": {artifactCreatedPayload{}, "artifact.created's payload", func(*testing.T) shape {
			payload := mapShape(docs.ArtifactCreatedEventPayload(model.Artifact{}, model.ReferenceChanges{}))
			payload["artifact"] = goShape(reflect.TypeOf(model.Artifact{}), map[reflect.Type]bool{})
			return payload
		}},
		"main.artifactVersionPayload": {artifactVersionPayload{}, "artifact.version's payload", func(*testing.T) shape {
			diff := "diff"
			payload := mapShape(docs.ArtifactVersionEventPayload("id", "name", model.Version{}, &diff, model.ReferenceChanges{}))
			payload["version"] = goShape(reflect.TypeOf(model.Version{}), map[reflect.Type]bool{})
			return payload
		}},
		"main.servedIssueEventPayload":      {servedIssueEventPayload{}, "issue.created's, issue.updated's and issue.closed's payload", goType(model.IssueEventPayload{})},
		"main.servedIssueClaimEventPayload": {servedIssueClaimEventPayload{}, "issue.claimed's and issue.released's payload", goType(model.IssueClaimEventPayload{})},
		"main.servedCommentEventPayload":    {servedCommentEventPayload{}, "a comment.* event's payload", goType(model.CommentEventPayload{})},
		"main.servedAskEventPayload":        {servedAskEventPayload{}, "an ask.* event's payload", goType(model.AskEventPayload{})},
		"main.refsAnswer":                   {refsAnswer{}, "GET /api/v1/issues/{key}/references", goType(model.IssueReferences{})},
		"main.servedIssue":                  {servedIssue{}, "an issue (POST /api/v1/issues, GET /api/v1/issues/{key})", goType(model.Issue{})},
		"main.servedIssueSummary":           {servedIssueSummary{}, "a row of GET /api/v1/issues", goType(displaymodel.IssueSummary{})},
		"main.servedArtifact":               {servedArtifact{}, "a row of an issue's artifact listing", goType(model.Artifact{})},
		"main.servedArtifactBlock":          {servedArtifactBlock{}, "a block of GET /api/v1/artifacts/{id}/blocks", goType(model.ArtifactBlock{})},
		"main.servedAsk":                    {servedAsk{}, "an ask", goType(model.Ask{})},
		"main.stubEmbedRequest":             {stubEmbedRequest{}, "the body Dispatch's Azure client sends (Azure's embeddings request)", goType(embed.AzureEmbedRequest{})},
		"main.servedDashboardBuilds":        {servedDashboardBuilds{}, "GET /api/v1/dashboard/builds", answer("GET /api/v1/dashboard/builds")},
	}
}

// Every decode of the replay, and of the harness's other readers of Dispatch, of an answer, an
// event payload or a frame is into a type of the server, or into a record of the load test that
// reads only fields the server's shape carries: wirecheck finds each value decoded where the
// replay reads Dispatch, also where a function returns what a transport call answered it, as
// replaySeeder.write returns POST /api/v1/issues's answer to createIssue, and each record's fields
// are held to the server's answer (the OpenAPI document the server renders), the server's type or
// the keys its payload builder writes. A decode into a type the list does not name, or a record
// field the server does not carry, fails by name.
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
		case f.Type == "main.proxyStats":
		default:
			t.Errorf("%s: %s decodes into %s, which is no type of the server and no record of decodeRecords", f.Pos, f.Call, f.Type)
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

// The field check names a field a record reads that the server's shape does not carry, at its
// path, as F-dispatch-server-444 found: a comment answer read for a payload's thread_root_id.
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
	for _, f := range jsonFields(t) {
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

func jsonFields(t reflect.Type) []jsonField {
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
	for _, f := range jsonFields(t) {
		out[f.name] = goShape(f.typ, visiting)
	}
	return out
}

func mapShape(m map[string]any) shape {
	out := shape{}
	for k := range m {
		out[k] = nil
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
	var doc map[string]any
	for _, f := range files {
		if f.Version == 1 {
			if err := json.Unmarshal(f.Bytes, &doc); err != nil {
				t.Fatal(err)
			}
		}
	}
	out := shape{}
	for _, route := range routes {
		method, pattern, _ := strings.Cut(route, " ")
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
