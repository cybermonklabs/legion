package embed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/testport"
)

const testAzureKey = "test-azure-key-never-in-errors"

// azureVector is a DefaultDimension-wide vector whose first component is mark, so a test can tell
// which input it was answered for.
func azureVector(mark float32) []float32 {
	v := make([]float32, DefaultDimension)
	v[0] = mark
	return v
}

// azureAnswer renders Azure's Get Embeddings response with one item per index, in the order
// given, each vector marked with its own index. It runs inside a test server's handler, so it
// takes no *testing.T: encoding ints and finite floats cannot fail.
func azureAnswer(indices ...int) []byte {
	type item struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	}
	data := make([]item, len(indices))
	for i, index := range indices {
		data[i] = item{Index: index, Embedding: azureVector(float32(index))}
	}
	body, _ := json.Marshal(map[string]any{"object": "list", "data": data, "model": "embed-v-4-0"})
	return body
}

// testAzureClient builds an AzureClient against server's "/models" base with the key form of
// credential unless cfg sets the token form.
func testAzureClient(t *testing.T, server *httptest.Server, cfg AzureConfig) *AzureClient {
	t.Helper()
	cfg.Endpoint = server.URL + "/models"
	if cfg.Deployment == "" {
		cfg.Deployment = "embed-v-4-0"
	}
	if cfg.TokensPerMinute == 0 {
		cfg.TokensPerMinute = 300_000
	}
	if cfg.Tokens == nil && cfg.APIKey == "" {
		cfg.APIKey = testAzureKey
	}
	cfg.HTTPClient = server.Client()
	client, err := NewAzure(cfg)
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	return client
}

type staticTokens struct {
	token string
	err   error
}

func (s staticTokens) Token(context.Context) (string, error) { return s.token, s.err }

// TestAzureEmbedSendsTheDocumentedRequestForBothInputTypes checks the request field by field: the
// route and api-version, the deployment as model, Azure's names for the two input types, 1536
// dimensions, float encoding, and nothing else in the body.
func TestAzureEmbedSendsTheDocumentedRequestForBothInputTypes(t *testing.T) {
	for _, tc := range []struct {
		inputType InputType
		want      string
	}{
		{InputDocument, "document"},
		{InputQuery, "query"},
	} {
		t.Run(string(tc.inputType), func(t *testing.T) {
			var gotMethod, gotPath, gotVersion, gotContentType, gotKey, gotAuthorization string
			var gotBody map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath, gotVersion = r.Method, r.URL.Path, r.URL.Query().Get("api-version")
				gotContentType = r.Header.Get("Content-Type")
				gotKey, gotAuthorization = r.Header.Get("api-key"), r.Header.Get("Authorization")
				if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
					t.Errorf("decode request body: %v", err)
				}
				_, _ = w.Write(azureAnswer(0, 1))
			}))
			defer server.Close()

			client := testAzureClient(t, server, AzureConfig{Deployment: "my-deployment"})
			if _, err := client.Embed(context.Background(), []string{"first", "second"}, tc.inputType); err != nil {
				t.Fatalf("Embed: %v", err)
			}
			if gotMethod != http.MethodPost || gotPath != "/models/embeddings" || gotVersion != "2024-05-01-preview" {
				t.Errorf("request = %s %s api-version=%q, want POST /models/embeddings api-version=2024-05-01-preview", gotMethod, gotPath, gotVersion)
			}
			if gotContentType != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", gotContentType)
			}
			if gotKey != testAzureKey || gotAuthorization != "" {
				t.Errorf("api-key = %q, Authorization = %q; want the key in api-key and no Authorization", gotKey, gotAuthorization)
			}
			want := map[string]any{
				"model":           "my-deployment",
				"input":           []any{"first", "second"},
				"input_type":      tc.want,
				"dimensions":      float64(1536),
				"encoding_format": "float",
			}
			if !reflect.DeepEqual(gotBody, want) {
				t.Errorf("request body = %v, want %v", gotBody, want)
			}
		})
	}
}

