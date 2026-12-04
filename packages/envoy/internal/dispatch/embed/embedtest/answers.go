package embedtest

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/fakeanswers"
)

// Answer describes one distinct HTTP answer shape written by the fake Bedrock embedder server
// (BedrockServer): the id of its row in testdata/answer-inventory.tsv, its route, its status and
// what its body holds. TestEveryAnswerOfTheFakeHasARow holds this table and that file to each
// other, and every row's id to the test that brings the answer about: the contract row's to embed's
// TestTheBedrockServerAnswersAsTheClientReads (bedrock_fake_contract_test.go), a fake-only row's
// to fake_test.go.
type Answer = fakeanswers.Answer

// The routes of the rows below.
const (
	routeInvoke     = "POST /model/{modelId}/invoke"
	routeGetCalls   = "GET /__fixture/calls"
	routePutMarkers = "PUT /__fixture/markers"
	routePutCalls   = "PUT /__fixture/calls"
	routePutReset   = "PUT /__fixture/reset"
)

// fakeAnswers is every answer the server writes, in the order of testdata/answer-inventory.tsv.
var fakeAnswers = []Answer{
	{ID: "invoke-embeddings", Route: routeInvoke, Status: http.StatusOK, Description: "{embeddings: {float: [[1536 floats], ...]}}, one unit vector for each text of texts, in order; a text that holds a word of a seeded marker group gets that group's vector"},
	{ID: "invoke-empty", Route: routeInvoke, Status: http.StatusOK, Description: "{embeddings: {float: []}}: a request with no texts or empty texts"},
	{ID: "control-get-calls-empty", Route: routeGetCalls, Status: http.StatusOK, Description: "{calls: []}"},
	{ID: "control-get-calls-recorded", Route: routeGetCalls, Status: http.StatusOK, Description: "{calls: [{input_type, texts}]}, oldest first"},
	{ID: "control-put-markers", Route: routePutMarkers, Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "control-put-calls", Route: routePutCalls, Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "control-put-reset", Route: routePutReset, Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "healthz", Route: "/healthz (any method)", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "catch-all-404", Route: "any other method and path", Status: http.StatusNotFound, Description: `{message: "not found"}`},
	{ID: "invoke-invalid-body", Route: routeInvoke, Status: http.StatusBadRequest, Description: `{message: "Malformed input request: <error>"}, X-Amzn-ErrorType: ValidationException: a body that does not decode, the error naming a member the client does not send`},
	{ID: "control-invalid-body", Route: "PUT /__fixture/markers, /calls or /reset", Status: http.StatusBadRequest, Description: "{code: invalid_fixture, error}: a control body that does not decode, the error naming the route and an unknown member"},
}
