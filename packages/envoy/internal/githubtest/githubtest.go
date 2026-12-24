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

type Spec struct {
	Token  string
	Record func(*http.Request)
	Handle http.HandlerFunc
}

func Server(t *testing.T, spec Spec) string {
	t.Helper()
	return Serve(t, spec).URL
}

func Serve(t *testing.T, spec Spec) *httptest.Server {
	t.Helper()
	own := "/" + rand.Text()
	owns.Store(own, struct{}{})
	drawn.Store(own, struct{}{})
	t.Cleanup(func() { owns.Delete(own) })
	server := httptest.NewServer(http.StripPrefix(own, recordedHandler(t, func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), ownPath{}, own))
		if r.URL.Path == "" {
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

type ownPath struct{}

var owns sync.Map

var drawn sync.Map

func OwnPaths() []string {
	var out []string
	drawn.Range(func(own, _ any) bool {
		out = append(out, strings.TrimPrefix(own.(string), "/"))
		return true
	})
	slices.Sort(out)
	return out
}

func Path(path string) string {
	first, rest, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if _, serving := owns.Load("/" + first); !serving {
		return path
	}
	return "/" + rest
}

func URL(r *http.Request, path string) string {
	scheme, host := r.URL.Scheme, r.URL.Host
	if host == "" {
		scheme, host = "http", r.Host
	}
	own, _ := r.Context().Value(ownPath{}).(string)
	return scheme + "://" + host + own + path
}

func Unexpected(t testing.TB, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
	w.WriteHeader(http.StatusNotFound)
}

func LinkNextPage(w http.ResponseWriter, r *http.Request, page int) {
	q := r.URL.Query()
	q.Set("page", strconv.Itoa(page))
	w.Header().Set("Link", fmt.Sprintf(`<%s?%s>; rel="next"`, URL(r, r.URL.EscapedPath()), q.Encode()))
}
