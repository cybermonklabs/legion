package githubapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

var errTestStop = errors.New("the test's send stop")

type stopMarkKey struct{}

// stallingGitHub answers every request only once the request's own context ends, and counts the
// requests it was sent.
func stallingGitHub(t *testing.T) (*Client, *atomic.Int64) {
	t.Helper()
	var sent atomic.Int64
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		<-r.Context().Done()
	}})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.stop", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("build the client: %v", err)
	}
	return client, &sent
}

// A send stop ends a call in flight with its cause, and leaves the caller's own context running.
func TestASendStopEndsACallInFlightAndNotTheCallersContext(t *testing.T) {
	t.Parallel()
	client, sent := stallingGitHub(t)
	ctx := t.Context()
	stop, end := context.WithCancelCause(context.Background())
	t.Cleanup(func() { end(nil) })
	go func() {
		for sent.Load() == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		end(errTestStop)
	}()
	began := time.Now()
	_, _, _, err := client.Read(WithSendStop(ctx, stop, nil), "ghs_stop", "/repos/acme/web/pulls/1")
	if !errors.Is(err, errTestStop) {
		t.Fatalf("a call its send stop ended answered %v, want an error that names the stop's cause", err)
	}
	if waited := time.Since(began); waited > RequestTimeout/2 {
		t.Fatalf("the call ended %s after it began, want it ended at the stop, far inside its own %s bound", waited, RequestTimeout)
	}
	if ctx.Err() != nil {
		t.Fatalf("the send stop ended the caller's own context: %v", ctx.Err())
	}
	if got := sent.Load(); got != 1 {
		t.Fatalf("GitHub was sent %d requests, want the one the stop ended", got)
	}
}

// A call whose send stop has already ended sends nothing, over REST and GraphQL alike.
func TestACallPastItsSendStopSendsNothing(t *testing.T) {
	t.Parallel()
	client, sent := stallingGitHub(t)
	stop, end := context.WithCancelCause(context.Background())
	end(errTestStop)
	var stopped atomic.Int64
	ctx := WithSendStop(t.Context(), stop, func(call context.Context) {
		if call.Value(stopMarkKey{}) == "marked" {
			stopped.Add(1)
		}
	})
	ctx = context.WithValue(ctx, stopMarkKey{}, "marked")
	if _, _, _, err := client.Read(ctx, "ghs_stop", "/repos/acme/web/pulls/1"); !errors.Is(err, errTestStop) {
		t.Fatalf("a REST call past its send stop answered %v, want an error that names the stop's cause", err)
	}
	if _, _, _, err := client.GraphQL(ctx, "ghs_stop", "query { viewer { login } }", nil); !errors.Is(err, errTestStop) {
		t.Fatalf("a GraphQL query past its send stop answered %v, want an error that names the stop's cause", err)
	}
	if got := sent.Load(); got != 0 {
		t.Fatalf("GitHub was sent %d requests past the stop, want none", got)
	}
	if got := stopped.Load(); got < 2 {
		t.Fatalf("the stop told its caller of %d calls it kept from GitHub, want the REST call and the GraphQL query, each on its own context", got)
	}
}

