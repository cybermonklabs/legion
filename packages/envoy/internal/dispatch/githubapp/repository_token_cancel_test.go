package githubapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/roundtrip"
)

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
		callers.Go(func() { _, _ = client.RepositoryToken(firstCtx, "acme", "web") })
		<-transport.held
		callers.Go(func() { secondToken, secondErr = client.RepositoryToken(context.Background(), "acme", "web") })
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
		permitted := WithRESTRequestPermit(t.Context(), func(context.Context, RequestAttempt, func() error) (func(bool), *githubrate.Ticket, error) {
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
		refusing := WithRESTRequestPermit(t.Context(), func(context.Context, RequestAttempt, func() error) (func(bool), *githubrate.Ticket, error) {
			close(entered)
			<-refuse
			return nil, nil, late
		})
		permitted := WithRESTRequestPermit(t.Context(), func(_ context.Context, _ RequestAttempt, held func() error) (func(bool), *githubrate.Ticket, error) {
			return func(bool) {}, nil, held()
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

func TestAFailedColdMintDoesNotFailAnotherRepositorysToken(t *testing.T) {
	t.Parallel()
	testColdMintRecovery(t, false)
}

func TestACallerJoiningAMintRetryDoesNotReloadTheGrant(t *testing.T) {
	t.Parallel()
	testColdMintRecovery(t, true)
}

func testColdMintRecovery(t *testing.T, joinRetry bool) {
	t.Helper()
	_, pemText := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		const (
			lookupA = "GET /repos/acme/web/installation"
			lookupB = "GET /repos/acme/docs/installation"
			mint    = "POST /app/installations/7/access_tokens"
			token   = "ghs_mint_retry"
		)
		var mu sync.Mutex
		var requests []string
		mints := 0
		firstReply, laterReplies := make(chan struct{}), make(chan struct{})
		releaseFirst := sync.OnceFunc(func() { close(firstReply) })
		releaseLater := sync.OnceFunc(func() { close(laterReplies) })
		defer releaseFirst()
		defer releaseLater()
		transport := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				defer r.Body.Close()
			}
			request := r.Method + " " + r.URL.Path
			mu.Lock()
			requests = append(requests, request)
			if request == mint {
				mints++
			}
			firstMint := request == mint && mints == 1
			mu.Unlock()

			w := httptest.NewRecorder()
			switch request {
			case lookupA, lookupB, "GET /app/installations/7":
				fmt.Fprint(w, `{"id":7,"permissions":{"contents":"read"}}`)
			case mint:
				if firstMint {
					<-firstReply
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"message":"Internal Server Error"}`)
				} else {
					<-laterReplies
					w.WriteHeader(http.StatusCreated)
					fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"contents":"read"}}`,
						token, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
				}
			default:
				t.Errorf("unexpected GitHub request %s", request)
				w.WriteHeader(http.StatusNotFound)
			}
			return w.Result(), nil
		})
		client, err := New(&auth.AppConfig{ClientID: "Iv1.mint", PEM: pemText}, "https://github.test",
			WithHTTPClient(&http.Client{Transport: transport}))
		if err != nil {
			t.Fatal(err)
		}
		ctx := t.Context()
		for _, repo := range []string{"web", "docs"} {
			if id, err := client.installationID(ctx, "acme", repo); err != nil || id != 7 {
				t.Fatalf("warm acme/%s installation = (%d, %v), want installation 7", repo, id, err)
			}
		}
		type answer struct {
			token string
			err   error
		}
		readToken := func(repo string) <-chan answer {
			result := make(chan answer, 1)
			go func() {
				got, err := client.RepositoryToken(ctx, "acme", repo)
				result <- answer{got, err}
			}()
			return result
		}
		a := readToken("web")
		synctest.Wait()
		if want := []string{lookupA, lookupB, mint}; !slices.Equal(requests, want) {
			t.Fatalf("requests before acme/docs joins = %v, want %v", requests, want)
		}
		b := readToken("docs")
		synctest.Wait()
		releaseFirst()
		if !joinRetry {
			releaseLater()
		}

		if got := <-a; got.token != "" || got.err == nil || !strings.Contains(got.err.Error(), "status 500") {
			t.Errorf("leader acme/web = (%q, %v), want its HTTP 500 and no token", got.token, got.err)
		}
		if joinRetry {
			synctest.Wait()
			if want := []string{lookupA, lookupB, mint, mint}; !slices.Equal(requests, want) {
				t.Fatalf("requests before the third caller joins = %v, want %v with the second mint still in flight", requests, want)
			}
			third := readToken("docs")
			synctest.Wait()
			releaseLater()
			if got := <-third; got.token != token || got.err != nil {
				t.Errorf("third caller for acme/docs = (%q, %v), want the successful second mint", got.token, got.err)
			}
		}
		if got := <-b; got.token != token || got.err != nil {
			t.Errorf("joined acme/docs = (%q, %v), want the successful second mint", got.token, got.err)
		}
		if got, err := client.RepositoryToken(ctx, "acme", "docs"); got != token || err != nil {
			t.Errorf("next acme/docs token = (%q, %v), want the cached token", got, err)
		}
		if want := []string{lookupA, lookupB, mint, mint}; !slices.Equal(requests, want) {
			t.Errorf("GitHub requests = %v, want %v (two mints and no lookups after warming)", requests, want)
		}
	})
}

// A caller that ends while its App call is admitted, or while its request permit answers, gets its
// call unsent: it spends nothing of its budget (githubreads.Spend) and counts as not sent
// (githubreads.NoteSent), and GitHub gets nothing; main's transport sent nothing on an ended context
// either. Here the permit ends the caller and then grants the call. Fails with the control that
// drops the client's last check of its caller before it spends
// (controls/fb10/fb10-12-no-final-check.patch), whose call spends the caller's one request.
func TestACallerThatEndsBeforeItsCallSpendsSendsNothingAndSpendsNothing(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		fake := &limitGitHub{installationID: 7}
		client, err := New(&auth.AppConfig{ClientID: "Iv1.ended", PEM: pemText}, "https://github.test",
			WithHTTPClient(&http.Client{Transport: memoryGitHub{fake: fake}}))
		if err != nil || client == nil {
			t.Fatalf("new client: %v", err)
		}
		budget := githubreads.WithBudget(context.Background(), 1)
		asked, end := context.WithCancel(budget)
		defer end()
		caller, attempt := githubreads.Begin(asked, githubreads.WebhookRedelivery)
		permitted := WithRESTRequestPermit(caller, func(context.Context, RequestAttempt, func() error) (func(bool), *githubrate.Ticket, error) {
			end()
			return func(bool) {}, nil, nil
		})
		if _, err := client.Installed(permitted, "acme", "web"); !errors.Is(err, context.Canceled) {
			t.Fatalf("the App call whose caller ended before it spent answered %v, want its caller's end", err)
		}
		sent, _, _ := attempt.Outcome()
		if spent := githubreads.Spend(budget); spent != nil || sent || fake.count("/repos/acme/web/installation") != 0 {
			t.Fatalf("the App call whose caller ended left its budget %v, counted sent %t, and GitHub got %d requests; want its budget whole, not sent, and none",
				spent, sent, fake.count("/repos/acme/web/installation"))
		}
	})
}
