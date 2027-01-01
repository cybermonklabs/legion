//go:build testhooks

package rest_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func answerUnder(tb testing.TB, handler http.Handler, target, encoding string) *httptest.ResponseRecorder {
	tb.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	if encoding != "" {
		request.Header.Set("Accept-Encoding", encoding)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// If this test fails because it is brittle, delete it.
func TestAnAnswerIsGzippedForACallerThatTakesGzip(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	target := "/api/v1/issues/" + apitest.IssueWithComments(t, handler, "GZIP", 4) + "/comments"

	plain := answerUnder(t, handler, target, "")
	if plain.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, plain.Code, plain.Body.String())
	}
	if got := plain.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("GET %s with no Accept-Encoding: Content-Encoding = %q, want none", target, got)
	}
	if plain.Body.Len() <= core.CompressibleMinimumForTest {
		t.Fatalf("GET %s answers %d bytes, which is under the %d this test must be above", target, plain.Body.Len(), core.CompressibleMinimumForTest)
	}

	compressed := answerUnder(t, handler, target, "gzip")
	if compressed.Code != plain.Code {
		t.Errorf("GET %s under gzip: status=%d, want %d", target, compressed.Code, plain.Code)
	}
	if got := compressed.Header().Get("Content-Encoding"); got != "gzip" {
		t.Errorf("GET %s under gzip: Content-Encoding = %q, want gzip", target, got)
	}
	if decoded := apitest.Gunzip(t, compressed.Body.Bytes()); !bytes.Equal(decoded, plain.Body.Bytes()) {
		t.Errorf("GET %s under gzip decodes to %d bytes, want the %d bytes the same request is answered without the header", target, len(decoded), plain.Body.Len())
	}
	if compressed.Body.Len() >= plain.Body.Len() {
		t.Errorf("GET %s under gzip is %d bytes, want fewer than the %d it answers uncompressed", target, compressed.Body.Len(), plain.Body.Len())
	}
	for name, want := range plain.Header() {
		if name == "Content-Encoding" {
			continue
		}
		if got := compressed.Header().Values(name); strings.Join(got, ", ") != strings.Join(want, ", ") {
			t.Errorf("GET %s under gzip: %s = %v, want %v", target, name, got, want)
		}
	}
	for name := range compressed.Header() {
		if name != "Content-Encoding" && plain.Header().Values(name) == nil {
			t.Errorf("GET %s under gzip carries %s, which the uncompressed answer does not", target, name)
		}
	}
	if got := compressed.Header().Get("Content-Length"); got != "" {
		t.Errorf("GET %s under gzip: Content-Length = %q, want none on a compressed answer", target, got)
	}
}

func TestEveryAnswerCarriesNosniffAndAMediaType(t *testing.T) {
	t.Parallel()
	answers := []struct {
		name      string
		serve     http.HandlerFunc
		code      int
		mediaType string
	}{
		{
			name: "a handler that names its own type",
			serve: func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]any{"body": strings.Repeat("a stored text. ", 200)})
			},
			code:      http.StatusOK,
			mediaType: "application/json",
		},
		{
			name: "a handler that names none",
			serve: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("<" + strings.Repeat("markup a person wrote. ", 200)))
			},
			code:      http.StatusOK,
			mediaType: "application/octet-stream",
		},
		{
			name: "an answer with no body",
			serve: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			},
			code: http.StatusNoContent,
		},
	}
	for _, answer := range answers {
		for _, encoding := range []string{"", "gzip"} {
			caller := "a caller that takes gzip"
			if encoding == "" {
				caller = "a caller that takes none"
			}
			t.Run(answer.name+", "+caller, func(t *testing.T) {
				response := answerUnder(t, requestkit.CompressAnswersForTest(answer.serve), "/", encoding)
				if response.Code != answer.code {
					t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), answer.code)
				}
				if got := response.Header().Get("X-Content-Type-Options"); got != "nosniff" {
					t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
				}
				got := response.Header().Get("Content-Type")
				if answer.mediaType == "" {
					if got != "" {
						t.Errorf("Content-Type = %q, want none on an answer with no body", got)
					}
					return
				}
				if !strings.HasPrefix(got, answer.mediaType) {
					t.Errorf("Content-Type = %q, want %s", got, answer.mediaType)
				}
			})
		}
	}
}

