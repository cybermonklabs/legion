package cijobs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestTheBrokerRouteSendsEveryCallThroughTheProxy(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	r.options.MaxCalls = 3
	const token = "agent-secrets-placeholder-test-value"
	requests := 0
	proxy := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		requests++
		if req.URL.Host != "api.github.com" || req.Header.Get("Authorization") != "Bearer "+token {
			t.Errorf("request origin or bearer differs")
		}
		a := r.defaultReply(strings.TrimPrefix(req.URL.RequestURI(), "/"))
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Remaining", "12000")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(r.now.Add(time.Hour).Unix()))
		w.Header().Set("X-Echo", token)
		w.WriteHeader(a.Status)
		_, _ = w.Write(a.Body)
	}})
	tr, err := newHTTPTransport(func(string) string { return token }, func(string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(proxy.URL)
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = http.ProxyURL(u)
	defer base.CloseIdleConnections()
	tr.BaseURL = "http://api.github.com"
	tr.Client = &http.Client{Transport: base}
	r.engine.Transport = tr
	var log bytes.Buffer
	r.engine.Log = func(b Batch) { _ = json.NewEncoder(&log).Encode(b) }
	b := r.batch()
	if !strings.Contains(log.String(), `"calls":3`) || !strings.Contains(log.String(), `"x-ratelimit-remaining":12000`) {
		t.Fatalf("final budget reading not logged: %s", &log)
	}
	if b.Calls != 3 || requests != 3 || b.Limit != 15000 || b.Remaining != 12000 {
		t.Fatalf("batch %+v requests=%d", b, requests)
	}
	if _, err = tr.Get(t.Context(), "https://example.invalid/other"); err == nil || requests != 3 {
		t.Fatal("sent a request to another origin")
	}
	s := r.state()
	if err := uploadBatch(t, r, true); err != nil {
		t.Fatal(err)
	}
	s = r.state()
	for _, part := range s.Parts {
		raw, err := os.ReadFile(filepath.Join(r.dir, part.Name))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(token)) {
			t.Fatal("credential in compressed part")
		}
		for _, answer := range partAnswers(t, filepath.Join(r.dir, part.Name)) {
			raw, _ = json.Marshal(answer)
			if bytes.Contains(raw, []byte(token)) {
				t.Fatal("credential in envelope")
			}
		}
	}
	raw, _ := json.Marshal(s)
	if bytes.Contains(raw, []byte(token)) || strings.Contains(log.String(), token) {
		t.Fatal("credential in state or batch log")
	}
}
func TestAProxyGrantEndKeepsTheReadPendingAndChargesItsAttempt(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"broker-grant-ended.http", "broker-grant-read-failed.http"} {
		t.Run(name, func(t *testing.T) {
			r := newEngineRig(t)
			r.options.PartBytes = 0
			response := capturedAnswer(t, name)
			requests := 0
			proxy := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
				requests++
				if req.Method != http.MethodConnect {
					githubtest.Unexpected(t, w, req)
					return
				}
				for key, values := range response.Header {
					for _, value := range values {
						w.Header().Add(key, value)
					}
				}
				w.Header().Set("Content-Length", fmt.Sprint(len(response.Body)))
				w.WriteHeader(response.Status)
				_, _ = w.Write(response.Body)
			}})
			tr, err := newHTTPTransport(func(string) string { return "placeholder-not-saved" }, func(string) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			base := tr.Client.Transport.(*http.Transport)
			u, _ := url.Parse(proxy.URL)
			base.Proxy = http.ProxyURL(u)
			defer base.CloseIdleConnections()
			r.engine.Transport = tr
			b := r.batch()
			if err := uploadBatch(t, r, false); err != nil {
				t.Fatal(err)
			}
			s := r.state()
			want := 1
			if response.Status == 503 {
				want = 5
			}
			if b.Exit != 10 || b.Calls != want || requests != want || s.Pace.OwnCalls != want || len(s.Pending) != 1 || len(s.Repositories[0].Failures) != 0 {
				t.Fatalf("proxy response consumed pending source: %+v requests=%d state=%+v", b, requests, s)
			}
			if response.Status == 503 && b.NextAt.Before(r.now.Add(5*time.Minute)) {
				t.Fatalf("proxy 503 did not take bounded backoff %+v", b)
			}
			if len(r.uploads.files[StateName(r.options.Installation)]) == 0 {
				t.Fatal("accounting and pending cursor were not checkpointed")
			}
		})
	}
}
