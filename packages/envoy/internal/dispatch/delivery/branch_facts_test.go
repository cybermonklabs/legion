package delivery

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRepositoryReadKeepsItsForkAndItsName(t *testing.T) {
	t.Parallel()
	var failing atomic.Bool
	fake := newFakeGitHub(t)
	answers := map[string]string{
		"acme/widgets": `{"id":7,"full_name":"acme/widgets","default_branch":"main","fork":true,"visibility":"private"}`,
		"acme/plain":   `{"full_name":"Acme/Plain","default_branch":"main","fork":false}`,
		"acme/old":     `{"full_name":"acme/new","default_branch":"main","fork":false}`,
	}
	for repo, answer := range answers {
		fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
			if failing.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprint(w, `{"message":"Service Unavailable"}`)
				return
			}
			fmt.Fprint(w, answer)
		})
	}
	client := fake.newTestClient()
	ctx := t.Context()
	branches := &Branches{}
	asked := time.Now()
	for _, row := range []struct {
		repo          string
		fork, renamed bool
	}{
		{"acme/widgets", true, false},
		{"acme/plain", false, false},
		{"acme/old", false, true},
	} {
		if branch, read, _ := branches.DefaultBranchOf(ctx, client, row.repo, asked); branch != "main" || read != RepositoryReadable {
			t.Fatalf("DefaultBranchOf(%s) = %q, %v; want main, %v", row.repo, branch, read, RepositoryReadable)
		}
		if facts := branches.RepositoryFacts(nil, row.repo); facts != (RepositoryFacts{Fork: row.fork, Renamed: row.renamed}) {
			t.Fatalf("RepositoryFacts(%s) = %+v; want fork %v, renamed %v", row.repo, facts, row.fork, row.renamed)
		}
	}
	if facts := branches.RepositoryFacts(nil, "acme/other"); facts != (RepositoryFacts{}) {
		t.Fatalf("RepositoryFacts of a repository never read = %+v; want all false", facts)
	}

	failing.Store(true)
	if _, read, _ := branches.DefaultBranchOf(ctx, client, "acme/widgets", asked.Add(BranchCommitStaleAfter)); read != RepositoryReadFailed {
		t.Fatalf("DefaultBranchOf(acme/widgets) while GitHub answers 503 = %v, want %v", read, RepositoryReadFailed)
	}
	if facts := branches.RepositoryFacts(nil, "acme/widgets"); facts != (RepositoryFacts{Fork: true}) {
		t.Fatalf("RepositoryFacts(acme/widgets) after a failed read = %+v; want the last answer's fork true, renamed false", facts)
	}

	failing.Store(false)
	token, err := client.RepositoryToken(ctx, "acme", "widgets")
	if err != nil {
		t.Fatal(err)
	}
	want := githubapp.RepositoryAnswer{DefaultBranch: "main", FullName: "acme/widgets", Fork: true}
	if repository, err := client.Repository(ctx, token, "acme", "widgets"); err != nil || repository != want {
		t.Fatalf("Repository(acme/widgets) = %+v, %v; want %+v", repository, err, want)
	}
}

type deadlineAfterBodyCloseTransport struct {
	base    http.RoundTripper
	onClose func()
}

func (t *deadlineAfterBodyCloseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || !strings.HasSuffix(req.URL.Path, "/access_tokens") {
		return resp, err
	}
	resp.Body = &deadlineClosingBody{ReadCloser: resp.Body, onClose: t.onClose}
	return resp, nil
}

type deadlineClosingBody struct {
	io.ReadCloser
	onClose func()
	once    sync.Once
}

func (b *deadlineClosingBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.onClose)
	return err
}

func TestATokenRefusalBeforeTheGitHubDeadlineStaysARefusal(t *testing.T) {
	t.Parallel()
	errDeadline := errors.New("test GitHub deadline")
	t.Run("a token refusal stays a refusal when the deadline fires before done", func(t *testing.T) {
		t.Parallel()
		mux := http.NewServeMux()
		mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"id":1,"app_slug":"delivery-test","permissions":{"contents":"read"}}`)
		})
		mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
		})
		stop, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		client := newAppClient(t, githubtest.Spec{Handle: mux.ServeHTTP}, githubapp.WithHTTPClient(&http.Client{
			Transport: &deadlineAfterBodyCloseTransport{
				base:    http.DefaultTransport,
				onClose: func() { cancel(errDeadline) },
			},
		}))
		ctx := WithGitHubDeadline(t.Context(), stop)
		branches := &Branches{}
		_, read, err := branches.DefaultBranchOf(ctx, client, "acme/widgets", time.Now())
		if read == RepositoryReadable || err == nil {
			t.Fatalf("DefaultBranchOf = read %v, err %v; want failed token refusal error", read, err)
		}
		if CutByGitHubDeadline(ctx, err) || errors.Is(err, errDeadline) {
			t.Errorf("a 403 token refusal before the deadline was reclassified as a deadline cut: %v", err)
		}
	})
	t.Run("a refusal a call answers after the deadline ended its context stays a refusal, and the cancellation the deadline caused is a cut", func(t *testing.T) {
		t.Parallel()
		stop, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		ctx := WithGitHubDeadline(t.Context(), stop)
		refusal := &githubapp.StatusError{Status: http.StatusForbidden, Body: `{"message":"Resource not accessible by integration"}`}
		call, done := GitHubCall(ctx)
		cancel(errDeadline)
		testwait.Receive(t, "the deadline to end the call's context", call.Done())
		if err := done(refusal); !errors.Is(err, refusal) || CutByGitHubDeadline(ctx, err) {
			t.Errorf("a 403 refusal the call answered after the deadline ended its context returned %v, want the refusal, not a cut", err)
		}
		call, done = GitHubCall(ctx)
		testwait.Receive(t, "the passed deadline to end the next call's context", call.Done())
		if err := done(context.Canceled); !CutByGitHubDeadline(ctx, err) {
			t.Errorf("a call the passed deadline cancelled returned %v, want a cut by the deadline", err)
		}
	})
	t.Run("control: a token mint blocked until the deadline fires is cut by the deadline", func(t *testing.T) {
		t.Parallel()
		arrived := make(chan struct{})
		var once sync.Once
		mux := http.NewServeMux()
		mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"id":1,"app_slug":"delivery-test","permissions":{"contents":"read"}}`)
		})
		mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(_ http.ResponseWriter, r *http.Request) {
			once.Do(func() { close(arrived) })
			select {
			case <-r.Context().Done():
			case <-t.Context().Done():
			}
		})
		stop, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		client := newAppClient(t, githubtest.Spec{Handle: mux.ServeHTTP})
		ctx := WithGitHubDeadline(t.Context(), stop)
		done := make(chan error, 1)
		go func() {
			branches := &Branches{}
			_, _, err := branches.DefaultBranchOf(ctx, client, "acme/widgets", time.Now())
			done <- err
		}()
		testwait.Receive(t, "the token mint to reach GitHub", arrived)
		cancel(errDeadline)
		err := testwait.Receive(t, "the blocked token mint to end at the deadline", done)
		if !CutByGitHubDeadline(ctx, err) || !errors.Is(err, errDeadline) {
			t.Errorf("a token mint cancelled by the deadline returned %v, want CutByGitHubDeadline true", err)
		}
	})
}
