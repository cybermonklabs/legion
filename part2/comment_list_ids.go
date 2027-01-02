package conversations

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// commentListing is which comments a list has: a condition on the rows that its statements name listed.
type commentListing struct {
	with, where string
	arguments   []any
}

const firstOfAThread = " and listed.reply_to is null"

func commentsOfIssue(issue string, firstAlone bool) commentListing {
	return commentListing{where: "listed.issue_key = $1", arguments: []any{issue}}.keeping(firstAlone)
}

func commentsOfDocument(document string, firstAlone bool) commentListing {
	return commentListing{where: "listed.artifact_id = $1::uuid", arguments: []any{document}}.keeping(firstAlone)
}

func commentsOnTheTextOf(issue, document string, firstAlone bool) commentListing {
	if firstAlone {
		return commentListing{where: "listed.issue_key = $1 and listed.anchor->>'artifact_id' = $2" + firstOfAThread, arguments: []any{issue, document}}
	}
	return commentListing{
		with: `with recursive thread as (
				select first.id from comments first
				where first.issue_key = $1 and first.anchor->>'artifact_id' = $2 and first.reply_to is null
				union
				select reply.id from thread join comments reply on reply.reply_to = thread.id
			) `,
		where: "listed.id in (select id from thread)", arguments: []any{issue, document},
	}
}

func commentsByID(who model.Actor, viewer model.Viewer, ids []string, firstAlone bool) commentListing {
	person, session := refs.DirectPostReader(who)
	return commentListing{
		where:     `listed.id = any($1::uuid[]) and (` + access.EveryRowSeen("$2") + ` or ` + access.PostClause("listed", "$2") + `) and ` + refs.DirectPostPartySQL("listed", "$3", "$4"),
		arguments: []any{ids, access.VisibilityArgument(viewer), person, session},
	}.keeping(firstAlone)
}

func (listing commentListing) keeping(firstAlone bool) commentListing {
	if firstAlone {
		listing.where += firstOfAThread
	}
	return listing
}

type listedComment struct {
	id    string
	place keyset.Place
}

func placeOfListed(row listedComment) keyset.Place { return row.place }

// read gives the comments behind the place of page, in its order and one more than it holds, and how many the list has.
func (listing commentListing) read(ctx context.Context, q core.Queryer, page resource.PlacePage) (listed []listedComment, total int, err error) {
	from := ` from comments listed where ` + listing.where
	var reads pgx.Batch
	reads.Queue(listing.with+`select count(*)`+from, listing.arguments...).QueryRow(func(row pgx.Row) error { return row.Scan(&total) })
	if page.Limit > 0 {
		limit := len(listing.arguments) + 1
		behind, place := page.Behind(limit + 1)
		reads.Queue(listing.with+`select listed.id::text, `+page.Order.Place()+from+` and `+behind+
			` order by `+page.Order.Terms()+fmt.Sprintf(` limit $%d`, limit),
			slices.Concat(listing.arguments, []any{page.Fetch()}, place)...).Query(func(rows pgx.Rows) error {
			for rows.Next() {
				var row listedComment
				var place []*string
				if err := rows.Scan(&row.id, &place); err != nil {
					return err
				}
				if row.place, err = page.Order.ReadPlace(place); err != nil {
					return err
				}
				listed = append(listed, row)
			}
			return rows.Err()
		})
	}
	if err := q.SendBatch(ctx, &reads).Close(); err != nil {
		return nil, 0, fmt.Errorf("list comments: %w", err)
	}
	return listed, total, nil
}
