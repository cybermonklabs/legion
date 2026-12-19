package delivery

import (
	"context"
	"fmt"
)

// A whole-read request is pull_request_heads.ci_read_whole_sha: the commit of a pull request's
// current head that Dispatch's CI reconcile is asked to read from GitHub whole, its check runs and
// its workflow runs included, and null where none is asked. The check states settler asks where
// the CI record of an open pull request's current head lacks the facts of a GitHub Actions suite
// its checks need or its runs are not whole, and a writer's results read where GitHub lists a GitHub
// Actions run whose suite has no run in the record; neither of them asks GitHub anything. The
// reconcile takes the request up once the pull request's newest stored event is UnreadGrace old
// (cireconcile's unreadHeadsQuery), reads the head whole even where webhooks carry its record, and
// clears it; a settle that finds the record holding what every issue's checks need clears it
// first. Both functions write only the row that wins across the case spellings of the pull
// request's repository (headWinsItsSpellings), the row the reconcile, the settler and the results
// read all read, so a caller needs no read to find it. Each is one conditional statement that
// writes no row it would leave as it is, so a repeat costs no write and moves no row's version,
// and runs on q, the pool or the caller's transaction.

// RequestCIWholeRead asks the CI reconcile for a whole read of pull request number of repo, named
// in any case, at sha: it sets the request to sha where the winning row is open and holds sha as
// its head, and writes nothing elsewhere, nor where the request names sha already.
func RequestCIWholeRead(ctx context.Context, q dbWriter, repo string, number int, sha string) error {
	if _, err := q.Exec(ctx, `
		update pull_request_heads h set ci_read_whole_sha = $3
		where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open' and h.head_sha = $3
		  and h.ci_read_whole_sha is distinct from $3
		  and `+headWinsItsSpellings, repo, number, sha); err != nil {
		return fmt.Errorf("ask a whole CI read of %s#%d at %s: %w", repo, number, sha, err)
	}
	return nil
}

// ClearCIWholeRead clears the whole-read request of pull request number of repo, named in any
// case, where the winning row's request names sha, and writes nothing elsewhere: a request a later
// head's settle set stays for the reconcile.
func ClearCIWholeRead(ctx context.Context, q dbWriter, repo string, number int, sha string) error {
	if _, err := q.Exec(ctx, `
		update pull_request_heads h set ci_read_whole_sha = null
		where lower(h.repo) = lower($1) and h.number = $2 and h.ci_read_whole_sha = $3
		  and `+headWinsItsSpellings, repo, number, sha); err != nil {
		return fmt.Errorf("clear the whole CI read of %s#%d at %s: %w", repo, number, sha, err)
	}
	return nil
}
