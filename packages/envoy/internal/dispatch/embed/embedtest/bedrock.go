package embedtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// BedrockDimension is the width of every vector BedrockServer answers: Cohere Embed v4's 1536,
// embed.Dimension, which Dispatch's client asks for (output_dimension) and the embeddings column
// is sized for. This package cannot import embed, whose own tests import it, so the width is
// stated here again, and embed's TestTheBedrockServerAnswersAsTheClientReads holds the two equal.
const BedrockDimension = 1536

// BedrockServer is AWS Bedrock's InvokeModel for Cohere Embed v4 as Dispatch's browser harness
// stands it up: an http.Handler serving POST /model/{modelId}/invoke with Cohere Embed v4's body,
// as the AWS SDK reaches Bedrock (embed's BedrockClient, addressed through
// AWS_ENDPOINT_URL_BEDROCK_RUNTIME), the fixture routes under /__fixture/, and /healthz, the
// harness's readiness probe. It checks no signature: the SDK signs every call with the static,
// fake credentials the harness hands it, and nothing before Bedrock itself would verify them.
//
// It replaces packages/dispatch/e2e/fake-embedder.ts and keeps that fake's routes, its control
// paths and JSON bodies, so e2e/fake-embedder-helpers.ts sends what it sent: PUT
// /__fixture/markers, /calls and /reset, and GET /__fixture/calls. Every body is decoded with
// unknown members refused. A control body that does not decode answers 400 naming the route and
// the member, so a helper that drifts from this server fails at once; an invoke body that does not
// answers 400 ValidationException naming the member, as Bedrock refuses a malformed body, so a
// member Dispatch's client renames fails too.
//
// It is deterministic, text-keyed and counting. A text's vector is BedrockDimension floats from a
// generator seeded by the text's FNV-1a hash, scaled to length 1 - the vector fake-embedder.ts
// answered for the same text - so two different texts are near-orthogonal (a cosine of about
// 0 ± 0.03 at this width, well under the floor search keeps a meaning hit above, the api package's
// searchMeaningFloor of 0.25), and one text always takes the same vector, whatever its input type.
// A row that wants a hit by meaning seeds groups of words (PUT /__fixture/markers): a text that
// holds a word of a group anywhere in it, without regard to case, is embedded as that group, so a
// query and the item a row means it to find take one vector, a cosine of exactly 1. Every call is
// recorded with its input type and read back (GET /__fixture/calls), so a row reads how many
// embeddings a stretch of typing cost.
//
// Bedrock is outside the repository and nothing here holds an AWS credential to capture its
// answer, so Dispatch's client is the contract: TestTheBedrockServerAnswersAsTheClientReads
// (embed's bedrock_fake_contract_test.go) embeds through this server with embed's own
// BedrockClient. Every answer it writes is declared in fakeAnswers (answers.go), each with the id
// of its row of testdata/answer-inventory.tsv.
//
// One state serves every caller, as fake-embedder.ts's did. Each request reads and writes it under
// one lock, taken after its body is read and given back before its answer is written.
type BedrockServer struct {
	mu    sync.Mutex
	calls []BedrockCall
	// markers are the marker groups a row seeded, each word lower-cased.
	markers [][]string
}

// BedrockCall is one call the server answered, as GET /__fixture/calls lists it: its input type as
// Dispatch named it (search_query for a search's own query, search_document for the text of an
// indexed item) and the texts it carried.
type BedrockCall struct {
	InputType string   `json:"input_type"`
	Texts     []string `json:"texts"`
}

// BedrockCalls is the answer of GET /__fixture/calls: every call since the last PUT
// /__fixture/calls or /reset, oldest first.
type BedrockCalls struct {
	Calls []BedrockCall `json:"calls"`
}

// NewBedrockServer builds a server that has recorded no call and holds no marker group, so each
// text is embedded as itself.
func NewBedrockServer() *BedrockServer {
	return &BedrockServer{calls: []BedrockCall{}}
}

// Close releases what the server holds. It holds no request open and starts no goroutine, so there
// is nothing to release, and every Close is the same as the first; it is here so the launcher
// stops each of its fakes the same way.
func (s *BedrockServer) Close() {}

