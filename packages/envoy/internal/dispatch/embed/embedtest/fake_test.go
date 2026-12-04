package embedtest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The server's own rows, the ones no answer of Bedrock that Dispatch's client reads gives
// (testdata/answer-inventory.tsv's fake-only rows): each is a case below named by its row's id,
// which drives the server over HTTP into that answer and checks it, and the status fakeAnswers
// declares for it. Every control route is a case, with the refusal of a body naming a member it
// does not know. The one contract row, invoke-embeddings, is embed's
// TestTheBedrockServerAnswersAsTheClientReads (bedrock_fake_contract_test.go).

// invokePath is the path of Dispatch's InvokeModel call as the AWS SDK sends it for embed's
// BedrockModel, the model id's colon percent-encoded.
const invokePath = "/model/us.cohere.embed-v4%3A0/invoke"

// serverSide is a server of the test's own, served on a loopback listener of its own
// (testport.ListenLoopback) until the test ends, with a client of its own.
type serverSide struct {
	url    string
	client *http.Client
}

func newServerSide(t *testing.T) *serverSide {
	t.Helper()
	server := NewBedrockServer()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the Bedrock server: %v", err)
	}
	served := &httptest.Server{Listener: listener, Config: &http.Server{Handler: server}}
	served.Start()
	t.Cleanup(served.Close)
	// The launcher's stop, twice: the second does nothing more than the first.
	t.Cleanup(server.Close)
	t.Cleanup(server.Close)
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &serverSide{url: served.URL, client: &http.Client{Transport: transport}}
}

// answer is one answer of the server: its status, the error type its X-Amzn-ErrorType header
// names, its body as sent, and that body decoded (nil when it is no JSON).
type answer struct {
	status    int
	errorType string
	raw       []byte
	body      any
	isJSON    bool
}

func (s *serverSide) do(t *testing.T, method, path, body string) answer {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, s.url+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := s.client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of %s %s: %v", method, path, err)
	}
	got := answer{status: response.StatusCode, errorType: response.Header.Get("X-Amzn-ErrorType"), raw: raw}
	got.isJSON = json.Unmarshal(raw, &got.body) == nil
	return got
}

func (s *serverSide) get(t *testing.T, path string) answer {
	t.Helper()
	return s.do(t, http.MethodGet, path, "")
}

func (s *serverSide) put(t *testing.T, path, body string) answer {
	t.Helper()
	return s.do(t, http.MethodPut, path, body)
}

// mustSeed puts body to the control route path, as e2e/fake-embedder-helpers.ts sends it, and
// fails t unless the server takes it.
func (s *serverSide) mustSeed(t *testing.T, path, body string) {
	t.Helper()
	if got := s.put(t, path, body); got.status != http.StatusOK {
		t.Fatalf("PUT %s %s = %d %s, want 200", path, body, got.status, got.raw)
	}
}

// embed sends texts to the invoke route under inputType, as Dispatch's client sends them, and
// answers the vectors, failing t unless the answer is 200 and decodes with nothing left over.
func (s *serverSide) embed(t *testing.T, inputType string, texts ...string) [][]float64 {
	t.Helper()
	body, err := json.Marshal(invokeRequest{InputType: inputType, Texts: texts, EmbeddingTypes: []string{"float"}, OutputDimension: BedrockDimension})
	if err != nil {
		t.Fatal(err)
	}
	got := s.do(t, http.MethodPost, invokePath, string(body))
	if got.status != http.StatusOK {
		t.Fatalf("POST %s %s = %d %s, want 200", invokePath, body, got.status, got.raw)
	}
	decoder := json.NewDecoder(bytes.NewReader(got.raw))
	decoder.DisallowUnknownFields()
	var decoded invokeResponse
	if err := decoder.Decode(&decoded); err != nil {
		t.Fatalf("the answer to %s does not decode: %v", body, err)
	}
	if len(decoded.Embeddings.Float) != len(texts) {
		t.Fatalf("the answer to %s holds %d vectors, want one for each of %d texts", body, len(decoded.Embeddings.Float), len(texts))
	}
	return decoded.Embeddings.Float
}

