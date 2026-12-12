package reads

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/github"
)

// ErrNoGrant is a repository the caller has no live read grant of, or whose account the hook
// list's installations do not name: no call of it goes to GitHub.
var ErrNoGrant = errors.New("intake reads: no live read grant names the repository")

// limitBody is the longest answer body the budget reads to tell a rate limit in a 403 or 429.
const limitBody = 1 << 20

// CallerConfig is one loop's way to GitHub.
type CallerConfig struct {
	// Loop is the loop whose budget and pace each call counts in, and Call the `call` of each
	// call's line (github.CallRead, github.CallReconcile).
	Loop Loop
	Call string
	// Grants is the transport of the read grant that names a repository, "<owner>/<name>", false
	// where none does: github.ReadGrants.Transport, or a test's stand-in.
	Grants func(repository string) (http.RoundTripper, bool)
	// Recorder records each call (github.Recorder.Transport); nil records none.
	Recorder *github.Recorder
	// Budget is the process's budget, which admits each call (budgeted.RoundTrip).
	Budget *Budget
	// Installations is the hook list's installations, by account.
	Installations map[string]string
	// APIBase is GitHub's API, github.APIBase in production.
	APIBase string
	Clock   clock.Clock
	// PerSecond is the most requests the loop sends in any second: Loop.Rate where zero.
	PerSecond int
}

// Caller is one loop's way to GitHub: a client for each repository whose read grant is live, each
// call through the grant's transport, recorded, admitted by the installation's budget and paced to
// the loop's requests a second.
type Caller struct {
	config        CallerConfig
	installations map[string]string
	pace          *pacer
}

// NewCaller is the caller config describes.
func NewCaller(config CallerConfig) (*Caller, error) {
	if config.Grants == nil || config.Budget == nil || config.Call == "" || config.Loop == "" {
		return nil, errors.New("intake reads: a caller needs its loop, its call, the read grants and the budget")
	}
	if config.APIBase == "" {
		config.APIBase = github.APIBase
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.PerSecond <= 0 {
		config.PerSecond = config.Loop.Rate()
	}
	installations := make(map[string]string, len(config.Installations))
	for account, installation := range config.Installations {
		installations[strings.ToLower(account)] = installation
	}
	return &Caller{config: config, installations: installations, pace: &pacer{clock: config.Clock, per: config.PerSecond}}, nil
}

// Client is the GitHub client of owner/repo, and the installation its calls go under: each list to
// its last page, each call through the read grant that names the repository. It answers ErrNoGrant
// where no live grant names it, or where its account has no installation.
func (c *Caller) Client(owner, repo string) (*github.Client, string, error) {
	installation, ok := c.installations[strings.ToLower(owner)]
	if !ok {
		return nil, "", fmt.Errorf("%s/%s: %w", owner, repo, ErrNoGrant)
	}
	grant, ok := c.config.Grants(owner + "/" + repo)
	if !ok {
		return nil, "", fmt.Errorf("%s/%s: %w", owner, repo, ErrNoGrant)
	}
	var transport http.RoundTripper = grant
	if c.config.Recorder != nil {
		transport = c.config.Recorder.Transport(grant, c.config.Call, github.AuthInstallationToken)
	}
	client, err := github.NewClient(github.ClientConfig{
		Transport: &budgeted{caller: c, installation: installation, base: transport},
		APIBase:   c.config.APIBase,
		Clock:     c.config.Clock,
	})
	if err != nil {
		return nil, "", err
	}
	return client, installation, nil
}

// budgeted is one installation's calls of a caller: each reads the installation's backoff, waits
// for the loop's pace, which admits it with the budget's word at that moment, and has its answer
// read for the budget, a limit GitHub named among them, which holds every caller of the
// installation (Budget.Answered).
type budgeted struct {
	caller       *Caller
	installation string
	base         http.RoundTripper
}

func (t *budgeted) RoundTrip(request *http.Request) (*http.Response, error) {
	ctx := request.Context()
	started := startedOf(ctx)
	err := t.caller.pace.wait(ctx, t.caller.config.Budget, t.caller.config.Loop, t.installation)
	if err != nil {
		closeBody(request)
		started()
		return nil, err
	}
	started()
	response, err := t.base.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	var body []byte
	if response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusTooManyRequests {
		body, err = io.ReadAll(io.LimitReader(response.Body, limitBody))
		_ = response.Body.Close()
		if err != nil {
			return nil, err
		}
		response.Body = io.NopCloser(bytes.NewReader(body))
	}
	until, limited := t.caller.config.Budget.Answered(t.installation, response.StatusCode, response.Header, body)
	if until.IsZero() {
		return response, nil
	}
	// The answer holds the installation, as a limit or as one that leaves no request before its
	// reset: the read it was part of stops here and is read again after until, rather than wait for
	// it with a worker held, and the client holds nothing of its own.
	_ = response.Body.Close()
	reason := heldBackoff
	if !limited {
		reason = "the answer leaves no request before the reset"
	}
	return nil, &HeldError{Installation: t.installation, Until: until, Reason: reason, Sent: true}
}

// closeBody closes a request's body that is not sent, as a RoundTripper must.
func closeBody(request *http.Request) {
	if request.Body != nil {
		_ = request.Body.Close()
	}
}

// pacer keeps one loop's requests to per in any second.
type pacer struct {
	clock clock.Clock
	per   int

	mu sync.Mutex
	// sent is when each request of the last second went, oldest first.
	sent []time.Time
}

// wait reads the shared backoff before seeking a pace slot, and again after every wait. It checks
// and charges the budget only when a slot is available, at the final admission time. Neither lock
// is held over a KV read, a sleep, or an HTTP response.
func (p *pacer) wait(ctx context.Context, budget *Budget, loop Loop, installation string) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := budget.readBackoff(installation); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		p.mu.Lock()
		now := p.clock.Now()
		kept := p.sent[:0]
		for _, at := range p.sent {
			if now.Sub(at) < time.Second {
				kept = append(kept, at)
			}
		}
		p.sent = kept
		if len(p.sent) < p.per {
			if err := budget.admit(loop, installation, now); err != nil {
				p.mu.Unlock()
				return err
			}
			p.sent = append(p.sent, now)
			p.mu.Unlock()
			return nil
		}
		wait := p.sent[0].Add(time.Second).Sub(now)
		p.mu.Unlock()
		if err := p.clock.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// startedKey carries the signal of a read's first call (withStarted).
type startedKey struct{}

// withStarted is ctx whose first call through a caller, sent or held, calls started, once.
func withStarted(ctx context.Context, started func()) context.Context {
	return context.WithValue(ctx, startedKey{}, sync.OnceFunc(started))
}

// startedOf is ctx's signal of its first call, a no-op where it carries none.
func startedOf(ctx context.Context) func() {
	if started, ok := ctx.Value(startedKey{}).(func()); ok {
		return started
	}
	return func() {}
}
