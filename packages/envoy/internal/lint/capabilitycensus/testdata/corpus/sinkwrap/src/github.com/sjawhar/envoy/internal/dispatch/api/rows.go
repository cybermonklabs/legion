package api

import "net/http"

// bufferedWriter holds the status a handler writes and writes it back when the handler is done.
type bufferedWriter struct {
	http.ResponseWriter
	status int
}

// WriteHeader keeps the status it is given.
// corpus+: sink/wrapper-status-from-row
func (b *bufferedWriter) WriteHeader(status int) {
	b.status = status
}

// flush writes the kept status back unchanged.
// corpus+: sink/wrapper-status-from-row
func (b *bufferedWriter) flush() {
	if b.status != 0 {
		b.ResponseWriter.WriteHeader(b.status)
	}
}

// storedAnswer is a row that names the status its write answers.
type storedAnswer struct{ status int }

// The wrapper's status field is also stored from a row's value, which no rule decides.
// corpus: sink/wrapper-status-from-row
func (b *bufferedWriter) adopt(answer storedAnswer) {
	b.status = answer.status
}

func (s *server) handleBuffered(w http.ResponseWriter, r *http.Request) {
	buffered := &bufferedWriter{ResponseWriter: w}
	buffered.adopt(storedAnswer{status: len(r.Method)})
	buffered.flush()
}

func (s *server) judgeBuffered(input string) (*ruleAtCall, error) { return nil, nil }
