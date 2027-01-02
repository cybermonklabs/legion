//go:build testhooks

package requests_test

import (
	"bytes"
	"compress/gzip"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestHTTPAnswerRecoverySeesBufferedTransportCommitment(t *testing.T) {
	t.Parallel()
	for _, layer := range []string{"compression", "conditional"} {
		for _, encoding := range []string{"", "gzip"} {
			if layer == "compression" && encoding == "" {
				continue
			}
			t.Run(layer+"/"+encoding, func(t *testing.T) {
				t.Parallel()
				logged := &logtest.Buffer{}
				logger := slog.New(slog.NewTextHandler(logged, nil))
				registry := metrics.New()
				panicking := func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("ETag", "stale")
					if layer == "conditional" {
						w.Header().Del("ETag")
					}
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, `{"secret":"not committed"}`)
					panic("do not return this panic")
				}
				served := requestkit.CompressAnswersForTest(panicking)
				if layer == "conditional" {
					served = requestkit.TagAnswersForTest(served)
				}
				mux := http.NewServeMux()
				mux.Handle("/api/v2/answer", accesslog.HandlerOn("/api/v2/answer", served, nil, logger, nil))
				mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
				server := httptest.NewServer(httpanswer.Wrap(mux, httpanswer.Options{Metrics: registry, Logger: logger}))
				defer server.Close()
				request, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+"/api/v2/answer", nil)
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Accept-Encoding", encoding)
				response, err := server.Client().Do(request)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if err != nil || response.StatusCode != 500 || response.Header.Get("Content-Type") != apirefusal.ProblemContentType || string(body) != `{"type":"`+dispatchwire.ProblemTypeBase+`#internal","title":"Internal Server Error","status":500,"detail":"internal server error","code":"INTERNAL","error":"internal server error"}`+"\n" {
					t.Fatalf("buffered panic = %d %q %v", response.StatusCode, body, err)
				}
				if response.Header.Get("Content-Encoding") != "" || response.Header.Get("ETag") != "" {
					t.Fatalf("buffered panic kept stale headers: %v", response.Header)
				}
				rows := testwait.Until(t, "the recovered answer's completed access row", func() ([]string, bool) {
					rows := accesslogtest.Lines(logged.String())
					return rows, len(rows) != 0
				})
				if len(rows) != 1 || !strings.Contains(rows[0], "status=500") || !strings.Contains(rows[0], "aborted=true") || strings.Count(logged.String(), `msg="dispatch: a handler panicked"`) != 1 {
					t.Fatalf("buffered panic diagnostics = %s", logged.String())
				}
				health, err := server.Client().Get(server.URL + "/healthz")
				if err != nil {
					t.Fatal(err)
				}
				_ = health.Body.Close()
				if health.StatusCode != 200 {
					t.Fatalf("next request = %d", health.StatusCode)
				}
			})
		}
	}
}

func TestHTTPAnswerFlushErrorsCrossEveryAPIWrapper(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"plain", "gzip", "tagging", "successor", "past", "draining"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logged := &logtest.Buffer{}
			logger := slog.New(slog.NewTextHandler(logged, nil))
			writeResult := make(chan error, 1)
			handler := func(w http.ResponseWriter, _ *http.Request) {
				wrapped := w
				switch name {
				case "plain":
					wrapped = &requestkit.TypedWriterForTest{ResponseWriter: w}
				case "gzip":
					wrapped = &requestkit.CompressingWriterForTest{ResponseWriter: w}
					wrapped.Header().Set("Content-Type", "application/json")
				case "tagging":
					wrapped = &requestkit.TaggingWriterForTest{ResponseWriter: w}
				case "successor":
					wrapped = requestkit.NewSuccessorWriterForTest(requestkit.SuccessorWriterFieldsForTest{ResponseWriter: w, Linked: true})
				case "past":
					wrapped = core.NewPastAnswerForTest(core.PastAnswerFieldsForTest{ResponseWriter: w, Decided: true})
				case "draining":
					wrapped = requestkit.NewDrainingWriterForTest(requestkit.DrainingWriterFieldsForTest{ResponseWriter: w, Begun: true})
				}
				wrapped.WriteHeader(202)
				if err := http.NewResponseController(wrapped).Flush(); err != nil {
					writeResult <- err
					return
				}
				body := make([]byte, 1024)
				for index := range body {
					body[index] = byte(index*37 + index/17)
				}
				for range 1 << 20 {
					if _, err := wrapped.Write(body); err != nil {
						writeResult <- err
						return
					}
					if err := http.NewResponseController(wrapped).Flush(); err != nil {
						writeResult <- err
						return
					}
				}
				writeResult <- nil
			}
			server, _ := apitest.AnswerSocketServer(t, accesslog.HandlerOn("/flush", http.HandlerFunc(handler), nil, logger, nil), httpanswer.Options{Bounds: httpanswer.Bounds{Whole: 150 * time.Millisecond}})
			apitest.SendAnswerRequest(t, server, "/flush")
			expired := time.NewTimer(1150 * time.Millisecond)
			defer expired.Stop()
			select {
			case err := <-writeResult:
				if err == nil {
					t.Fatal("socket-buffer-filling answer lost its flush error")
				}
			case <-expired.C:
				t.Fatal("wrapper hid the blocked transport's deadline")
			}
			for {
				text, changed := logged.Snapshot()
				if strings.Contains(text, "cut=write_deadline") && strings.Contains(text, "aborted=true") && strings.Contains(text, "status=202") {
					break
				}
				select {
				case <-changed:
				case <-expired.C:
					t.Fatalf("flush error was absent from final access row: %s", text)
				}
			}
		})
	}
}

func TestHTTPAnswerFinishesCompressionAndConditionalResponses(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte("a compressed body. "), 1000)
	handler := requestkit.TagAnswersForTest(requestkit.CompressAnswersForTest(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	server := httptest.NewServer(httpanswer.Wrap(handler, httpanswer.Options{}))
	defer server.Close()
	request, _ := http.NewRequestWithContext(t.Context(), "GET", server.URL, nil)
	request.Header.Set("Accept-Encoding", "gzip")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	decoded, err := gzip.NewReader(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(decoded)
	_ = decoded.Close()
	if err != nil || !bytes.Equal(body, payload) || response.Header.Get("ETag") == "" {
		t.Fatalf("compressed conditional response = %d bytes, tag %q, %v", len(body), response.Header.Get("ETag"), err)
	}
	request, _ = http.NewRequestWithContext(t.Context(), "GET", server.URL, nil)
	request.Header.Set("Accept-Encoding", "gzip")
	request.Header.Set("If-None-Match", response.Header.Get("ETag"))
	notModified, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = notModified.Body.Close() }()
	body, err = io.ReadAll(notModified.Body)
	if err != nil || notModified.StatusCode != 304 || len(body) != 0 {
		t.Fatalf("conditional response = %d %q %v", notModified.StatusCode, body, err)
	}
}

// TestAnEmptyWriteAfterA304NamesNoType: Huma writes the empty body of an operation's answer after the
// status, and the header that a 304 was sent with stays as it is.
func TestAnEmptyWriteAfterA304NamesNoType(t *testing.T) {
	t.Parallel()
	answered := httptest.NewRecorder()
	requestkit.TagAnswersForTest(requestkit.CompressAnswersForTest(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"held"`)
		w.WriteHeader(http.StatusNotModified)
		_, _ = w.Write([]byte{})
	}))(answered, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if stated, named := answered.Header()["Content-Type"]; named || answered.Code != http.StatusNotModified {
		t.Errorf("the answer is %d and names the Content-Type %q, want 304 and none", answered.Code, stated)
	}
}