// requireAnswer fails t unless got is answer id's declared status and its body is want, compared
// as JSON.
func requireAnswer(t *testing.T, id string, got answer, want string) {
	t.Helper()
	if declared := declaredStatus(id); declared == 0 || got.status != declared {
		t.Fatalf("%s: status %d, want %d, the status fakeAnswers declares (body %s)", id, got.status, declared, got.raw)
	}
	var wanted any
	if err := json.Unmarshal([]byte(want), &wanted); err != nil {
		t.Fatalf("%s: the wanted body does not decode: %v", id, err)
	}
	if !got.isJSON || !jsonEqual(got.body, wanted) {
		t.Fatalf("%s: body %s, want %s", id, got.raw, want)
	}
}

// declaredStatus is the status fakeAnswers declares for the answer id.
func declaredStatus(id string) int {
	for _, a := range fakeAnswers {
		if a.ID == id {
			return a.Status
		}
	}
	return 0
}

func jsonEqual(a, b any) bool {
	encodedA, errA := json.Marshal(a)
	encodedB, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(encodedA) == string(encodedB)
}

// dot is the cosine of two unit vectors.
func dot(a, b []float64) float64 {
	sum := 0.0
	for i := range a {
		sum += a[i] * b[i]
	}
	return sum
}

// requireApart fails t unless a and b, the vectors of the texts it names, are near-orthogonal:
// well under the floor search keeps a meaning hit above (the api package's searchMeaningFloor,
// 0.25).
func requireApart(t *testing.T, a, b []float64, texts string) {
	t.Helper()
	if cosine := dot(a, b); cosine > 0.2 || cosine < -0.2 {
		t.Fatalf("the cosine of %s = %.3f, want near 0: two texts of no group are near-orthogonal", texts, cosine)
	}
}

// TestAnEmptyRequestGetsNoVectors: an invoke body with no texts, or with an empty or null list of
// them, answers {embeddings: {float: []}}, and is recorded as a call with no texts, as
// fake-embedder.ts recorded it. Dispatch's client never sends one (embed's boundBatch answers a
// call of no texts before any request), so only this row reaches the answer.
func TestAnEmptyRequestGetsNoVectors(t *testing.T) {
	t.Parallel()
	t.Run("invoke-empty", func(t *testing.T) {
		s := newServerSide(t)
		for _, body := range []string{
			`{"input_type":"search_document","texts":[],"embedding_types":["float"],"output_dimension":1536}`,
			`{"input_type":"search_query","texts":null}`,
			`{"input_type":"search_query"}`,
		} {
			requireAnswer(t, "invoke-empty", s.do(t, http.MethodPost, invokePath, body), `{"embeddings":{"float":[]}}`)
		}
		requireAnswer(t, "control-get-calls-recorded", s.get(t, "/__fixture/calls"),
			`{"calls":[{"input_type":"search_document","texts":[]},{"input_type":"search_query","texts":[]},{"input_type":"search_query","texts":[]}]}`)
	})
}

// TestATextKeepsTheVectorFakeEmbedderTsGaveIt: the answer to one invoke body is, byte for byte,
// the answer fake-embedder.ts gave the same body, with no marker group seeded and with two seeded,
// so every text, a marker group's too, keeps the vector it had and no row's expected order moves.
// The digests were taken from fake-embedder.ts under Bun on 2026-12-04, from the same requests.
func TestATextKeepsTheVectorFakeEmbedderTsGaveIt(t *testing.T) {
	t.Parallel()
	s := newServerSide(t)
	const body = `{"input_type":"search_document","texts":["quasar","Octant calibration","naïve café ☕","","marker group 0"],` +
		`"embedding_types":["float"],"output_dimension":1536}`
	for _, c := range []struct {
		name, markers, begins, digest string
	}{
		{"no marker group", "", `{"embeddings":{"float":[[-0.03954752235409756,0.02268787521805436,0.03128660566407052,`,
			"3cd0337da4e92dc0803bad859b60846540f97c5e6f884184e96d71709f52439a"},
		{"two marker groups", `[["Quasar","octant"],["Café"]]`, `{"embeddings":{"float":[[`,
			"4ea0ee2308eff512ea95881dc00a694ebf7043ec25e1e0d3ad321ce7167a656b"},
	} {
		if c.markers != "" {
			s.mustSeed(t, "/__fixture/markers", c.markers)
		}
		got := s.do(t, http.MethodPost, invokePath, body)
		digest := sha256.Sum256(got.raw)
		if got.status != http.StatusOK || !bytes.HasPrefix(got.raw, []byte(c.begins)) || hex.EncodeToString(digest[:]) != c.digest {
			t.Errorf("%s: the answer is %d, %d bytes of sha256 %x beginning %.120s; fake-embedder.ts answered 200, sha256 %s, beginning %s",
				c.name, got.status, len(got.raw), digest, got.raw, c.digest, c.begins)
		}
	}
}

