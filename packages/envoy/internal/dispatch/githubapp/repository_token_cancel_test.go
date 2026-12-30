package githubapp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// heldLookupTransport answers the client's GitHub calls in memory from a limitGitHub, holding
// each repository installation lookup until release closes or the lookup's own context ends, as
// a real transport gives up on a request whose caller went away. Every lookup it holds is
// announced on held.
type heldLookupTransport struct {
	fake    *limitGitHub
	held    chan struct{}
	release chan struct{}
}

func (h *heldLookupTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/web/installation" {
		h.held <- struct{}{}
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-h.release:
		}
	}
	recorder := httptest.NewRecorder()
	h.fake.serve(recorder, r)
	return recorder.Result(), nil
}

// Two requests for one repository's token arrive together, as the GitHub proxy serves two
// browser reads of one repository. The first caller goes away (its browser tab closed) while
// GitHub is still answering the installation lookup. The second caller, still waiting, gets its
// token: one caller's cancellation is never another caller's failure.
func TestOneCallersCancellationDoesNotFailAnotherCallersRepositoryToken(t *testing.T) {
	_, pemText := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		fake := &limitGitHub{installationID: 7}
		transport := &heldLookupTransport{fake: fake, held: make(chan struct{}, 4), release: make(chan struct{})}
		client, err := New(&auth.AppConfig{ClientID: "Iv1.cancel", PEM: pemText}, "https://github.test",
			WithHTTPClient(&http.Client{Transport: transport}))
		if err != nil || client == nil {
			t.Fatalf("new client: %v", err)
		}

		firstCtx, cancelFirst := context.WithCancel(context.Background())
		defer cancelFirst()
		var callers sync.WaitGroup
		var secondErr error
		var secondToken string
		// The first caller's own answer is not the contract here: once cancelled, it may fail.
		callers.Go(func() { _, _ = client.RepositoryToken(firstCtx, "acme", "web") })
		<-transport.held
		callers.Go(func() { secondToken, secondErr = client.RepositoryToken(context.Background(), "acme", "web") })
		// Both callers are now waiting on GitHub's answer to the lookup.
		synctest.Wait()

		cancelFirst()
		synctest.Wait()
		close(transport.release)
		callers.Wait()

		if secondErr != nil || secondToken == "" {
			t.Fatalf("the second caller's RepositoryToken(acme/web) = (%q, %v), want its token: the first caller's "+
				"context was cancelled mid-lookup and failed the second caller's live request too, because the "+
				"shared installation lookup runs on the first caller's context", secondToken, secondErr)
		}
	})
}

func TestAnExhaustedRESTPermitDoesNotFailAnOrdinaryRepositoryToken(t *testing.T) {
	_, pemText := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		fake := &limitGitHub{installationID: 7}
		releaseTransport := make(chan struct{})
		close(releaseTransport)
		transport := &heldLookupTransport{fake: fake, held: make(chan struct{}, 4), release: releaseTransport}
		client, err := New(&auth.AppConfig{ClientID: "Iv1.permit", PEM: pemText}, "https://github.test",
			WithHTTPClient(&http.Client{Transport: transport}))
		if err != nil {
			t.Fatal(err)
		}
		spent := errors.New("test REST request allowance spent")
		entered, releasePermit := make(chan struct{}), make(chan struct{})
		permitted := WithRESTRequestPermit(t.Context(), func(context.Context, RequestAttempt, func() error) (func(bool, githubrate.WindowSample), *githubrate.Ticket, error) {
			close(entered)
			<-releasePermit
			return nil, nil, spent
		})
		refused := make(chan error, 1)
		go func() {
			_, err := client.RepositoryToken(permitted, "acme", "web")
			refused <- err
		}()
		<-entered
		var token string
		var ordinaryErr error
		done := make(chan struct{})
		go func() {
			token, ordinaryErr = client.RepositoryToken(t.Context(), "acme", "web")
			close(done)
		}()
		synctest.Wait()
		close(releasePermit)
		<-done
		if !errors.Is(<-refused, spent) {
			t.Fatal("the caller with no permit was not refused")
		}
		if ordinaryErr != nil || token == "" {
			t.Fatalf("the ordinary caller's token lookup failed: %v", ordinaryErr)
		}
	})
}

func TestAnotherCallersRefusedPermitDoesNotFailAPermittedRepositoryToken(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		fake := &limitGitHub{installationID: 7}
		releaseTransport := make(chan struct{})
		close(releaseTransport)
		transport := &heldLookupTransport{fake: fake, held: make(chan struct{}, 4), release: releaseTransport}
		client, err := New(&auth.AppConfig{ClientID: "Iv1.permits", PEM: pemText}, "https://github.test",
			WithHTTPClient(&http.Client{Transport: transport}))
		if err != nil {
			t.Fatal(err)
		}
		late := errors.New("the first caller's request started too late")
		entered, refuse := make(chan struct{}), make(chan struct{})
		refusing := WithRESTRequestPermit(t.Context(), func(context.Context, RequestAttempt, func() error) (func(bool, githubrate.WindowSample), *githubrate.Ticket, error) {
			close(entered)
			<-refuse
			return nil, nil, late
		})
		permitted := WithRESTRequestPermit(t.Context(), func(_ context.Context, _ RequestAttempt, held func() error) (func(bool, githubrate.WindowSample), *githubrate.Ticket, error) {
			return func(bool, githubrate.WindowSample) {}, nil, held()
		})
		refused := make(chan error, 1)
		go func() {
			_, err := client.RepositoryToken(refusing, "acme", "web")
			refused <- err
		}()
		<-entered
		var token string
		var permittedErr error
		done := make(chan struct{})
		go func() {
			token, permittedErr = client.RepositoryToken(permitted, "acme", "web")
			close(done)
		}()
		synctest.Wait()
		close(refuse)
		<-done
		if err := <-refused; !errors.Is(err, late) {
			t.Fatalf("the caller whose permit refused got %v, want its refusal", err)
		}
		if permittedErr != nil || token == "" {
			t.Fatalf("the permitted caller that joined the refused caller's installation lookup got (%q, %v), want its token: "+
				"another caller's refusal is not its own", token, permittedErr)
		}
		if lookups := len(transport.held); lookups != 1 {
			t.Fatalf("the transport saw %d installation lookups, want the permitted caller's one", lookups)
		}
	})
}
