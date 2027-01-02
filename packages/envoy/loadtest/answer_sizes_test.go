package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// sizedAnswers answers each path's text, gzipped where the path starts with /gzip and the request
// takes gzip, with the status its ?status= names, and gives how many bytes it sent of a path.
func sizedAnswers(t *testing.T, texts map[string]string) (*api, func(path string) int64) {
	t.Helper()
	encoded := func(path, accept string) ([]byte, bool) {
		if !strings.HasPrefix(path, "/gzip") || accept != encodingGzip {
			return []byte(texts[path]), false
		}
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		if _, err := io.WriteString(w, texts[path]); err != nil {
			t.Error(err)
		}
		if err := w.Close(); err != nil {
			t.Error(err)
		}
		return b.Bytes(), true
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := http.StatusOK
		if named := r.URL.Query().Get("status"); named != "" {
			status, _ = strconv.Atoi(named)
		}
		body, zipped := encoded(r.URL.Path, r.Header.Get("Accept-Encoding"))
		if zipped {
			w.Header().Set("Content-Encoding", encodingGzip)
		}
		w.WriteHeader(status)
		if status != http.StatusNotModified {
			_, _ = w.Write(body)
		}
	}))
	t.Cleanup(srv.Close)
	a := newAPI(srv.URL, "", 1)
	t.Cleanup(a.client.CloseIdleConnections)
	return a, func(path string) int64 {
		body, _ := encoded(path, encodingGzip)
		return int64(len(body))
	}
}

// An answer's size is the bytes its server sent, as production's request line counts them: the
// gzipped bytes of an answer sent gzipped, whose body the caller still reads as text, the text's of
// one sent plain, and 0 of a 304, which carries none though it names an encoding.
func TestAnAnswersSizeIsTheBytesItsServerSent(t *testing.T) {
	t.Parallel()
	long := strings.Repeat(`{"title":"harbor"},`, 500)
	a, sent := sizedAnswers(t, map[string]string{"/gzip/list": long, "/plain/list": long, "/plain/empty": "[]\n"})
	for _, c := range []struct {
		path, body string
		status     int
		bytes      int64
	}{
		{"/gzip/list", long, http.StatusOK, sent("/gzip/list")},
		{"/plain/list", long, http.StatusOK, int64(len(long))},
		{"/plain/empty", "[]\n", http.StatusOK, 3},
		{"/gzip/list?status=304", "", http.StatusNotModified, 0},
		{"/gzip/list?status=404", long, http.StatusNotFound, sent("/gzip/list")},
	} {
		res := a.callMix(t.Context(), http.MethodGet, c.path, who{}, nil, sendOptions{})
		if res.err != nil || res.status != c.status || string(res.body) != c.body || res.bytes != c.bytes {
			t.Errorf("%s answered %d with %d bytes sent and a body of %d (%v), want %d, %d bytes and a body of %d",
				c.path, res.status, res.bytes, len(res.body), res.err, c.status, c.bytes, len(c.body))
		}
	}
	if res := a.callMix(t.Context(), http.MethodGet, "/gzip/list", who{}, nil, sendOptions{plain: true}); res.err != nil || string(res.body) != long || res.bytes != int64(len(long)) {
		t.Errorf("a read without gzip got %d bytes and a body of %d (%v), want the text's %d", res.bytes, len(res.body), res.err, len(long))
	}
	if gz := sent("/gzip/list"); gz >= int64(len(long))/2 {
		t.Fatalf("the gzipped list is %d bytes of %d, so the test tells no wire size from a text's", gz, len(long))
	}
}