// invokeRequest is Cohere Embed v4's body as Dispatch's client sends it (embed's
// bedrockEmbedRequest), and no more: Bedrock takes other members (truncate among them), which the
// client never sends, and the server refuses each, so a member the client renames is refused
// rather than read as absent.
type invokeRequest struct {
	InputType       string   `json:"input_type"`
	Texts           []string `json:"texts"`
	EmbeddingTypes  []string `json:"embedding_types"`
	OutputDimension int      `json:"output_dimension"`
}

// invokeResponse is Bedrock's answer as embed's bedrockEmbedResponse reads it, the shape a live
// call confirmed (2026-10-05): the vectors nest under embeddings.float, whatever embedding types
// were asked for. It carries nothing the client does not read, so the contract test decodes it
// with unknown members refused.
type invokeResponse struct {
	Embeddings invokeEmbeddings `json:"embeddings"`
}

// invokeEmbeddings holds one vector per text. Each is float64, as fake-embedder.ts's JavaScript
// numbers were, so the answer is the JSON that fake wrote, byte for byte; the client reads each
// component as a float32.
type invokeEmbeddings struct {
	Float [][]float64 `json:"float"`
}

// bedrockMessage is Bedrock's error body, {message}, which the AWS SDK reads an error's message
// from, and fake-embedder.ts's 404.
type bedrockMessage struct {
	Message string `json:"message"`
}

// okBody is the body of every fixture write and of /healthz.
type okBody struct {
	OK bool `json:"ok"`
}

// invalidFixtureCode is the code of a control body that does not decode, the other Go fakes' own.
const invalidFixtureCode = "invalid_fixture"

// controlRefusal is the answer to a control body that does not decode: {code, error}, the error
// naming the route and what did not decode, an unknown member by its name.
type controlRefusal struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// reply is one answer: its status, the Bedrock error type its X-Amzn-ErrorType header names, if
// any, and the value its JSON body encodes.
type reply struct {
	status    int
	errorType string
	body      any
}

