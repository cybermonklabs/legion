package deliverystore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	windowCurrentFiles = `merge_window_current_file_lists c
		join pull_request_window_files f on f.repo = c.repo and f.number = c.number
		left join pull_request_window_facts w on w.repo = c.repo and w.number = c.number`
	windowOpenFileHead = `join pull_request_heads h on lower(h.repo) = lower(c.repo) and h.number = c.number and h.state = 'open'
			and h.head_sha = c.head_sha and h.base_ref = c.base_ref`
	windowFilesCounted = `(w.changed_files is null or (f.changed_files is not distinct from w.changed_files
		and f.additions is not distinct from w.additions and f.deletions is not distinct from w.deletions))`
	windowCatchUpFileLists = `select f.number, f.head_sha, f.base_ref from pull_request_window_files f
		join merge_window_base_force_pushes p on p.repo = f.repo and p.base_ref = f.base_ref
		where f.repo = $1 and (f.read_at <= p.bootstrap_at or (p.uncertain and f.read_at <= p.invalidated_at))`
)

var windowFileBootstrapPermit = store.NewStatement("delivery.windowFileBootstrapPermit", `insert into merge_window_file_bootstrap_budget as budget (singleton, used, last_admitted_at)
	values (true, 1, clock_timestamp()) on conflict (singleton) do update set
		used = case when budget.last_admitted_at <= clock_timestamp() - interval '1 hour' then 1 else budget.used + 1 end,
		last_admitted_at = clock_timestamp()
	where budget.used < $1 or budget.last_admitted_at <= clock_timestamp() - interval '1 hour'`, store.Write)
var windowCodeOwnersWrite = store.NewStatement("delivery.windowCodeOwnersWrite", `insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at)
	values ($1, $2, $3, $4, $5, clock_timestamp())
	on conflict (repo) do update set base_sha = excluded.base_sha, path = excluded.path, content = excluded.content, unread = excluded.unread, read_at = excluded.read_at
	where not (excluded.unread <> '' and merge_window_code_owners.unread = '' and merge_window_code_owners.base_sha = excluded.base_sha)`, store.Write)
var windowFilesPrune = store.NewStatement("delivery.windowFilesPrune", `delete from pull_request_window_files f where f.repo = $1
	and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`, store.Write)
var windowFileFailuresPrune = store.NewStatement("delivery.windowFileFailuresPrune", `delete from merge_window_file_failures f where f.repo = $1
	and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`, store.Write)
var windowForcePushesPrune = store.NewStatement("delivery.windowForcePushesPrune", `delete from merge_window_base_force_pushes p where p.repo = $1
	and p.invalidated_at < clock_timestamp() - $2::interval
	and not exists (select from pull_request_window_files f where f.repo = p.repo and f.base_ref = p.base_ref and f.read_at <= p.invalidated_at)`, store.Write)
var windowAgedFilesRead = store.NewStatement("delivery.windowAgedFilesRead", `select c.repo, c.number, c.head_sha, c.base_ref from `+windowCurrentFiles+`
	join merge_window_repositories r on r.repo = c.repo `+windowOpenFileHead+`
	where c.repo = any($1) and r.require_code_owner_review and ($2 = '' or not ($2 = any(r.required_checks)))
		and c.unread = '' and `+windowFilesCounted+` and f.read_at <= statement_timestamp() - $3::interval
		and not exists (select from merge_window_file_failures d where d.repo = c.repo and d.number = c.number
			and d.head_sha = c.head_sha and d.base_ref = c.base_ref and d.failed_at > statement_timestamp() - interval '1 hour')
	order by f.read_at, c.repo, c.number limit $4`, store.Read)
var windowFileFailuresRead = store.NewStatement("delivery.windowFileFailuresRead", `select number, head_sha, base_ref, failed_at from merge_window_file_failures where repo = $1
	union all select number, head_sha, base_ref, null from (`+windowCatchUpFileLists+`) catch_up`, store.Read)
var windowApprovedFileHeads = store.NewStatement("delivery.windowApprovedFileHeads", `select h.number, h.head_sha, h.head_ref, h.base_ref from pull_request_heads h
	where lower(h.repo) = lower($1) and h.number = any($2) and h.state = 'open'
		and exists (select from pull_request_reviews r where r.repo = $1 and r.number = h.number and r.state = 'APPROVED' and r.write_access)
		and not exists (select from `+windowCurrentFiles+` where c.repo = $1 and c.number = h.number and c.head_sha = h.head_sha and c.base_ref = h.base_ref and `+windowFilesCounted+`)
	order by exists (select from (`+windowCatchUpFileLists+`) b where b.number = h.number and b.head_sha = h.head_sha and b.base_ref = h.base_ref), h.number`, store.Read)
