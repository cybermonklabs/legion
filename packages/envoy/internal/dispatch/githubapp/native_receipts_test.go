package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/logtest"
)

type nativeAnswerTransport struct {
	body      string
	err       error
	bodyError bool
}

func (f nativeAnswerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Path != "/graphql" {
		return http.DefaultTransport.RoundTrip(request)
	}
	if f.err != nil {
		return nil, f.err
	}
	var body io.ReadCloser = io.NopCloser(strings.NewReader(f.body))
	if f.bodyError {
		body = &nativeErrorBody{Reader: strings.NewReader(f.body)}
	}
	return &http.Response{StatusCode: 200, Body: body, Header: http.Header{"X-Ratelimit-Resource": {"graphql"}}}, nil
}

type nativeErrorBody struct{ io.Reader }

func (b *nativeErrorBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		return n, errors.New("body transfer ended after the received JSON")
	}
	return n, err
}
func (*nativeErrorBody) Close() error { return nil }

func TestNativeReceiptClientRetainsAnswersAndAttemptCounts(t *testing.T) {
	for _, row := range []struct {
		name      string
		transport nativeAnswerTransport
		unknown   bool
		price     bool
		outcome   string
	}{
		{"priced_answer", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7},"private":"not logged"}}`}, false, true, "priced"},
		{"priced_body_and_error", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7}}}`, bodyError: true}, false, true, "priced"},
		{"priced_oversized_body", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7}}}` + strings.Repeat(" ", responseLimit)}, false, true, "priced"},
		{"unpriced_answer", nativeAnswerTransport{body: `{"data":{}}`}, false, false, "unpriced"},
		{"unknown_installation", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7}}}`}, true, true, "priced"},
		{"unanswered", nativeAnswerTransport{err: errors.New("connection lost")}, false, false, "transport"},
		{"timeout", nativeAnswerTransport{err: context.DeadlineExceeded}, false, false, "timeout"},
		{"priced_timeout", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7}},"errors":[{"type":"TIMEOUT","message":"query timed out"}]}`}, false, true, "timeout"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var out logtest.Buffer
			stream, err := githubrate.NewReceiptStream(githubrate.ProcessIdentity{Program: "dispatch", Process: "dispatch-0", Instance: "test-instance", Revision: "fixture-revision"},
				slog.New(slog.NewJSONHandler(&out, nil)), time.Now)
			if err != nil {
				t.Fatal(err)
			}
			counter := githubrate.NewCounter()
			counter.SetReceiptStream(stream)
			_, client := startRateGitHub(t, WithRateCounter(counter), WithHTTPClient(&http.Client{Transport: row.transport}))
			token, err := client.Token(t.Context(), 7)
			if err != nil {
				t.Fatal(err)
			}
			if row.unknown {
				token = "ghs_unknown_invented"
			}
			var calls RequestCounter
			ctx := calls.Observe(githubrate.WithCaller(t.Context(), "merge_window"), "acme/widgets")
			body, _, _, err := client.GraphQL(ctx, token, "query { rateLimit { cost } }", nil)
			if row.transport.bodyError && (err == nil || string(body) != row.transport.body) {
				t.Fatalf("received priced body was lost beside error: body %q, error %v", body, err)
			}
			if int64(len(row.transport.body)) > responseLimit {
				var tooLarge *ResponseTooLargeError
				if !errors.As(err, &tooLarge) || tooLarge.Limit != responseLimit || int64(len(body)) != responseLimit+1 {
					t.Fatalf("oversized priced body: bytes %d, error %v", len(body), err)
				}
			}
			stream.Close()
			counts := calls.Counts()
			if len(counts) != 1 || counts[0].Count != 1 || counts[0].Endpoint != "POST /graphql" {
				t.Fatalf("HTTP attempts stopped being counts: %+v", counts)
			}
			var start, terminal githubrate.Receipt
			for _, line := range logtest.JSONLines(t, out.String()) {
				encoded, _ := json.Marshal(line)
				var receipt githubrate.Receipt
				if err := json.Unmarshal(encoded, &receipt); err != nil {
					t.Fatal(err)
				}
				if receipt.Kind == "attempt" && receipt.API == "graphql" {
					start = receipt
				}
				if receipt.Kind == "price" || receipt.Kind == "unanswered" {
					terminal = receipt
				}
			}
			if start.Attempt == 0 || terminal.Attempt != start.Attempt || terminal.Outcome != row.outcome ||
				row.price && (terminal.Amount == nil || *terminal.Amount != 7) || !row.price && terminal.Amount != nil {
				t.Fatalf("native evidence: start %+v terminal %+v\n%s", start, terminal, out.String())
			}
			if row.unknown && (start.Installation != "" || start.Credential != "unknown") ||
				!row.unknown && (start.Installation != "7" || start.Credential != "installation") {
				t.Fatalf("installation evidence = %+v", start)
			}
			if strings.Contains(out.String(), token) || strings.Contains(out.String(), "not logged") {
				t.Fatal("receipt contains a credential or private response")
			}
		})
	}
}
