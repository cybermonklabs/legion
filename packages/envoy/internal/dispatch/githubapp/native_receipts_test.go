package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/logtest"
)

type nativeAnswerTransport struct {
	body      string
	status    int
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
	status := f.status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Body: body, Header: http.Header{"X-Ratelimit-Resource": {"graphql"}}}, nil
}

var errNativeBodyTransfer = errors.New("body transfer ended after the received JSON")

type nativeErrorBody struct {
	io.Reader
	failed bool
}

func (b *nativeErrorBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF && !b.failed {
		b.failed = true
		return n, errNativeBodyTransfer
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
		{"priced_refusal_body_and_error", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7}}}`, bodyError: true, status: http.StatusForbidden}, false, true, "priced"},
		{"priced_oversized_body", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7}}}` + strings.Repeat(" ", responseLimit)}, false, true, "priced"},
		{"unpriced_answer", nativeAnswerTransport{body: `{"data":{}}`}, false, false, "unpriced"},
		{"unknown_installation", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7}}}`}, true, true, "priced"},
		{"unanswered", nativeAnswerTransport{err: errors.New("connection lost")}, false, false, "transport"},
		{"timeout", nativeAnswerTransport{err: context.DeadlineExceeded}, false, false, "timeout"},
		{"priced_timeout", nativeAnswerTransport{body: `{"data":{"rateLimit":{"cost":7}},"errors":[{"type":"TIMEOUT","message":"query timed out"}]}`}, false, true, "timeout"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var out logtest.Buffer
			stream := githubrate.NewReceiptStream(githubrate.ProcessIdentity{Program: "dispatch", Process: "dispatch-0", Instance: "test-instance", Revision: "fixture-revision"},
				slog.New(slog.NewJSONHandler(&out, nil)), time.Now)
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
			body, status, header, err := client.GraphQL(ctx, token, "query { rateLimit { cost } }", nil)
			if row.transport.bodyError && (!errors.Is(err, errNativeBodyTransfer) || string(body) != row.transport.body ||
				status != max(row.transport.status, http.StatusOK) || header.Get("X-RateLimit-Resource") != "graphql") {
				t.Fatalf("received priced body or its error was lost: body %q, status %d, header %v, error %v", body, status, header, err)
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

type nativeCheckingBody struct {
	io.ReadCloser
	check func()
}

func (b *nativeCheckingBody) Read(p []byte) (int, error) {
	if b.check != nil {
		b.check()
		b.check = nil
	}
	return b.ReadCloser.Read(p)
}

func TestNativeRESTReceiptAndObserverPrecedeBodyReads(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusForbidden, http.StatusBadGateway} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			var out logtest.Buffer
			stream := githubrate.NewReceiptStream(githubrate.ProcessIdentity{Program: "dispatch", Instance: "rest-body"},
				slog.New(slog.NewJSONHandler(&out, nil)), time.Now)
			defer stream.Close()
			counter := githubrate.NewCounter()
			counter.SetReceiptStream(stream)
			var calls RequestCounter
			read := false
			transport := restTransport(func(request *http.Request) (*http.Response, error) {
				if request.URL.Path != "/repos/acme/widgets/pulls/1" {
					return http.DefaultTransport.RoundTrip(request)
				}
				body := &nativeCheckingBody{ReadCloser: io.NopCloser(strings.NewReader(`{"id":1}`)), check: func() {
					read = true
					if counts := calls.Counts(); len(counts) != 1 || counts[0].Count != 1 {
						t.Errorf("body read before the HTTP attempt was observed: %+v", counts)
					}
					lines := logtest.JSONLines(t, out.String())
					last := lines[len(lines)-1]
					if last["kind"] != "answer" || last["status"] != float64(status) || last["amount"] != float64(1) {
						t.Errorf("body read before its native answer receipt: %+v", last)
					}
				}}
				return &http.Response{StatusCode: status, Body: body, Header: http.Header{
					"X-Ratelimit-Resource": {"core"},
				}}, nil
			})
			_, client := startRateGitHub(t, WithRateCounter(counter), WithHTTPClient(&http.Client{Transport: transport}))
			token, err := client.Token(t.Context(), 7)
			if err != nil {
				t.Fatal(err)
			}
			ctx := calls.Observe(githubrate.WithCaller(t.Context(), "api"), "acme/widgets")
			body, gotStatus, _, err := client.Read(ctx, token, "/repos/acme/widgets/pulls/1")
			if err != nil || gotStatus != status || string(body) != `{"id":1}` || !read {
				t.Fatalf("REST answer: status %d, body %q, read %v, error %v", gotStatus, body, read, err)
			}
		})
	}
}

func TestNativeRESTAttemptsStaySingleAcrossRetriesAndRedirects(t *testing.T) {
	var out logtest.Buffer
	stream := githubrate.NewReceiptStream(githubrate.ProcessIdentity{Program: "dispatch", Instance: "rest-attempts"},
		slog.New(slog.NewJSONHandler(&out, nil)), time.Now)
	defer stream.Close()
	counter := githubrate.NewCounter()
	counter.SetReceiptStream(stream)
	limits := &holdingLimits{}
	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	sent, terminal := 0, 0
	transport := restTransport(func(request *http.Request) (*http.Response, error) {
		if !strings.HasPrefix(request.URL.Path, "/repos/acme/widgets/pulls/") {
			return http.DefaultTransport.RoundTrip(request)
		}
		sent++
		header := http.Header{
			"X-Ratelimit-Resource": {"core"}, "X-Ratelimit-Reset": {reset},
			"X-Ratelimit-Used": {strconv.Itoa(sent)}, "X-Ratelimit-Limit": {"5000"},
		}
		status := http.StatusMovedPermanently
		if request.URL.Path == "/repos/acme/widgets/pulls/1" {
			header.Set("Location", "/repos/acme/widgets/pulls/2")
		} else {
			terminal++
			status = http.StatusOK
			if terminal == 1 {
				status = http.StatusServiceUnavailable
			}
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})
	_, client := startRateGitHub(t, WithRateCounter(counter), WithLimits(limits), WithHTTPClient(&http.Client{Transport: transport}))
	token, err := client.Token(t.Context(), 7)
	if err != nil {
		t.Fatal(err)
	}
	prior := len(logtest.JSONLines(t, out.String()))
	var recorded []githubrate.Call
	counter.SetRecorder(func(call githubrate.Call) { recorded = append(recorded, call) })
	var calls RequestCounter
	ctx := calls.Observe(githubrate.WithCaller(t.Context(), "ci_reconcile"), "acme/widgets")
	// The caller retries the unsuccessful read; each try follows its own redirect.
	for _, want := range []int{http.StatusServiceUnavailable, http.StatusOK} {
		if _, status, _, err := client.Read(ctx, token, "/repos/acme/widgets/pulls/1"); err != nil || status != want {
			t.Fatalf("read answered %d, %v; want %d", status, err, want)
		}
	}
	beforeHold := len(logtest.JSONLines(t, out.String()))
	limits.held = InstallationScope(7)
	if _, _, _, err := client.Read(ctx, token, "/repos/acme/widgets/pulls/1"); err == nil {
		t.Fatal("the shared hold did not refuse the read")
	}
	if after := len(logtest.JSONLines(t, out.String())); after != beforeHold {
		t.Fatalf("a held read emitted native receipts: before %d, after %d", beforeHold, after)
	}
	total := 0
	for _, count := range calls.Counts() {
		total += count.Count
	}
	if sent != 4 || total != sent || len(recorded) != sent {
		t.Fatalf("sent %d, observed %d, recorded %d; want four attempts", sent, total, len(recorded))
	}
	for i, class := range []string{"3xx", "5xx", "3xx", "2xx"} {
		call := recorded[i]
		if call.Installation != "7" || call.Resource != "core" || call.Caller != "ci_reconcile" || call.StatusClass != class {
			t.Errorf("attempt %d recorded %+v; want installation 7, core, ci_reconcile, %s", i, call, class)
		}
	}
	core, graphql, points := client.OwnCalls(7)
	if !maps.Equal(core, map[string]int{"ci_reconcile": 4}) || len(graphql) != 0 || len(points) != 0 {
		t.Errorf("own calls: core %v, graphql %v, points %v", core, graphql, points)
	}
	attempts, answers := 0, 0
	for _, line := range logtest.JSONLines(t, out.String())[prior:] {
		switch line["kind"] {
		case "attempt":
			attempts++
			if line["caller"] != "ci_reconcile" || line["installation"] != "7" || line["api"] != "rest" {
				t.Errorf("attempt lost attribution: %+v", line)
			}
		case "answer":
			answers++
			if line["amount"] != float64(1) {
				t.Errorf("REST answer lost its native request unit: %+v", line)
			}
		}
	}
	if attempts != sent || answers != sent {
		t.Fatalf("sent %d attempts but emitted %d native attempts and %d answers", sent, attempts, answers)
	}
}