// TestTheCallsAreReadBackOldestFirst: GET /__fixture/calls answers {calls: []} before any call,
// and then every call, oldest first, each with its input type and its texts as they were sent.
func TestTheCallsAreReadBackOldestFirst(t *testing.T) {
	t.Parallel()
	s := newServerSide(t)
	t.Run("control-get-calls-empty", func(t *testing.T) {
		requireAnswer(t, "control-get-calls-empty", s.get(t, "/__fixture/calls"), `{"calls":[]}`)
	})
	t.Run("control-get-calls-recorded", func(t *testing.T) {
		s.embed(t, "search_document", "Quasar sightings log", "Octant calibration")
		s.embed(t, "search_query", "quasar")
		requireAnswer(t, "control-get-calls-recorded", s.get(t, "/__fixture/calls"),
			`{"calls":[{"input_type":"search_document","texts":["Quasar sightings log","Octant calibration"]},`+
				`{"input_type":"search_query","texts":["quasar"]}]}`)
	})
}

// TestAMarkerGroupsTextsTakeOneVector: PUT /__fixture/markers answers {ok: true}, and then every
// text that holds a word of one group anywhere in it, without regard to case, a query's and a
// document's alike, takes that group's one vector, while a text of another group or of none
// stays apart from it. A second seed replaces the groups wholesale.
func TestAMarkerGroupsTextsTakeOneVector(t *testing.T) {
	t.Parallel()
	t.Run("control-put-markers", func(t *testing.T) {
		s := newServerSide(t)
		requireAnswer(t, "control-put-markers", s.put(t, "/__fixture/markers", `[["Quasar","octant"],["harbour"]]`), `{"ok":true}`)
		documents := s.embed(t, "search_document", "Quasar sightings log", "OCTANT calibration", "quasars", "The Harbour wall", "Compilers and their passes")
		query := s.embed(t, "search_query", "quasar")
		for i, text := range []string{"OCTANT calibration", "quasars"} {
			if !slices.Equal(documents[i+1], documents[0]) {
				t.Errorf("the vector of %q is not the vector of %q: both hold a word of the first group", text, "Quasar sightings log")
			}
		}
		if !slices.Equal(query[0], documents[0]) {
			t.Errorf("the query quasar's vector is not its group's: a query and a document of one group take one vector")
		}
		requireApart(t, documents[0], documents[3], "the first group and the second")
		requireApart(t, documents[0], documents[4], "the first group and a text of none")

		requireAnswer(t, "control-put-markers", s.put(t, "/__fixture/markers", `[]`), `{"ok":true}`)
		again := s.embed(t, "search_document", "Quasar sightings log", "OCTANT calibration")
		requireApart(t, again[0], again[1], `"Quasar sightings log" and "OCTANT calibration" once no group is seeded`)
	})
}

// TestForgettingTheCallsKeepsTheMarkers: PUT /__fixture/calls, with the {} the harness sends or
// with no body, answers {ok: true} and forgets every call so far, and the groups seeded before it
// still hold.
func TestForgettingTheCallsKeepsTheMarkers(t *testing.T) {
	t.Parallel()
	t.Run("control-put-calls", func(t *testing.T) {
		for _, body := range []string{`{}`, ``} {
			s := newServerSide(t)
			s.mustSeed(t, "/__fixture/markers", `[["quasar","octant"]]`)
			s.embed(t, "search_query", "quasar")
			requireAnswer(t, "control-put-calls", s.put(t, "/__fixture/calls", body), `{"ok":true}`)
			requireAnswer(t, "control-get-calls-empty", s.get(t, "/__fixture/calls"), `{"calls":[]}`)
			vectors := s.embed(t, "search_document", "Quasar sightings log", "Octant calibration")
			if !slices.Equal(vectors[0], vectors[1]) {
				t.Errorf("PUT /__fixture/calls %q: the texts of the seeded group take two vectors, want the group kept", body)
			}
		}
	})
}

