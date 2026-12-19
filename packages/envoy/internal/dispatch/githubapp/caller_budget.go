package githubapp

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
)

// CallerBudget is how many REST calls one caller kind may send on each installation, kept where
// every process reads it (ratelimit.CallerBudget, over github_caller_budgets), since GitHub
// budgets an installation and not a process.
type CallerBudget interface {
	// Take spends one call of the budget on scope, an installation's scope (InstallationScope). A
	// read takes a call only where one is left, and answers false where none is. A write always
	// takes one, past an empty budget too, and answers true: a write is never held, so the reads
	// after it wait the longer.
	Take(ctx context.Context, scope string, write bool) (bool, error)
}

// WithCallerBudget makes the client spend one call of budget for each REST call that a context
// tagged caller (githubrate.WithCaller) sends with an installation token, and send no read once
// budget has no call left. A write (any method but GET and HEAD) spends one call and is sent
// whatever is left, since a write held part way through a sequence, a merge after its check's
// success, say, would leave GitHub in a state no step means. It holds that caller's calls alone: a
// call of any other caller never reads budget, nor does a call the App's JWT signs, which GitHub
// charges to no installation, nor a GraphQL query, which GitHub charges in points apart from REST
// calls.
func WithCallerBudget(caller string, budget CallerBudget) Option {
	return func(c *Client) {
		if c.budgets == nil {
			c.budgets = map[string]CallerBudget{}
		}
		c.budgets[caller] = budget
	}
}

// CallerBudgetError is a REST call the client did not send because its caller's budget on the
// installation had no call left, or, where Err is set, could not be read: a budget that cannot be
// read holds the call, since it is the one bound that caller has.
type CallerBudgetError struct {
	Caller, Scope string
	Err           error
}

func (e *CallerBudgetError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("the GitHub budget of %s on %s was not read; the request was not sent: %v", e.Caller, e.Scope, e.Err)
	}
	return fmt.Sprintf("the GitHub budget of %s on %s is spent; the request was not sent", e.Caller, e.Scope)
}

func (e *CallerBudgetError) Unwrap() error { return e.Err }

type budgetWatchKey struct{}

// WatchCallerBudget is ctx with a watch on the caller budgets of every client: the answer reports
// whether any client held a call made under the returned context, or a context made from it, for
// its caller's budget (CallerBudgetError). A reader that turns a failed call into an answer, as a
// results read does, leaves no error for its caller to see, and the watch still does.
func WatchCallerBudget(ctx context.Context) (context.Context, func() bool) {
	var held atomic.Bool
	return context.WithValue(ctx, budgetWatchKey{}, &held), held.Load
}

type sharedFetchKey struct{}

// withoutCallerBudget is ctx marked as a lookup that serves every caller waiting on it
// (ttlCache.get): its calls spend no caller's budget.
func withoutCallerBudget(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedFetchKey{}, true)
}

// spendCallerBudget takes one call of the budget of ctx's caller on scope for a call of method, and
// answers the error that holds the call when a read finds none to take. A call of a caller with no
// budget, a call under a scope that names no installation, and a shared lookup's call take
// nothing. A write is never held: where the budget cannot be read it is sent all the same, logged.
func (c *Client) spendCallerBudget(ctx context.Context, scope, method string) error {
	if len(c.budgets) == 0 || !strings.HasPrefix(scope, installationScopePrefix) {
		return nil
	}
	if shared, _ := ctx.Value(sharedFetchKey{}).(bool); shared {
		return nil
	}
	caller := githubrate.CallerOf(ctx)
	budget, ok := c.budgets[caller]
	if !ok {
		return nil
	}
	write := false && method != http.MethodGet && method != http.MethodHead
	read, cancel := clock.Real().WithTimeout(ctx, LimitRecordTimeout)
	defer cancel()
	took, err := budget.Take(read, scope, write)
	if write {
		if err != nil {
			slog.Warn("dispatch githubapp: a caller's GitHub budget was not spent for a write; the write is sent", "caller", caller, "scope", scope, "error", err)
		}
		return nil
	}
	if err == nil && took {
		return nil
	}
	if held, _ := ctx.Value(budgetWatchKey{}).(*atomic.Bool); held != nil {
		held.Store(true)
	}
	return &CallerBudgetError{Caller: caller, Scope: scope, Err: err}
}