// A token mint a send stop cuts in flight keeps the repository's installation: the next mint of
// the repository's token sends no second lookup of it, as a client with no stop sends none.
func TestAMintItsSendStopCutKeepsTheRepositorysInstallation(t *testing.T) {
	t.Parallel()
	var lookups, mints atomic.Int64
	minting := make(chan struct{}, 1)
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/web/installation":
			lookups.Add(1)
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"contents":"read","metadata":"read"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations/7":
			_, _ = fmt.Fprint(w, `{"permissions":{"contents":"read","metadata":"read","pull_requests":"read"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens":
			if mints.Add(1) == 1 {
				// Read the body first: the server sees the client go (and ends r's context) only
				// once a request's body is read.
				_, _ = io.Copy(io.Discard, r.Body)
				minting <- struct{}{}
				select {
				case <-r.Context().Done():
				case <-t.Context().Done():
				}
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"ghs_stop_7","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.stop", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("build the client: %v", err)
	}
	stop, end := context.WithCancelCause(context.Background())
	t.Cleanup(func() { end(nil) })
	go func() {
		select {
		case <-minting:
			end(errTestStop)
		case <-t.Context().Done():
		}
	}()
	if _, err := client.RepositoryToken(WithSendStop(t.Context(), stop, nil), "acme", "web"); !errors.Is(err, errTestStop) {
		t.Fatalf("the mint its send stop cut answered %v, want an error that names the stop's cause", err)
	}
	if _, err := client.RepositoryToken(t.Context(), "acme", "web"); err != nil {
		t.Fatalf("mint acme/web's token with no stop: %v", err)
	}
	if got, minted := lookups.Load(), mints.Load(); got != 1 || minted != 2 {
		t.Fatalf("GitHub was asked %d times for acme/web's installation and %d times for a token, want the installation once and a token twice", got, minted)
	}
}

// A context with no send stop is bounded by nothing more: the control for the two tests above,
// whose stand-in only answers when a request's context ends.
func TestAContextWithNoSendStopIsItself(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	bounded, done := stopBounded(ctx)
	defer done()
	if bounded != ctx {
		t.Fatal("a context with no send stop was bounded again")
	}
}

// The permit of each send names the installation it is about: an installation token's REST call
// and GraphQL query name the installation, the App's read of the installation and its token's mint
// name the installation too, and the App's lookup of the repository's installation names none.
func TestAPermitNamesTheInstallationOfItsSend(t *testing.T) {
	t.Parallel()
	_, client := startRateGitHub(t, WithRateCounter(githubrate.NewCounter()))
	var mu sync.Mutex
	var named []int64
	ctx := WithRESTRequestPermit(t.Context(), func(ctx context.Context) error {
		id, installation := PermitInstallation(ctx)
		if !installation {
			id = -1
		}
		mu.Lock()
		defer mu.Unlock()
		named = append(named, id)
		return nil
	})
	token, err := client.RepositoryToken(ctx, "acme", "web")
	if err != nil {
		t.Fatalf("mint acme/web's token: %v", err)
	}
	mu.Lock()
	minting := slices.Clone(named)
	named = nil
	mu.Unlock()
	if !slices.Contains(minting, -1) || !slices.Contains(minting, 7) || slices.ContainsFunc(minting, func(id int64) bool { return id != -1 && id != 7 }) {
		t.Fatalf("the lookup and mint's permits named installations %v, want the repository's lookup naming none (-1) and the mint naming installation 7", minting)
	}
	if _, status, _, err := client.Read(ctx, token, "/repos/acme/web/pulls/1"); err != nil || status != http.StatusOK {
		t.Fatalf("read with the minted token: status %d, %v", status, err)
	}
	if _, status, _, err := client.GraphQL(ctx, token, "query { viewer { login } }", nil); err != nil || status != http.StatusOK {
		t.Fatalf("query with the minted token: status %d, %v", status, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(named, []int64{7, 7}) {
		t.Fatalf("the read's and the query's permits named %v, want installation 7 twice", named)
	}
}

// InstallationRemaining is the core count GitHub's last answer of the hour named for the
// installation, and unknown for an installation no answer named or a client with no Counter.
func TestInstallationRemainingIsTheCountGitHubNamed(t *testing.T) {
	t.Parallel()
	_, client := startRateGitHub(t, WithRateCounter(githubrate.NewCounter()))
	ctx := t.Context()
	if _, known := client.InstallationRemaining(7); known {
		t.Fatal("installation 7's remaining count is known before any answer named it")
	}
	token, err := client.Token(ctx, 7)
	if err != nil {
		t.Fatalf("mint installation 7's token: %v", err)
	}
	if _, status, _, err := client.Read(ctx, token, "/repos/acme/web/pulls/1"); err != nil || status != http.StatusOK {
		t.Fatalf("read with the minted token: status %d, %v", status, err)
	}
	if remaining, known := client.InstallationRemaining(7); !known || remaining != 4990 {
		t.Fatalf("installation 7 has %d left (known %t), want the 4990 GitHub named", remaining, known)
	}
	if _, known := client.InstallationRemaining(8); known {
		t.Fatal("installation 8's remaining count is known, though no answer named it")
	}
	_, counterless := startRateGitHub(t)
	if _, known := counterless.InstallationRemaining(7); known {
		t.Fatal("a client with no Counter knows a remaining count")
	}
}
