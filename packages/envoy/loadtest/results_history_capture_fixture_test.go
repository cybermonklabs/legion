package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type captureDispatch struct {
	mu     sync.Mutex
	agents map[string]string
	server *httptest.Server
}

func (d *captureDispatch) agent(key string) (string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ua, read := d.agents[key]
	return ua, read
}

func newCaptureDispatch(t *testing.T, fakeURL string, answer func(issue, route string) (int, string)) *captureDispatch {
	t.Helper()
	d := &captureDispatch{agents: map[string]string{}}
	d.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			_, _ = fmt.Fprint(w, `{"ok":true,"commit":"buildsha"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if len(parts) != 5 || parts[2] != "issues" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		route := map[string]string{"v1/results": historyRouteV1, "v2/checks": historyRouteV2}[parts[1]+"/"+parts[4]]
		if route == "" || (route == historyRouteV2) != (r.URL.RawQuery == "limit=200") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		d.mu.Lock()
		d.agents[parts[3]+" "+route] = r.Header.Get("User-Agent")
		d.mu.Unlock()
		if parts[3] == "HIST-2" && fakeURL != "" {
			resp, err := http.Get(fakeURL + "/repos/acme/widgets/commits/" + strings.Repeat("a", 40) + "/pulls")
			if err == nil {
				_ = resp.Body.Close()
			}
		}
		status, body := answer(parts[3], route)
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(d.server.Close)
	return d
}

func writeCapturePlan(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "plan.json")
	writeJudgeStepJSON(t, dir, "plan.json", resultsHistoryPlan{Schema: 1, Issues: []historyIssue{
		{Key: "HIST-1", Class: historyClassFed, Repo: "acme/widgets", Capture: true},
		{Key: "HIST-2", Class: historyClassFill, Repo: "acme/widgets", Capture: true},
		{Key: "HIST-3", Class: historyClassLeftOut, Repo: "acme/widgets"},
	}})
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("fixture-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