// A client with a query deployment embeds each search query (InputQuery) through it and each
// passage (InputDocument) through its deployment, both at the set's size (the request's
// dimensions), and its identity is the passage deployment's alone: a query deployment serves a
// model that shares the passage model's space, as Cohere Embed v5 Fast shares Embed v5 Pro's
// (RC5 of dispatch://INFRA-5538), so its query vectors rank the vectors stored under that
// identity. The control is the same client without a query deployment: its queries go to the
// deployment, under the same identity.
func TestAQueryDeploymentEmbedsQueriesUnderThePassageIdentity(t *testing.T) {
	const size = 1024
	type sent struct {
		model      string
		inputType  string
		dimensions int
	}
	var requests []sent
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body azureEmbedRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		requests = append(requests, sent{model: body.Model, inputType: body.InputType, dimensions: body.Dimensions})
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		data := make([]item, len(body.Input))
		for i := range data {
			data[i] = item{Index: i, Embedding: make([]float32, body.Dimensions)}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
	}))
	defer server.Close()
	identities := map[string]bool{}
	for _, tc := range []struct {
		name, queryDeployment, queriedModel string
	}{
		{"with a query deployment", "embed-v-5-fast", "embed-v-5-fast"},
		{"without one", "", "embed-v-5-pro"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests = nil
			client := testAzureClient(t, server, AzureConfig{Deployment: "embed-v-5-pro", QueryDeployment: tc.queryDeployment, Dimensions: size})
			if place, model := IdentityPlace(client.Identity()); place != PlaceAzure || model != "embed-v-5-pro" {
				t.Errorf("Identity() = %q, which names %s and %s; want Azure and the passage deployment embed-v-5-pro", client.Identity(), place, model)
			}
			identities[client.Identity()] = true
			for _, inputType := range []InputType{InputDocument, InputQuery} {
				vectors, err := client.Embed(context.Background(), []string{"a text"}, inputType)
				if err != nil || len(vectors) != 1 || len(vectors[0]) != size {
					t.Fatalf("Embed(%s) = %d vectors, %v; want one %d-wide vector", inputType, len(vectors), err, size)
				}
			}
			want := []sent{{"embed-v-5-pro", "document", size}, {tc.queriedModel, "query", size}}
			if !reflect.DeepEqual(requests, want) {
				t.Errorf("requests %+v, want the passage to the deployment and the query to %s, each at %d dimensions: %+v", requests, tc.queriedModel, size, want)
			}
		})
	}
	if len(identities) != 1 {
		t.Errorf("identities %v: a query deployment changed the client's identity, want the passage deployment's alone", identities)
	}
}

// An endpoint that carries a made-up token as its user name, with nothing listening: the error is
// the failure's class alone and holds no part of the token, though net/http's error quotes the
// request URL with only a password masked. Boot refuses such a DISPATCH_AZURE_EMBED_ENDPOINT (and
// the client one with a query); the client prints none of it all the same.
func TestAzureEmbedPrintsNoTokenOfTheEndpointOnAFailedCall(t *testing.T) {
	const token = "madeUpEmbedToken0123"
	client, err := NewAzure(AzureConfig{
		Endpoint:        "http://" + token + "@" + testport.Refused(t) + "/models",
		Deployment:      "embed-v-4-0",
		TokensPerMinute: 300_000,
		APIKey:          testAzureKey,
	})
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	_, err = client.Embed(t.Context(), []string{"a text"}, InputDocument)
	if err == nil || err.Error() != "embed: azure embeddings: connection refused" {
		t.Fatalf("Embed = %v, want the failed call's class alone", err)
	}
	if strings.Contains(err.Error(), token[:10]) {
		t.Errorf("Embed = %q, which holds part of the token", err)
	}
}

