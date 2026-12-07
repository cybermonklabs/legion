// Package serverwait reads the wait a server names before the next request, in Retry-After or in
// GitHub's X-RateLimit-Reset, by the one rule every reader of such a wait in this module keeps: a
// wait past MaxWait, one hour, reads as MaxWait, never as zero or a negative wait; a negative wait
// reads as no wait; and any other wait reads as itself. Converted as it came, a count of seconds
// past what a time.Duration holds wraps time.Duration(seconds)*time.Second to an arbitrary value,
// often negative, and an epoch near math.MaxInt64 overflows time.Unix into the distant past and
// reads as no wait, so a reader could ask again at once.
//
// Its readers are Dispatch's GitHub client (internal/dispatch/githubapp, rateLimitWait), the
// broker's mint (internal/cipher/secrets, serverWait), the model loop's one retry
// (internal/cipher/judge/internal/agentloop, retryable), the broker helper's refresh and its
// machine login's device code poll (internal/cipher/helper, retryAfter, which names its readers
// there), the NATS writer hold's client (internal/holdrecord, RouteError.RetryAfter), the
// broker's token exchange client (internal/cipherclient, UnavailableError.RetryAfter), which the
// legion binary links too, agent-secrets' own calls to the broker (cmd/cipher,
// apiError.RetryAfter), the broker-token check's introspection (internal/ciphertoken, RetryAfter)
// and the edge listener's read of its projects' repositories (cmd/listener,
// edgeRepositories.read). Each keeps its own fallback for an answer that names no wait. It imports
// the standard library alone, so no binary that links it links a module more.
//
// Waitable is the one rule for whether a caller's context has the time to wait out such a wait
// before a retry, read at the caller's own now. Its readers are the broker's mint retry
// (internal/cipher/secrets, mintRetry.again), which asks it for the wait and a whole attempt after
// it on the Retry's clock, and the model loop's one retry
// (internal/cipher/judge/internal/agentloop, runLeavesWait), which asks it on the wall clock, the
// clock a caller's deadline is set on.
//
// A reader whose failures are otherwise plain errors carries the wait out in a Waited, which
// WaitIn reads back from anywhere in an error's chain: the broker-token check's introspection and
// the edge listener's read of its projects' repositories do, each putting the wait on as Read
// reads it, capped at no bound of its own, since whoever reads it back answers a request it serves
// with a wait no shorter. A schedule of the reader's own, the edge's refresh, keeps its own bound.
package serverwait

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"
)

// MaxWait is the longest wait Read answers: one hour, GitHub's own longest. GitHub counts its
// primary rate limits per hour, so its X-RateLimit-Reset is at most an hour ahead, and its
// best-practices page asks a client for Retry-After's seconds, or a minute when there are none.
// A longer bound buys nothing and costs much: Dispatch records the wait in github_rate_limits
// under the App's scope, so every App-JWT call of every Dispatch process waits it out, and only
// deleting the row ends it sooner. A wait cut to the bound costs at most one more request, which
// a limit still in force answers with a fresh wait.
const MaxWait = time.Hour

// maxWaitSeconds is MaxWait in whole seconds, what a count of seconds is held to before it is
// multiplied out.
const maxWaitSeconds = int64(MaxWait / time.Second)

// Read is the wait header names, read against now: Retry-After's, in seconds or as an HTTP date
// (RFC 9110), else, when X-RateLimit-Remaining is 0, the time until X-RateLimit-Reset's epoch
// seconds. named is false when it names neither, and the caller's own fallback decides the wait.
// A count past what an int64 holds still names a wait: ParseInt answers it as the largest or the
// smallest int64 with ErrRange, which the rule reads as MaxWait or as no wait.
func Read(header http.Header, now time.Time) (wait time.Duration, named bool) {
	retryAfter := header.Get("Retry-After")
	if seconds, err := strconv.ParseInt(retryAfter, 10, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		return time.Duration(min(max(seconds, 0), maxWaitSeconds)) * time.Second, true
	}
	if at, err := http.ParseTime(retryAfter); err == nil {
		return bounded(at.Sub(now)), true
	}
	if header.Get("X-RateLimit-Remaining") != "0" {
		return 0, false
	}
	reset, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	// time.Unix wraps an epoch this close to math.MaxInt64 into the distant past, so a reset
	// further out than MaxWait is held first to one second past it, which the rule then reads as
	// MaxWait whatever fraction of a second now carries.
	return bounded(time.Unix(min(reset, now.Unix()+maxWaitSeconds+1), 0).Sub(now)), true
}

// bounded is the rule on a wait already read as a Duration: a negative wait is none, and one past
// MaxWait is MaxWait. time.Time.Sub answers the largest or the smallest Duration for a gap past
// what one holds, so a date or a reset never wraps before it reaches here.
func bounded(wait time.Duration) time.Duration {
	return min(max(wait, 0), MaxWait)
}

// Waitable is whether ctx has the time to wait out wait, read at now: false for a context already
// done, whatever deadline it carries; true for one that carries no deadline; and otherwise
// whether its deadline is more than wait past now. The bound is strict, so a deadline exactly
// wait ahead leaves no time. now is the caller's, read on the clock its retry runs on, which need
// not be the wall clock: a test's fake clock, or a Retry's.
func Waitable(ctx context.Context, wait time.Duration, now time.Time) bool {
	if ctx.Err() != nil {
		return false
	}
	deadline, ok := ctx.Deadline()
	return !ok || deadline.Sub(now) > wait
}

// Waited is Err, a failed request whose answer named Wait before the next request, as Read reads
// it. Its text is Err's, which the wait adds nothing to, and it unwraps to Err, so it still
// matches whatever Err matches.
type Waited struct {
	Err  error
	Wait time.Duration
}

func (w *Waited) Error() string { return w.Err.Error() }

func (w *Waited) Unwrap() error { return w.Err }

// WaitIn is the wait a Waited carries anywhere in err's chain, and false for an err that holds
// none.
func WaitIn(err error) (time.Duration, bool) {
	var waited *Waited
	if !errors.As(err, &waited) {
		return 0, false
	}
	return waited.Wait, true
}
