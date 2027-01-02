import re
P = 'packages/envoy/internal/dispatch/'

def sub(*pairs):
    def edit(text):
        for old, new in pairs:
            assert text.count(old) == 1, (old, text.count(old))
            text = text.replace(old, new)
        return text
    return edit

OPS = '''// Package requestkeys declares the reads of the caller's own request keys, the Idempotency-Keys that
// its writes carry.
package requestkeys

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("request-keys", routing.Policy{})

var Received = routing.Declare(Operations, routing.Operation[ReceivedInput, ReceivedAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/request-keys/{key}/received",
		Description: "How much of the body of the caller's own keyed request under {key} (its Idempotency-Key) " +
			"this Dispatch process has read so far: {received, length}, length the request's Content-Length " +
			"(-1 for none), of the newest active body under the key, since each attempt of a write sends its body again " +
			"under the same key. A client that holds an upload's attempt to a silence bound asks it while it " +
			"waits; a number that grew is the upload still arriving. The count is this process's own and no other's. " +
			"EOF, a read error, Close, an answer given before the body was read whole, or the end of its request, " +
			"whichever comes first, removes that body's count, even while a handler still runs. A key with no " +
			"active body for this caller in this process answers 404 KEY_NOT_RECEIVING. A key that is not valid " +
			"answers 400 KEY_INVALID.",
	},
	Policy: routing.Policy{
		Resource: "received",
		Kind:     routing.KindReport,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightOwn,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.RequestKeyMalformed, Code: apicode.KeyInvalid},
			{Condition: apicode.RequestKeyNotReceiving, Code: apicode.KeyNotReceiving},
		},
	},
})

type ReceivedInput struct {
	routing.Chain
	Key string `path:"key"`
}

type ReceivedAnswer struct {
	CacheControl string `header:"Cache-Control" hidden:"true"`
	Body         RequestKeyReceived
}

type RequestKeyReceived struct {
	Received int64 `json:"received"`
	Length   int64 `json:"length"`
}
'''

OPS_BUILD = '''load("//bazel/go:defs.bzl", "go_library")

go_library(
    name = "requestkeys",
    srcs = ["requestkeys.go"],
    importpath = "github.com/sjawhar/envoy/dispatchops/requestkeys",
    visibility = ["//packages/envoy:__subpackages__"],
    deps = [
        "//packages/envoy/internal/dispatch/api/apicode",
        "//packages/envoy/internal/dispatch/platform/routing",
        "@com_github_danielgtaylor_huma_v2//:huma",
    ],
)
'''

HANDLER = '''package platform

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/requestkeys"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RequestKeyOperations binds the reads of the request keys to handlers that run on the server that
// server answers.
func RequestKeyOperations(server func() *core.Server) []routing.Binding {
	received := func(_ context.Context, in *requestkeys.ReceivedInput) (*requestkeys.ReceivedAnswer, error) {
		return readRequestKeyReceived(server(), in)
	}
	return []routing.Binding{routing.Bind(requestkeys.Received, received, routing.Hooks{})}
}

func readRequestKeyReceived(s *core.Server, in *requestkeys.ReceivedInput) (*requestkeys.ReceivedAnswer, error) {
	caller, human, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	if !core.RequestKeyPattern.MatchString(in.Key) {
		return nil, apicode.Refuse(apicode.KeyInvalid, "the key must be 1 to %d letters, digits, '.', '_', ':' or '-'",
			contracts.IdempotencyKeyMax)
	}
	read, length, ok := s.Receiving.Received(core.ReceivingKey{Login: core.RequestKeyLogin(caller.(model.Actor), human), Key: in.Key})
	if !ok {
		return nil, apicode.Refuse(apicode.KeyNotReceiving, "this Dispatch process is reading no body of yours under that key")
	}
	return &requestkeys.ReceivedAnswer{
		CacheControl: "private, no-store",
		Body:         requestkeys.RequestKeyReceived{Received: read, Length: length},
	}, nil
}
'''

MODULE = '''package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
)

func requestKeys(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: platform.RequestKeyOperations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
'''

TEST = '''//go:build testhooks

package app_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/requestkeys"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestWhatArrivedOfAKeyedBodyIsReadWithItsOwnTypes sends a part of a keyed write's body and calls the
// read on a composed server with the output that its operation declares.
func TestWhatArrivedOfAKeyedBodyIsReadWithItsOwnTypes(t *testing.T) {
	t.Parallel()
	served := apptest.New(t, apptest.WithDatabase(storetest.Open(t))).Mux
	client, address := calledAs(t, "alice", served)
	sent, arriving := io.Pipe()
	write := httptest.NewRequest(http.MethodPost, "/api/v2/priorities", sent)
	write.ContentLength = 64
	write.Header.Set("Content-Type", "application/json")
	write.Header.Set(identity.UserHeader, "alice")
	write.Header.Set(contracts.IdempotencyKeyHeader, "arriving")
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		served.ServeHTTP(httptest.NewRecorder(), write)
	}()
	testcleanup.Add(t, func() {
		arriving.CloseWithError(io.ErrUnexpectedEOF)
		testwait.Receive(t, "the write to end", answered)
	})
	part := `{"title":`
	if _, err := io.WriteString(arriving, part); err != nil {
		t.Fatal(err)
	}
	read := testwait.Until(t, "the read to answer the part that arrived", func() (routing.Answer[requestkeys.ReceivedAnswer], bool) {
		answer, err := apptest.Call(t.Context(), requestkeys.Received, client, address, requestkeys.ReceivedInput{Key: "arriving"})
		return answer, err == nil && answer.Output.Body.Received == int64(len(part))
	})
	if read.Output.Body.Length != write.ContentLength || read.Output.CacheControl != "private, no-store" {
		t.Errorf("the read answers %+v, want the length %d and a Cache-Control of private, no-store", read.Output, write.ContentLength)
	}
}
'''

