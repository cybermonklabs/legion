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
	// A write of the bot past its spent budget is sent: one held part way through a sequence would
	// leave GitHub as no step means it.
	if _, status, _, err := a.readREST(bot, http.MethodPost, a.base+"/repos/acme/web/issues/1/comments", tokenA,
		restOptions{scope: a.TokenScope(tokenA)}); err != nil || status != http.StatusOK {
		t.Fatalf("the bot's write past its spent budget: status %d, %v; want GitHub's answer", status, err)
	}
	if got := fake.count("POST /repos/acme/web/issues/1/comments"); got != 1 {
		t.Fatalf("GitHub got the bot's write past its spent budget %d times, want once", got)
	}
}

// spentBudget is a caller budget with no call left for a read.
type spentBudget struct{}

func (spentBudget) Take(_ context.Context, _ string, write bool) (bool, error) { return write, nil }

// A cached lookup serves every caller waiting on it, so it spends no caller's budget: one the
// merge bot starts under an installation's token, with the bot's budget spent, still asks GitHub
// and answers, and so never hands the bot's hold to an agent's or a route's call waiting on it.
func TestASharedLookupTheBotStartsSpendsNoBudget(t *testing.T) {
	fake := startLimitGitHub(t)
	_, a, _ := twoProcesses(t, fake)
	WithCallerBudget("merge_bot", spentBudget{})(a)
	bot := githubrate.WithCaller(context.Background(), "merge_bot")
	if _, err := a.ListInstallationRepositoriesByID(bot, 7); err != nil {
		t.Fatalf("the installation's repositories, a shared lookup the bot started with its budget spent: %v; want GitHub's answer", err)
	}
	if got := fake.count("GET /installation/repositories"); got != 1 {
		t.Fatalf("GitHub got the shared lookup %d times, want once", got)
	}
}
