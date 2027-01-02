import subprocess
P = 'packages/envoy/internal/dispatch/'
ROUTING = '\t"github.com/sjawhar/envoy/internal/dispatch/platform/routing"\n'

def sub(*pairs):
    def edit(text):
        for old, new, *count in pairs:
            want = count[0] if count else 1
            assert text.count(old) == want, (old, text.count(old))
            text = text.replace(old, new)
        return text
    return edit

OPS = '''// Package routeindex declares the two reads that say what the API is: the index of its routes and its
// OpenAPI document.
package routeindex

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("route-index", routing.Policy{})

// Docs is the skill that guides an agent through the routes.
const Docs = "skill://using-dispatch"

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Description: "This index: every /api/v2 route, sorted by path then method; every route is on one page unless the request names a limit (any of 1 or more) or an offset." +
			" The response uses the list envelope. Its docs member names the skill that guides an agent through the routes, " + Docs + ".",
	},
	Policy: routing.Policy{
		Resource: "routes",
		Kind:     routing.KindCollection,
		Versions: routing.OnlyV2,
		Caller:   routing.Caller{Kind: routing.CallerNone},
		Sight:    routing.SightDeployment,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		List:     routing.ListBounds{Whole: true},
		Refusals: []apicode.Refusal{
			{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit},
			{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset},
		},
	},
})

var Document = routing.Declare(Operations, routing.Operation[struct{}, DocumentAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/openapi",
@DESCRIPTION@
	},
	Policy: routing.Policy{
		Resource:            "openapi",
		Kind:                routing.KindBytes,
		Versions:            routing.OnlyV2,
		Caller:              routing.Caller{Kind: routing.CallerNone},
		CallerIntrospection: true,
		Sight:               routing.SightDeployment,
		Read:                routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	},
	Answers: routing.AnswerForm{
		Opaque:             "the pre-rendered OpenAPI document is written as JSON bytes",
		OpaqueContentTypes: []string{"application/json"},
		Also:               []routing.StatusBody{{Status: http.StatusNotModified}},
	},
})

type ListInput struct {
	Limit  int `query:"limit" minimum:"1"`
	Offset int `query:"offset" minimum:"0" default:"0"`
}

type ListAnswer struct{ Body RouteIndexV2 }

type RouteIndexV2 struct {
	Docs                                         string `json:"docs"`
	dispatchwire.Page[routing.RouteIndexV2Entry] `dispatch:"private"`
}

// DocumentAnswer is the document in the coding that the request takes, or a 304 with no body.
type DocumentAnswer struct {
	Status          int
	ContentType     string `header:"Content-Type" hidden:"true"`
	ContentEncoding string `header:"Content-Encoding" hidden:"true"`
	ETag            string `header:"ETag" hidden:"true"`
	CacheControl    string `header:"Cache-Control" hidden:"true"`
	Body            []byte
}
'''

OPS_BUILD = '''load("//bazel/go:defs.bzl", "go_library")

go_library(
    name = "routeindex",
    srcs = ["routeindex.go"],
    importpath = "github.com/sjawhar/envoy/dispatchops/routeindex",
    visibility = ["//packages/envoy:__subpackages__"],
    deps = [
        "//packages/envoy/dispatchwire",
        "//packages/envoy/internal/dispatch/api/apicode",
        "//packages/envoy/internal/dispatch/platform/routing",
        "@com_github_danielgtaylor_huma_v2//:huma",
    ],
)
'''

ENTRY = '''
type RouteIndexV2Entry struct {
	Method       string              `json:"method"`
	Path         string              `json:"path"`
	Auth         string              `json:"auth"`
	Scopes       []string            `json:"scopes"`
	Description  string              `json:"description"`
	Resource     string              `json:"resource"`
	Kind         string              `json:"kind"`
	Key          string              `json:"key"`
	TimeFields   []string            `json:"time_fields"`
	Position     *RouteIndexPosition `json:"position"`
	List         *RouteIndexList     `json:"list"`
	CrossProject bool                `json:"cross_project"`
}

type RouteIndexList struct {
	DefaultLimit *int `json:"default_limit"`
	MaxLimit     *int `json:"max_limit"`
	MinLimit     int  `json:"min_limit"`
}
'''

