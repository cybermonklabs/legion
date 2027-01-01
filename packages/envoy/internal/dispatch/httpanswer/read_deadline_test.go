package httpanswer

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const readBoundForTest = 200 * time.Millisecond

type readTimeoutAnswer struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func awaitReadEnd(r *http.Request) {
	giveUp := time.NewTimer(5 * time.Second)
	defer giveUp.Stop()
	select {
	case <-r.Context().Done():
	case <-giveUp.C:
	}
}

func readServer(t *testing.T, route string, handler http.HandlerFunc, options Options) (*httptest.Server, *logtest.Buffer) {
	t.Helper()
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	options.Logger = logger
	if options.Bounds.Read == 0 {
		options.Bounds.Read = readBoundForTest
	}
	server := httptest.NewServer(Wrap(accesslog.HandlerOn(route, handler, nil, logger, nil), options))
	t.Cleanup(server.Close)
	return server, logged
}

func requestRead(t *testing.T, server *httptest.Server, method, path string) (*http.Response, []byte, time.Duration) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	sent := time.Now()
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("%s %s: read the body: %v", method, path, err)
	}
	return response, body, time.Since(sent)
}

func accessRow(t *testing.T, logged *logtest.Buffer) string {
	t.Helper()
	return testwait.Until(t, "the request's access-log row", func() (string, bool) {
		row := logged.Lines(`msg="` + accesslog.Message + `"`)
		return row, row != ""
	})
}

func requireReadTimeout(t *testing.T, response *http.Response, body []byte, bound time.Duration, method string) {
	t.Helper()
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d %q, want the read deadline's 503", response.StatusCode, body)
	}
	if got := response.Header.Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1", got)
	}
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if method == http.MethodHead {
		return
	}
	var answer readTimeoutAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("the 503's body %q is not the server's error body: %v", body, err)
	}
	if answer.Code != "REQUEST_TIMEOUT" || !strings.Contains(answer.Error, bound.String()) {
		t.Errorf("the 503's body = %+v, want code REQUEST_TIMEOUT and an error that names the %s bound", answer, bound)
	}
}

func requireReadDeadlineRow(t *testing.T, logged *logtest.Buffer) {
	t.Helper()
	row := accessRow(t, logged)
	for _, want := range []string{" status=503 ", " cut=read_deadline"} {
		if !strings.Contains(row, want) {
			t.Errorf("the row lacks %q: %s", want, row)
		}
	}
	for _, lacked := range []string{"status=499", "aborted=", "cut=as_of"} {
		if strings.Contains(row, lacked) {
			t.Errorf("the row carries %q: %s", lacked, row)
		}
	}
}

