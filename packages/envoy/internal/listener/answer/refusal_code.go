package answer

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/listenerwire"
)

func requireRefusalCode(value any) {
	body, err := json.Marshal(value)
	if err != nil || !codeless(body) {
		return
	}
	var stack []byte
	if recordingRefusals() {
		stack = debug.Stack()
	}
	noteCodelessRefusal(body, stack)
}

// CheckRefusalCodes serves next through a writer that sees each answer whichever call writes it. A
// request that already passes through such a check is served as it is, so each answer is judged once.
func CheckRefusalCodes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refusalCodesChecked(w) {
			next.ServeHTTP(w, r)
			return
		}
		checked := &refusalCheckedWriter{ResponseWriter: w}
		next.ServeHTTP(checked, r)
		if checked.codeless() {
			noteCodelessRefusal(checked.body, checked.stack)
		}
	})
}

// Routes registers each route on Mux behind CheckRefusalCodes.
type Routes struct{ Mux *http.ServeMux }

// Handle is http.ServeMux's.
func (r Routes) Handle(pattern string, handler http.Handler) {
	r.Mux.Handle(pattern, CheckRefusalCodes(handler))
}

// HandleFunc is http.ServeMux's.
func (r Routes) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	r.Handle(pattern, http.HandlerFunc(handler))
}

type refusalCheckedWriter struct {
	http.ResponseWriter
	status int
	body   []byte
	stack  []byte
}

const maxCheckedRefusalBody = 64 << 10

func (w *refusalCheckedWriter) WriteHeader(status int) {
	if w.status == 0 && status >= http.StatusOK {
		w.status = status
		if status == http.StatusServiceUnavailable && recordingRefusals() {
			w.stack = debug.Stack()
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *refusalCheckedWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.status == http.StatusServiceUnavailable && len(w.body) < maxCheckedRefusalBody {
		w.body = append(w.body, p[:min(len(p), maxCheckedRefusalBody-len(w.body))]...)
	}
	return w.ResponseWriter.Write(p)
}

// Unwrap is the writer under the check, which http.ResponseController reaches through to flush or
// to take the connection.
func (w *refusalCheckedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *refusalCheckedWriter) codeless() bool {
	return w.status == http.StatusServiceUnavailable && codeless(w.body)
}

func refusalCodesChecked(w http.ResponseWriter) bool {
	for {
		switch next := w.(type) {
		case *refusalCheckedWriter:
			return true
		case interface{ Unwrap() http.ResponseWriter }:
			w = next.Unwrap()
		default:
			return false
		}
	}
}

func codeless(body []byte) bool {
	var refusal map[string]json.RawMessage
	if json.Unmarshal(body, &refusal) != nil || refusal == nil {
		return true
	}
	if _, isRefusal := refusal["error"]; !isRefusal {
		return false
	}
	var code string
	return json.Unmarshal(refusal["code"], &code) != nil || !listenerwire.IsCode(code)
}

func recordingRefusals() bool {
	codelessRefusals.Lock()
	defer codelessRefusals.Unlock()
	return codelessRefusals.recording
}

func noteCodelessRefusal(body, stack []byte) {
	codelessRefusals.Lock()
	recording := codelessRefusals.recording
	if recording {
		codelessRefusals.seen = append(codelessRefusals.seen, string(body)+"\n"+string(stack))
	}
	codelessRefusals.Unlock()
	if !recording {
		slog.Error("listener: a 503 refusal names no listenerwire code; a client can tell its cause only by its words", "body", string(body))
	}
}

// KeepCodelessRefusals has each later refusal that names no code kept, with the stack that wrote
// it, in place of its log line, and answers what is kept so far. It is for a test binary: nothing
// frees what it keeps.
func KeepCodelessRefusals() (kept func() []string) {
	codelessRefusals.Lock()
	defer codelessRefusals.Unlock()
	codelessRefusals.recording = true
	return func() []string {
		codelessRefusals.Lock()
		defer codelessRefusals.Unlock()
		return slices.Clone(codelessRefusals.seen)
	}
}

var codelessRefusals struct {
	sync.Mutex
	recording bool
	seen      []string
}