HANDLERS = '''package api

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/routeindex"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RouteIndexOperations binds the reads of what the API is to handlers that answer for the server of
// served.
func RouteIndexOperations(served func() *Background) []routing.Binding {
	list := func(_ context.Context, in *routeindex.ListInput) (*routeindex.ListAnswer, error) {
		page := routing.PageQuery{Limit: in.Limit, Offset: in.Offset}
		return &routeindex.ListAnswer{Body: routeIndexV2Body(served().Server.RouteIndexV2, page)}, nil
	}
	document := func(ctx context.Context, _ *struct{}) (*routeindex.DocumentAnswer, error) {
		request, _ := routing.RequestOf(ctx)
		return served().OpenAPI.answer(ctx, request.Headers)
	}
	return []routing.Binding{
		routing.Bind(routeindex.List, list, routing.Hooks{}),
		routing.Bind(routeindex.Document, document, routing.Hooks{}),
	}
}

func routeIndexV2Body(entries []routing.RouteIndexV2Entry, page routing.PageQuery) routeindex.RouteIndexV2 {
	return routeindex.RouteIndexV2{Docs: routeindex.Docs, Page: routing.PageOf(entries, page)}
}
'''

MODULE = '''package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func routeIndex(core.Deps) Built {
	var served *api.Background
	return Built{
		Operations: api.RouteIndexOperations(func() *api.Background { return served }),
		Background: func(background *api.Background) { served = background },
	}
}
'''

TEST = '''//go:build testhooks

package app_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/routeindex"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheIndexAndTheDocumentAreReadWithTheirOwnTypes calls the two reads on a composed server, each
// with the input and the output that its operation declares.
func TestTheIndexAndTheDocumentAreReadWithTheirOwnTypes(t *testing.T) {
	t.Parallel()
	client, address := calledAs(t, "alice", apptest.New(t, apptest.WithDatabase(storetest.Open(t))).Mux)
	whole, err := apptest.Call(t.Context(), routeindex.List, client, address, routeindex.ListInput{})
	if err != nil || whole.Status != http.StatusOK {
		t.Fatalf("the index answered %d, %v, want 200", whole.Status, err)
	}
	index := whole.Output.Body
	if index.Docs != routeindex.Docs || index.Total == 0 || len(index.Items) != index.Total || index.Limit != index.Total {
		t.Errorf("the index answers %d routes of %d at the limit %d and the guide %q, want each route on one page", len(index.Items), index.Total, index.Limit, index.Docs)
	}
	page, err := apptest.Call(t.Context(), routeindex.List, client, address, routeindex.ListInput{Limit: 2, Offset: 1})
	if err != nil || len(page.Output.Body.Items) != 2 || page.Output.Body.Items[0].Path != index.Items[1].Path || page.Output.Body.Total != index.Total {
		t.Errorf("the index at the limit 2 and the offset 1 answers %+v, %v, want the second route and the third", page.Output.Body, err)
	}
	document, err := apptest.Call(t.Context(), routeindex.Document, client, address, struct{}{})
	if err != nil || document.Status != http.StatusOK || !json.Valid(document.Output.Body) || document.Output.ETag == "" {
		t.Errorf("the document answers %d with the tag %q, %v, want 200, a JSON body and a tag", document.Status, document.Output.ETag, err)
	}
}
'''

FRAGMENT = '''kind: Changed
body: |-
  `GET /api/v2` and `GET /api/v2/openapi` are served from one declaration each, which the server, its published document and a Go client all read. The answers, the refusals and the headers stay as they were.
time: 2027-01-02T05:00:00.000000000Z
custom:
  Issue: INFRA-10462
'''

def description():
    import subprocess
    text = subprocess.run(['git', '-C', '/legion/scratch/tmp/i10462/clone1', 'show', 'b1c73734380d:' + P + 'api/route_api_v2_openapi+get.go'], capture_output=True, text=True, check=True).stdout
    return text[text.index('\t\tDescription: '):text.index('\t\tHandler: func')].rstrip('\n')