// A clean endpoint's failed call prints the failure itself, without net/http's quote of the URL
// and its api-version query: a refused dial names the address it dialled, and a TLS failure the
// certificate's fault, which the operator reads to fix it, where the class alone said "TLS failed".
func TestAzureEmbedPrintsTheFailureOfACleanEndpoint(t *testing.T) {
	refused := testport.Refused(t)
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(tlsServer.Close)
	for endpoint, want := range map[string]string{
		"http://" + refused + "/models": "embed: azure embeddings: dial tcp " + refused + ": connect: connection refused",
		tlsServer.URL + "/models":       "embed: azure embeddings: tls: failed to verify certificate: x509: ",
	} {
		client, err := NewAzure(AzureConfig{Endpoint: endpoint, Deployment: "embed-v-4-0", TokensPerMinute: 300_000, APIKey: testAzureKey})
		if err != nil {
			t.Fatalf("NewAzure: %v", err)
		}
		if _, err = client.Embed(t.Context(), []string{"a text"}, InputDocument); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("Embed at %s = %v, want %q", endpoint, err, want)
		}
	}
}

func TestAzureEmbedSendsABearerTokenInTheKeylessForm(t *testing.T) {
	var gotKey, gotAuthorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotAuthorization = r.Header.Get("api-key"), r.Header.Get("Authorization")
		_, _ = w.Write(azureAnswer(0))
	}))
	defer server.Close()
	client := testAzureClient(t, server, AzureConfig{Tokens: staticTokens{token: "entra-access-token"}})
	if _, err := client.Embed(context.Background(), []string{"x"}, InputQuery); err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if gotAuthorization != "Bearer entra-access-token" || gotKey != "" {
		t.Errorf("Authorization = %q, api-key = %q; want the bearer token and no api-key", gotAuthorization, gotKey)
	}
}

// TestAzureEmbedFailsWithoutACallWhenSignInFails proves a token source's failure is a plain,
// non-throttled error, and no unauthenticated request goes out in its place.
func TestAzureEmbedFailsWithoutACallWhenSignInFails(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer server.Close()
	client := testAzureClient(t, server, AzureConfig{Tokens: staticTokens{err: errors.New("simulated sign-in failure")}})
	_, err := client.Embed(context.Background(), []string{"x"}, InputDocument)
	if err == nil || !strings.Contains(err.Error(), "simulated sign-in failure") || IsThrottled(err) {
		t.Fatalf("Embed error = %v, want the sign-in failure, not throttled", err)
	}
	if called {
		t.Error("Embed called Azure after sign-in failed")
	}
}

func TestAzureEmbedPlacesVectorsByIndexNotByPosition(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(azureAnswer(2, 0, 1))
	}))
	defer server.Close()
	vectors, err := testAzureClient(t, server, AzureConfig{}).Embed(context.Background(), []string{"a", "b", "c"}, InputDocument)
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	for i, v := range vectors {
		if len(v) != DefaultDimension || v[0] != float32(i) {
			t.Errorf("vectors[%d] is the vector Azure gave index %v, want index %d's", i, v[0], i)
		}
	}
}

func TestAzureEmbedOfZeroTextsAnswersNilWithoutACall(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer server.Close()
	vectors, err := testAzureClient(t, server, AzureConfig{}).Embed(context.Background(), nil, InputDocument)
	if err != nil || vectors != nil {
		t.Fatalf("Embed(nil) = %v, %v, want nil, nil", vectors, err)
	}
	if called {
		t.Error("Embed(nil) made an HTTP call; it should return before building one")
	}
}

func TestAzureEmbedRefusesMoreThanTheBatchLimit(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer server.Close()
	client := testAzureClient(t, server, AzureConfig{})
	texts := make([]string, client.Limits().MaxBatchTexts+1)
	for i := range texts {
		texts[i] = "x"
	}
	if _, err := client.Embed(context.Background(), texts, InputDocument); err == nil {
		t.Fatal("Embed with one text past the batch limit: want an error, got nil")
	}
	if called {
		t.Error("Embed past the batch limit made an HTTP call")
	}
}

