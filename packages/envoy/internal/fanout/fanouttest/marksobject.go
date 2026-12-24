//go:build natslive

package fanouttest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// MarksObjectState is how the marks-on object stand-in answers a read.
type MarksObjectState int32

const (
	// MarksObjectFound answers each read with the object.
	MarksObjectFound MarksObjectState = iota
	// MarksObjectAbsent answers each read 404, the object absent.
	MarksObjectAbsent
	// MarksObjectFailing answers each read 503, a read that decides nothing.
	MarksObjectFailing
)

// MarksObject stands in for the storage that holds fan-out's marks-on object, on httptest: it
// answers each read of an object, its metadata (/storage/v1/b/<bucket>/o/<object>) or its media
// (?alt=media, or /<bucket>/<object>), as its state says, which the test switches (Set). A test
// gives its URL to marksobject.New as its endpoint (option.WithEndpoint, with
// option.WithoutAuthentication).
type MarksObject struct {
	server *httptest.Server
	state  atomic.Int32
	reads  atomic.Int64
}

// NewMarksObject is the stand-in, answering MarksObjectFound until Set, closed when the test ends.
func NewMarksObject(t testing.TB) *MarksObject {
	t.Helper()
	m := &MarksObject{}
	m.server = httptest.NewServer(http.HandlerFunc(m.answer))
	t.Cleanup(m.server.Close)
	return m
}

// URL is the stand-in's endpoint.
func (m *MarksObject) URL() string { return m.server.URL }

// Set switches how each later read is answered.
func (m *MarksObject) Set(state MarksObjectState) { m.state.Store(int32(state)) }

// Reads is how many reads the stand-in answered.
func (m *MarksObject) Reads() int64 { return m.reads.Load() }

func (m *MarksObject) answer(w http.ResponseWriter, r *http.Request) {
	m.reads.Add(1)
	if r.Method != http.MethodGet {
		http.Error(w, `{"error":{"code":405,"message":"the marks-on object is only read"}}`, http.StatusMethodNotAllowed)
		return
	}
	switch MarksObjectState(m.state.Load()) {
	case MarksObjectAbsent:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":404,"message":"No such object"}}`))
		return
	case MarksObjectFailing:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":503,"message":"the marks-on object's storage is failing"}}`))
		return
	}
	bucket, object, metadata := objectOf(r)
	if !metadata {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("on"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"kind": "storage#object", "bucket": bucket, "name": object, "generation": "1", "metageneration": "1", "size": "2",
		"contentType": "application/octet-stream",
	})
}

// objectOf is the bucket and object r reads, and whether it reads the object's metadata rather than
// its media.
func objectOf(r *http.Request) (bucket, object string, metadata bool) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	if rest, ok := strings.CutPrefix(path, "storage/v1/b/"); ok {
		bucket, object, _ = strings.Cut(rest, "/o/")
		return bucket, object, r.URL.Query().Get("alt") != "media"
	}
	if rest, ok := strings.CutPrefix(path, "download/storage/v1/b/"); ok {
		bucket, object, _ = strings.Cut(rest, "/o/")
		return bucket, object, false
	}
	bucket, object, _ = strings.Cut(path, "/")
	return bucket, object, false
}