def served_document(text):
    start = text.index('func (s *server) getOpenAPIV2(')
    end = text.index('func (s *server) getOpenAPIInternal(')
    text = text[:start] + text[end:]
    start = text.index('func (s *server) getOpenAPIInternal(')
    end = text.index('func (s *server) prepareOpenAPI(')
    text = text[:start] + '''func (s *server) getOpenAPIInternal(w http.ResponseWriter, r *http.Request) {
	answer, err := s.openAPIInternal.answer(r.Context(), r.Header)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for name, value := range map[string]string{
		"Cache-Control": answer.CacheControl, "ETag": answer.ETag,
		"Content-Type": answer.ContentType, "Content-Encoding": answer.ContentEncoding,
	} {
		if value != "" {
			w.Header().Set(name, value)
		}
	}
	w.WriteHeader(answer.Status)
	_, _ = w.Write(answer.Body)
}

''' + text[end:]
    start = text.index('func (s *server) answerOpenAPI(')
    text = text[:start] + '''func (document *ServedOpenAPI) answer(ctx context.Context, headers http.Header) (*routeindex.DocumentAnswer, error) {
	if err := document.load(); err != nil {
		return nil, err
	}
	representation, encoding := &document.plain, ""
	if core.AcceptsEncoding(headers.Get("Accept-Encoding"), core.CompressedEncoding) {
		representation, encoding = &document.gzip, core.CompressedEncoding
	}
	answer := &routeindex.DocumentAnswer{Status: http.StatusNotModified, CacheControl: "max-age=300", ETag: representation.tag}
	if requestkit.CallerAllowsNotModified(ctx, headers) && core.IfNoneMatchMatches(headers.Values("If-None-Match"), representation.tag) {
		return answer, nil
	}
	answer.Status, answer.ContentType, answer.ContentEncoding, answer.Body = http.StatusOK, "application/json", encoding, representation.body
	return answer, nil
}
'''
    return sub(('\t"compress/gzip"\n', '\t"compress/gzip"\n\t"context"\n'),
               ('\t"github.com/sjawhar/envoy/internal/dispatch/api/core"\n', '\t"github.com/sjawhar/envoy/dispatchops/routeindex"\n\t"github.com/sjawhar/envoy/internal/dispatch/api/core"\n'))(text)

def v2_index(text):
    start = text.index('type RouteIndexV2Query struct'); end = text.index('func RouteIndexV2Entries(')
    text = text[:start] + text[end:]
    text = text[:text.index('const RouteIndexV2Docs')].rstrip() + '\n'
    return sub(('core.RouteIndexV2Entry', 'routing.RouteIndexV2Entry', 4), ('\t"net/http"\n', ''))(text)

def core_index(text):
    start = text.index('type RouteIndexV2Entry struct'); end = text.index('func RouteIndexPositionOf(')
    return sub(('*RouteIndexList {\n', '*routing.RouteIndexList {\n'), ('&RouteIndexList{', '&routing.RouteIndexList{'))(text[:start] + text[end:])

def sets(text):
    return sub(
        ('import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"\n', 'import (\n\t"github.com/sjawhar/envoy/dispatchops/routeindex"\n\t"github.com/sjawhar/envoy/internal/dispatch/platform/routing"\n)\n'),
        ('{ return nil }', '{ return []*routing.Set{routeindex.Operations} }'))(text)

def gofmt(text):
    r = subprocess.run(['gofmt'], input=text, capture_output=True, text=True)
    assert r.returncode == 0, r.stderr
    return r.stdout

def formatted(edit):
    return lambda text: gofmt(edit(text))

def caller_header(text):
    return sub(('import (\n\t"net/http"\n', 'import (\n\t"context"\n\t"net/http"\n'),
        ('func CallerAllowsNotModified(r *http.Request) bool {', 'func CallerAllowsNotModified(ctx context.Context, headers http.Header) bool {'),
        ('r.Header.Get(', 'headers.Get(', 4), ('core.HeldCallerOf(r.Context())', 'core.HeldCallerOf(ctx)'))(text)

