package delivery

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/nettimeout"
)

// githubPageAttempts bounds how many times one list/search page is asked for before the step
// gives up. A reconcile pass of a busy repository makes thousands of page requests and GitHub
// times a slow query out often enough that one of them usually does: three attempts turn a
// single slow page from a failed pass into a page that costs a few more seconds.
const githubPageAttempts = 3

// githubPageRetryWait is how long the first retry of a page waits before asking again, and twice
// it is how long the second waits (githubPageBackoff): 1 s, then 2 s, the two waits
// githubPageAttempts leaves room for. A page GitHub keeps timing out on costs its caller those
// 3 s beside the tries themselves.
//
// One attempt's own deadline is githubapp.RequestTimeout, which githubapp.Client.request applies
// to every call it makes. This file adds none of its own, so a page has one deadline however it
// is read.
const githubPageRetryWait = time.Second

// githubPageBackoff is the wait before each retry of a page, read by the attempt just made
// (Ceiling(attempt)): githubPageRetryWait doubled once per attempt, capped at twice it, so no wait
// holds a caller more than 2 s. With githubPageAttempts at 3 the cap is the second and last wait.
var githubPageBackoff = retry.Backoff{Base: githubPageRetryWait, Cap: 2 * githubPageRetryWait}

// pageClock is the part of a clock a page read waits on between its tries (askGitHubPage), a
// narrowing of clock.Clock: clock.Real in production, and a test's clocktest.Fake, on which a page
// is asked again only once the test moves the fake past the wait before it. The reconcile passes
// its own (Reconcile.clock) and the intakes theirs (heldDurable.clock) down through every reader
// below them; a read the results routes make through an exported reader that takes no clock
// (Attributor.ReadCommitPulls, PullRequestOpenOrMerged and their kin) waits on clock.Real.
type pageClock interface {
	Sleep(ctx context.Context, d time.Duration) error
}

// readGitHubPage performs one GET of a list page, retrying a timeout or one of GitHub's own
// timeout answers up to githubPageAttempts times. Returns the last attempt's answer exactly as
// githubapp.Client.Read would, so a caller's own status handling (a 404 that means "gone", a
// rate limit) is unchanged.
//
// token is the caller's. Every read of more than two requests asks githubapp for a token before
// each page, never once for the whole read (ListWorkflowRuns, ListWorkflowRunJobs, the merged-PR
// search, fetchCommitMessagesWithToken): githubapp.Client.Token hands back a cached token until
// five minutes (tokenExpirySlack) before it expires, and one page can take githubPageAttempts
// attempts of githubapp.RequestTimeout (20 s) and the waits between them, about 63 s, so five slow
// pages can outlast what a cached token has left; a walk whose visit reconciles between its pages
// can outlast a fresh token's hour too. An ask the cache answers costs no GitHub call. A read of
// one or two requests (FetchWorkflowRun, FetchPullRequest) takes one token, which lasts it: two
// requests take at most about two minutes.
//
// Each try runs in a held scope of the pass's attempt (askGitHubPage), and the wait before each
// try asked again is on waits, the caller's clock (pageClock).
func readGitHubPage(ctx context.Context, waits pageClock, client *githubapp.Client, token, path string) ([]byte, int, http.Header, error) {
	return askGitHubPage(ctx, waits, func(asked context.Context) ([]byte, int, http.Header, error) {
		return client.Read(asked, token, path)
	})
}

// readGitHubPageWithin is readGitHubPage with the caller's own body limit in place of the
// client's generic one, for a list whose page can be larger and whose caller decodes only part of
// it (commitPageLimit), and that its caller pages by whether each page came back full. Each try is
// conditional on the ETag of the answer GitHub last gave that page under the token's installation,
// so a page that has not changed comes back as that answer at no cost to the rate limit while one
// installation token lasts in this process (githubapp.Client.ReadRevalidatingWithin). Its waits
// between tries are on waits, as readGitHubPage's are.
func readGitHubPageWithin(ctx context.Context, waits pageClock, client *githubapp.Client, token, path string, limit int64) ([]byte, int, http.Header, error) {
	return askGitHubPage(ctx, waits, func(asked context.Context) ([]byte, int, http.Header, error) {
		return client.ReadRevalidatingWithin(asked, token, path, limit)
	})
}

// queryGitHubPage is readGitHubPage for one GraphQL search page: the same bounded retry on the same
// clock, each try held the same way. A GraphQL query is a read however GitHub spells it, so
// retrying one repeats nothing.
func queryGitHubPage(ctx context.Context, waits pageClock, client *githubapp.Client, token, query string, variables map[string]any) ([]byte, int, http.Header, error) {
	return askGitHubPage(ctx, waits, func(asked context.Context) ([]byte, int, http.Header, error) {
		return client.GraphQL(asked, token, query, variables)
	})
}

// askGitHubPage asks for one page through ask, again while retryGitHubPage says the outcome is
// worth asking again for, and returns the last try's answer. Before each retry it waits
// githubPageBackoff on waits, the caller's clock (pageClock); a caller's context that ends during
// that wait ends the page with the last try's answer.
//
// Each try runs in a held scope of the pass's attempt (githubreads.Hold): the failures the client
// notes on a try asked again are dropped, since the page's outcome is the try it returns, and that
// try's notes are kept. A page GitHub answers 502 once and then reads is no failure of the pass,
// and one it answers 502 every try is the last try's 502.
func askGitHubPage(ctx context.Context, waits pageClock, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
	for attempt := 1; ; attempt++ {
		asked, held := githubreads.Hold(ctx)
		body, status, header, err := ask(asked)
		if retryGitHubPage(ctx, attempt, status, err) && waits.Sleep(ctx, githubPageBackoff.Ceiling(attempt)) == nil {
			held.Drop()
			continue
		}
		held.Keep()
		return body, status, header, err
	}
}

// retryGitHubPage reports whether an attempt's outcome is worth asking again for: this attempt's
// own deadline passing while the caller's context is still alive, any other network timeout, or
// one of GitHub's own gateway-timeout answers (it reports a query it gave up on as a 502 or a
// 504). Everything else -- a 404, a rate limit, a decode failure, a response past the size cap,
// the caller's own context ending -- is the answer, not a reason to ask again.
//
// The other outage statuses (a 408, a 500, a 503: httpoutage.Is) go back to the caller,
// whose retry is the next reconcile pass: a step that fails a page fails its window, and the next
// pass, at most ReconcileInterval later, asks for it again from the last window it recorded; an
// intake handler owes the failed read to that pass's repair (readOwing) and acknowledges the
// envelope. Asking again within seconds helps a query GitHub gave up on under load. A 500 or a 503
// says GitHub is failing, which seconds rarely mend and the next pass meets minutes later, and each
// try would hold an intake handler 1 s and then 2 s more (githubPageBackoff). A 429 is a limit
// whose wait the caller keeps (githubapp.RateLimit).
func retryGitHubPage(ctx context.Context, attempt, status int, err error) bool {
	if attempt >= githubPageAttempts {
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	if err != nil {
		return nettimeout.InChain(err)
	}
	return status == http.StatusBadGateway || status == http.StatusGatewayTimeout
}

// pageAttemptsNote names the retry budget in an error, so a failure that exhausted it reads as
// "GitHub was asked three times" rather than looking like a single unlucky call.
func pageAttemptsNote() string {
	return fmt.Sprintf("after %d attempts", githubPageAttempts)
}
