package delivery

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CIWholeRead is one whole-read request: pull request Number of Repo, named in any case, at the
// commit SHA.
type CIWholeRead struct {
	Repo   string
	Number int
	SHA    string
}

const requestWholeReads = `
	update pull_request_heads h set ci_read_whole_sha = v.sha
	from unnest($1::text[], $2::bigint[], $3::text[]) as v(repo, number, sha)
	where lower(h.repo) = lower(v.repo) and h.number = v.number and h.state = 'open' and h.head_sha = v.sha
	  and h.ci_read_whole_sha is distinct from v.sha
	  and ` + HeadWinsItsSpellings

// RequestCIWholeReads asks the CI reconcile for a whole read of each of reads in one statement,
// whatever their count, so a caller that asks for several heads adds one statement: it sets each
// request to its commit where the winning row is open and holds that commit as its head, and
// writes nothing elsewhere, nor where the request names that commit already. With no reads it
// sends nothing. It writes as the owner, because a check is judged at heads that its reader may
// not see, and an update passes over a hidden row without an error.
func RequestCIWholeReads(ctx context.Context, pool *store.Pool, reads []CIWholeRead) error {
	if len(reads) == 0 {
		return nil
	}
	repos, numbers, shas := wholeReadColumns(reads)
	return wholeReadsError(reads, store.AsOwnerIn(ctx, pool, store.OwnerStoresPullRequestHeads, func(q store.Queryer) error {
		rows, err := q.Query(ctx, requestWholeReads, repos, numbers, shas)
		if err != nil {
			return err
		}
		rows.Close()
		return rows.Err()
	}))
}

// RequestCIWholeReadsInTransaction is RequestCIWholeReads in a transaction of its own, two round
// trips more, for a keyed route, which the keyedwrite rule allows no write outside one. The
// request is no part of the route's write, so it does not mark the route's key committed.
func RequestCIWholeReadsInTransaction(ctx context.Context, pool *store.Pool, reads []CIWholeRead) error {
	if len(reads) == 0 {
		return nil
	}
	repos, numbers, shas := wholeReadColumns(reads)
	return wholeReadsError(reads, execDiscoveryWriteAsOwner(ctx, pool, store.OwnerStoresPullRequestHeads, requestWholeReads, repos, numbers, shas))
}

func wholeReadColumns(reads []CIWholeRead) (repos []string, numbers []int64, shas []string) {
	repos, numbers, shas = make([]string, len(reads)), make([]int64, len(reads)), make([]string, len(reads))
	for i, read := range reads {
		repos[i], numbers[i], shas[i] = read.Repo, int64(read.Number), read.SHA
	}
	return repos, numbers, shas
}

func wholeReadsError(reads []CIWholeRead, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("ask a whole CI read of %s#%d at %s and %d more: %w", reads[0].Repo, reads[0].Number, reads[0].SHA, len(reads)-1, err)
}

// ClearCIWholeRead clears the whole-read request of pull request number of repo, named in any
// case, where the winning row's request names sha, and writes nothing elsewhere: a request a later
// head's settle set stays for the reconcile.
func ClearCIWholeRead(ctx context.Context, q dbWriter, repo string, number int, sha string) error {
	if _, err := q.Exec(ctx, `
		update pull_request_heads h set ci_read_whole_sha = null
		where lower(h.repo) = lower($1) and h.number = $2 and h.ci_read_whole_sha = $3
		  and `+HeadWinsItsSpellings, repo, number, sha); err != nil {
		return fmt.Errorf("clear the whole CI read of %s#%d at %s: %w", repo, number, sha, err)
	}
	return nil
}