var windowCodeOwnersRequired = store.NewStatement("delivery.windowCodeOwnersRequired", `select require_code_owner_review, required_checks from merge_window_repositories where repo = $1`, store.Read)
var windowFileFailureRecord = store.NewStatement("delivery.windowFileFailureRecord", `insert into merge_window_file_failures (repo, number, head_sha, base_ref, failed_at)
	values ($1, $2, $3, $4, clock_timestamp()) on conflict (repo, number) do update set head_sha = excluded.head_sha, base_ref = excluded.base_ref, failed_at = excluded.failed_at`, store.Write)
var windowFileReadState = store.NewStatement("delivery.windowFileReadState", `select clock_timestamp(), saved.read_at, saved.counts,
	exists (select from (`+windowCatchUpFileLists+`) b where b.number = $2 and b.head_sha = $3 and b.base_ref = $4)
	from (select 1) seed left join lateral (
		select f.read_at, case when $5 then array[w.changed_files, w.additions, w.deletions] end as counts
		from `+windowCurrentFiles+` where c.repo = $1 and c.number = $2 and c.head_sha = $3 and c.base_ref = $4 and `+windowFilesCounted+`
	) saved on true`, store.Read)
var windowFilesWrite = store.NewStatement("delivery.windowFilesWrite", `insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at, changed_files, additions, deletions)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) on conflict (repo, number) do update set head_sha = excluded.head_sha, base_ref = excluded.base_ref,
		files = excluded.files, unread = excluded.unread, read_at = excluded.read_at, changed_files = excluded.changed_files, additions = excluded.additions, deletions = excluded.deletions`, store.Write)
var windowAgedFilesReplace = store.NewStatement("delivery.windowAgedFilesReplace", `with refreshed as (
		update pull_request_window_files kept set files = $5, read_at = $6, changed_files = $7, additions = $8, deletions = $9
		where kept.repo = $1 and kept.number = $2 and kept.head_sha = $3 and kept.base_ref = $4 and kept.read_at = $10
			and exists (select from `+windowCurrentFiles+` `+windowOpenFileHead+`
				where c.repo = kept.repo and c.number = kept.number and c.unread = ''
					and (w.changed_files is null or w.head_sha = c.head_sha)
					and array[w.changed_files, w.additions, w.deletions] is not distinct from $11::bigint[]
					and not exists (select from merge_window_base_force_pushes p where p.repo = c.repo and p.base_ref = c.base_ref and p.invalidated_at >= $6)
					and `+windowFilesCounted+`)
		returning kept.repo, kept.number, kept.head_sha, kept.changed_files, kept.additions, kept.deletions
	), counted as (
		update pull_request_window_facts w set changed_files = f.changed_files, additions = f.additions, deletions = f.deletions
		from refreshed f where w.repo = f.repo and w.number = f.number and w.head_sha = f.head_sha and w.changed_files is not null
			and (w.changed_files, w.additions, w.deletions) is distinct from (f.changed_files, f.additions, f.deletions)
	) select exists (select from refreshed)`, store.Write)
var windowCodeOwnersRead = store.NewStatement("delivery.windowCodeOwnersRead", `select path, content, unread from merge_window_code_owners where repo = $1`, store.Read)
var windowCurrentFilesRead = store.NewStatement("delivery.windowCurrentFilesRead", `select c.number, c.head_sha, c.base_ref, c.files, c.unread from `+windowCurrentFiles+` `+windowOpenFileHead+` where c.repo = $1 and `+windowFilesCounted, store.Read)

