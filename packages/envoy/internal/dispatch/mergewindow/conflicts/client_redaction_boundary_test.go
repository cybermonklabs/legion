package conflicts_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/redact/redacttest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAConflictWorkerTransportErrorDoesNotExposeACredential(t *testing.T) {
	t.Parallel()
	const token = "ghs_transport_boundary_fixture_credential_must_not_leak"
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	served := make(chan struct{})
	go func() {
		defer close(served)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		req, err := http.ReadRequest(bufio.NewReader(conn))
		if err == nil {
			_, _ = io.Copy(io.Discard, req.Body)
			_ = req.Body.Close()
		}
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 %s\r\n\r\n", token)
	}()

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client := conflicts.NewClient("http://"+listener.Addr().String(), &http.Client{Transport: transport})
	_, err = client.Conflicts(t.Context(), conflicts.Request{
		Repo:       "acme/widgets",
		FetchToken: token,
		Base:       strings.Repeat("a", 40),
		Questions:  []conflicts.Question{{Head: strings.Repeat("1", 40), Protected: strings.Repeat("2", 40)}},
	})
	testwait.Receive(t, "the peer to finish its malformed status line", served)
	if err == nil {
		t.Fatal("malformed HTTP status line succeeded, want transport error")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatal("conflict client transport error exposed the request fetch credential")
	}
}

func TestAConflictWorkerHTTPErrorKeepsValidUTF8WithEmptyToken(t *testing.T) {
	t.Parallel()
	const prefix = "worker refused: "
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, prefix+strings.Repeat("x", 511-len(prefix))+"€tail")
	}))
	t.Cleanup(worker.Close)

	client := conflicts.NewClient(worker.URL, worker.Client())
	_, err := client.Conflicts(t.Context(), conflicts.Request{
		Repo:      "acme/widgets",
		Base:      strings.Repeat("a", 40),
		Questions: []conflicts.Question{{Head: strings.Repeat("1", 40), Protected: strings.Repeat("2", 40)}},
	})
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("worker HTTP error = %v, want status 502", err)
	}
	if !utf8.ValidString(err.Error()) {
		t.Fatalf("empty-token worker HTTP error left invalid UTF-8: %q", err.Error())
	}
}

// TestAConflictWorkerRefusalPrintsItsWordsAsTheRuleReadsThem: the conflict worker, or whatever
// answers in its place, refuses a request with 502, its body words that quote a URL with made-up
// credentials. The client's error names the refusal with each credential redacted (Client.post,
// redact.Answer.Said). It printed the body as it came. Captures conflicts.answer-words/refusal.
func TestAConflictWorkerRefusalPrintsItsWordsAsTheRuleReadsThem(t *testing.T) {
	t.Parallel()
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, redacttest.Words)
	}))
	t.Cleanup(worker.Close)

	client := conflicts.NewClient(worker.URL, worker.Client())
	_, err := client.Conflicts(t.Context(), conflicts.Request{
		Repo:      "acme/widgets",
		Base:      strings.Repeat("a", 40),
		Questions: []conflicts.Question{{Head: strings.Repeat("1", 40), Protected: strings.Repeat("2", 40)}},
	})
	if err == nil || !strings.Contains(err.Error(), "the conflict worker answered /v1/conflicts 502 Bad Gateway: ") {
		t.Fatalf("worker HTTP error = %v, want the 502 named", err)
	}
	redacttest.RequireNone(t, "conflicts.answer-words/refusal", err.Error())
}

func TestAConflictWorkerErrorKeepsOnlyStandardContextIdentity(t *testing.T) {
	t.Parallel()
	const token = "ghs_context_identity_fixture_credential_must_not_leak"
	for _, body := range []bool{false, true} {
		for _, end := range []error{context.Canceled, context.DeadlineExceeded} {
			t.Run(fmt.Sprintf("answer body=%t/%s", body, end), func(t *testing.T) {
				t.Parallel()
				source := fmt.Errorf("worker refused %s: %w", token, end)
				transport := workerErrorTransport(func(_ *http.Request) (*http.Response, error) {
					if !body {
						return nil, source
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(workerErrorReader(func() error {
						return source
					}))}, nil
				})
				client := conflicts.NewClient("http://worker.example", &http.Client{Transport: transport})
				_, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "acme/widgets", FetchToken: token})
				if !errors.Is(err, end) {
					t.Fatalf("worker error = %v, want standard context identity %v", err, end)
				}
				want := "worker refused [redacted]: " + end.Error()
				if body {
					want = "read the conflict worker's answer: " + want
				} else {
					want = `call the conflict worker: Post "http://worker.example/v1/conflicts": ` + want
				}
				if err.Error() != want {
					t.Errorf("worker error = %q, want scrubbed diagnostic %q", err, want)
				}
				if errors.Is(err, source) || errors.Unwrap(err) != nil {
					t.Fatal("worker error retained its secret-bearing source error")
				}
				other := context.Canceled
				if end == context.Canceled {
					other = context.DeadlineExceeded
				}
				if errors.Is(err, other) {
					t.Fatalf("worker error also matches unrelated context identity %v", other)
				}
			})
		}
	}
}

