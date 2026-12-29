package refs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PullRequestHeadLockOf is the lock of PullRequestHeadLockKeyOf as store.LockAdvisory takes it, and
// PullRequestHeadAdvisoryKey with PullRequestHeadLockArg as store.LockAdvisories does.
func PullRequestHeadLockOf(repo string, number int) store.AdvisoryLock {
	return store.AdvisoryLock{Key: PullRequestHeadAdvisoryKey, Arg: PullRequestHeadLockArg(repo, number)}
}

const PullRequestHeadAdvisoryKey = `hashtextextended('pull-request-link-read:' || lower($1), 0)`

func PullRequestHeadLockArg(repo string, number int) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

func PullRequestHeadLockKeyOf(repo string) string {
	return `hashtextextended('pull-request-link-read:' || lower(` + repo + `) || '#' || number::text, 0)`
}

var PullRequestHeadLockKey = PullRequestHeadLockKeyOf("$1")

// LockPullRequestHeads takes the lock of PullRequestHeadLockOf for each of numbers in repo.
func LockPullRequestHeads(ctx context.Context, tx pgx.Tx, repo string, numbers []int64) error {
	args := make([]string, len(numbers))
	for index, number := range numbers {
		args[index] = PullRequestHeadLockArg(repo, int(number))
	}
	return store.LockAdvisories(ctx, tx, PullRequestHeadAdvisoryKey, args)
}

var PullRequestHeadsLock = `
	select pg_advisory_xact_lock(key)
	from (select distinct ` + PullRequestHeadLockKey + ` as key
		from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`
