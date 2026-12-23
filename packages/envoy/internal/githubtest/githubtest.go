// Package githubtest holds the fake GitHub server Envoy's tests share. A test that drives
// code which reads GitHub stands one up: an httptest server answering the handful of paths that
// code asks for, closed when the test ends. What every such fake does the same way — the server
// itself, the record it keeps of each request, the bearer gate, the JSON content type and the
// close — is Server's; what the test proves stays in the test's own handler: its switch, its
// default arm, and the state it keeps and reads. Unexpected is the default arm of a fake for
// which any request it did not plan for is a failure.
//
// A fake's URL has a path of its own, as GitHub Enterprise's API sits under /api/v3: a request
// outside it is a stranger's, from another process on the machine that dialled a port its own
// server freed, and the fake answers it 404 without recording it or handing it to the test's
// handler (http.StripPrefix). The handler and the record see each request's path without the
// fake's own part, as GitHub names it; a handler that writes a URL of the fake's into an answer
// builds it with URL.
package githubtest

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Spec is what a fake GitHub server is made of beyond its own handler.
type Spec struct {
	// Token, when set, is the bearer every request must carry; one that does not gets 401.
	Token string
	// Record, when set, is called with each request before the handler, from the server's own
	// goroutine, so a recorder a test reads keeps a lock of its own.
	Record func(*http.Request)
	// Handle is the caller's own switch, its default arm included.
	Handle http.HandlerFunc
}

// Server starts a fake GitHub server and returns its URL, its own path included; it is closed
// when the test ends.
func Server(t *testing.T, spec Spec) string {
	t.Helper()
	return Serve(t, spec).URL
}

// Serve is Server for a fake that needs the server itself rather than its URL — its client, its
// handler, or a close of its own beside the one Serve registers. The server's URL holds the
// fake's own path.
func Serve(t *testing.T, spec Spec) *httptest.Server {
	t.Helper()
	own := "/" + rand.Text()
	owns.Store(own, struct{}{})
	drawn.Store(own, struct{}{})
	t.Cleanup(func() { owns.Delete(own) })
	server := httptest.NewServer(http.StripPrefix(own, recordedHandler(t, func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), ownPath{}, own))
		if r.URL.Path == "" { // the fake's base itself, which GitHub names as its root
			r.URL.Path, r.URL.RawPath = "/", ""
		}
		if spec.Record != nil {
			spec.Record(r)
		}
		if spec.Token != "" && r.Header.Get("Authorization") != "Bearer "+spec.Token {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		spec.Handle(w, r)
	})))
	server.URL += own
	t.Cleanup(server.Close)
	return server
}

// ownPath is the context key under which Serve hands its handler the fake's own path.
type ownPath struct{}

// owns holds the own path of each fake still serving, for Path.
var owns sync.Map

// drawn holds the own path of every fake this process has served, closed ones included, for
// OwnPaths.
var drawn sync.Map

// OwnPaths is the own path of every fake this process has served, each without its slash, in
// order: a fake that has closed keeps its place, so a test that reads texts after its fakes have
// closed still knows each.
func OwnPaths() []string {
	var out []string
	drawn.Range(func(own, _ any) bool {
		out = append(out, strings.TrimPrefix(own.(string), "/"))
		return true
	})
	slices.Sort(out)
	return out
}

// Path is path, a request's URL path as the client sends it (URL.Path, or URL.EscapedPath), with
// a serving fake's own part taken off where that part is the whole first segment, as the fake
// sees the request: the base itself as the root "/". It is for a transport a test puts between a
// client and a fake, which reads the request before the fake takes its own part off. Any other
// path, a join that lacks its slash (<base>repos) among them, is answered as it is.
func Path(path string) string {
	first, rest, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if _, serving := owns.Load("/" + first); !serving {
		return path
	}
	return "/" + rest
}

// URL is the address of path on the fake that answers r, its own path included, for a handler
// that writes one of the fake's URLs into an answer: a redirect's Location, a page's link. A
// request a fake transport carries, rather than a server, names its own host and has no own
// path.
func URL(r *http.Request, path string) string {
	scheme, host := r.URL.Scheme, r.URL.Host
	if host == "" {
		scheme, host = "http", r.Host
	}
	own, _ := r.Context().Value(ownPath{}).(string)
	return scheme + "://" + host + own + path
}

// Unexpected answers a request the fake did not expect: it fails the test naming the method and
// path, and answers 404.
func Unexpected(t testing.TB, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
	w.WriteHeader(http.StatusNotFound)
}

// LinkNextPage adds the next-page link for the request's path and filters, on the fake that
// answers r (URL).
func LinkNextPage(w http.ResponseWriter, r *http.Request, page int) {
	q := r.URL.Query()
	q.Set("page", strconv.Itoa(page))
	w.Header().Set("Link", fmt.Sprintf(`<%s?%s>; rel="next"`, URL(r, r.URL.EscapedPath()), q.Encode()))
}