D = '        "//packages/envoy/internal/dispatch/'
def app_build(text):
    at = text.index('name = "app_test"')
    library, test = text[:at], text[at:]
    library = sub(('        "openapi.go",\n', '        "openapi.go",\n        "route_index.go",\n'))(library)
    test = sub(('        "refused_key_test.go",\n', '        "refused_key_test.go",\n        "route_index_test.go",\n'),
               ('        ":app",\n', '        ":app",\n        "//packages/envoy/dispatchops/routeindex",\n'))(test)
    return library + test

def routing_import(text):
    if ROUTING in text: return text
    lines = text.split('\n')
    mine = ROUTING.rstrip('\n')
    last = max(i for i, l in enumerate(lines) if l.startswith('\t"github.com/sjawhar/envoy/') and l < mine)
    return '\n'.join(lines[:last + 1] + [mine] + lines[last + 1:])

def tests(text):
    text = text.replace('core.RouteIndexV2EntryForTest', 'routing.RouteIndexV2Entry').replace('requestkit.RouteIndexV2ForTest', 'routeindex.RouteIndexV2')
    text = text.replace('requestkit.RouteIndexV2PageForTest(&paged)', 'paged.Page').replace('core.RouteIndexV2Entry{}', 'routing.RouteIndexV2Entry{}')
    if 'routeindex.' in text:
        first = text.index('\t"github.com/sjawhar/envoy/')
        text = text[:first] + '\t"github.com/sjawhar/envoy/dispatchops/routeindex"\n' + text[first:]
    for used, line in (('requestkit.', '\t"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"\n'), ('core.', '\t"github.com/sjawhar/envoy/internal/dispatch/api/core"\n')):
        import re
        if not re.search(r'(?<![\w"/])' + re.escape(used), text): text = text.replace(line, '')
    return gofmt(routing_import(text))

def policy(text):
    anchor = 'type RouteIndexPosition struct {\n\tField string `json:"field"`\n\tType  string `json:"type"`\n}\n'
    return sub((anchor, anchor + ENTRY))(text)

def state(text):
    return gofmt(sub(('import "net/http"\n', 'import (\n\t"net/http"\n\n' + ROUTING + ')\n'), ('[]RouteIndexV2Entry ', '[]routing.RouteIndexV2Entry '),
        ('\tOpenAPIV2Handler http.HandlerFunc `json:"-" dispatch:"private"`\n', ''))(text))

def documents_build(text):
    line = '        "//packages/envoy/dispatchops/routeindex",\n'
    return sub(('        "//packages/envoy/dispatchwire",\n', line + '        "//packages/envoy/dispatchwire",\n'))(text)

def tests_build(text):
    at = text.index('name = "routes_test"')
    import re
    first = re.search(r'    deps = \[\n', text[at:]).end() + at
    rows = re.match(r'(        ":[^\n]*\n)*', text[first:]).end() + first
    rest = text[rows:].split('\n')
    mine = '        "//packages/envoy/dispatchops/routeindex",'
    index = next(i for i, l in enumerate(rest) if l > mine or l.startswith('        "@') or l == '    ],')
    return text[:rows] + '\n'.join(rest[:index] + [mine] + rest[index:])

def architecture(text):
    line = '  - packages/envoy/dispatchops/routeindex\n'
    at = text.index('paths:\n') + len('paths:\n')
    return text[:at] + line + text[at:]

def left_row(text):
    return sub(('const left = "GET /api/v2"\n', 'const left = "GET /api/internal/openapi"\n'))(text)

