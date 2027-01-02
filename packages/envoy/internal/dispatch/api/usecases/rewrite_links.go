package usecases

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type storedLink struct{ Issue, URL string }

// RewriteLinks gives each stored link the address that a write stores now (refs.StoredLink), and reports how
// many it rewrote. It is not done, and changes nothing, while a live process of another build than commit
// serves, since an older one stores a link as it is typed. Each link keeps its issue and its kind. Where
// another issue has the new address already, as it can while two builds serve, the link gets
// refs.StoredLinkBeside. A pass whose ctx ends leaves the rest of the links to the next one.
func RewriteLinks(ctx context.Context, pool *store.Pool, commit string) (rewritten int, done bool, err error) {
	if uniform, err := processes.EveryLiveServes(ctx, pool, commit); err != nil || !uniform {
		return 0, false, err
	}
	rows, err := pool.Query(ctx, `select issue_key, url from issue_external_links where url ~* 'github' order by url`)
	if err != nil {
		return 0, false, fmt.Errorf("read the links to GitHub: %w", err)
	}
	links, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedLink])
	if err != nil {
		return 0, false, fmt.Errorf("read the links to GitHub: %w", err)
	}
	var failed []error
	for _, link := range links {
		address := refs.StoredLink(link.URL)
		if address == link.URL {
			continue
		}
		tag, err := pool.Exec(ctx, `update issue_external_links
			set url = case when exists (select from issue_external_links where url = $3) then $4 else $3 end
			where issue_key = $1 and url = $2`, link.Issue, link.URL, address, refs.StoredLinkBeside(address))
		if err != nil {
			failed = append(failed, fmt.Errorf("rewrite a link of %s: %w", link.Issue, err))
			if ctx.Err() != nil {
				break
			}
			continue
		}
		rewritten += int(tag.RowsAffected())
	}
	return rewritten, len(failed) == 0, errors.Join(failed...)
}