// TestAzureEmbedClassifiesStatuses: a 429 and a 503 are throttles; a 408 and every other 5xx are
// outages, which IsOutage marks and IsThrottled does not (embedqueue still bisects and confirms
// them with its canary, since one may be a text Azure fails on every time); every other failure
// is neither; and each error names the status and Azure's error code but never the key or the
// texts.
func TestAzureEmbedClassifiesStatuses(t *testing.T) {
	for _, tc := range []struct {
		status    int
		code      string
		throttled bool
		outage    bool
	}{
		{http.StatusTooManyRequests, "RateLimitReached", true, false},
		{http.StatusServiceUnavailable, "ServiceUnavailable", true, false},
		{http.StatusRequestTimeout, "Timeout", false, true},
		{http.StatusInternalServerError, "InternalServerError", false, true},
		{http.StatusNotImplemented, "NotImplemented", false, true},
		{http.StatusBadGateway, "BadGateway", false, true},
		{http.StatusGatewayTimeout, "Timeout", false, true},
		{http.StatusHTTPVersionNotSupported, "HTTPVersionNotSupported", false, true},
		{http.StatusBadRequest, "InvalidRequest", false, false},
		{http.StatusUnauthorized, "PermissionDenied", false, false},
		{http.StatusNotFound, "DeploymentNotFound", false, false},
		{http.StatusConflict, "Conflict", false, false},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"error":{"code":"` + tc.code + `","message":"simulated, quoting secret-text-to-embed"}}`))
			}))
			defer server.Close()
			_, err := testAzureClient(t, server, AzureConfig{}).Embed(context.Background(), []string{"secret-text-to-embed"}, InputDocument)
			if err == nil {
				t.Fatal("Embed: want an error, got nil")
			}
			if got := IsThrottled(err); got != tc.throttled {
				t.Errorf("IsThrottled(%v) = %v, want %v", err, got, tc.throttled)
			}
			if got := IsOutage(err); got != tc.outage {
				t.Errorf("IsOutage(%v) = %v, want %v", err, got, tc.outage)
			}
			text := err.Error()
			if !strings.Contains(text, http.StatusText(tc.status)) || !strings.Contains(text, tc.code) {
				t.Errorf("error %q does not name status %d and code %s", text, tc.status, tc.code)
			}
			if strings.Contains(text, testAzureKey) || strings.Contains(text, "secret-text-to-embed") {
				t.Errorf("error %q carries the key or the text", text)
			}
		})
	}
}

// An error body that names no code, such as a gateway's page, still names the status, and a 502
// is an outage, not a throttle.
func TestAzureEmbedNamesTheStatusOfAnErrorWithoutACode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("<html>bad gateway</html>"))
	}))
	defer server.Close()
	_, err := testAzureClient(t, server, AzureConfig{}).Embed(context.Background(), []string{"x"}, InputDocument)
	if err == nil || !strings.Contains(err.Error(), "502") || IsThrottled(err) || !IsOutage(err) {
		t.Fatalf("Embed error = %v, want an outage, unthrottled, naming HTTP 502", err)
	}
}

// TestAzureEmbedRefusesAMalformedAnswer: an answer that does not hold exactly one 1536-wide
// vector for each text, each at its own index, is an error rather than vectors stored at the
// wrong row or the wrong width.
func TestAzureEmbedRefusesAMalformedAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"too few", `{"data":[{"index":0,"embedding":` + vectorJSON(DefaultDimension) + `}]}`, "1 embeddings for 2 texts"},
		{"too many", `{"data":[{"index":0,"embedding":` + vectorJSON(DefaultDimension) + `},{"index":1,"embedding":` + vectorJSON(DefaultDimension) + `},{"index":2,"embedding":` + vectorJSON(DefaultDimension) + `}]}`, "3 embeddings for 2 texts"},
		{"narrow", `{"data":[{"index":0,"embedding":` + vectorJSON(DefaultDimension) + `},{"index":1,"embedding":` + vectorJSON(1024) + `}]}`, "1024-wide"},
		{"wide", `{"data":[{"index":0,"embedding":` + vectorJSON(DefaultDimension+1) + `},{"index":1,"embedding":` + vectorJSON(DefaultDimension) + `}]}`, "1537-wide"},
		{"duplicate index", `{"data":[{"index":1,"embedding":` + vectorJSON(DefaultDimension) + `},{"index":1,"embedding":` + vectorJSON(DefaultDimension) + `}]}`, "index 1 twice"},
		{"out-of-range index", `{"data":[{"index":0,"embedding":` + vectorJSON(DefaultDimension) + `},{"index":2,"embedding":` + vectorJSON(DefaultDimension) + `}]}`, "index 2 for 2 texts"},
		{"missing index", `{"data":[{"index":0,"embedding":` + vectorJSON(DefaultDimension) + `},{"embedding":` + vectorJSON(DefaultDimension) + `}]}`, "no index"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			vectors, err := testAzureClient(t, server, AzureConfig{}).Embed(context.Background(), []string{"a", "b"}, InputDocument)
			if err == nil || !strings.Contains(err.Error(), tc.want) || vectors != nil {
				t.Fatalf("Embed = %d vectors, error %v; want no vectors and an error naming %q", len(vectors), err, tc.want)
			}
			if IsThrottled(err) {
				t.Errorf("IsThrottled(%v) = true, want false", err)
			}
		})
	}
}

// TestAzureEmbedRefusesAnAnswerOverTheBodyCap: a 200 whose body runs past azureResponseBodyLimit
// is an error naming the cap, not a decode of as much as the cap allows, and not a throttle; the
// error carries none of the body.
func TestAzureEmbedRefusesAnAnswerOverTheBodyCap(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","model":"` + strings.Repeat("m", azureResponseBodyLimit) + `","data":[]}`))
	}))
	defer server.Close()
	vectors, err := testAzureClient(t, server, AzureConfig{}).Embed(context.Background(), []string{"a"}, InputDocument)
	if err == nil || vectors != nil {
		t.Fatalf("Embed = %d vectors, error %v; want no vectors and an error", len(vectors), err)
	}
	if IsThrottled(err) {
		t.Errorf("IsThrottled(%v) = true, want false", err)
	}
	if text := err.Error(); !strings.Contains(text, strconv.Itoa(azureResponseBodyLimit)) || strings.Contains(text, "mmmm") {
		t.Errorf("error %q does not name the %d-byte cap, or carries the body", text, azureResponseBodyLimit)
	}
}

