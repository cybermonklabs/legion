package api

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// withServerTiming holds a finite list answer until its last write is timed. A regular header
// must be set before the first byte goes out; a trailer would not be a Server-Timing header on
// the answer. Only routes declaring TestServerTiming, on a server with test hooks enabled, run
// this wrapper. Production answers are never buffered by it.
func withServerTiming(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body := heldAnswers.Get().(*bytes.Buffer)
		body.Reset()
		defer func() {
			if body.Cap() <= heldAnswerPoolBytes {
				heldAnswers.Put(body)
			}
		}()
		answer := serverTimingWriter{ResponseWriter: w, body: body, started: time.Now()}
		handler(&answer, r)
		if answer.status == 0 {
			answer.WriteHeader(http.StatusOK)
		}
		w.Header().Set("Server-Timing", fmt.Sprintf("app;dur=%.3f", float64(answer.lastWrite)/float64(time.Millisecond)))
		if answerNamesNoType(w.Header(), answer.status) {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		w.WriteHeader(answer.status)
		if body.Len() > 0 {
			if _, err := w.Write(body.Bytes()); err != nil {
				slog.Warn("dispatch: write timed answer failed", "error", err)
			}
		}
	}
}

// serverTimingWriter records the last write rather than the handler's return: work after the
// answer's last write is not time spent producing that answer. These list routes never stream
// or upgrade a connection, so this writer deliberately offers neither Flush nor Hijack.
type serverTimingWriter struct {
	http.ResponseWriter
	body      *bytes.Buffer
	started   time.Time
	lastWrite time.Duration
	status    int
}

func (w *serverTimingWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
		w.lastWrite = time.Since(w.started)
	}
}

func (w *serverTimingWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	written, err := w.body.Write(body)
	w.lastWrite = time.Since(w.started)
	return written, err
}
