package delivery

import (
	"context"
	"fmt"
)

// A whole-read request is pull_request_heads.ci_read_whole_sha: the commit of a pull request's
// current head that Dispatch's CI reconcile is asked to read from GitHub whole, its check runs and
// its workflow runs included, and null where none is asked. No code of this release sets one: its
// check states settler and results read take CI from Dispatch's CI record and ask for nothing. The
// reconcile takes a request up once the pull request's newest stored event is UnreadGrace old
// (cireconcile's unreadHeadsQuery), reads the head whole even where webhooks carry its record, and
// clears it.

// ClearCIWholeRead clears the whole-read request of pull request number of repo, named in any
// case, where the winning row's request names sha, and writes nothing elsewhere: a request that
// names a later head stays for the reconcile. It writes only the row that wins across the case
// spellings of the pull request's repository (HeadWinsItsSpellings), the row the reconcile reads,
// so a caller needs no read to find it. It is one conditional statement that writes no row it
// would leave as it is, so a repeat costs no write and moves no row's version, and runs on q, the
// pool or the caller's transaction.
func ClearCIWholeRead(ctx context.Context, q dbWriter, repo string, number int, sha string) error {
	if _, err := q.Exec(ctx, `
		update pull_request_heads h set ci_read_whole_sha = null
		where lower(h.repo) = lower($1) and h.number = $2 and h.ci_read_whole_sha = $3
		  and `+HeadWinsItsSpellings, repo, number, sha); err != nil {
		return fmt.Errorf("clear the whole CI read of %s#%d at %s: %w", repo, number, sha, err)
	}
	return nil
}