EDIT = {
    'packages/envoy/dispatchops/routeindex/routeindex.go': lambda _: gofmt(OPS.replace('@DESCRIPTION@', description())),
    'packages/envoy/dispatchops/routeindex/BUILD.bazel': lambda _: OPS_BUILD,
    P + 'platform/routing/policy.go': policy,
    P + 'api/core/v2_index.go': core_index,
    P + 'api/core/server_routes_state.go': state,
    P + 'api/core/bridge_routes_testhooks.go': sub(('type RouteIndexV2EntryForTest = RouteIndexV2Entry\n\n', '')),
    P + 'api/core/requestkit/v2_index.go': v2_index,
    P + 'api/core/requestkit/bridge_routes_testhooks.go': sub(('type RouteIndexV2ForTest = RouteIndexV2\n\n', ''),
        ('func RouteIndexV2PageForTest(v *RouteIndexV2) core.Page[core.RouteIndexV2Entry] { return v.Page }\n\n', ''),
        ('import (\n\t"io"\n\n\t"github.com/sjawhar/envoy/internal/dispatch/api/core"\n)\n', 'import "io"\n')),
    P + 'api/core/requestkit/caller_header.go': caller_header,
    P + 'api/core/requestkit/conditional_reads.go': sub(('CallerAllowsNotModified(r)', 'CallerAllowsNotModified(r.Context(), r.Header)')),
    P + 'api/openapi_serve.go': formatted(served_document),
    P + 'api/route_index_operations.go': lambda _: gofmt(HANDLERS),
    P + 'api/server.go': formatted(sub(
        ('s.OpenAPIV2Handler, s.OpenAPIInternalHandler = s.getOpenAPIV2, s.getOpenAPIInternal', 's.OpenAPIInternalHandler = s.getOpenAPIInternal'),
        ('\t\tPrepareOpenAPI:            s.prepareOpenAPI,\n', '\t\tPrepareOpenAPI:            s.prepareOpenAPI,\n\t\tOpenAPI:                   &s.openAPI,\n'),
        ('\tPrepareOpenAPI func() error\n', '\tPrepareOpenAPI func() error\n\t// OpenAPI is the document of /api/v2, which GET /api/v2/openapi answers.\n\tOpenAPI *ServedOpenAPI\n'))),
    P + 'api/module_routes.go': sub(('requestkit.RouteIndexV2Body(', 'routeIndexV2Body(')),
    P + 'api/openapi.go': sub(('*core.RouteIndexList', '*routing.RouteIndexList')),
    P + 'api/bridge_shared_testhooks.go': lambda text: routing_import(sub(('[]core.RouteIndexV2Entry', '[]routing.RouteIndexV2Entry'))(text)),
    P + 'api/BUILD.bazel': documents_build,
    P + 'api/usecases/route_api_v2+get.go': lambda _: None,
    P + 'api/usecases/BUILD.bazel': sub(('        "route_api_v2+get.go",\n', '')),
    P + 'api/route_api_v2_openapi+get.go': lambda _: None,
    P + 'api/tests/routes/routes_v2_tour_index_test.go': tests,
    P + 'api/tests/routes/routes_v2_tour_logs_test.go': tests,
    P + 'api/tests/issues/display_trees_routes_test.go': tests,
    P + 'api/tests/routes/BUILD.bazel': tests_build,
    P + 'app/route_index.go': lambda _: MODULE,
    P + 'app/route_index_test.go': lambda _: TEST,
    P + 'app/modules_test.go': left_row,
    P + 'app/modules.go': sub(('\t{Name: core.ModuleV1Legacy, Build: rowsOf(api.V1LegacyBindings)},\n', '\t{Name: core.ModuleV1Legacy, Build: rowsOf(api.V1LegacyBindings)},\n\t{Name: "route-index", Build: routeIndex, Served: []string{"GET ", "GET /openapi"}},\n')),
    P + 'app/humadoc/sets.go': sets,
    P + 'app/humadoc/BUILD.bazel': sub(('        "//packages/envoy/dispatchwire",\n', '        "//packages/envoy/dispatchops/routeindex",\n        "//packages/envoy/dispatchwire",\n')),
    P + 'app/BUILD.bazel': app_build,
    '.dispatch/architecture/dispatch-platform.md': architecture,
    'packages/envoy/.changes/unreleased/INFRA-10462-route-index-operations-Changed-20270102-050000.yaml': lambda _: FRAGMENT,
}
