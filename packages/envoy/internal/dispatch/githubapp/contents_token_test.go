package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func scopedMintRequest(t *testing.T, w http.ResponseWriter, r *http.Request) (map[string]string, bool) {
	t.Helper()
	var request struct {
		RepositoryIDs []int64           `json:"repository_ids"`
		Permissions   map[string]string `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		t.Errorf("decode mint: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return nil, false
	}
	if len(request.RepositoryIDs) == 0 {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_metadata", "expires_at": time.Now().Add(time.Hour), "permissions": request.Permissions})
		return nil, false
	}
	if len(request.RepositoryIDs) != 1 || request.RepositoryIDs[0] != 11 {
		t.Errorf("scoped mint requested the wrong repository IDs: %v", request.RepositoryIDs)
	}
	return request.Permissions, true
}

func TestWorkerTokenIsRepositoryContentsReadOnly(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/web/installation":
			fmt.Fprint(w, `{"id":7,"permissions":{"contents":"read","metadata":"read"}}`)
			return
		case "/repos/acme/web":
			fmt.Fprint(w, `{"id":11,"full_name":"acme/web"}`)
			return
		case "/installation/repositories":
			if r.Header.Get("Authorization") != "Bearer ghs_read_only" || r.URL.Query().Get("per_page") != "2" {
				t.Error("repository verification must use the scoped token and a bounded request")
			}
			w.Header().Set("X-RateLimit-Resource", "core")
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "4990")
			w.Header().Set("X-RateLimit-Used", "10")
			w.Header().Set("X-RateLimit-Reset", "1765000000")
			fmt.Fprint(w, `{"total_count":1,"repositories":[{"id":11,"full_name":"acme/web"}]}`)
			return
		}
		permissions, scoped := scopedMintRequest(t, w, r)
		if !scoped {
			return
		}
		if len(permissions) != 1 || permissions["contents"] != "read" {
			t.Errorf("worker token grant = %v", permissions)
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_read_only","expires_at":%q,"permissions":{"contents":"read","metadata":"read"}}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	var verification RequestAnswer
	ctx := WithRequestObserver(t.Context(), func(answer RequestAnswer) {
		if answer.PathTemplate == "/installation/repositories" {
			verification = answer
		}
	})
	token, expires, err := client.RepositoryContentsToken(ctx, "acme", "web")
	if err != nil || token != "ghs_read_only" || expires.IsZero() {
		t.Fatalf("worker token = %q, %v, %v", token, expires, err)
	}
	if sent := fake.last(t); sent.path != "/installation/repositories" {
		t.Fatalf("the listed repository scope was not read: %+v", sent)
	}
	// The scoped token's first request is counted under its installation, with the rate-limit
	// headers GitHub answered it with.
	want := RequestAnswer{Method: http.MethodGet, PathTemplate: "/installation/repositories", Installation: 7, Answer: http.StatusOK, Rate: RateHeaders{
		Resource: "core", Limit: 5000, Remaining: 4990, Used: 10, Reset: 1765000000,
		HasResource: true, HasLimit: true, HasRemaining: true, HasUsed: true, HasReset: true,
	}}
	if verification != want {
		t.Fatalf("scoped token's first request = %+v, want %+v", verification, want)
	}
	if scope := client.TokenScope(token); scope != InstallationScope(7) {
		t.Fatalf("worker token scope = %q", scope)
	}
}

func TestRepositoryChecksTokenDoesNotReturnAnUnusableGrant(t *testing.T) {
	for _, row := range []struct {
		name, installed, answer string
		wantMint                bool
	}{
		{"read-only installation", "read", "", false},
		{"grant contains contents", "write", `{"checks":"write","contents":"read"}`, true},
		{"checks is only read", "write", `{"checks":"read","metadata":"read"}`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/web/installation":
					fmt.Fprintf(w, `{"id":7,"permissions":{"checks":%q,"metadata":"read"}}`, row.installed)
				case "/repos/acme/web":
					fmt.Fprint(w, `{"id":11,"full_name":"acme/web"}`)
				case "/app/installations/7/access_tokens":
					if _, scoped := scopedMintRequest(t, w, r); !scoped {
						return
					}
					w.WriteHeader(http.StatusCreated)
					fmt.Fprintf(w, `{"token":"ghs_refused","expires_at":%q,"permissions":%s}`,
						time.Now().Add(time.Hour).Format(time.RFC3339), row.answer)
				default:
					t.Errorf("unexpected GitHub path: %s", r.URL.Path)
				}
			})
			token, expires, err := client.RepositoryChecksToken(t.Context(), "acme", "web")
			if err == nil || token != "" || !expires.IsZero() || client.TokenScope("ghs_refused") != "" {
				t.Fatalf("bad grant returned or registered a usable token: token returned=%v, expires=%v, err=%v",
					token != "", expires, err)
			}
			if row.wantMint {
				if sent := fake.last(t); sent.path != "/app/installations/7/access_tokens" {
					t.Fatalf("the mint response was not reached: %+v", sent)
				}
			} else if !errors.Is(err, ErrNoChecksWrite) || fake.last(t).path != "/repos/acme/web/installation" {
				t.Fatalf("a read-only installation should stop at the grant read: %v", err)
			}
		})
	}
}

func TestScopedMintRefusesAnotherRepository(t *testing.T) {
	for _, row := range []struct {
		permission, access string
		mint               func(*Client, context.Context, string, string) (string, time.Time, error)
	}{
		{"checks", "write", (*Client).RepositoryChecksToken},
		{"contents", "read", (*Client).RepositoryContentsToken},
	} {
		t.Run(row.permission, func(t *testing.T) {
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/web/installation":
					fmt.Fprint(w, `{"id":7,"permissions":{"checks":"write","contents":"read","metadata":"read"}}`)
				case "/repos/acme/web":
					fmt.Fprint(w, `{"id":11,"full_name":"acme/web"}`)
				case "/app/installations/7/access_tokens":
					if _, scoped := scopedMintRequest(t, w, r); !scoped {
						return
					}
					w.WriteHeader(http.StatusCreated)
					if r.Header.Get("Authorization") == "" {
						t.Error("an unsigned mint reached the test server")
					}
					fmt.Fprintf(w, `{"token":"ghs_wrong_repo","expires_at":%q,"permissions":{%q:%q},"repository_selection":"selected","repositories":[{"id":22,"full_name":"acme/other"}]}`,
						time.Now().Add(time.Hour).Format(time.RFC3339), row.permission, row.access)
				default:
					t.Errorf("unexpected GitHub path: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			token, expires, err := row.mint(client, t.Context(), "acme", "web")
			if err == nil || token != "" || !expires.IsZero() || client.TokenScope("ghs_wrong_repo") != "" {
				t.Fatalf("another repository was returned or registered: token returned=%v, expires=%v, err=%v", token != "", expires, err)
			}
		})
	}
}
