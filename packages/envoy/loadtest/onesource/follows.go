package onesource

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const (
	linksFollows  = 20270101041500
	followsToldOf = `select count(*) as follow_rows,
		       count(*) filter (where ev.type is null) as no_event,
		       count(*) filter (where ev.type is not null and ev.type <> case when s.follows then 'thread.follower_added' else 'thread.follower_removed' end) as opposite_event
		  from public.comment_thread_follows s
		  join public.comments c on c.id = s.comment_id
		  left join lateral (
		    select e.type
		      from (select * from public.events where issue_key = c.issue_key
		            union all
		            select * from public.events where artifact_id = c.artifact_id) e
		     where e.created_at between s.since - interval '1 hour' and s.since + interval '1 hour'
		       and e.type in ('thread.follower_added', 'thread.follower_removed')
		       and e.payload->>'comment_id' = s.comment_id::text and e.payload->>'session_id' = s.session_id
		     order by e.seq desc limit 1
		  ) ev on true`
)

// ErrUntold says that a later migration refuses the follows of a database.
var ErrUntold = Refuse("some follows of a thread have no event or the opposite one, and a later migration refuses them")

// Followed stops a run before a build that gives each follow of a comment's thread its link (20270101041500) meets a follow
// that no event explains, or whose last event says the opposite: that migration refuses the database. It looks as long as
// the database has not had the migration. Where some are expected, none at all stops it too.
func Followed(ctx context.Context, log *Log, config *pgx.ConnConfig, some bool) error {
	return onDatabase(ctx, config, func(db *pgx.Conn) error {
		for _, settled := range []struct {
			query string
			why   Word
		}{
			{`select 'yes' where to_regclass('public.comment_thread_follows') is null`, "the database no longer has their table"},
			{fmt.Sprintf(`select 'yes' where exists (select from public.schema_migrations where version = %d)`, linksFollows), "the database has had the migration that looks at them"},
		} {
			switch yes, err := column(ctx, db, settled.query); {
			case err != nil:
				return err
			case len(yes) > 0:
				log.Say("the follows of the threads are not looked at", Name("why", settled.why))
				return nil
			}
		}
		var all, without, opposite int64
		if err := db.QueryRow(ctx, followsToldOf).Scan(&all, &without, &opposite); err != nil {
			return Fail("the events of the follows", err)
		}
		log.Say("the follows of the threads and their events", Count("follows", all), Count("without_event", without), Count("opposite_event", opposite))
		if without+opposite > 0 {
			return ErrUntold
		}
		if some && all == 0 {
			return failure{said: "the copy of production holds no follow of a thread, so nobody knows whether a later migration refuses one", cause: ErrUntold}
		}
		return nil
	})
}
