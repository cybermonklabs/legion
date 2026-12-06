package githubapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestRepositoryIDRefusesUnverifiedAndUnavailableAnswers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		body   string
		limit  bool
		want   error
	}{
		{"own name", 200, `{"id":11,"full_name":"ACME/Web"}`, false, nil},
		{"another full name", 200, `{"id":11,"full_name":"acme/other"}`, false, ErrRepositoryUnverified},
		{"no positive id", 200, `{"id":0,"full_name":"acme/web"}`, false, ErrRepositoryUnverified},
		{"missing", 404, `{"message":"Not Found"}`, false, ErrRepositoryUnverified},
		{"forbidden", 403, `{"message":"Resource not accessible by integration"}`, false, ErrRepositoryUnverified},
		{"rate limited 403", 403, `{"message":"API rate limit exceeded"}`, true, ErrRepositoryUnavailable},
		{"rate limited 429", 429, `{"message":"API rate limit exceeded"}`, true, ErrRepositoryUnavailable},
		{"unavailable", 503, `{"message":"unavailable"}`, false, ErrRepositoryUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/web/installation":
					fmt.Fprint(w, `{"id":7,"permissions":{"metadata":"read"}}`)
				case "/repos/acme/web":
					if row.limit {
						w.Header().Set("Retry-After", "60")
						w.Header().Set("X-RateLimit-Remaining", "0")
					}
					w.WriteHeader(row.status)
					fmt.Fprint(w, row.body)
				case "/app/installations/7/access_tokens":
					scopedMintRequest(t, w, r)
				default:
					t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
				}
			})
			id, err := client.RepositoryID(t.Context(), "acme", "web")
			if row.want == nil {
				if err != nil || id != 11 {
					t.Fatalf("RepositoryID = %d, %v; want 11, nil", id, err)
				}
			} else if id != 0 || !errors.Is(err, row.want) {
				t.Fatalf("RepositoryID = %d, %v; want 0, %v", id, err, row.want)
			}
		})
	}
}

func TestRepositoryIDNeverFollowsAnOldNamesRedirect(t *testing.T) {
	t.Parallel()
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/web/installation":
			fmt.Fprint(w, `{"id":7,"permissions":{"metadata":"read"}}`)
		case "/app/installations/7/access_tokens":
			scopedMintRequest(t, w, r)
		case "/repos/acme/web":
			w.Header().Set("Location", "/repositories/11")
			w.WriteHeader(http.StatusMovedPermanently)
		default:
			t.Errorf("the identity read escaped its repository: %s", r.URL.Path)
			fmt.Fprint(w, `{"id":11,"full_name":"acme/web"}`)
		}
	})
	id, err := client.RepositoryID(t.Context(), "acme", "web")
	if id != 0 || !errors.Is(err, ErrRepositoryUnverified) || !errors.Is(err, ErrRedirectedOffRepository) {
		t.Fatalf("redirected RepositoryID = %d, %v; want unverified redirect with no id", id, err)
	}
}

//ci:reads packages/contracts/fixtures/github-repository-read/*
func TestRepositoryIDReadsEachCapturedAnswer(t *testing.T) {
	t.Parallel()
	type captured struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    json.RawMessage   `json:"body"`
	}
	for _, row := range []struct {
		file, owner, name string
		id                int64
		want              error
	}{
		{"own-200.json", "cybermonklabs", "legion", 1146927990, nil},
		{"old-name-301.json", "sjawhar", "legion", 0, ErrRepositoryUnverified},
		{"redirect-target-200.json", "sjawhar", "legion", 0, ErrRepositoryUnverified},
		{"missing-404.json", "cybermonklabs", "no-such-repository-infra-8102", 0, ErrRepositoryUnverified},
	} {
		t.Run(row.file, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "github-repository-read", row.file))
			if err != nil {
				t.Fatal(err)
			}
			var answer captured
			if err := json.Unmarshal(body, &answer); err != nil {
				t.Fatal(err)
			}
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				base := "/repos/" + row.owner + "/" + row.name
				switch r.URL.Path {
				case base + "/installation":
					fmt.Fprint(w, `{"id":7,"permissions":{"contents":"read","metadata":"read"}}`)
				case "/app/installations/7/access_tokens":
					scopedMintRequest(t, w, r)
				case base:
					for name, value := range answer.Headers {
						if name == "location" {
							value = "/repositories/1146927990"
						}
						w.Header().Set(name, value)
					}
					w.WriteHeader(answer.Status)
					w.Write(answer.Body)
				default:
					t.Errorf("captured identity read escaped to %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			id, err := client.RepositoryID(t.Context(), row.owner, row.name)
			if id != row.id || (row.want == nil && err != nil) || (row.want != nil && !errors.Is(err, row.want)) {
				t.Fatalf("captured %s: id=%d error=%v; want id=%d error=%v", row.file, id, err, row.id, row.want)
			}
			if row.file == "old-name-301.json" && !errors.Is(err, ErrRedirectedOffRepository) {
				t.Fatalf("old name was not refused as a held redirect: %v", err)
			}
		})
	}
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprintf("uncaptured-%d", status), func(t *testing.T) {
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/web/installation":
					fmt.Fprint(w, `{"id":7,"permissions":{"contents":"read","metadata":"read"}}`)
				case "/app/installations/7/access_tokens":
					scopedMintRequest(t, w, r)
				case "/repos/acme/web":
					if status != http.StatusServiceUnavailable {
						w.Header().Set("X-RateLimit-Remaining", "0")
						w.Header().Set("Retry-After", "3600")
					}
					w.WriteHeader(status)
					fmt.Fprint(w, `{"message":"API rate limit exceeded or service unavailable"}`)
				default:
					t.Errorf("unexpected GitHub request %s", r.URL.Path)
					w.WriteHeader(404)
				}
			})
			id, err := client.RepositoryID(t.Context(), "acme", "web")
			if id != 0 || !errors.Is(err, ErrRepositoryUnavailable) {
				t.Fatalf("status %d: id=%d error=%v", status, id, err)
			}
		})
	}
}
