package githubapp

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestQueueTokenNeedsBothWritePermissions(t *testing.T) {
	for _, missing := range []string{"", "contents", "pull_requests"} {
		t.Run(missing, func(t *testing.T) {
			mints := 0
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/web/installation":
					contents, pulls := "write", "write"
					if missing == "contents" {
						contents = "read"
					}
					if missing == "pull_requests" {
						pulls = "read"
					}
					_, _ = fmt.Fprintf(w, `{"id":7,"permissions":{"contents":%q,"pull_requests":%q,"metadata":"read"}}`, contents, pulls)
				case "/repos/acme/web":
					_, _ = fmt.Fprint(w, `{"id":11,"full_name":"acme/web"}`)
				case "/app/installations/7/access_tokens":
					permissions, scoped := scopedMintRequest(t, w, r)
					if !scoped {
						return
					}
					mints++
					if len(permissions) != 2 || permissions["contents"] != "write" || permissions["pull_requests"] != "write" {
						t.Errorf("unexpected queue token permissions: %v", permissions)
					}
					w.WriteHeader(http.StatusCreated)
					_, _ = fmt.Fprintf(w, `{"token":"ghs_queue","expires_at":%q,"permissions":{"contents":"write","pull_requests":"write","metadata":"read"},"repositories":[{"id":11,"full_name":"acme/web"}]}`, time.Now().Add(time.Hour).Format(time.RFC3339))
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			writer, ok := any(client).(interface {
				RepositoryQueueToken(context.Context, string, string) (string, time.Time, error)
			})
			if !ok {
				t.Fatal("queue token mint is unavailable")
			}
			token, _, err := writer.RepositoryQueueToken(t.Context(), "acme", "web")
			if missing == "" {
				if err != nil || token != "ghs_queue" || mints != 1 {
					t.Fatalf("mint = %q, %v, count %d", token, err, mints)
				}
			} else if err == nil || token != "" || mints != 0 {
				t.Fatalf("missing %s granted token=%q error=%v mints=%d", missing, token, err, mints)
			}
		})
	}
}
