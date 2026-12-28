package delivery

import (
	"sync"
	"testing"
	"time"
)

// A result at a commit a later push replaced is answered by the stored former head of its pull
// request: the results read asks GitHub nothing about it (INFRA-3663).
func TestAFormerHeadIsAStoredHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const former = "2222222222222222222222222222222222222222"
	const current = "3333333333333333333333333333333333333333"
	const never = "4444444444444444444444444444444444444444"
	at := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 7, HeadSHA: current, HeadRef: "topic-7", BaseRef: "main", State: "open",
		AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: "https://github.com/acme/widgets/pull/7", EventAt: &at,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 7, $1)`, former); err != nil {
		t.Fatal(err)
	}
	var none HeadAnswers
	for _, row := range []struct {
		what, sha string
		stored    bool
	}{
		{"the current head", current, true},
		{"a former head", former, true},
		{"a commit no head of a stored pull request was", never, false},
	} {
		stored, _, err := HeadStoredAt(ctx, pool, "Acme/Widgets", row.sha, "", none)
		if err != nil {
			t.Fatal(err)
		}
		if stored != row.stored {
			t.Fatalf("HeadStoredAt at %s = %v, want %v", row.what, stored, row.stored)
		}
	}
}

// An answer naming no pull request headed at its commit, made while pull request events arrive, is
// kept until a head is written at the commit: a month or a year later it still holds every
// process off (INFRA-3663).
func TestANoPullRequestAnswerIsKeptForGood(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const sha = "5555555555555555555555555555555555555555"
	now := time.Date(2026, 12, 28, 23, 0, 0, 0, time.UTC)
	if err := RecordCommitPullAnswered(ctx, pool, "acme/widgets", sha, CommitPullHeldForGood, now, false); err != nil {
		t.Fatal(err)
	}
	for _, later := range []time.Duration{72 * time.Hour, 30 * 24 * time.Hour, 365 * 24 * time.Hour} {
		answered, err := AnsweredCommitPulls(ctx, pool, []string{sha}, now.Add(later))
		if err != nil {
			t.Fatal(err)
		}
		if held, found := answered[[2]string{"acme/widgets", sha}]; !found || !held {
			t.Fatalf("the answer %s after it: answered %v, held %v; want answered and held", later, found, held)
		}
	}
	var stamped bool
	if err := pool.QueryRow(ctx, `select answered_at is not null from commit_pull_reads where sha = $1`, sha).Scan(&stamped); err != nil {
		t.Fatal(err)
	}
	if !stamped {
		t.Fatal("the answer has no answered_at, want the moment it was stored")
	}
}

// No 60 minutes hold more than CommitPullReadsPerHour commit-pulls reads of one installation, across
// a clock hour's turn too: the budget counts the minutes up to each read, not the clock hour's
// (INFRA-3663). Another installation's reads draw on their own budget.
func TestCommitPullReadsStayInTheBudgetInEveryRollingHour(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	start := time.Date(2026, 12, 26, 6, 59, 0, 0, time.UTC)
	var granted []time.Time
	take := func(account string, at time.Time) bool {
		t.Helper()
		taken, err := TakeCommitPullRead(ctx, pool, account, at)
		if err != nil {
			t.Fatal(err)
		}
		if taken && account == "cybermonklabs" {
			granted = append(granted, at)
		}
		return taken
	}
	for read := range CommitPullReadsPerHour {
		if !take("cybermonklabs", start) {
			t.Fatalf("read %d of the minute was refused, want the first %d taken", read+1, CommitPullReadsPerHour)
		}
	}
	if take("cybermonklabs", start.Add(30*time.Second)) {
		t.Fatalf("read %d in one minute was taken, want refused", CommitPullReadsPerHour+1)
	}
	if !take("CybermonkLabs-Other", start) {
		t.Fatal("another installation's read was refused, want its own budget")
	}
	for _, after := range []time.Duration{time.Minute, 59*time.Minute + 30*time.Second} {
		if take("CyberMonkLabs", start.Add(after)) {
			t.Fatalf("a read %s after %d reads was taken, want refused: the budget bounds every 60 minutes, not the clock hour", after, CommitPullReadsPerHour)
		}
	}
	for read := range 10 {
		if !take("cybermonklabs", start.Add(61*time.Minute)) {
			t.Fatalf("read %d 61 minutes after the spent minute was refused, want taken", read+1)
		}
	}
	for index, from := range granted {
		within := 0
		for _, at := range granted[index:] {
			if at.Sub(from) < time.Hour {
				within++
			}
		}
		if within > CommitPullReadsPerHour {
			t.Fatalf("the 60 minutes from %s hold %d reads, want at most %d", from, within, CommitPullReadsPerHour)
		}
	}
}

// Readers on separate connections, as separate processes are, share one budget.
func TestConcurrentReadersShareTheCommitPullReadBudget(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	at := time.Date(2026, 12, 27, 1, 13, 0, 0, time.UTC)
	var mu sync.Mutex
	var wait sync.WaitGroup
	taken := 0
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for range CommitPullReadsPerHour * 3 / 4 {
				ok, err := TakeCommitPullRead(ctx, pool, "cybermonklabs", at)
				if err != nil {
					t.Error(err)
					return
				}
				if ok {
					mu.Lock()
					taken++
					mu.Unlock()
				}
			}
		}()
	}
	wait.Wait()
	if taken != CommitPullReadsPerHour {
		t.Fatalf("two readers of %d tries each took %d reads in one minute, want %d", CommitPullReadsPerHour*3/4, taken, CommitPullReadsPerHour)
	}
}
