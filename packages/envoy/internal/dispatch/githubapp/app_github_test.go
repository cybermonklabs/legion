package githubapp

import (
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	primaryTestClientID     = "Iv1.primary"
	primaryTestInstallation = 77
)

type appRequest struct {
	line, ifNoneMatch, body string
	status                  int
}

type appGitHub struct {
	t      *testing.T
	server *httptest.Server
	public *rsa.PublicKey

	mu            sync.Mutex
	now           func() time.Time
	installations map[string]int64
	grants        map[string]map[string]string
	mintAnswer    func(answer map[string]any)
	listAnswer    string
	answer        map[string]http.HandlerFunc
	mints         int
	requests      []appRequest
}

func startRevalidatingGitHub(t *testing.T) *appGitHub {
	t.Helper()
	key, _ := githubtest.Key(t)
	fake := &appGitHub{
		t: t, public: &key.PublicKey, now: time.Now,
		installations: map[string]int64{primaryTestClientID: primaryTestInstallation},
		grants:        map[string]map[string]string{primaryTestClientID: {"actions": "read", "contents": "read", "metadata": "read"}},
		listAnswer:    `{"total_count":1,"repositories":[{"id":11,"full_name":"acme/web"}]}`,
		answer:        map[string]http.HandlerFunc{},
	}
	fake.server = githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		answer := httptest.NewRecorder()
		maps.Copy(answer.Header(), w.Header())
		fake.serve(answer, r)
		status, validator := answer.Code, r.Header.Get("If-None-Match")
		if r.Method == http.MethodGet && status == http.StatusOK {
			digest := sha256.Sum256(answer.Body.Bytes())
			etag := `"` + hex.EncodeToString(digest[:8]) + `"`
			answer.Header().Set("ETag", etag)
			if validator == etag {
				status = http.StatusNotModified
			}
		}
		fake.change(func(f *appGitHub) {
			f.requests[len(f.requests)-1].status = status
		})
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(status)
		if status != http.StatusNotModified {
			_, _ = w.Write(answer.Body.Bytes())
		}
	}})
	return fake
}

func (f *appGitHub) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		f.t.Errorf("read the request body: %v", err)
	}
	if sent := r.Header.Get("Content-Type"); (len(body) != 0) != (sent == "application/json") {
		f.t.Errorf("%s %s sent Content-Type %q with a body of %d bytes; want application/json with a body alone", r.Method, r.URL.Path, sent, len(body))
	}
	signer, issuer := r.Header.Get("Authorization"), ""
	if token, ok := strings.CutPrefix(signer, "Bearer "); ok {
		signer = token
		if strings.Count(token, ".") == 2 {
			issuer = f.issuer(token)
			signer = "jwt " + issuer
		}
	}
	route := r.Method + " " + r.URL.Path
	line := route
	if r.URL.RawQuery != "" {
		line += "?" + r.URL.RawQuery
	}
	f.mu.Lock()
	f.requests = append(f.requests, appRequest{
		line: line + " " + signer, ifNoneMatch: r.Header.Get("If-None-Match"), body: string(body),
	})
	override := f.answer[route]
	installation, grant, list := f.installations[issuer], f.grants[issuer], f.listAnswer
	f.mu.Unlock()
	app := "/app/installations/" + strconv.FormatInt(installation, 10)
	switch {
	case override != nil:
		override(w, r)
	case issuer != "" && r.Method == http.MethodGet && (r.URL.Path == "/repos/acme/web/installation" || r.URL.Path == app):
		_ = json.NewEncoder(w).Encode(map[string]any{"id": installation, "permissions": grant})
	case issuer != "" && r.Method == http.MethodPost && r.URL.Path == app+"/access_tokens":
		f.mint(w, installation, body)
	case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
		if _, err := fmt.Fprint(w, list); err != nil {
			f.t.Errorf("write the answer to %s: %v", route, err)
		}
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/web/"):
		if _, err := fmt.Fprint(w, `{}`); err != nil {
			f.t.Errorf("write the answer to %s: %v", route, err)
		}
	default:
		githubtest.Unexpected(f.t, w, r)
	}
}

func (f *appGitHub) mint(w http.ResponseWriter, installation int64, body []byte) {
	var mint struct {
		RepositoryIDs []int64           `json:"repository_ids"`
		Permissions   map[string]string `json:"permissions"`
	}
	if err := json.Unmarshal(body, &mint); err != nil {
		f.t.Errorf("decode the mint body %s: %v", body, err)
	}
	f.mu.Lock()
	f.mints++
	n, now, change := f.mints, f.now(), f.mintAnswer
	f.mu.Unlock()
	permissions := maps.Clone(mint.Permissions)
	permissions["metadata"] = "read"
	answer := map[string]any{
		"token": fmt.Sprintf("ghs_%d_read_%d", installation, n), "expires_at": now.Add(time.Hour).UTC(), "permissions": permissions,
	}
	if len(mint.RepositoryIDs) != 0 {
		answer["repository_selection"] = "selected"
		answer["repositories"] = []map[string]any{{"id": 11, "full_name": "acme/web"}}
		if change != nil {
			change(answer)
		}
	}
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(answer)
}

func (f *appGitHub) issuer(token string) string {
	issuer, ok := githubtest.JWTIssuer(token, f.public)
	if !ok || issuer == "" {
		f.t.Errorf("a JWT-shaped bearer does not verify against the App key, or names no issuer")
	}
	return issuer
}

func (f *appGitHub) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	lines := make([]string, len(f.requests))
	for i, request := range f.requests {
		lines[i] = request.line
	}
	return lines
}

func (f *appGitHub) requestsSince(n int) []appRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests[n:])
}

func (f *appGitHub) mintBodies() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var bodies []string
	for _, request := range f.requests {
		if strings.Contains(request.line, "/access_tokens ") {
			bodies = append(bodies, request.body)
		}
	}
	return bodies
}

func (f *appGitHub) change(change func(*appGitHub)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}
