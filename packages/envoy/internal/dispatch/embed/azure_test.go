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
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/azurefoundry"
)

const testAzureKey = "test-azure-key-never-in-errors"

func azureVector(mark float32) []float32 {
	v := make([]float32, Dimension)
	v[0] = mark
	return v
}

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

func TestAzureEmbedSendsTheDocumentedRequestForBothInputTypes(t *testing.T) {
	for _, tc := range []struct {
		inputType InputType
		want      string
	}{
		{InputDocument, "document"},
		{InputQuery, "query"},
	} {
		t.Run(string(tc.inputType), func(t *testing.T) {
			var gotMethod, gotPath, gotVersion, gotKey, gotAuthorization string
			var gotBody map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath, gotVersion = r.Method, r.URL.Path, r.URL.Query().Get("api-version")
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
		if len(v) != Dimension || v[0] != float32(i) {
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
				_, _ = w.Write([]byte(`{"error":{"code":"` + tc.code + `"}}`))
			}))
			defer server.Close()
			_, err := testAzureClient(t, server, AzureConfig{}).Embed(context.Background(), []string{"a text"}, InputDocument)
			var failed *azurefoundry.Error
			if !errors.As(err, &failed) || failed.Status != tc.status || failed.Code != tc.code {
				t.Fatalf("Embed = %#v, want the poster's refusal of HTTP %d with code %s", err, tc.status, tc.code)
			}
			if got := IsThrottled(err); got != tc.throttled {
				t.Errorf("IsThrottled(%v) = %v, want %v", err, got, tc.throttled)
			}
			if got := IsOutage(err); got != tc.outage {
				t.Errorf("IsOutage(%v) = %v, want %v", err, got, tc.outage)
			}
		})
	}
}

func TestAzureEmbedRefusesAMalformedAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"too few", `{"data":[{"index":0,"embedding":` + vectorJSON(Dimension) + `}]}`, "1 embeddings for 2 texts"},
		{"too many", `{"data":[{"index":0,"embedding":` + vectorJSON(Dimension) + `},{"index":1,"embedding":` + vectorJSON(Dimension) + `},{"index":2,"embedding":` + vectorJSON(Dimension) + `}]}`, "3 embeddings for 2 texts"},
		{"narrow", `{"data":[{"index":0,"embedding":` + vectorJSON(Dimension) + `},{"index":1,"embedding":` + vectorJSON(1024) + `}]}`, "1024-wide"},
		{"wide", `{"data":[{"index":0,"embedding":` + vectorJSON(Dimension+1) + `},{"index":1,"embedding":` + vectorJSON(Dimension) + `}]}`, "1537-wide"},
		{"duplicate index", `{"data":[{"index":1,"embedding":` + vectorJSON(Dimension) + `},{"index":1,"embedding":` + vectorJSON(Dimension) + `}]}`, "index 1 twice"},
		{"out-of-range index", `{"data":[{"index":0,"embedding":` + vectorJSON(Dimension) + `},{"index":2,"embedding":` + vectorJSON(Dimension) + `}]}`, "index 2 for 2 texts"},
		{"missing index", `{"data":[{"index":0,"embedding":` + vectorJSON(Dimension) + `},{"embedding":` + vectorJSON(Dimension) + `}]}`, "no index"},
		{"past the embedder's cap", `{"data":[],"pad":"` + strings.Repeat("x", azureResponseBodyLimit) + `"}`, "embed: azure embeddings: answer exceeds 16777216 bytes"},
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

func vectorJSON(width int) string {
	body, _ := json.Marshal(make([]float32, width))
	return string(body)
}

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
		{"no deployment", func(c *AzureConfig) { c.Deployment = "" }},
		{"zero quota", func(c *AzureConfig) { c.TokensPerMinute = 0 }},
		{"negative quota", func(c *AzureConfig) { c.TokensPerMinute = -1 }},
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

type timedOutError struct{}

func (timedOutError) Error() string   { return "simulated: i/o timeout" }
func (timedOutError) Timeout() bool   { return true }
func (timedOutError) Temporary() bool { return true }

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