FRAGMENT = '''kind: Changed
body: |-
  `GET /api/v2/request-keys/{key}/received` and its `/api/v1` address are served from one declaration, which the server, its published document and a Go client all read. The answer, the refusals and the headers stay as they were.
time: 2027-01-02T04:00:00.000000000Z
custom:
  Issue: INFRA-10462
'''

def tests(text):
    assert text.count('platform.RequestKeyReceivedForTest') == 3
    text = text.replace('platform.RequestKeyReceivedForTest', 'requestkeys.RequestKeyReceived')
    text = sub(('\t"github.com/sjawhar/envoy/internal/dispatch/api/platform"\n', ''))(text)
    return sub(('\t"github.com/sjawhar/envoy/internal/contracts"\n', '\t"github.com/sjawhar/envoy/dispatchops/requestkeys"\n\t"github.com/sjawhar/envoy/internal/contracts"\n'))(text)

def sets(text):
    return sub(
        ('import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"\n', 'import (\n\t"github.com/sjawhar/envoy/dispatchops/requestkeys"\n\t"github.com/sjawhar/envoy/internal/dispatch/platform/routing"\n)\n'),
        ('{ return nil }', '{ return []*routing.Set{requestkeys.Operations} }'))(text)

EDIT = {
    'packages/envoy/dispatchops/requestkeys/requestkeys.go': lambda _: OPS,
    'packages/envoy/dispatchops/requestkeys/BUILD.bazel': lambda _: OPS_BUILD,
    P + 'api/platform/request_key_received.go': lambda _: HANDLER,
    P + 'api/platform/route_api_v2_request-keys_{key}_received+get.go': lambda _: None,
    P + 'api/platform/bridge_routes_testhooks.go': sub(('type RequestKeyReceivedForTest = requestKeyReceived\n\n', '')),
    P + 'api/platform/BUILD.bazel': sub(
        ('        "route_api_v2_request-keys_{key}_received+get.go",\n', ''),
        ('        "//packages/envoy/clock",\n', '        "//packages/envoy/clock",\n        "//packages/envoy/dispatchops/requestkeys",\n')),
    P + 'api/tests/requests/request_key_received_test.go': tests,
    P + 'api/tests/requests/BUILD.bazel': sub(
        ('        "//packages/envoy/dispatchwire",\n', '        "//packages/envoy/dispatchops/requestkeys",\n        "//packages/envoy/dispatchwire",\n')),
    P + 'app/request_keys.go': lambda _: MODULE,
    P + 'app/request_keys_test.go': lambda _: TEST,
    P + 'app/modules.go': sub(
        ('\t{Name: core.ModuleV1Legacy, Build: rowsOf(api.V1LegacyBindings)},\n', '\t{Name: core.ModuleV1Legacy, Build: rowsOf(api.V1LegacyBindings)},\n\t{Name: "request-keys", Build: requestKeys, Served: []string{"GET /request-keys/{key}/received"}},\n')),
    P + 'app/humadoc/sets.go': sets,
    P + 'app/humadoc/BUILD.bazel': sub(
        ('    deps = [\n        "//packages/envoy/dispatchwire",\n        "//packages/envoy/dispatchwire/invocations",\n', '    deps = [\n        "//packages/envoy/dispatchops/requestkeys",\n        "//packages/envoy/dispatchwire",\n        "//packages/envoy/dispatchwire/invocations",\n')),
    P + 'app/BUILD.bazel': sub(
        ('        "openapi.go",\n        "sets.go",\n', '        "openapi.go",\n        "request_keys.go",\n        "sets.go",\n'),
        ('        "//packages/envoy/internal/dispatch/api/core/requestkit",\n        "//packages/envoy/internal/dispatch/app/docbuild",\n', '        "//packages/envoy/internal/dispatch/api/core/requestkit",\n        "//packages/envoy/internal/dispatch/api/platform",\n        "//packages/envoy/internal/dispatch/app/docbuild",\n'),
        ('        "refused_key_test.go",\n', '        "refused_key_test.go",\n        "request_keys_test.go",\n'),
        ('        ":app",\n', '        ":app",\n        "//packages/envoy/dispatchops/requestkeys",\n')),
    '.dispatch/architecture/dispatch-platform.md': sub(('\npaths:\n', '\npaths:\n  - packages/envoy/dispatchops/requestkeys\n')),
    'packages/envoy/.changes/unreleased/INFRA-10462-received-operation-Changed-20270102-040000.yaml': lambda _: FRAGMENT,
}