func TestAReadPastItsBoundAnswersTheReadDeadlines503(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			causes := make(chan error, 1)
			server, logged := readServer(t, "/read", func(w http.ResponseWriter, r *http.Request) {
				awaitReadEnd(r)
				causes <- context.Cause(r.Context())
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"code":"INTERNAL","error":"the read was cancelled"}`)
			}, Options{})
			response, body, took := requestRead(t, server, method, "/read")
			requireReadTimeout(t, response, body, readBoundForTest, method)
			if took < readBoundForTest || took > readBoundForTest+time.Second {
				t.Errorf("the 503 came %s after the request, want within a second after its %s bound", took, readBoundForTest)
			}
			if cause := <-causes; !errors.Is(cause, accesslog.ErrReadDeadline) {
				t.Errorf("the request's context ended with cause %v, want accesslog.ErrReadDeadline", cause)
			}
			requireReadDeadlineRow(t, logged)
		})
	}
}

func TestADeclaredReadBoundEndsTheReadAtThatBound(t *testing.T) {
	t.Parallel()
	const declared = 2 * readBoundForTest
	server, logged := readServer(t, "/read", func(w http.ResponseWriter, r *http.Request) {
		DeclareReadBound(w, declared)
		awaitReadEnd(r)
		_, _ = io.WriteString(w, "an answer after the declared bound")
	}, Options{})
	response, body, took := requestRead(t, server, http.MethodGet, "/read")
	requireReadTimeout(t, response, body, declared, http.MethodGet)
	if took < declared || took > declared+time.Second {
		t.Errorf("the 503 came %s after the request, want within a second after the declared %s bound", took, declared)
	}
	requireReadDeadlineRow(t, logged)
}

type declaration struct {
	name    string
	declare func(w http.ResponseWriter) error
	answer  func(w http.ResponseWriter)
}

func declarations() []declaration {
	whole := func(w http.ResponseWriter) { _, _ = io.WriteString(w, "the whole answer") }
	return []declaration{
		{"a download", func(w http.ResponseWriter) error { Declare(w, Download); return nil }, whole},
		{"an event stream", func(w http.ResponseWriter) error {
			Declare(w, EventStream)
			w.Header().Set("Content-Type", "text/event-stream")
			return nil
		}, func(w http.ResponseWriter) {
			BeginFrame(w)
			whole(w)
		}},
		{"an answer with a fixed end", func(w http.ResponseWriter) error {
			DeclareUntil(w, time.Now().Add(time.Minute))
			return nil
		}, whole},
		{"a bound of its own of four times the default", func(w http.ResponseWriter) error {
			DeclareReadBound(w, 4*readBoundForTest)
			return nil
		}, whole},
		{"an upgrade", func(w http.ResponseWriter) error {
			conn, buffered, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return err
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_, _ = io.WriteString(buffered, "HTTP/1.1 200 OK\r\nContent-Length: 16\r\nConnection: close\r\n\r\nthe whole answer")
				_ = buffered.Flush()
			}()
			return nil
		}, func(http.ResponseWriter) {}},
	}
}

func TestADeclaredAnswerOutlivesTheReadBound(t *testing.T) {
	t.Parallel()
	for _, row := range declarations() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ended := make(chan error, 1)
			server, _ := readServer(t, "/declared", func(w http.ResponseWriter, r *http.Request) {
				if err := row.declare(w); err != nil {
					t.Errorf("declare %s: %v", row.name, err)
					return
				}
				timer := time.NewTimer(3 * readBoundForTest)
				defer timer.Stop()
				select {
				case <-timer.C:
				case <-r.Context().Done():
				}
				ended <- context.Cause(r.Context())
				row.answer(w)
			}, Options{Bounds: Bounds{Whole: time.Minute, Download: time.Minute, EventFrame: time.Minute}})
			response, body, _ := requestRead(t, server, http.MethodGet, "/declared")
			if response.StatusCode != http.StatusOK || string(body) != "the whole answer" {
				t.Fatalf("%s answered %d %q, want 200 and its whole answer", row.name, response.StatusCode, body)
			}
			if cause := <-ended; cause != nil {
				t.Errorf("%s: the request's context ended within three read bounds after the declaration: %v", row.name, cause)
			}
		})
	}
}

func TestADeclarationAfterTheReadBoundGetsThe503InItsPlace(t *testing.T) {
	t.Parallel()
	for _, row := range declarations() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, logged := readServer(t, "/late", func(w http.ResponseWriter, r *http.Request) {
				awaitReadEnd(r)
				if err := row.declare(w); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				row.answer(w)
			}, Options{Bounds: Bounds{Whole: time.Minute, Download: time.Minute, EventFrame: time.Minute}})
			response, body, _ := requestRead(t, server, http.MethodGet, "/late")
			requireReadTimeout(t, response, body, readBoundForTest, http.MethodGet)
			requireReadDeadlineRow(t, logged)
		})
	}
}

type expiredTimerClock struct{ clock.Clock }

func (expiredTimerClock) AfterFunc(time.Duration, func()) clock.Timer { return expiredTimer{} }

type expiredTimer struct{}

func (expiredTimer) C() <-chan time.Time      { return nil }
func (expiredTimer) Stop() bool               { return false }
func (expiredTimer) Reset(time.Duration) bool { return false }
func (expiredTimer) ResetAt(time.Time) bool   { return false }

func TestAnExpiredTimerWhoseCallbackHasNotRunStillAnswersThe503(t *testing.T) {
	t.Parallel()
	whole := declaration{"a whole answer", func(http.ResponseWriter) error { return nil }, func(w http.ResponseWriter) { _, _ = io.WriteString(w, "the whole answer") }}
	for _, row := range append([]declaration{whole}, declarations()...) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, logged := readServer(t, "/expired", func(w http.ResponseWriter, _ *http.Request) {
				if err := row.declare(w); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				row.answer(w)
			}, Options{Clock: expiredTimerClock{clock.Real()}, Bounds: Bounds{Whole: time.Minute, Download: time.Minute, EventFrame: time.Minute}})
			response, body, _ := requestRead(t, server, http.MethodGet, "/expired")
			requireReadTimeout(t, response, body, readBoundForTest, http.MethodGet)
			requireReadDeadlineRow(t, logged)
		})
	}
}

func TestABodyThatArrivesSlowlyIsNoRead(t *testing.T) {
	t.Parallel()
	const parts = 4
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprintf(w, "read %d bytes", len(body))
	})
	_, listener := startTransport(t, handler, Options{Bounds: Bounds{Read: readBoundForTest, Whole: time.Minute}})
	client, _ := dialTransport(t, listener)
	if err := client.SetReadDeadline(time.Now().Add(parts*readBoundForTest + 3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(client, "POST /upload HTTP/1.1\r\nHost: localhost\r\nContent-Length: %d\r\n\r\n", parts); err != nil {
		t.Fatal(err)
	}
	for range parts {
		pause := time.NewTimer(readBoundForTest)
		<-pause.C
		if _, err := io.WriteString(client, "x"); err != nil {
			t.Fatal(err)
		}
	}
	response, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK || string(body) != fmt.Sprintf("read %d bytes", parts) {
		t.Fatalf("a POST whose body took %s answered %d %q (%v), want 200", parts*readBoundForTest, response.StatusCode, body, err)
	}
}

func TestAHandlerThatIgnoresItsContextGetsThe503(t *testing.T) {
	t.Parallel()
	ignore := func() {
		pause := time.NewTimer(readBoundForTest + readBoundForTest/2)
		<-pause.C
	}
	for _, row := range []struct {
		name   string
		handle func(w http.ResponseWriter)
	}{
		{"it answers 200 after the bound", func(w http.ResponseWriter) {
			ignore()
			_, _ = io.WriteString(w, `{"answer":"complete but late"}`)
		}},
		{"it answers 200 after the bound with a header it set before", func(w http.ResponseWriter) {
			w.Header().Set("ETag", `"late"`)
			w.WriteHeader(http.StatusOK)
			ignore()
			_, _ = io.WriteString(w, `{"answer":"complete but late"}`)
		}},
		{"it writes nothing after the bound", func(http.ResponseWriter) { ignore() }},
		{"it aborts where its late answer, too long to hold, is refused, as the gzip layer does", func(w http.ResponseWriter) {
			ignore()
			if _, err := io.WriteString(w, strings.Repeat("x", accesslog.BufferBeforeChunkingSize+1)); err != nil {
				panic(http.ErrAbortHandler)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, logged := readServer(t, "/ignores", func(w http.ResponseWriter, _ *http.Request) { row.handle(w) }, Options{})
			response, body, _ := requestRead(t, server, http.MethodGet, "/ignores")
			requireReadTimeout(t, response, body, readBoundForTest, http.MethodGet)
			if response.Header.Get("ETag") != "" {
				t.Errorf("the 503 kept the handler's header: %v", response.Header)
			}
			requireReadDeadlineRow(t, logged)
			if strings.Contains(logged.String(), "level=ERROR") {
				t.Errorf("the read deadline's 503 wrote an ERROR line: %s", logged.String())
			}
		})
	}
}

func TestAPanicAfterTheReadBoundKeepsTheFixed500(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	server, logged := readServer(t, "/panics", func(w http.ResponseWriter, r *http.Request) {
		awaitReadEnd(r)
		panic("after the read bound")
	}, Options{Metrics: registry})
	response, body, _ := requestRead(t, server, http.MethodGet, "/panics")
	if response.StatusCode != http.StatusInternalServerError || string(body) != internalBody {
		t.Fatalf("a panic after the read bound answered %d %q, want the fixed 500", response.StatusCode, body)
	}
	if !strings.Contains(logged.String(), `msg="dispatch: a handler panicked"`) {
		t.Errorf("no panic ERROR line: %s", logged.String())
	}
	if counted := string(registry.Text(HandlerPanicsMetric)); !strings.Contains(counted, `answer="500"} 1`) {
		t.Errorf("the panic counted %s, want answer=\"500\" 1", counted)
	}
	row := accessRow(t, logged)
	if !strings.Contains(row, " status=500 ") || strings.Contains(row, "cut=read_deadline") {
		t.Errorf("the row of a panic after the read bound = %s, want status=500 and no read-deadline cut", row)
	}
}

func TestAWholeAnswerWhoseHeaderWentBeforeTheReadBoundIsNotCut(t *testing.T) {
	t.Parallel()
	ended := make(chan error, 1)
	server, _ := readServer(t, "/whole", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		pause := time.NewTimer(2 * readBoundForTest)
		defer pause.Stop()
		select {
		case <-pause.C:
		case <-r.Context().Done():
		}
		ended <- context.Cause(r.Context())
		_, _ = io.WriteString(w, "the body after the read bound")
	}, Options{Bounds: Bounds{Whole: time.Minute}})
	response, body, _ := requestRead(t, server, http.MethodGet, "/whole")
	if response.StatusCode != http.StatusOK || string(body) != "the body after the read bound" {
		t.Fatalf("a whole answer whose header went before the read bound answered %d %q", response.StatusCode, body)
	}
	if cause := <-ended; cause != nil {
		t.Errorf("the read bound ended a request whose header had gone: %v", cause)
	}
}

func TestTheReadBoundEndsWithItsRequest(t *testing.T) {
	t.Parallel()
	const byDefault = time.Minute
	for _, row := range []struct {
		name    string
		declare func(w http.ResponseWriter)
		ends    time.Duration
	}{
		{"the first ends at a shorter bound that it declares", func(w http.ResponseWriter) { DeclareReadBound(w, time.Second) }, time.Second},
		{"the first ends at the default", func(http.ResponseWriter) {}, byDefault},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			served := 0
			alive := make(chan error, 1)
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				served++
				if served == 1 {
					row.declare(w)
					fake.Advance(row.ends)
					awaitReadEnd(r)
					return
				}
				fake.Advance(byDefault - time.Millisecond)
				alive <- context.Cause(r.Context())
				_, _ = io.WriteString(w, "the second read")
			})
			_, listener := startTransport(t, handler, Options{Clock: fake, Bounds: Bounds{Read: byDefault, Whole: time.Minute}})
			client, _ := dialTransport(t, listener)
			reader := bufio.NewReader(client)
			for index, want := range []int{http.StatusServiceUnavailable, http.StatusOK} {
				if _, err := io.WriteString(client, "GET /read HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
					t.Fatal(err)
				}
				response, err := http.ReadResponse(reader, nil)
				if err != nil {
					t.Fatalf("read the answer to request %d on the connection: %v", index+1, err)
				}
				if _, err := io.Copy(io.Discard, response.Body); err != nil {
					t.Fatal(err)
				}
				if response.StatusCode != want {
					t.Fatalf("request %d on the connection answered %d, want %d", index+1, response.StatusCode, want)
				}
			}
			if cause := <-alive; cause != nil {
				t.Errorf("the second request's context ended a millisecond before the whole default: %v", cause)
			}
		})
	}
}