// TestResetForgetsTheCallsAndTheMarkers: PUT /__fixture/reset, with the {} the harness sends or
// with no body, answers {ok: true} and leaves the server as NewBedrockServer made it: no call
// recorded, and each text embedded as itself.
func TestResetForgetsTheCallsAndTheMarkers(t *testing.T) {
	t.Parallel()
	t.Run("control-put-reset", func(t *testing.T) {
		for _, body := range []string{`{}`, ``} {
			s := newServerSide(t)
			s.mustSeed(t, "/__fixture/markers", `[["quasar","octant"]]`)
			s.embed(t, "search_query", "quasar")
			requireAnswer(t, "control-put-reset", s.put(t, "/__fixture/reset", body), `{"ok":true}`)
			requireAnswer(t, "control-get-calls-empty", s.get(t, "/__fixture/calls"), `{"calls":[]}`)
			vectors := s.embed(t, "search_document", "Quasar sightings log", "Octant calibration")
			requireApart(t, vectors[0], vectors[1], `"Quasar sightings log" and "Octant calibration" after a reset`)
		}
	})
}

// TestHealthzAnswersEveryMethod: /healthz, the harness's readiness probe, answers {ok: true} to any
// method.
func TestHealthzAnswersEveryMethod(t *testing.T) {
	t.Parallel()
	t.Run("healthz", func(t *testing.T) {
		s := newServerSide(t)
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete} {
			got := s.do(t, method, "/healthz", "")
			if method == http.MethodHead {
				if got.status != http.StatusOK {
					t.Fatalf("HEAD /healthz = %d, want 200", got.status)
				}
				continue
			}
			requireAnswer(t, "healthz", got, `{"ok":true}`)
		}
	})
}

// TestEveryOtherRouteIsTheServersNotFound: any path the server does not serve, and a served path
// under another method, answers 404 {message: "not found"}.
func TestEveryOtherRouteIsTheServersNotFound(t *testing.T) {
	t.Parallel()
	t.Run("catch-all-404", func(t *testing.T) {
		s := newServerSide(t)
		for _, c := range []struct{ method, path, body string }{
			{http.MethodGet, "/", ""},
			{http.MethodGet, invokePath, ""},
			{http.MethodPut, invokePath, `{"texts":["a"]}`},
			{http.MethodPost, "/model/us.cohere.embed-v4%3A0/converse", `{"texts":["a"]}`},
			{http.MethodPost, "/models/us.cohere.embed-v4%3A0/invoke", `{"texts":["a"]}`},
			{http.MethodPost, "/__fixture/calls", `{}`},
			{http.MethodGet, "/__fixture/markers", ""},
			{http.MethodDelete, "/__fixture/reset", ""},
			{http.MethodPut, "/__fixture/no-such-fixture", `{}`},
		} {
			requireAnswer(t, "catch-all-404", s.do(t, c.method, c.path, c.body), `{"message":"not found"}`)
		}
		requireAnswer(t, "control-get-calls-empty", s.get(t, "/__fixture/calls"), `{"calls":[]}`)
	})
}

