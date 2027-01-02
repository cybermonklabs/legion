package onesource

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	deliveriesAtOnce = 8
	deliveryStep     = "the copying of the delivery of the old events"
	deliveriesOf     = `
		insert into public.event_delivery_state (id, published_at, attempt_count, next_attempt_at, published_destinations, publish_error, refused_destinations, owed_keys, owed_seq)
		select id, published_at, attempt_count, next_attempt_at, published_destinations, publish_error, refused_destinations, owed_keys, owed_seq from `
	lackingDelivery = `select count(*) from public.events e, public.event_delivery_rollout r
		where r.one and e.id <= r.through_id and not exists (select from public.event_delivery_state s where s.id = e.id)`
)

// Deliver gives each older event its row of event_delivery_state, where the database has that table: a later migration
// refuses a database that lacks one, and the worker takes hours for the events of a large copy. Each range of so many
// events has a transaction of its own, and eight run at once. The ids leave gaps of billions, so a range counts events and
// not ids. A published event changes no more, so only an open one is locked. Each range shares the lock of the row that a
// page of the worker takes, so the worker leaves its pages out until no range is open: a page and a range could wait for
// each other.
func Deliver(ctx context.Context, log *Log, config *pgx.ConnConfig, each int64) error {
	return onDatabase(ctx, config, func(db *pgx.Conn) error {
		owes, err := seeding(ctx, db)
		if err != nil || !owes {
			return err
		}
		var through, lacking, copied int64
		if err := db.QueryRow(ctx, `select through_id, (`+lackingDelivery+`) from public.event_delivery_rollout where one`).Scan(&through, &lacking); err != nil {
			return Fail(deliveryStep, err)
		}
		if lacking == 0 {
			return nil
		}
		began := time.Now()
		ends, err := endsOf(ctx, db, through, each)
		if err != nil {
			return Fail(deliveryStep, err)
		}
		if copied, err = deliver(ctx, config, ends); err != nil {
			return Fail(deliveryStep, err)
		}
		if err := db.QueryRow(ctx, lackingDelivery).Scan(&lacking); err != nil {
			return Fail(deliveryStep, err)
		}
		log.Say(deliveryStep, Yes("done", lacking == 0), Count("events", copied), Count("still_without", lacking), Millis("took", time.Since(began)))
		if lacking > 0 {
			return Refuse("some old events still have no row in event_delivery_state")
		}
		return nil
	})
}

func endsOf(ctx context.Context, db *pgx.Conn, through, each int64) ([]int64, error) {
	rows, err := db.Query(ctx, `select id from (select id, row_number() over (order by id) as place from public.events where id <= $1) e where place % $2 = 0 and id < $1 order by id`, through, each)
	if err != nil {
		return nil, err
	}
	ends, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	return append(ends, through), err
}

func deliver(ctx context.Context, config *pgx.ConnConfig, ends []int64) (int64, error) {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var next, copied atomic.Int64
	var copying sync.WaitGroup
	for range deliveriesAtOnce {
		copying.Go(func() {
			if err := onDatabase(ctx, config, func(db *pgx.Conn) error {
				for {
					at := next.Add(1) - 1
					if at >= int64(len(ends)) {
						return nil
					}
					after := int64(math.MinInt64)
					if at > 0 {
						after = ends[at-1]
					}
					rows, err := deliverRange(ctx, db, after, ends[at])
					if err != nil {
						return err
					}
					copied.Add(rows)
				}
			}); err != nil {
				stop(err)
			}
		})
	}
	copying.Wait()
	return copied.Load(), context.Cause(ctx)
}

func deliverRange(ctx context.Context, db *pgx.Conn, after, last int64) (rows int64, err error) {
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local enable_seqscan = off; select 1 from public.event_delivery_rollout where one for share`); err != nil {
			return err
		}
		for _, statement := range []string{
			deliveriesOf + `public.events where id > $1 and id <= $2 and published_at is not null order by id on conflict (id) do nothing`,
			`with still_open as materialized (select * from public.events where id > $1 and id <= $2 and published_at is null order by id for no key update)` +
				deliveriesOf + `still_open order by id on conflict (id) do nothing`,
		} {
			done, err := tx.Exec(ctx, statement, after, last)
			if err != nil {
				return err
			}
			rows += done.RowsAffected()
		}
		return nil
	})
	return rows, err
}

// Delivered waits until the worker has given each older event its row of event_delivery_state, where the database has that
// table: a later migration refuses a database that lacks one. It gives up once the worker has copied none for still. It logs each
// look, since the worker rests for a minute after each half minute of work, and its pace is asked for without the rests.
func Delivered(ctx context.Context, log *Log, db *pgx.Conn, still, every time.Duration) error {
	owes, err := seeding(ctx, db)
	if err != nil || !owes {
		return err
	}
	began := time.Now()
	last, moved := int64(-1), began
	for {
		var at, through int64
		var done bool
		if err := db.QueryRow(ctx, `select cursor_id, through_id, seeded from public.event_delivery_rollout where one`).Scan(&at, &through, &done); err != nil {
			return Fail(deliveryStep, err)
		}
		if at != last {
			last, moved = at, time.Now()
		}
		log.Say(deliveryStep, Yes("done", done), Count("at", at), Count("through", through), Millis("waited", time.Since(began)))
		if done {
			var events int64
			if err := db.QueryRow(ctx, `select count(*) from public.events where id <= $1`, through).Scan(&events); err != nil {
				return Fail(deliveryStep, err)
			}
			log.Say("the worker has copied the delivery of the old events", Count("events", events), Millis("took", moved.Sub(began)))
			return nil
		}
		if time.Since(moved) >= still {
			return Refuse("the worker copies the delivery of no further event, and some still lack it")
		}
		if err := pause(ctx, every); err != nil {
			return err
		}
	}
}

func seeding(ctx context.Context, db *pgx.Conn) (bool, error) {
	there, err := column(ctx, db, `select 'yes' where to_regclass('public.event_delivery_rollout') is not null`)
	if err != nil || len(there) == 0 {
		return false, err
	}
	lacking, err := column(ctx, db, `select 'yes' from public.event_delivery_rollout where one and not seeded`)
	return len(lacking) > 0, err
}
