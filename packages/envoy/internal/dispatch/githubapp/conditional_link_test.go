package githubapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// A reader that pages by GitHub's Link header reads unconditionally: a 304 carries no Link, and the
// Link of a kept answer can be out of date for a page whose body has not changed. Each row reads
// twice from a GitHub that answers every GET an empty list under an ETag of its URL and a Link
// header, and 304 to an If-None-Match naming that ETag, and neither read may carry If-None-Match.
// Read, the control, pages by nothing, and its second read carries the ETag of its first answer.
func TestAReadThatPagesByLinkIsNeverConditional(t *testing.T) {
	t.Parallel()
	since := time.Now().Add(-time.Hour)
	const pulls = "/repos/acme/widgets/pulls?per_page=100"
	for _, row := range []struct {
		name        string
		read        func(ctx context.Context, client *Client, token string) error
		conditional bool
	}{
		{name: "ListIssueCommentsSince", read: func(ctx context.Context, client *Client, token string) error {
			_, err := client.ListIssueCommentsSince(ctx, token, "acme", "widgets", 7, since)
			return err
		}},
		{name: "NewestIssueCloseEventSince", read: func(ctx context.Context, client *Client, token string) error {
			_, _, err := client.NewestIssueCloseEventSince(ctx, token, "acme", "widgets", 7, since, func(IssueEvent) bool { return true })
			return err
		}},
		{name: "Deliveries", read: func(ctx context.Context, client *Client, _ string) error {
			_, err := client.Deliveries(ctx, since, nil)
			return err
		}},
		{name: "ReadConditionalWithin with no etag", read: func(ctx context.Context, client *Client, token string) error {
			_, status, _, err := client.ReadConditionalWithin(ctx, token, pulls, "", responseLimit)
			if err == nil && status != http.StatusOK {
				err = fmt.Errorf("status %d, want 200", status)
			}
			return err
		}},
		{name: "Read, the control", conditional: true, read: func(ctx context.Context, client *Client, token string) error {
			_, status, _, err := client.Read(ctx, token, pulls)
			if err == nil && status != http.StatusOK {
				err = fmt.Errorf("status %d, want 200", status)
			}
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, github := newLinkGitHub(t)
			token, err := client.Token(t.Context(), 1)
			if err != nil {
				t.Fatalf("mint a token: %v", err)
			}
			for i := range 2 {
				if err := row.read(t.Context(), client, token); err != nil {
					t.Fatalf("read %d: %v", i+1, err)
				}
			}
			sent := github.sent()
			if len(sent) != 2 {
				t.Fatalf("two reads sent GitHub %d requests, want 2: %+v", len(sent), sent)
			}
			want := ""
			if row.conditional {
				want = sent[0].etag
			}
			if sent[0].ifNoneMatch != "" || sent[1].ifNoneMatch != want {
				t.Fatalf("the two reads sent If-None-Match %q and %q, want none and %q", sent[0].ifNoneMatch, sent[1].ifNoneMatch, want)
			}
		})
	}
}

// linkGitHub is a GitHub that mints a token for any installation and answers every other GET with
// an empty list under an ETag of its URL and a Link header naming the page itself as the first,
// which no reader follows, or 304 to an If-None-Match naming that ETag.
type linkGitHub struct {
	mu   sync.Mutex
	seen []linkRequest
}

// linkRequest is one GET linkGitHub answered: the If-None-Match it carried and the ETag it was
// answered under.
type linkRequest struct {
	ifNoneMatch, etag string
}

// newLinkGitHub is the stand-in and an App client pointed at it.
func newLinkGitHub(t *testing.T) (*Client, *linkGitHub) {
	t.Helper()
	f := &linkGitHub{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%s,"permissions":{"contents":"read","metadata":"read"}}`, r.PathValue("id"))
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_link_%s","expires_at":%q,"permissions":{"contents":"read","metadata":"read"}}`,
			r.PathValue("id"), time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		digest := sha256.Sum256([]byte(r.URL.RequestURI()))
		request := linkRequest{ifNoneMatch: r.Header.Get("If-None-Match"), etag: `"` + hex.EncodeToString(digest[:8]) + `"`}
		f.mu.Lock()
		f.seen = append(f.seen, request)
		f.mu.Unlock()
		w.Header().Set("ETag", request.etag)
		w.Header().Set("Link", "<http://"+r.Host+r.URL.RequestURI()+`>; rel="first"`)
		if request.ifNoneMatch == request.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		fmt.Fprint(w, "[]")
	})
	base := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	_, pemText := testKeyPEM(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return client, f
}

// sent is every GET the stand-in answered but the token mint's, in order.
func (f *linkGitHub) sent() []linkRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]linkRequest(nil), f.seen...)
}
