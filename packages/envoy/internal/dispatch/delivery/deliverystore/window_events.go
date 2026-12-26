package deliverystore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowRequiredChecksRead = store.NewStatement("delivery.windowRequiredChecksRead", `select w.required_checks, w.required_check_apps from merge_window_repositories w
	join pull_request_window_facts f on f.repo = w.repo where w.repo = $1 and f.number = $2 and f.head_sha = $3
		and exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`, store.Read)
var windowFormerBaseRead = store.NewStatement("delivery.windowFormerBaseRead", `select stack_base from pull_request_window_facts
	where repo = $1 and number = $2 and ($3::timestamptz is null or event_at is null or $3 >= event_at)`, store.Read)
var windowOnDefaultBranch = store.NewStatement("delivery.windowOnDefaultBranch", `select exists (select from merge_window_repositories where repo = $1 and 'refs/heads/' || default_branch = $2)`, store.Read)
var windowEventWrite = store.NewStatement("delivery.windowEventWrite", `with stamp as materialized (select clock_timestamp() as at)
	insert into merge_window_events (repo, number, head, kind, source, source_id, event_at, recorded_at)
	select $1::text, $2::integer, $3::text, $4::text, 'github', $5::text, coalesce($6::timestamptz, stamp.at), stamp.at from stamp
	where not ($7::boolean and exists (select from merge_window_events e
		where e.repo = $1 and e.source = 'github' and e.kind = $4 and e.number = $2 and e.head = $3 and e.source_id = $5))
	on conflict do nothing`, store.Write)

func ReadWindowRequiredChecks(ctx context.Context, db any, repo string, number int, head string) ([]string, map[string][]int64, bool, error) {
	type read struct {
		Required []string
		Apps     map[string][]int64
		Found    bool
	}
	r, err := WithTx(ctx, db, func(tx pgx.Tx) (read, error) {
		var r read
		err := windowRequiredChecksRead.QueryRow(ctx, tx, repo, number, head).Scan(&r.Required, &r.Apps)
		if errors.Is(err, pgx.ErrNoRows) {
			return r, nil
		}
		r.Found = err == nil
		return r, err
	})
	return r.Required, r.Apps, r.Found, err
}
func ReadWindowFormerBase(ctx context.Context, db any, repo string, number int, at *time.Time) (string, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (string, error) {
		var base string
		err := windowFormerBaseRead.QueryRow(ctx, tx, repo, number, at).Scan(&base)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return base, err
	})
}
func WindowOnDefaultBranch(ctx context.Context, db any, repo, ref string) (bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (bool, error) {
		var onDefault bool
		err := windowOnDefaultBranch.QueryRow(ctx, tx, repo, ref).Scan(&onDefault)
		return onDefault, err
	})
}
func WriteWindowEvent(ctx context.Context, db any, repo string, number int, head, kind, id string, at *time.Time, dedupe bool) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := windowEventWrite.Exec(ctx, tx, repo, number, head, kind, id, at, dedupe)
		return err
	})
}