func PermitWindowFileBootstrap(ctx context.Context, db any, limit int) (bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (bool, error) {
		tag, err := windowFileBootstrapPermit.Exec(ctx, tx, limit)
		return tag.RowsAffected() > 0, err
	})
}
func WriteWindowCodeOwners(ctx context.Context, db any, repo, base string, owners deliverydata.WindowCodeOwners) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := windowCodeOwnersWrite.Exec(ctx, tx, repo, base, owners.Path, owners.Content, owners.Unread)
		return err
	})
}
func PruneWindowFiles(ctx context.Context, db any, repo string, horizon time.Duration) error {
	if err := Do(ctx, db, func(tx pgx.Tx) error {
		_, err := windowFilesPrune.Exec(ctx, tx, repo)
		return err
	}); err != nil {
		return err
	}
	if err := Do(ctx, db, func(tx pgx.Tx) error {
		_, err := windowFileFailuresPrune.Exec(ctx, tx, repo)
		return err
	}); err != nil {
		return err
	}
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := windowForcePushesPrune.Exec(ctx, tx, repo, horizon)
		return err
	})
}
func ReadAgedWindowFiles(ctx context.Context, db any, repos []string, checkName string, maxAge time.Duration, limit int) ([]deliverydata.HeadRecord, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.HeadRecord, error) {
		rows, err := windowAgedFilesRead.Query(ctx, tx, repos, checkName, maxAge, limit)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.HeadRecord, error) {
			var h deliverydata.HeadRecord
			err := row.Scan(&h.Repo, &h.Number, &h.HeadSHA, &h.BaseRef)
			return h, err
		})
	})
}
func ReadWindowFileFailures(ctx context.Context, db any, repo string) ([]deliverydata.WindowFileFailure, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.WindowFileFailure, error) {
		rows, err := windowFileFailuresRead.Query(ctx, tx, repo)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.WindowFileFailure, error) {
			var f deliverydata.WindowFileFailure
			err := row.Scan(&f.Number, &f.Head, &f.Base, &f.FailedAt)
			return f, err
		})
	})
}
func ReadApprovedWindowFileHeads(ctx context.Context, db any, repo string, numbers []int) ([]deliverydata.HeadRecord, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.HeadRecord, error) {
		rows, err := windowApprovedFileHeads.Query(ctx, tx, repo, numbers)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.HeadRecord, error) {
			h := deliverydata.HeadRecord{Repo: repo, State: "open"}
			err := row.Scan(&h.Number, &h.HeadSHA, &h.HeadRef, &h.BaseRef)
			return h, err
		})
	})
}
func ReadWindowCodeOwnersRequirement(ctx context.Context, db any, repo string) (found, codeOwners bool, required []string, err error) {
	type req struct {
		Found, CodeOwners bool
		Required          []string
	}
	r, err := WithTx(ctx, db, func(tx pgx.Tx) (req, error) {
		var r req
		err := windowCodeOwnersRequired.QueryRow(ctx, tx, repo).Scan(&r.CodeOwners, &r.Required)
		if errors.Is(err, pgx.ErrNoRows) {
			return r, nil
		}
		r.Found = err == nil
		return r, err
	})
	return r.Found, r.CodeOwners, r.Required, err
}
func RecordWindowFileFailure(ctx context.Context, db any, repo string, number int, head, base string) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := windowFileFailureRecord.Exec(ctx, tx, repo, number, head, base)
		return err
	})
}
func ReadWindowFileState(ctx context.Context, db any, repo string, number int, head, base string, aged bool) (deliverydata.WindowFileRead, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (deliverydata.WindowFileRead, error) {
		var r deliverydata.WindowFileRead
		err := windowFileReadState.QueryRow(ctx, tx, repo, number, head, base, aged).Scan(&r.Started, &r.Current, &r.Counts, &r.CatchUp)
		return r, err
	})
}
func WriteWindowFiles(ctx context.Context, db any, args ...any) error {
	return Do(ctx, db, func(tx pgx.Tx) error { _, err := windowFilesWrite.Exec(ctx, tx, args...); return err })
}
func ReplaceAgedWindowFiles(ctx context.Context, tx pgx.Tx, args ...any) (bool, error) {
	var wrote bool
	err := windowAgedFilesReplace.QueryRow(ctx, tx, args...).Scan(&wrote)
	return wrote, err
}
func ReadWindowCodeOwners(ctx context.Context, db any, repo string) (*deliverydata.WindowCodeOwners, []deliverydata.WindowFileRow, error) {
	owners, err := WithTx(ctx, db, func(tx pgx.Tx) (*deliverydata.WindowCodeOwners, error) {
		var owners deliverydata.WindowCodeOwners
		err := windowCodeOwnersRead.QueryRow(ctx, tx, repo).Scan(&owners.Path, &owners.Content, &owners.Unread)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return &owners, err
	})
	if err != nil {
		return nil, nil, err
	}
	files, err := WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.WindowFileRow, error) {
		rows, err := windowCurrentFilesRead.Query(ctx, tx, repo)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.WindowFileRow, error) {
			var f deliverydata.WindowFileRow
			err := row.Scan(&f.Number, &f.Head, &f.Base, &f.Files, &f.Unread)
			return f, err
		})
	})
	return owners, files, err
}
