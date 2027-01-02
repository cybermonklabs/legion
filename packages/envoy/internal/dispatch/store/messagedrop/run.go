package messagedrop

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// RetryInterval is how long Run rests after a try that left the tables.
const RetryInterval = 5 * time.Minute

const (
	holdOfFill = "key_fill_waits_for_message_tables"

	stopOfMigration = "The key fill ran until 20270102060000_messages_left stopped it. It goes on by itself once the message tables are gone, " +
		"which happens after the server has found each message in its comment. After clear-stop it stays paused."
)

var stopOfOlderBuild = `: SQLSTATE (42P01: relation "(public\.)?(` + strings.Join(tables, "|") + `)"|42703: column "?(\w+\.)?(` + strings.Join(columns, "|") + `)"?( of relation "\w+")?) does not exist$`

const endStepsOfMessages = `
	insert into public.key_fills (table_name, started_at, done_at)
	select step, case when begun then now() end, now()
	from unnest($1::text[]) step, (select exists (select from public.key_fills where started_at is not null and done_at is distinct from started_at)) fill(begun)
	union all select 'moved_post_writers', null, now()
	on conflict (table_name) do update
	set started_at = coalesce(key_fills.started_at, excluded.started_at), done_at = coalesce(key_fills.done_at, excluded.done_at)
	where key_fills.done_at is null or key_fills.started_at is null and excluded.started_at is not null`

const liftStop = `
	with lifted as (
		update public.key_fill_control set stopped_because = null, paused = false
		where paused and to_regclass('public.messages') is null and (stopped_because = $1 or stopped_because ~ $2)
		returning true)
	select exists (select from lifted), coalesce((select paused from public.key_fill_control) and not exists (select from lifted), false)`

// Run marks the steps of the fill, tries until the tables are gone, and then lifts the stops that the drop explains. After that it
// lifts them again at each wake, since an older server can come back, stop its fill on a table that is gone, and leave.
func Run(ctx context.Context, database *store.Store, commit string, retry time.Duration, wake <-chan struct{}) {
	run := running{database: database, commit: commit}
	ctx = poolguard.WithTransactionTracking(ctx)
	for ctx.Err() == nil {
		if run.pass(ctx) {
			select {
			case <-ctx.Done():
			case <-wake:
			}
			continue
		}
		timer := clock.Real().NewTimer(retry)
		select {
		case <-ctx.Done():
		case <-wake:
		case <-timer.C():
		}
		timer.Stop()
	}
}

type running struct {
	database     *store.Store
	commit       string
	marked, told bool
}

func (r *running) pass(ctx context.Context) (settled bool) {
	done, err := r.try(ctx)
	if err == nil {
		err = servesAlone(ctx, r.database.Pool, r.commit)
	}
	var lifted, waits bool
	if err == nil {
		err = r.database.Pool.QueryRow(ctx, liftStop, stopOfMigration, stopOfOlderBuild).Scan(&lifted, &waits)
		if err != nil {
			err = failed("lift the stop of the key fill", err)
		}
	}
	if ctx.Err() != nil {
		return true
	}
	if err != nil {
		report(done, err)
		return false
	}
	if done.dropped || lifted || !r.told {
		r.told = true
		slog.Info("dispatch: the message tables are gone", "dropped_now", done.dropped, "messages", done.compared.Messages, "attempts", done.compared.Attempts,
			"dismissals", done.compared.Dismissals, "key_fill_goes_on", lifted, "key_fill_waits_for_a_start", waits)
	}
	return true
}

func (r *running) try(ctx context.Context) (outcome, error) {
	if !r.marked {
		stands, err := standing(ctx, r.database.Pool)
		if err != nil {
			return outcome{}, err
		}
		if stands == takenOut {
			return outcome{}, errTakenOut
		}
		if _, err := r.database.Pool.Exec(ctx, endStepsOfMessages, store.StepsOfMessages()); err != nil {
			return outcome{}, failed("end the steps of the key fill over messages", err)
		}
		r.marked = true
	}
	return served.drop(ctx, r.database, r.commit)
}

const messagesPerLine = 200

func report(done outcome, err error) {
	switch {
	case errors.Is(err, ErrDiffers):
		for differ := range slices.Chunk(done.compared.Differences, messagesPerLine) {
			named := make([]string, len(differ))
			for index, difference := range differ {
				named[index] = difference.Message + " " + difference.Reason
			}
			slog.Warn("dispatch: a message differs from its comment, so the message tables, the readers of these posts and the key fill stay as they are until their repair is written",
				"differ", len(done.compared.Differences), "of", done.compared.Messages, "messages", named)
		}
	case errors.Is(err, ErrNamed), errors.Is(err, errTakenOut):
		slog.Warn("dispatch: the message tables stay", "error", err)
	case errors.Is(err, ErrOlderBuild), errors.Is(err, ErrElsewhere), errors.Is(err, ErrHeld):
		slog.Info("dispatch: the drop of the message tables waits", "for", err)
	default:
		slog.Error("dispatch: a statement of the drop of the message tables failed", "error", err)
	}
}
