package deliverystore

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var requestCIWholeReads = store.NewStatement("delivery.requestCIWholeReads", `
	update pull_request_heads h set ci_read_whole_sha = v.sha
	from unnest($1::text[], $2::bigint[], $3::text[]) as v(repo, number, sha)
	where lower(h.repo) = lower(v.repo) and h.number = v.number and h.state = 'open' and h.head_sha = v.sha
	  and h.ci_read_whole_sha is distinct from v.sha
	  and `+HeadWinsItsSpellings, store.Write)
var clearCIWholeRead = store.NewStatement("delivery.clearCIWholeRead", `
	update pull_request_heads h set ci_read_whole_sha = null
	where lower(h.repo) = lower($1) and h.number = $2 and h.ci_read_whole_sha = $3
	  and `+HeadWinsItsSpellings, store.Write)

// RequestCIWholeReads asks the CI reconcile for a whole read of each of reads in one statement,
// whatever their count, so a caller that asks for several heads adds one statement: it sets each
// request to its commit where the winning row is open and holds that commit as its head, and
// writes nothing elsewhere, nor where the request names that commit already. With no reads it
// sends nothing.
func RequestCIWholeReads(ctx context.Context, db any, reads []deliverydata.CIWholeRead) error {
	if len(reads) == 0 {
		return nil
	}
	repos, numbers, shas := make([]string, len(reads)), make([]int64, len(reads)), make([]string, len(reads))
	for i, read := range reads {
		repos[i], numbers[i], shas[i] = read.Repo, int64(read.Number), read.SHA
	}
	if _, err := store.RunOn(db).ExecStatement(ctx, requestCIWholeReads, repos, numbers, shas); err != nil {
		return fmt.Errorf("ask a whole CI read of %s#%d at %s and %d more: %w", reads[0].Repo, reads[0].Number, reads[0].SHA, len(reads)-1, err)
	}
	return nil
}

// ClearCIWholeRead clears the whole-read request of pull request number of repo, named in any
// case, where the winning row's request names sha, and writes nothing elsewhere: a request a later
// head's settle set stays for the reconcile.
func ClearCIWholeRead(ctx context.Context, db any, repo string, number int, sha string) error {
	if _, err := store.RunOn(db).ExecStatement(ctx, clearCIWholeRead, repo, number, sha); err != nil {
		return fmt.Errorf("clear the whole CI read of %s#%d at %s: %w", repo, number, sha, err)
	}
	return nil
}
