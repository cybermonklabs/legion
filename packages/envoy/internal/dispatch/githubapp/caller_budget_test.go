package githubapp

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
)

// Two processes spend one caller's budget on an installation together: once the budget holds no
// call, the next call of that caller is not sent, from either process, and the watch on its
// context sees it. Another caller's call under the same installation, and the App's own call,
// read no budget and are sent.
func TestTwoProcessesShareOneCallersBudgetAndHoldNoOtherCall(t *testing.T) {
	fake := startLimitGitHub(t)
	database, a, b := twoProcesses(t, fake)
	// A budget of 20 calls an hour holds a burst of 2.
	budget := ratelimit.NewCallerBudget(database.Pool, "merge_bot", 20)
	WithCallerBudget("merge_bot", budget)(a)
	WithCallerBudget("merge_bot", budget)(b)
	ctx := context.Background()
	tokenA, err := a.Token(ctx, 7)
	if err != nil {
		t.Fatalf("A's token: %v", err)
	}
	tokenB, err := b.Token(ctx, 7)
	if err != nil {
		t.Fatalf("B's token: %v", err)
	}
	bot := githubrate.WithCaller(ctx, "merge_bot")
	for _, read := range []struct {
		client *Client
		token  string
	}{{a, tokenA}, {b, tokenB}} {
		if _, status, _, err := read.client.Read(bot, read.token, "/repos/acme/web/pulls/1"); err != nil || status != http.StatusOK {
			t.Fatalf("a call inside the budget: status %d, %v; want GitHub's 200", status, err)
		}
	}
	watched, held := WatchCallerBudget(bot)
	_, _, _, err = a.Read(watched, tokenA, "/repos/acme/web/pulls/2")
	var spent *CallerBudgetError
	if !errors.As(err, &spent) || spent.Caller != "merge_bot" || spent.Scope != InstallationScope(7) || spent.Err != nil {
		t.Fatalf("the call past the budget answered %v; want the merge bot's budget on installation 7 spent", err)
	}
	if !held() {
		t.Fatal("the watch on the held call's context saw no hold")
	}
	if got := fake.count("GET /repos/acme/web/pulls/2"); got != 0 {
		t.Fatalf("GitHub got the call past the budget %d times, want none", got)
	}
	if _, status, _, err := b.Read(githubrate.WithCaller(ctx, "api"), tokenB, "/repos/acme/web/pulls/3"); err != nil || status != http.StatusOK {
		t.Fatalf("another caller's call under the spent budget's installation: status %d, %v; want GitHub's 200", status, err)
	}
	if _, err := b.ListInstallations(bot); err != nil {
		t.Fatalf("the App's own call on the merge bot's context: %v; want GitHub's answer", err)
	}
	if _, quiet := WatchCallerBudget(githubrate.WithCaller(ctx, "api")); quiet() {
		t.Fatal("a watch on a context with no held call saw a hold")
	}
}
