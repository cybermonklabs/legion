package embedtest

import "net/http"

// Answer describes one distinct HTTP answer shape written by the fake Bedrock embedder server
// (BedrockServer): the id of its row in testdata/answer-inventory.tsv, its route, its status and
// what its body holds. TestEveryAnswerOfTheFakeHasARow holds this table and that file to each
// other, and every row's id to the test that brings the answer about: the contract row's to embed's
// TestTheBedrockServerAnswersAsTheClientReads (bedrock_fake_contract_test.go), a fake-only row's
// to fake_test.go.
type Answer struct {
	ID          string
	Route       string
	Status      int
	Description string
}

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
	{"invoke-embeddings", routeInvoke, http.StatusOK, "{embeddings: {float: [[1536 floats], ...]}}, one unit vector for each text of texts, in order; a text that holds a word of a seeded marker group gets that group's vector"},
	{"invoke-empty", routeInvoke, http.StatusOK, "{embeddings: {float: []}}: a request with no texts or empty texts"},
	{"control-get-calls-empty", routeGetCalls, http.StatusOK, "{calls: []}"},
	{"control-get-calls-recorded", routeGetCalls, http.StatusOK, "{calls: [{input_type, texts}]}, oldest first"},
	{"control-put-markers", routePutMarkers, http.StatusOK, "{ok: true}"},
	{"control-put-calls", routePutCalls, http.StatusOK, "{ok: true}"},
	{"control-put-reset", routePutReset, http.StatusOK, "{ok: true}"},
	{"healthz", "/healthz (any method)", http.StatusOK, "{ok: true}"},
	{"catch-all-404", "any other method and path", http.StatusNotFound, `{message: "not found"}`},
	{"invoke-invalid-body", routeInvoke, http.StatusBadRequest, `{message: "Malformed input request: <error>"}, X-Amzn-ErrorType: ValidationException: a body that does not decode, the error naming a member the client does not send`},
	{"control-invalid-body", "PUT /__fixture/markers, /calls or /reset", http.StatusBadRequest, "{code: invalid_fixture, error}: a control body that does not decode, the error naming the route and an unknown member"},
}