func TestOnlyAnAcceptEncodingThatTakesGzipIsAnsweredWithIt(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	target := "/api/v1/issues/" + apitest.IssueWithComments(t, handler, "ENCO", 4) + "/comments"
	plain := answerUnder(t, handler, target, "").Body.Bytes()

	for _, test := range []struct {
		encoding string
		gzipped  bool
	}{
		{"", false},
		{"identity", false},
		{"deflate", false},
		{"br", false},
		{"gzip;q=0", false},
		{"gzip;q=0, *", false},
		{"*;q=0", false},
		{"gzip", true},
		{"GZIP", true},
		{"gzip, deflate, br", true},
		{"deflate;q=0.5, gzip;q=0.9", true},
		{"br;q=1.0, *;q=0.1", true},
	} {
		t.Run(test.encoding, func(t *testing.T) {
			answer := answerUnder(t, handler, target, test.encoding)
			if answer.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", answer.Code, answer.Body.String())
			}
			switch encoding := answer.Header().Get("Content-Encoding"); {
			case test.gzipped && encoding != "gzip":
				t.Fatalf("Content-Encoding = %q, want gzip", encoding)
			case !test.gzipped && encoding != "":
				t.Fatalf("Content-Encoding = %q, want none", encoding)
			}
			got := answer.Body.Bytes()
			if test.gzipped {
				got = apitest.Gunzip(t, got)
			}
			if !bytes.Equal(got, plain) {
				t.Fatalf("the answer under %q is not the answer without it: %d bytes against %d", test.encoding, len(got), len(plain))
			}
		})
	}
}

func TestAcceptsEncodingReadsEachCoding(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		header   string
		br, gzip bool
	}{
		{header: "br, gzip", br: true, gzip: true},
		{header: "gzip", br: false, gzip: true},
		{header: "br;q=0, gzip", br: false, gzip: true},
		{header: "*", br: true, gzip: true},
		{header: "identity", br: false, gzip: false},
		{header: "", br: false, gzip: false},
		{header: "gzip;q=0, *", br: true, gzip: false},
		{header: "*;q=0", br: false, gzip: false},
		{header: "BR;q=0.5", br: true, gzip: false},
		{header: "gzip, deflate, br, zstd", br: true, gzip: true},
	} {
		t.Run(test.header, func(t *testing.T) {
			if got := core.AcceptsEncoding(test.header, "br"); got != test.br {
				t.Errorf("AcceptsEncoding(%q, br) = %t, want %t", test.header, got, test.br)
			}
			if got := core.AcceptsEncoding(test.header, "gzip"); got != test.gzip {
				t.Errorf("AcceptsEncoding(%q, gzip) = %t, want %t", test.header, got, test.gzip)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAnswerUnderTheThresholdIsNotCompressed(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const target = "/api/v1/issues/GONE-1"

	answer := answerUnder(t, handler, target, "gzip")
	if answer.Code != http.StatusNotFound {
		t.Fatalf("GET %s: status=%d body=%s, want 404", target, answer.Code, answer.Body.String())
	}
	if answer.Body.Len() >= core.CompressibleMinimumForTest {
		t.Fatalf("GET %s answers %d bytes, which is over the %d threshold this test must be under", target, answer.Body.Len(), core.CompressibleMinimumForTest)
	}
	if got := answer.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("GET %s under gzip: Content-Encoding = %q, want none under the threshold", target, got)
	}
	if !bytes.Equal(answer.Body.Bytes(), answerUnder(t, handler, target, "").Body.Bytes()) {
		t.Errorf("GET %s under gzip is not the answer the same request gets without the header", target)
	}
}

func TestADownloadIsNotCompressed(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.IssueWithComments(t, handler, "DOWN", 0)
	pixels := strings.Repeat("pixels, and plenty of them, all alike. ", 100)
	uploaded := apitest.UploadImage(t, handler, issue, "picture.png", pixels)
	target := "/api/v1/issues/" + issue + "/artifacts/" + uploaded.Artifact.Slug + "/versions/1"

	answer := answerUnder(t, handler, target, "gzip")
	if answer.Code != http.StatusOK {
		t.Fatalf("download: status=%d body=%s", answer.Code, answer.Body.String())
	}
	if got := answer.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("download under gzip: Content-Encoding = %q, want none", got)
	}
	if !bytes.Equal(answer.Body.Bytes(), apitest.PngBytes(pixels)) {
		t.Errorf("download under gzip is %d bytes, want the %d stored", answer.Body.Len(), len(apitest.PngBytes(pixels)))
	}
	if got := answer.Header().Get("Content-Length"); got == "" {
		t.Error("download under gzip carries no Content-Length, which an uncompressed answer keeps")
	}
}

func TestTheLiveSocketUpgradesForACallerThatTakesGzip(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, time.Now(), "HUB")
	header := apitest.AsUser("alice")
	header.Set("Accept-Encoding", "gzip")
	client := rig.DialBuild(t, "dev", header)
	client.Send(t, testserver.DeliverySubscribe("live", testserver.LegionView("HUB")))
	client.Snapshot(t, "live")
}

func BenchmarkCompressingAnAnswer(b *testing.B) {
	handler, _, _ := testserver.NewTestServer(b, testserver.TestServerOptions{})
	target := "/api/v1/issues/" + apitest.IssueWithComments(b, handler, "BENCH", 113) + "/comments"
	answer := answerUnder(b, handler, target, "").Body.Bytes()
	if len(answer) < 90_000 || len(answer) > 130_000 {
		b.Fatalf("the comment list is %d bytes, want about 100 KB; change the comment count", len(answer))
	}
	written := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer)
	}
	compressing := requestkit.CompressAnswersForTest(written)
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Accept-Encoding", "gzip")

	measured := &countingWriter{header: http.Header{}}
	compressing(measured, request)

	b.ResetTimer()
	for range b.N {
		compressing(&countingWriter{header: http.Header{}}, request)
	}
	b.StopTimer()
	b.ReportMetric(float64(len(answer)), "bytes-plain")
	b.ReportMetric(float64(measured.written), "bytes-gzip")
}

