package cijobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func testHTTPRoute(t *testing.T) {
	token := "test-bearer-never-saved"
	for _, status := range []int{200, 404, 403} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			reads, unsets := 0, 0
			tr, e := newHTTPTransport(func(key string) string {
				reads++
				if key != "GITHUB_READ" {
					t.Fatal(key)
				}
				return token
			}, func(key string) error { unsets++; return nil })
			if e != nil || reads != 1 || unsets != 1 {
				t.Fatalf("constructor %d %d %v", reads, unsets, e)
			}
			clientTransport, ok := tr.Client.Transport.(*http.Transport)
			if !ok || clientTransport.Proxy == nil {
				t.Fatal("broker proxy not configured")
			}
			server := githubtest.Serve(t, githubtest.Spec{Token: token, Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/repos/owner-a/repo-0001" {
					githubtest.Unexpected(t, w, r)
					return
				}
				if r.Header.Get("Accept") != "application/vnd.github+json" || r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
					t.Error("missing API headers")
				}
				w.Header().Set("X-RateLimit-Limit", "15000")
				w.Header().Set("X-RateLimit-Remaining", "12000")
				w.WriteHeader(status)
				body := `{"message":"Not Found"}`
				if status == 200 {
					body = `{"ok":true}`
				} else if status == 403 {
					body = `{"message":"You have exceeded a secondary rate limit"}`
				}
				fmt.Fprint(w, body)
			}})
			tr.BaseURL = server.URL
			tr.Client = server.Client()
			a, e := tr.Get(t.Context(), "repos/owner-a/repo-0001")
			if e != nil || a.Status != status {
				t.Fatalf("%+v %v", a, e)
			}
			if n, ok := a.RateLimit(); !ok || n != 15000 {
				t.Fatal("rate headers lost")
			}
			b, _ := json.Marshal(a)
			if strings.Contains(string(b), token) {
				t.Fatal("saved bearer")
			}
		})
	}
	t.Run("transport failure and credential redaction", func(t *testing.T) {
		tr, e := newHTTPTransport(func(string) string { return token }, func(string) error { return nil })
		if e != nil {
			t.Fatal(e)
		}
		tr.Client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("refused " + token) })}
		a, e := tr.Get(t.Context(), "repos/owner-a/repo-0001")
		if e == nil || a.ErrorKind != FailureTransport {
			t.Fatal(a, e)
		}
		b, _ := json.Marshal(a)
		if strings.Contains(string(b), token) || strings.Contains(e.Error(), token) {
			t.Fatal("bearer in error or answer")
		}
	})
	t.Run("echoed credential is never saved", func(t *testing.T) {
		tr, e := newHTTPTransport(func(string) string { return token }, func(string) error { return nil })
		if e != nil {
			t.Fatal(e)
		}
		server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Echo", token)
			fmt.Fprintf(w, `{"echo":%q}`, token)
		}})
		tr.BaseURL = server.URL
		tr.Client = server.Client()
		a, e := tr.Get(t.Context(), "repos/owner-a/repo-0001")
		b, _ := json.Marshal(a)
		if e != nil || strings.Contains(string(b), token) {
			t.Fatalf("unsafe answer %s %v", b, e)
		}
	})
	t.Run("absolute URL refused without request", func(t *testing.T) {
		tr, e := newHTTPTransport(func(string) string { return token }, func(string) error { return nil })
		if e != nil {
			t.Fatal(e)
		}
		tr.Client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Error("sent bearer to untrusted host")
			return nil, errors.New("unexpected request")
		})}
		if _, e := tr.Get(t.Context(), "https://example.invalid"); e == nil {
			t.Fatal("absolute call accepted")
		}
	})
}
