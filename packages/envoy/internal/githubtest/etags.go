package githubtest

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// ETags answers as Next does and adds GitHub's conditional requests: each 200 carries an ETag, and
// a request that sends the ETag of its answer gets a 304. The ETag of a commit read as its SHA alone
// is that SHA. Every other ETag is the SHA-256 of the request's Accept, its Authorization and the
// body.
type ETags struct {
	Next http.Handler

	mu       sync.Mutex
	fixed    string
	answered []Answered
}

// Answered is one request that ETags answered, and the status it gave.
type Answered struct {
	Method, Path, IfNoneMatch, Authorization string
	Status                                   int
}

// Paid reports whether GitHub counts the request against the rate limit. It counts no 304.
func (a Answered) Paid() bool { return a.Status != http.StatusNotModified }

// FixETags makes opaque the ETag of every answer that is no commit's SHA, whatever its body.
func (e *ETags) FixETags(opaque string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.fixed = opaque
}

// Take returns the requests answered since the last Take, in the order of their answers.
func (e *ETags) Take() []Answered {
	e.mu.Lock()
	defer e.mu.Unlock()
	taken := e.answered
	e.answered = nil
	return taken
}

func (e *ETags) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	next := httptest.NewRecorder()
	e.Next.ServeHTTP(next, r)
	e.mu.Lock()
	defer e.mu.Unlock()
	answered := Answered{
		Method: r.Method, Path: r.URL.Path, IfNoneMatch: r.Header.Get("If-None-Match"),
		Authorization: r.Header.Get("Authorization"), Status: next.Code,
	}
	maps.Copy(w.Header(), next.Header())
	if next.Code == http.StatusOK {
		etag := e.etag(r, next.Body.Bytes())
		w.Header().Set("ETag", "W/"+etag)
		if strings.TrimPrefix(answered.IfNoneMatch, "W/") == etag {
			w.Header().Set("ETag", etag)
			answered.Status = http.StatusNotModified
		}
	}
	e.answered = append(e.answered, answered)
	w.WriteHeader(answered.Status)
	if answered.Status != http.StatusNotModified {
		_, _ = w.Write(next.Body.Bytes())
	}
}

func (e *ETags) etag(r *http.Request, body []byte) string {
	accept := r.Header.Get("Accept")
	if accept == "application/vnd.github.sha" {
		return `"` + string(body) + `"`
	}
	if e.fixed != "" {
		return `"` + e.fixed + `"`
	}
	digest := sha256.Sum256([]byte(accept + ":" + r.Header.Get("Authorization") + ":" + string(body)))
	return `"` + hex.EncodeToString(digest[:]) + `"`
}