// ServeHTTP answers one request, matching its method and its path as fake-embedder.ts did: the
// invoke route, then the fixture routes, then /healthz for any method, and 404 {message: "not
// found"} for everything else.
func (s *BedrockServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A body cut short is answered as what arrived of it, which then does not decode.
	body, _ := io.ReadAll(r.Body)
	answer, encoded := s.respond(r.Method, r.URL.EscapedPath(), body)
	if answer.errorType != "" {
		w.Header().Set("X-Amzn-ErrorType", answer.errorType)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(answer.status)
	// An error here is the connection's, which leaves nobody to answer.
	_, _ = w.Write(encoded)
}

// respond is the answer to one request, encoded under the lock, so no later request changes what
// it holds.
func (s *BedrockServer) respond(method, path string, body []byte) (reply, []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := s.answer(method, path, body)
	// Every body is one of the server's own types, each of which marshals: no vector component is
	// NaN or infinite, since every vector has a length above zero.
	encoded, _ := json.Marshal(answer.body)
	return answer, encoded
}

// answer is the answer to one request. The caller holds s.mu.
func (s *BedrockServer) answer(method, path string, body []byte) reply {
	switch {
	case method == http.MethodPost && strings.HasPrefix(path, "/model/") && strings.HasSuffix(path, "/invoke"):
		return s.invoke(body)
	case method == http.MethodGet && path == "/__fixture/calls":
		return reply{status: http.StatusOK, body: BedrockCalls{Calls: s.calls}}
	case method == http.MethodPut && path == "/__fixture/markers":
		// The groups replace the ones seeded before, wholesale.
		var groups [][]string
		if err := decodeBody(body, &groups); err != nil {
			return controlRefused(method, path, err)
		}
		for _, words := range groups {
			for i, word := range words {
				words[i] = strings.ToLower(word)
			}
		}
		s.markers = groups
	case method == http.MethodPut && path == "/__fixture/calls":
		// The calls alone, so a row that made the server embed while it set its fixture up counts
		// from zero without seeding its markers again.
		if err := decodeNothing(body); err != nil {
			return controlRefused(method, path, err)
		}
		s.calls = []BedrockCall{}
	case method == http.MethodPut && path == "/__fixture/reset":
		if err := decodeNothing(body); err != nil {
			return controlRefused(method, path, err)
		}
		s.calls, s.markers = []BedrockCall{}, nil
	case path == "/healthz":
	default:
		return reply{status: http.StatusNotFound, body: bedrockMessage{Message: "not found"}}
	}
	return reply{status: http.StatusOK, body: okBody{OK: true}}
}

// invoke answers POST /model/{modelId}/invoke, for any model id, and records the call: one vector
// for each text of the body's texts, in order, and none for a body with no texts. A body that does
// not decode is refused as Bedrock refuses a malformed body, 400 ValidationException with a
// message naming what did not decode, and is recorded nowhere.
func (s *BedrockServer) invoke(body []byte) reply {
	var request invokeRequest
	if err := decodeBody(body, &request); err != nil {
		return reply{
			status:    http.StatusBadRequest,
			errorType: "ValidationException",
			body:      bedrockMessage{Message: "Malformed input request: " + err.Error()},
		}
	}
	texts := request.Texts
	if texts == nil {
		texts = []string{}
	}
	s.calls = append(s.calls, BedrockCall{InputType: request.InputType, Texts: texts})
	vectors := make([][]float64, len(texts))
	for i, text := range texts {
		vectors[i] = unitVector(s.keyOf(text))
	}
	return reply{status: http.StatusOK, body: invokeResponse{Embeddings: invokeEmbeddings{Float: vectors}}}
}

// keyOf is the text a vector is drawn from: "marker group <index>" for the first seeded group one
// of whose words text holds, lower-cased, anywhere in it (as fake-embedder.ts matched, a substring
// and not a whole word), so a query and the item a row means it to find are one text to this
// server, and text itself where it holds no group's word. The caller holds s.mu.
func (s *BedrockServer) keyOf(text string) string {
	if len(s.markers) == 0 {
		return text
	}
	lowered := strings.ToLower(text)
	for index, words := range s.markers {
		for _, word := range words {
			if strings.Contains(lowered, word) {
				return "marker group " + strconv.Itoa(index)
			}
		}
	}
	return text
}

// unitVector is key's vector, the one fake-embedder.ts's vectorOf answered: BedrockDimension
// floats from xorshift32, seeded by key's FNV-1a hash (or 1 for a hash of 0, which xorshift32
// cannot leave), each centred on zero so the directions spread over the whole sphere rather than
// one corner of it, and scaled to length 1.
func unitVector(key string) []float64 {
	seed := fnv1a(key)
	if seed == 0 {
		seed = 1
	}
	vector := make([]float64, BedrockDimension)
	length := 0.0
	for i := range vector {
		seed ^= seed << 13
		seed ^= seed >> 17
		seed ^= seed << 5
		component := float64(seed)/0xffffffff - 0.5
		vector[i] = component
		// The conversion rounds the product before the sum, as JavaScript does, where a compiler
		// for another architecture may otherwise fuse the two into one operation that does not.
		length += float64(component * component)
	}
	scale := 1 / math.Sqrt(length)
	for i := range vector {
		vector[i] *= scale
	}
	return vector
}

// fnv1a is the 32-bit FNV-1a hash of text's bytes, the hash embed's DevClient uses for the same
// purpose: a word differs from the word beside it in every bit of the result.
func fnv1a(text string) uint32 {
	const offset, prime = 2166136261, 16777619
	hash := uint32(offset)
	for i := range len(text) {
		hash = (hash ^ uint32(text[i])) * prime
	}
	return hash
}

// decodeBody decodes body, one JSON value, into into with unknown members refused. encoding/json
// matches a member's name to a field's without regard to case, so a member that differs from a
// known one in case alone is read as that one.
func decodeBody(body []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if _, next := decoder.Token(); !errors.Is(next, io.EOF) {
		return errors.New("the body holds more than one JSON value")
	}
	return nil
}

// decodeNothing decodes the body of PUT /__fixture/calls and /reset, which names nothing: {}, as
// e2e/fake-embedder-helpers.ts sends it, or no body at all, since fake-embedder.ts read neither.
func decodeNothing(body []byte) error {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var nothing struct{}
	return decodeBody(body, &nothing)
}

// controlRefused is the answer to a control body that does not decode, err saying why. The
// server's state stays as it was.
func controlRefused(method, path string, err error) reply {
	return reply{
		status: http.StatusBadRequest,
		body:   controlRefusal{Code: invalidFixtureCode, Error: method + " " + path + ": " + err.Error()},
	}
}
