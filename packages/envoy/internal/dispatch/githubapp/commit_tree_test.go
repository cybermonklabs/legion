package githubapp

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestCommitTreeReadsTheRootTree(t *testing.T) {
	tree := "abcdef0123456789abcdef0123456789abcdef01"
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q}}`, checkRunCommit, tree)
	})
	got, err := client.CommitTree(t.Context(), "token", "acme", "web", checkRunCommit)
	if err != nil || got != tree {
		t.Fatalf("tree = %q, %v, want %q", got, err, tree)
	}
	if sent := fake.last(t); sent.path != "/repos/acme/web/git/commits/"+checkRunCommit {
		t.Fatalf("read %+v", sent)
	}
}

func TestCommitTreeRefusesMissingOrWrongCommitAndTree(t *testing.T) {
	for _, answer := range []string{`{}`, `{"sha":"wrong","tree":{"sha":"abcdef0123456789abcdef0123456789abcdef01"}}`, `{"sha":"0123456789abcdef0123456789abcdef01234567","tree":{"sha":"short"}}`} {
		t.Run(answer, func(t *testing.T) {
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, answer) })
			if got, err := client.CommitTree(t.Context(), "token", "acme", "web", checkRunCommit); err == nil || got != "" {
				t.Fatalf("tree = %q, %v", got, err)
			}
		})
	}
}

func TestRepositoryActionsWriteTokenAsksForActionsWriteAlone(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/web/installation":
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"actions":"write","metadata":"read"}}`)
		case "/repos/acme/web":
			_, _ = fmt.Fprint(w, `{"id":11,"full_name":"acme/web"}`)
		case "/app/installations/7/access_tokens":
			permissions, scoped := scopedMintRequest(t, w, r)
			if !scoped {
				return
			}
			if len(permissions) != 1 || permissions["actions"] != "write" {
				t.Errorf("permissions = %v", permissions)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"actions-token","expires_at":%q,"permissions":{"actions":"write"},"repositories":[{"id":11,"full_name":"acme/web"}]}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		default:
			t.Errorf("unexpected path %s", r.URL)
			w.WriteHeader(404)
		}
	})
	token, _, err := client.RepositoryActionsWriteToken(t.Context(), "acme", "web")
	if err != nil || token != "actions-token" {
		t.Fatalf("token = %q, %v", token, err)
	}
}

func TestRepositoryActionsWriteTokenRefusesAnInstallationWithoutActionsWrite(t *testing.T) {
	mints := 0
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/web/installation" {
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"actions":"read"}}`)
			return
		}
		mints++
		w.WriteHeader(500)
	})
	_, _, err := client.RepositoryActionsWriteToken(t.Context(), "acme", "web")
	if !errors.Is(err, ErrNoActionsWrite) || mints != 0 {
		t.Fatalf("err = %v, mints = %d", err, mints)
	}
}