func TestAConflictWorkerContextCauseStaysPrivate(t *testing.T) {
	t.Parallel()
	for _, body := range []bool{false, true} {
		for _, deadline := range []bool{false, true} {
			t.Run(fmt.Sprintf("answer body=%t/deadline=%t", body, deadline), func(t *testing.T) {
				t.Parallel()
				cause := errors.New("private caller-supplied context cause, not the fetch token")
				var ctx context.Context
				var end func()
				wantEnd := context.Canceled
				if deadline {
					clock := clocktest.New(time.Now())
					bounded, cancel := clock.WithTimeoutCause(t.Context(), time.Hour, cause)
					t.Cleanup(cancel)
					ctx, end = bounded, func() { clock.Advance(time.Hour) }
					wantEnd = context.DeadlineExceeded
				} else {
					canceled, cancel := context.WithCancelCause(t.Context())
					t.Cleanup(func() { cancel(nil) })
					ctx, end = canceled, func() { cancel(cause) }
				}
				transport := workerErrorTransport(func(_ *http.Request) (*http.Response, error) {
					if !body {
						end()
						return nil, cause
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(workerErrorReader(func() error {
						end()
						return cause
					}))}, nil
				})
				client := conflicts.NewClient("http://worker.example", &http.Client{Transport: transport})
				_, err := client.Conflicts(ctx, conflicts.Request{Repo: "acme/widgets", FetchToken: "ghs_unrelated_fixture_token"})
				if !errors.Is(err, wantEnd) {
					t.Fatalf("worker error = %v, want standard context identity %v", err, wantEnd)
				}
				prefix := "call the conflict worker: "
				if body {
					prefix = "read the conflict worker's answer: "
				}
				if want := prefix + wantEnd.Error(); err.Error() != want {
					t.Errorf("worker error = %q, want only the standard context diagnostic %q", err, want)
				}
				if errors.Is(err, cause) || errors.Unwrap(err) != nil {
					t.Fatal("worker error retained its caller-supplied context cause")
				}
			})
		}
	}
}

func TestForwardMergesKeepsCustomContextCausesPrivateBeforeARequest(t *testing.T) {
	t.Parallel()
	for _, deadline := range []bool{false, true} {
		t.Run(fmt.Sprintf("deadline=%t", deadline), func(t *testing.T) {
			t.Parallel()
			cause := errors.New("private caller-supplied context cause, not the fetch token")
			var ctx context.Context
			wantEnd := context.Canceled
			if deadline {
				clock := clocktest.New(time.Now())
				bounded, cancel := clock.WithTimeoutCause(t.Context(), time.Hour, cause)
				t.Cleanup(cancel)
				clock.Advance(time.Hour)
				ctx, wantEnd = bounded, context.DeadlineExceeded
			} else {
				canceled, cancel := context.WithCancelCause(t.Context())
				t.Cleanup(func() { cancel(nil) })
				cancel(cause)
				ctx = canceled
			}
			transport := workerErrorTransport(func(_ *http.Request) (*http.Response, error) {
				t.Error("a call whose context had ended sent a worker request")
				return nil, errors.New("unexpected worker request")
			})
			pairs := []conflicts.ForwardMergePair{
				{From: strings.Repeat("1", 40), To: strings.Repeat("2", 40)},
				{From: strings.Repeat("3", 40), To: strings.Repeat("4", 40)},
			}
			client := conflicts.NewClient("http://worker.example", &http.Client{Transport: transport})
			got, err := client.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: "acme/widgets", Pairs: pairs})
			if !errors.Is(err, wantEnd) || errors.Is(err, cause) {
				t.Fatalf("worker error = %v, want only standard context identity %v", err, wantEnd)
			}
			want := "sent no request for the last 2 forward-merge pairs, since the call's context had ended: " + wantEnd.Error()
			if err.Error() != want {
				t.Errorf("worker error = %q, want only the standard context diagnostic %q", err, want)
			}
			if len(got.Answers) != len(pairs) {
				t.Fatalf("call answered %d of %d pairs", len(got.Answers), len(pairs))
			}
			for i, answer := range got.Answers {
				if answer.Pair != pairs[i] || answer.Error != want || answer.ForwardMergeOnly || answer.ConflictMerges != nil {
					t.Errorf("answer %d = %+v, want its pair with only the standard context diagnostic", i, answer)
				}
			}
		})
	}
}

type workerErrorTransport func(*http.Request) (*http.Response, error)

func (f workerErrorTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type workerErrorReader func() error

func (f workerErrorReader) Read([]byte) (int, error) { return 0, f() }
