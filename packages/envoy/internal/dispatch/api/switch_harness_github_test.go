package api

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"hash/fnv"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type switchHarnessRepository struct {
	ID          *int64  `json:"repository_id,omitempty"`
	FullName    *string `json:"full_name,omitempty"`
	Unavailable bool    `json:"unavailable,omitempty"`
}

type switchHarnessGitHub struct {
	mu           sync.Mutex
	server       *httptest.Server
	path         string
	repositories map[string]switchHarnessRepository
}

func newSwitchHarnessGitHub(t *testing.T, dir string) *switchHarnessGitHub {
	t.Helper()
	fake := &switchHarnessGitHub{path: filepath.Join(dir, "github-repositories.json"), repositories: map[string]switchHarnessRepository{}}
	if body, err := os.ReadFile(fake.path); err == nil {
		if err := json.Unmarshal(body, &fake.repositories); err != nil {
			t.Fatal(err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	fake.server = githubtest.Serve(t, githubtest.Spec{Handle: fake.serve})
	return fake
}

func (fake *switchHarnessGitHub) app(t *testing.T) *auth.AppConfig {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return &auth.AppConfig{ClientID: "1", PEM: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))}
}

func stableSwitchHarnessRepositoryID(name string) int64 {
	hash := fnv.New64a()
	hash.Write([]byte(strings.ToLower(name)))
	return int64(hash.Sum64()&0x7fffffffffffffff)%9007199254740991 + 1
}

func (fake *switchHarnessGitHub) serve(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) == 4 && parts[0] == "repos" && parts[3] == "installation" {
		WriteJSON(w, 200, map[string]any{"id": 7, "permissions": map[string]string{"contents": "read", "metadata": "read", "issues": "read", "pull_requests": "read", "actions": "read", "checks": "read", "deployments": "read", "statuses": "read"}})
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens" {
		var input struct {
			Permissions map[string]string `json:"permissions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			http.Error(w, "bad token request", 400)
			return
		}
		WriteJSON(w, 201, map[string]any{"token": "ghs_disposable_switchharness", "expires_at": time.Now().Add(time.Hour), "permissions": input.Permissions, "repository_selection": "all"})
		return
	}
	if r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "repos" {
		name := strings.ToLower(parts[1] + "/" + parts[2])
		fake.mu.Lock()
		answer := fake.repositories[name]
		fake.mu.Unlock()
		if answer.Unavailable {
			WriteJSON(w, 503, map[string]string{"message": "disposable GitHub unavailable"})
			return
		}
		id := stableSwitchHarnessRepositoryID(name)
		if answer.ID != nil {
			id = *answer.ID
		}
		fullName := name
		if answer.FullName != nil {
			fullName = *answer.FullName
		}
		WriteJSON(w, 200, map[string]any{"id": id, "full_name": fullName, "name": parts[2], "private": false})
		return
	}
	http.NotFound(w, r)
}

func (fake *switchHarnessGitHub) control(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Repository   string  `json:"repository"`
		RepositoryID *int64  `json:"repository_id"`
		FullName     *string `json:"full_name"`
		Unavailable  *bool   `json:"unavailable"`
	}
	if err := decodeJSON(r, &input); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	raw, _ := json.Marshal(input.Repository)
	repository, _, err := parseIssueRepo(raw, "repository", apicode.RepositoryJoinInput)
	if err != nil || repository == nil || (input.RepositoryID != nil && *input.RepositoryID <= 0) {
		http.Error(w, "repository must be owner/name and repository_id must be positive", 400)
		return
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	answer := fake.repositories[*repository]
	if input.RepositoryID != nil {
		answer.ID = input.RepositoryID
	}
	if input.FullName != nil {
		answer.FullName = input.FullName
	}
	if input.Unavailable != nil {
		answer.Unavailable = *input.Unavailable
	}
	fake.repositories[*repository] = answer
	body, err := json.Marshal(fake.repositories)
	if err == nil {
		err = os.WriteFile(fake.path+".new", body, 0600)
	}
	if err == nil {
		err = os.Rename(fake.path+".new", fake.path)
	}
	if err != nil {
		http.Error(w, "cannot persist fake GitHub control", 500)
		return
	}
	WriteJSON(w, 200, map[string]any{"repository": *repository, "repository_id": answer.ID, "full_name": answer.FullName, "unavailable": answer.Unavailable})
}