// TestEveryControlBodyRefusesWhatItDoesNotKnow: each control route that takes a body refuses, 400
// invalid_fixture naming the route, a member it does not know, by its name, and a body of another
// shape, or that holds a second value; the state the server held before stays as it was. The
// markers body is a list of lists of words, which has no member, so its refusals are of shape.
func TestEveryControlBodyRefusesWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	t.Run("control-invalid-body", func(t *testing.T) {
		s := newServerSide(t)
		s.mustSeed(t, "/__fixture/markers", `[["quasar","octant"]]`)
		s.embed(t, "search_query", "quasar")
		refused := func(path, body string) string {
			t.Helper()
			got := s.put(t, path, body)
			refusal, _ := got.body.(map[string]any)
			message, _ := refusal["error"].(string)
			if got.status != declaredStatus("control-invalid-body") || refusal["code"] != invalidFixtureCode || len(refusal) != 2 ||
				!strings.HasPrefix(message, "PUT "+path+": ") {
				t.Errorf("PUT %s %q = %d %s, want 400 {code: invalid_fixture, error} naming the route", path, body, got.status, got.raw)
			}
			return message
		}
		for _, c := range []struct{ path, body, member string }{
			{"/__fixture/calls", `{"calls":[]}`, "calls"},
			{"/__fixture/reset", `{"markers":[]}`, "markers"},
			{"/__fixture/reset", `{"everything":true}`, "everything"},
		} {
			if message := refused(c.path, c.body); !strings.Contains(message, `"`+c.member+`"`) {
				t.Errorf("PUT %s %s refused with %q, want the error to name the member %q", c.path, c.body, message, c.member)
			}
		}
		for _, c := range []struct{ path, body string }{
			{"/__fixture/markers", `{"markers":[["harbour"]]}`},
			{"/__fixture/markers", `[["harbour"],"quay"]`},
			{"/__fixture/markers", `[["harbour",1]]`},
			{"/__fixture/markers", `[["harbour"]] [["quay"]]`},
			{"/__fixture/markers", `not json`},
			{"/__fixture/markers", ``},
			{"/__fixture/calls", `[]`},
			{"/__fixture/calls", `{} {}`},
			{"/__fixture/reset", `not json`},
		} {
			refused(c.path, c.body)
		}
		requireAnswer(t, "control-get-calls-recorded", s.get(t, "/__fixture/calls"), `{"calls":[{"input_type":"search_query","texts":["quasar"]}]}`)
		vectors := s.embed(t, "search_document", "Quasar sightings log", "Octant calibration", "The harbour wall")
		if !slices.Equal(vectors[0], vectors[1]) {
			t.Errorf("after the refused bodies, the texts of the group seeded before them take two vectors, want the group kept")
		}
		requireApart(t, vectors[0], vectors[2], "the seeded group and a text no refused body seeded")
	})
}

// TestAnInvokeBodyRefusesAMemberTheClientDoesNotSend: an invoke body that names a member Dispatch's
// client does not send (embed's bedrockEmbedRequest: input_type, texts, embedding_types and
// output_dimension), a member of Bedrock's (truncate) or one renamed, is refused 400
// ValidationException, as Bedrock refuses a malformed body, with a message naming it; so is a body
// of another shape, or that holds a second value. None is recorded as a call.
func TestAnInvokeBodyRefusesAMemberTheClientDoesNotSend(t *testing.T) {
	t.Parallel()
	t.Run("invoke-invalid-body", func(t *testing.T) {
		s := newServerSide(t)
		refused := func(body string) string {
			t.Helper()
			got := s.do(t, http.MethodPost, invokePath, body)
			refusal, _ := got.body.(map[string]any)
			message, _ := refusal["message"].(string)
			if got.status != declaredStatus("invoke-invalid-body") || got.errorType != "ValidationException" || len(refusal) != 1 ||
				!strings.HasPrefix(message, "Malformed input request: ") {
				t.Errorf("POST %s %q = %d (X-Amzn-ErrorType %q) %s, want 400 ValidationException {message}", invokePath, body, got.status, got.errorType, got.raw)
			}
			return message
		}
		for _, c := range []struct{ body, member string }{
			{`{"input_type":"search_query","texts":["a"],"embedding_types":["float"],"output_dimension":1536,"truncate":"END"}`, "truncate"},
			{`{"input_type":"search_query","text":["a"],"embedding_types":["float"],"output_dimension":1536}`, "text"},
			{`{"inputType":"search_query","texts":["a"]}`, "inputType"},
		} {
			if message := refused(c.body); !strings.Contains(message, `"`+c.member+`"`) {
				t.Errorf("POST %s %s refused with %q, want the message to name the member %q", invokePath, c.body, message, c.member)
			}
		}
		for _, body := range []string{`not json`, ``, `{"texts":"a"}`, `{"texts":["a"]} {"texts":["b"]}`, `[]`} {
			refused(body)
		}
		requireAnswer(t, "control-get-calls-empty", s.get(t, "/__fixture/calls"), `{"calls":[]}`)
	})
}