type countingWriter struct {
	header  http.Header
	written int
}

func (w *countingWriter) Header() http.Header { return w.header }

func (w *countingWriter) Write(body []byte) (int, error) {
	w.written += len(body)
	return len(body), nil
}

func (w *countingWriter) WriteHeader(int) {}

type failAfterArmedWriter struct {
	*httptest.ResponseRecorder
	armed bool
	err   error
}

func (w *failAfterArmedWriter) Write(p []byte) (int, error) {
	if w.armed {
		return 0, w.err
	}
	return w.ResponseRecorder.Write(p)
}

// TestAGzippedAnswerWhoseTrailerFailsIsAnEarlyEnd checks that when compressingWriter.finish fails
// to write the gzip trailer after a handler returns on any route:
//   - with a live request context, CompressAnswers records stream_end=write and panics with
//     http.ErrAbortHandler so the access log line marks aborted=true and stream_end=write;
//   - with a cancelled request context (client closed), it marks the client's close (status=499)
//     with no aborted and no stream_end.
//
//nolint:paralleltest // its rows swap the default logger (captureLog, logtest.SetDefault).
func TestAGzippedAnswerWhoseTrailerFailsIsAnEarlyEnd(t *testing.T) {
	payload := []byte(`{"text":"` + strings.Repeat("compressible-body-", 128) + `"}` + "\n")
	if len(payload) < core.CompressibleMinimumForTest {
		t.Fatalf("test payload is %d bytes, want at least %d", len(payload), core.CompressibleMinimumForTest)
	}
	trailerErr := errors.New("broken pipe writing gzip trailer")

	runCase := func(t *testing.T, cancelBeforeReturn bool) (line string, panicked any) {
		t.Helper()
		logged := apitest.CaptureLog(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		sink := &failAfterArmedWriter{ResponseRecorder: httptest.NewRecorder(), err: trailerErr}
		handler := accesslog.HandlerOn("/api/v1/issues/{key}/comments", requestkit.CompressAnswersForTest(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if _, err := w.Write(payload); err != nil {
				t.Fatalf("write body: %v", err)
			}
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Fatalf("flush body before trailer: %v", err)
			}
			sink.armed = true
			if cancelBeforeReturn {
				cancel()
			}
		}), nil, nil, nil)
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/issues/PA-1/comments", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		return apitest.ServeWith(t, handler, logged, sink, req)
	}

	t.Run("live context", func(t *testing.T) {
		line, panicked := runCase(t, false)
		if panicked != http.ErrAbortHandler {
			t.Errorf("panic = %v, want http.ErrAbortHandler", panicked)
		}
		if aborted := accesslogtest.Field(line, "aborted"); aborted != "true" {
			t.Errorf("line %q: aborted=%q, want true", line, aborted)
		}
		if end := accesslogtest.Field(line, "stream_end"); end != "write" {
			t.Errorf("line %q: stream_end=%q, want write", line, end)
		}
	})

	t.Run("cancelled context", func(t *testing.T) {
		line, panicked := runCase(t, true)
		if panicked != nil {
			t.Errorf("panic = %v, want nil (client closed)", panicked)
		}
		if status := accesslogtest.Field(line, "status"); status != "499" {
			t.Errorf("line %q: status=%q, want 499", line, status)
		}
		if aborted := accesslogtest.Field(line, "aborted"); aborted != "" {
			t.Errorf("line %q: unexpected aborted=%q on client close", line, aborted)
		}
		if end := accesslogtest.Field(line, "stream_end"); end != "" {
			t.Errorf("line %q: unexpected stream_end=%q on client close", line, end)
		}
	})
}