func vectorJSON(width int) string {
	body, _ := json.Marshal(make([]float32, width))
	return string(body)
}

// TestAzureEmbedSendsAMaxInputCharsTextWhole proves a body at Dispatch's own limit reaches Azure
// whole: the server counts the runes it got.
func TestAzureEmbedSendsAMaxInputCharsTextWhole(t *testing.T) {
	full := longText()
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body azureEmbedRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		if len(body.Input) == 1 {
			got = body.Input[0]
		}
		_, _ = w.Write(azureAnswer(0))
	}))
	defer server.Close()
	if _, err := testAzureClient(t, server, AzureConfig{}).Embed(context.Background(), []string{full}, InputDocument); err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if n := utf8.RuneCountInString(got); n != 32000 || got != full {
		t.Errorf("server received %d runes (equal to the text sent: %v), want all 32000", n, got == full)
	}
}

func TestAzureEmbedTruncatesAnOverlongTextByRunes(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body azureEmbedRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = body.Input[0]
		_, _ = w.Write(azureAnswer(0))
	}))
	defer server.Close()
	overlong := strings.Repeat("é", MaxInputRunes+100)
	if _, err := testAzureClient(t, server, AzureConfig{}).Embed(context.Background(), []string{overlong}, InputDocument); err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if n := utf8.RuneCountInString(got); n != MaxInputRunes || !utf8.ValidString(got) {
		t.Errorf("server received %d runes (valid UTF-8: %v), want %d", n, utf8.ValidString(got), MaxInputRunes)
	}
}

