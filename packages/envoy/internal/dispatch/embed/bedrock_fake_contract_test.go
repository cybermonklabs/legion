package embed

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed/embedtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The Bedrock fake's contract is this package's own client: Bedrock has no Go type in the
// repository but the ones bedrock.go sends and reads, and nothing here holds an AWS credential to
// capture an answer of the live service (plan.md, decision 3). The one contract row of embedtest's
// testdata/answer-inventory.tsv, invoke-embeddings, is the subtest of
// TestTheBedrockServerAnswersAsTheClientReads named by its id: BedrockClient embeds through
// embedtest.BedrockServer, every answer the client read decodes into bedrockEmbedResponse with
// unknown members refused, so a member bedrock.go reads under another name fails naming it, and
// the server refuses a member the client does not send, so a member bedrock.go sends under another
// name fails too. embedtest's fake_test.go holds the server's fake-only rows.

// bedrockExchange is one InvokeModel call as it crossed the wire between the client and the
// server: the request body the client sent, and the status and body the server answered.
type bedrockExchange struct {
	request []byte
	status  int
	answer  []byte
}

// recordingBedrock serves the server and keeps every InvokeModel exchange, so the test reads the
// very answers the client read.
type recordingBedrock struct {
	server *embedtest.BedrockServer

	mu        sync.Mutex
	exchanges []bedrockExchange
}

func (h *recordingBedrock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/model/") {
		h.server.ServeHTTP(w, r)
		return
	}
	request, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(request))
	recorder := httptest.NewRecorder()
	h.server.ServeHTTP(recorder, r)
	h.mu.Lock()
	h.exchanges = append(h.exchanges, bedrockExchange{request: request, status: recorder.Code, answer: recorder.Body.Bytes()})
	h.mu.Unlock()
	maps.Copy(w.Header(), recorder.Header())
	w.WriteHeader(recorder.Code)
	_, _ = w.Write(recorder.Body.Bytes())
}

func (h *recordingBedrock) recorded() []bedrockExchange {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.exchanges)
}

// bedrockFakeCall sends body to url with client, and answers the status, the X-Amzn-ErrorType and
// the body of the answer.
func bedrockFakeCall(t *testing.T, client *http.Client, method, url, body string) (int, string, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of %s %s: %v", method, url, err)
	}
	return response.StatusCode, response.Header.Get("X-Amzn-ErrorType"), answer
}