func TestAzureIdentityAndLimitsAreAzuresOwn(t *testing.T) {
	client, err := NewAzure(AzureConfig{
		Endpoint:        "https://Example-Resource.services.ai.azure.com/models/",
		Deployment:      "embed-v-4-0",
		TokensPerMinute: 300_000,
		APIKey:          "k",
	})
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	if got, want := client.Identity(), "azure:example-resource.services.ai.azure.com/embed-v-4-0"; got != want {
		t.Errorf("Identity() = %q, want %q", got, want)
	}
	if got, want := client.Limits(), (Limits{MaxBatchTexts: 96, MaxBatchBytes: 320_000, BackgroundTokensPerMinute: 200_000}); got != want {
		t.Errorf("Limits() = %+v, want %+v", got, want)
	}
	if got, want := client.url, "https://Example-Resource.services.ai.azure.com/models/embeddings?api-version=2024-05-01-preview"; got != want {
		t.Errorf("request URL = %q, want %q", got, want)
	}
}

func TestNewAzureRefusesAMisshapenConfig(t *testing.T) {
	valid := AzureConfig{
		Endpoint:        "https://example.services.ai.azure.com/models",
		Deployment:      "embed-v-4-0",
		TokensPerMinute: 300_000,
		APIKey:          "k",
	}
	if _, err := NewAzure(valid); err != nil {
		t.Fatalf("NewAzure(a valid config): %v", err)
	}
	for _, tc := range []struct {
		name   string
		change func(*AzureConfig)
	}{
		{"no endpoint", func(c *AzureConfig) { c.Endpoint = "" }},
		{"relative endpoint", func(c *AzureConfig) { c.Endpoint = "example.services.ai.azure.com/models" }},
		{"unparsable endpoint", func(c *AzureConfig) { c.Endpoint = "https://exa mple/%zz" }},
		{"endpoint with a query", func(c *AzureConfig) { c.Endpoint += "?api-version=1" }},
		{"no deployment", func(c *AzureConfig) { c.Deployment = "" }},
		{"zero quota", func(c *AzureConfig) { c.TokensPerMinute = 0 }},
		{"negative quota", func(c *AzureConfig) { c.TokensPerMinute = -1 }},
		{"negative size", func(c *AzureConfig) { c.Dimensions = -1 }},
		{"no credential", func(c *AzureConfig) { c.APIKey = "" }},
		{"both credentials", func(c *AzureConfig) { c.Tokens = staticTokens{token: "t"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.change(&cfg)
			if _, err := NewAzure(cfg); err == nil {
				t.Errorf("NewAzure(%s): want an error, got nil", tc.name)
			}
		})
	}
}

// TestAzureEmbedNeverFollowsARedirectWithTheCredential: a service that answers 3xx - or anyone
// able to answer for it - must not have this process present the deployment's credential to a
// host it was never configured with. net/http strips Authorization across domains but strips
// api-key from nothing, so the client refuses the redirect instead: the second host is never
// called, and the call fails on the 302 as it fails on any other non-2xx. Both forms of
// credential are tried, because each is sent in a header of its own.
func TestAzureEmbedNeverFollowsARedirectWithTheCredential(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  AzureConfig
	}{
		{"the key form", AzureConfig{APIKey: testAzureKey}},
		{"the keyless form", AzureConfig{Tokens: staticTokens{token: "entra-access-token"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			var gotKey, gotAuthorization string
			other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				gotKey, gotAuthorization = r.Header.Get("api-key"), r.Header.Get("Authorization")
				_, _ = w.Write(azureAnswer(0))
			}))
			defer other.Close()
			redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL+"/models/embeddings", http.StatusFound)
			}))
			defer redirecting.Close()

			client := testAzureClient(t, redirecting, tc.cfg)
			_, err := client.Embed(context.Background(), []string{"x"}, InputQuery)
			if calls != 0 {
				t.Fatalf("the other host served %d calls (api-key %q, Authorization %q), want none: no redirect is followed",
					calls, gotKey, gotAuthorization)
			}
			if err == nil {
				t.Fatal("Embed followed the redirect and answered no error, want the 302 refused")
			}
		})
	}
}

// TestNewAzureLeavesTheCallersClientAlone: the client a caller passes is the caller's, so
// refusing redirects is set on a copy of it. A test's own httptest client would otherwise stop
// following redirects for everything else that test does with it.
func TestNewAzureLeavesTheCallersClientAlone(t *testing.T) {
	caller := &http.Client{}
	if _, err := NewAzure(AzureConfig{
		Endpoint:        "https://resource.services.ai.azure.com/models",
		Deployment:      "embed-v-4-0",
		TokensPerMinute: 300_000,
		APIKey:          testAzureKey,
		HTTPClient:      caller,
	}); err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	if caller.CheckRedirect != nil {
		t.Error("NewAzure wrote CheckRedirect onto the caller's own client, want it set on a copy")
	}
}

// hangingServer answers no request: each handler reads the request whole, so net/http watches its
// connection and ends the request's context when the client gives up, and waits for that or for
// the test's end, which releases it before the server closes.
func hangingServer(t *testing.T) *httptest.Server {
	t.Helper()
	ended := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-ended:
		}
	}))
	t.Cleanup(func() {
		close(ended)
		server.Close()
	})
	return server
}

// A call to Azure that runs out of time while its caller still waits - here the HTTP client's own
// timeout - is an outage (IsOutage) and no throttle: Azure did not answer in time. A call whose
// caller's own context ended first is neither: the caller left, which says nothing of Azure.
func TestAzureEmbedMarksACallThatRanOutOfTimeAnOutage(t *testing.T) {
	t.Run("the client's timeout", func(t *testing.T) {
		server := hangingServer(t)
		server.Client().Timeout = 100 * time.Millisecond
		_, err := testAzureClient(t, server, AzureConfig{}).Embed(context.Background(), []string{"x"}, InputDocument)
		if err == nil || !IsOutage(err) || IsThrottled(err) {
			t.Fatalf("Embed error = %v (outage %v, throttled %v), want an outage and no throttle", err, IsOutage(err), IsThrottled(err))
		}
	})
	t.Run("the caller's own deadline", func(t *testing.T) {
		server := hangingServer(t)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := testAzureClient(t, server, AzureConfig{}).Embed(ctx, []string{"x"}, InputDocument)
		if !errors.Is(err, context.DeadlineExceeded) || IsOutage(err) {
			t.Fatalf("Embed error = %v (outage %v), want the caller's context.DeadlineExceeded and no outage", err, IsOutage(err))
		}
	})
}

// timedOutError is a network error that names itself a timeout, as net/http's client timeout does.
type timedOutError struct{}

func (timedOutError) Error() string   { return "simulated: i/o timeout" }
func (timedOutError) Timeout() bool   { return true }
func (timedOutError) Temporary() bool { return true }

// timedOut reads a deadline or a network timeout, wrapped or not, as a call that ran out of time,
// and nothing else; and nothing at all once the caller's own context has ended.
func TestTimedOutIsADeadlineOrATimeoutWhileTheCallerWaits(t *testing.T) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	readTimeout := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ETIMEDOUT)}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"a deadline", context.Background(), fmt.Errorf("embed: azure embeddings: %w", context.DeadlineExceeded), true},
		{"a network timeout", context.Background(), fmt.Errorf("embed: bedrock invoke model: %w", timedOutError{}), true},
		{"a read timeout wrapped by the transport's read loop", context.Background(), &url.Error{Op: "Post", URL: "https://example.invalid/embeddings", Err: fmt.Errorf("readLoopPeekFailLocked: %w", readTimeout)}, true},
		{"another failure", context.Background(), errors.New("embed: azure embeddings: connection refused"), false},
		{"a cancellation", context.Background(), context.Canceled, false},
		{"no failure", context.Background(), nil, false},
		{"a deadline after the caller left", ended, context.DeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := timedOut(tc.ctx, tc.err); got != tc.want {
				t.Errorf("timedOut(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