func TestTheBedrockServerAnswersAsTheClientReads(t *testing.T) {
	t.Parallel()
	if embedtest.BedrockDimension != Dimension {
		t.Fatalf("embedtest.BedrockDimension = %d, want Dimension, %d: the fake answers vectors of a width the client does not ask for", embedtest.BedrockDimension, Dimension)
	}
	t.Run("invoke-embeddings", func(t *testing.T) {
		server := embedtest.NewBedrockServer()
		recording := &recordingBedrock{server: server}
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatalf("listen for the Bedrock fake: %v", err)
		}
		served := &httptest.Server{Listener: listener, Config: &http.Server{Handler: recording}}
		served.Start()
		t.Cleanup(served.Close)
		t.Cleanup(server.Close)
		transport := &http.Transport{}
		t.Cleanup(transport.CloseIdleConnections)
		raw := &http.Client{Transport: transport}

		// One marker group, as a row seeds it: the documents and the query holding one of its
		// words take one vector.
		if status, _, answer := bedrockFakeCall(t, raw, http.MethodPut, served.URL+"/__fixture/markers", `[["Harbour","quay"]]`); status != http.StatusOK {
			t.Fatalf("PUT /__fixture/markers = %d %s, want 200", status, answer)
		}

		client := NewBedrockWithConfig(embedtest.BedrockConfig(), WithBaseEndpoint(served.URL))
		ctx := testwait.Context(t)
		documents := []string{"The HARBOUR at dawn", "A quay of grey stone", "Compilers and their passes"}
		queries := []string{"where is the harbour", "Compilers and their passes"}
		documentVectors, documentErr := client.Embed(ctx, documents, InputDocument)
		queryVectors, queryErr := client.Embed(ctx, queries, InputQuery)
		againVectors, againErr := client.Embed(ctx, queries[1:], InputQuery)

		// Each answer the client read, as the server wrote it: Bedrock's shape, with no member
		// bedrockEmbedResponse does not read.
		exchanges := recording.recorded()
		if len(exchanges) != 3 {
			t.Fatalf("the server answered %d InvokeModel calls, want the client's 3", len(exchanges))
		}
		for _, exchange := range exchanges {
			if exchange.status != http.StatusOK {
				t.Errorf("the server answered the client's request %s with %d %s, want 200: the server refuses a member the client sends", exchange.request, exchange.status, exchange.answer)
				continue
			}
			decoder := json.NewDecoder(bytes.NewReader(exchange.answer))
			decoder.DisallowUnknownFields()
			var decoded bedrockEmbedResponse
			if err := decoder.Decode(&decoded); err != nil {
				t.Errorf("the server's answer to %s does not decode into bedrockEmbedResponse with unknown members refused: %v (the answer begins %.80s)", exchange.request, err, exchange.answer)
			}
		}
		for _, call := range []struct {
			texts []string
			err   error
		}{{documents, documentErr}, {queries, queryErr}, {queries[1:], againErr}} {
			if call.err != nil {
				t.Fatalf("Embed %q through the fake: %v", call.texts, call.err)
			}
		}

		// Count, width and unit length of every vector the client answered.
		for _, call := range []struct {
			texts   []string
			vectors [][]float32
		}{{documents, documentVectors}, {queries, queryVectors}, {queries[1:], againVectors}} {
			if len(call.vectors) != len(call.texts) {
				t.Fatalf("Embed %q answered %d vectors, want one for each text (embeddings.float)", call.texts, len(call.vectors))
			}
			for i, vector := range call.vectors {
				if len(vector) != Dimension {
					t.Errorf("the vector of %q has %d floats, want Dimension, %d", call.texts[i], len(vector), Dimension)
					continue
				}
				if length := cosine(vector, vector); math.Abs(length-1) > 1e-4 {
					t.Errorf("the vector of %q has a squared length of %.6f, want 1", call.texts[i], length)
				}
			}
		}
		// One text embedded twice takes one vector.
		if !slices.Equal(queryVectors[1], againVectors[0]) {
			t.Errorf("the query %q embedded twice took two vectors, want one", queries[1])
		}
		// A marker group's texts, documents and query alike, take one vector, and a text of no
		// group stays apart from it, under search's floor for a meaning hit (searchMeaningFloor).
		for _, other := range [][]float32{documentVectors[1], queryVectors[0]} {
			if !slices.Equal(other, documentVectors[0]) {
				t.Errorf("the texts of the marker group (%q, %q, %q) took more than one vector, want one", documents[0], documents[1], queries[0])
				break
			}
		}
		if apart := cosine(documentVectors[0], documentVectors[2]); math.Abs(apart) > 0.2 {
			t.Errorf("the cosine of the marker group's vector and %q's = %.3f, want near 0", documents[2], apart)
		}

		// The server recorded each call with the client's own input type and texts.
		status, _, answer := bedrockFakeCall(t, raw, http.MethodGet, served.URL+"/__fixture/calls", "")
		decoder := json.NewDecoder(bytes.NewReader(answer))
		decoder.DisallowUnknownFields()
		var calls embedtest.BedrockCalls
		if err := decoder.Decode(&calls); status != http.StatusOK || err != nil {
			t.Fatalf("GET /__fixture/calls = %d %s (%v), want 200 {calls}", status, answer, err)
		}
		want := []embedtest.BedrockCall{
			{InputType: string(InputDocument), Texts: documents},
			{InputType: string(InputQuery), Texts: queries},
			{InputType: string(InputQuery), Texts: queries[1:]},
		}
		if !slices.EqualFunc(calls.Calls, want, func(a, b embedtest.BedrockCall) bool {
			return a.InputType == b.InputType && slices.Equal(a.Texts, b.Texts)
		}) {
			t.Errorf("the server recorded the calls %+v, want the client's %+v (input_type, texts)", calls.Calls, want)
		}

		// The client's own request with one member it does not send, Cohere's truncate: the server
		// refuses it as Bedrock refuses a malformed body, naming it.
		var members map[string]json.RawMessage
		if err := json.Unmarshal(exchanges[0].request, &members); err != nil {
			t.Fatalf("the client's request %s is no JSON object: %v", exchanges[0].request, err)
		}
		members["truncate"] = json.RawMessage(`"END"`)
		widened, _ := json.Marshal(members)
		status, errorType, answer := bedrockFakeCall(t, raw, http.MethodPost, served.URL+"/model/"+BedrockModel+"/invoke", string(widened))
		var refusal struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(answer, &refusal) != nil || status != http.StatusBadRequest || errorType != "ValidationException" ||
			!strings.Contains(refusal.Message, `"truncate"`) {
			t.Errorf("the server answered the client's request with truncate added, %s, with %d (X-Amzn-ErrorType %q) %s, want 400 ValidationException {message} naming truncate",
				widened, status, errorType, answer)
		}
	})
}
