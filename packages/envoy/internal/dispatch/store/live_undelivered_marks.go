package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/poolguard"
)

// UndeliveredMarksBatch bounds the queue rows held by one expiry pass.
const UndeliveredMarksBatch = 100

type undeliveredMark struct {
	id      int64
	message string
}

// DrainUndeliveredMarks repairs verified late-marked summaries on one owner-pool connection.
// Unverified or busy messages remain owed, deferred so they cannot hold later marks back.
func (s *Store) DrainUndeliveredMarks(ctx context.Context) (taken, repaired int, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("begin an undelivered marker repair: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, keyFillSettings); err != nil {
		return 0, 0, err
	}
	rows, err := tx.Query(ctx, `select id, message_id::text from public.live_undelivered_marks_owed
		where next_attempt_at <= now() order by next_attempt_at, id limit $1 for update skip locked`, UndeliveredMarksBatch)
	if err != nil {
		return 0, 0, fmt.Errorf("claim undelivered markers: %w", err)
	}
	marks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (undeliveredMark, error) {
		var mark undeliveredMark
		err := row.Scan(&mark.id, &mark.message)
		return mark, err
	})
	if err != nil {
		return 0, 0, fmt.Errorf("read claimed undelivered markers: %w", err)
	}
	if len(marks) == 0 {
		return 0, 0, nil
	}
	byMessage := make(map[string][]int64, len(marks))
	messages := make([]string, 0, len(marks))
	for _, mark := range marks {
		if _, seen := byMessage[mark.message]; !seen {
			messages = append(messages, mark.message)
		}
		byMessage[mark.message] = append(byMessage[mark.message], mark.id)
	}
	slices.Sort(messages)
	consumed := make([]int64, 0, len(marks))
	deferred := make([]int64, 0, len(marks))
	for _, message := range messages {
		unit, err := tx.Begin(ctx)
		if err != nil {
			return 0, 0, err
		}
		resolved, changed, repairErr := repairUndeliveredMark(ctx, unit, message)
		if repairErr != nil || !resolved {
			if err := unit.Rollback(ctx); err != nil {
				return 0, 0, fmt.Errorf("roll back an undelivered marker repair: %w", err)
			}
			if repairErr != nil && !ReadSQLState(repairErr).Is(pgerrcode.LockNotAvailable, pgerrcode.DeadlockDetected, pgerrcode.QueryCanceled) {
				return 0, 0, fmt.Errorf("repair undelivered message %s: %w", message, repairErr)
			}
			deferred = append(deferred, byMessage[message]...)
			continue
		}
		if err := unit.Commit(ctx); err != nil {
			return 0, 0, err
		}
		consumed = append(consumed, byMessage[message]...)
		if changed {
			repaired++
		}
	}
	if len(deferred) != 0 {
		if _, err := tx.Exec(ctx, `update public.live_undelivered_marks_owed set next_attempt_at = now() + interval '1 minute'
			where id = any($1::bigint[])`, deferred); err != nil {
			return 0, 0, fmt.Errorf("defer unresolved undelivered markers: %w", err)
		}
	}
	if len(consumed) != 0 {
		if _, err := tx.Exec(ctx, `delete from public.live_undelivered_marks_owed where id = any($1::bigint[])`, consumed); err != nil {
			return 0, 0, fmt.Errorf("consume repaired undelivered markers: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("commit undelivered marker repairs: %w", err)
	}
	return len(marks), repaired, nil
}

func repairUndeliveredMark(ctx context.Context, tx pgx.Tx, message string) (resolved, changed bool, err error) {
	var ownerIssue *string
	err = tx.QueryRow(ctx, `select issue_key from public.messages where id = $1::uuid`, message).Scan(&ownerIssue)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && ownerIssue == nil {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	owners := []Owner{IssueOwner(*ownerIssue)}
	held, err := TryLockOwners(ctx, tx, owners...)
	if err != nil {
		return false, false, err
	}
	if len(held) == 0 {
		return false, false, nil
	}
	var issue, role *string
	var authorKind, authorID string
	var recordedIDs []int64
	err = tx.QueryRow(ctx, `select issue_key, coalesce(author ->> 'kind', ''), coalesce(author ->> 'id', ''),
		undelivered_role, undelivered_event_ids from public.messages where id = $1::uuid for no key update nowait`, message).
		Scan(&issue, &authorKind, &authorID, &role, &recordedIDs)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if issue == nil || *issue != *ownerIssue || authorKind != "system" || authorID != "dispatch-outbox" || (role == nil) != (recordedIDs == nil) {
		return false, false, nil
	}
	_, noteComplete, _ := RowSecurityKeyCheck(RowSecurityClasses, "outbox_role_undelivered_notes")
	rows, err := tx.Query(ctx, `select event_id, role, issue_key, (`+noteComplete+`) is true and copied_reader_people is not null
		from public.outbox_role_undelivered_notes where message_id = $1::uuid order by event_id, role for no key update nowait`, message)
	if err != nil {
		return false, false, err
	}
	ids := make([]int64, 0)
	var sourceRole string
	agree := true
	for rows.Next() {
		var id int64
		var noteRole, noteIssue string
		var complete bool
		if err := rows.Scan(&id, &noteRole, &noteIssue, &complete); err != nil {
			rows.Close()
			return false, false, err
		}
		if len(ids) == 0 {
			sourceRole = noteRole
		}
		agree = agree && complete && noteRole == sourceRole && noteIssue == *issue && id > 0
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, false, err
	}
	if len(ids) == 0 || !agree || strings.TrimSpace(sourceRole) == "" || role != nil && (*role != sourceRole || !slices.Equal(recordedIDs, ids)) {
		return false, false, nil
	}
	rows, err = tx.Query(ctx, `select id from public.events where id = any($1::bigint[]) order by id for key share nowait`, ids)
	if err != nil {
		return false, false, err
	}
	sources, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return false, false, err
	}
	if !slices.Equal(ids, sources) {
		return false, false, nil
	}
	_, eventComplete, _ := RowSecurityKeyCheck(RowSecurityClasses, "events")
	rows, err = tx.Query(ctx, `select id, (`+eventComplete+`) is true and copied_reader_people is not null,
		issue_key = $2 or (issue_key is null and exists (select from public.artifacts a where a.id = events.artifact_id and a.issue_key = $2))
		from public.events where id = any($1::bigint[]) order by id`, ids, *issue)
	if err != nil {
		return false, false, err
	}
	sources = sources[:0]
	for rows.Next() {
		var id int64
		var complete bool
		var sameIssue *bool
		if err := rows.Scan(&id, &complete, &sameIssue); err != nil {
			rows.Close()
			return false, false, err
		}
		agree = agree && complete && sameIssue != nil && *sameIssue
		sources = append(sources, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, false, err
	}
	if !agree || !slices.Equal(ids, sources) {
		return false, false, nil
	}
	if _, err := tx.Exec(ctx, `select id from public.events
		where (type like 'message.%' and coalesce(payload ->> 'message_id', payload ->> 'id') = $1)
		   or (type = 'role.undelivered' and payload ->> 'role' = $2
		       and payload ->> 'event_id' in (select event_id::text from unnest($3::bigint[]) event_id))
		order by ctid for no key update nowait`, message, sourceRole, ids); err != nil {
		return false, false, err
	}
	if role == nil {
		if _, err := tx.Exec(ctx, `update public.messages set undelivered_role = $2, undelivered_event_ids = $3::bigint[]
			where id = $1::uuid`, message, sourceRole, ids); err != nil {
			return false, false, err
		}
	}
	if err := RefreshCopiedRowSecurityUnderOwners(ctx, tx, owners, "messages", "t.id = $1::uuid", message); err != nil {
		return false, false, err
	}
	if err := RefreshCopiedRowSecurityUnderOwners(ctx, tx, owners, "events",
		"t.type like 'message.%' and coalesce(t.payload ->> 'message_id', t.payload ->> 'id') = $1", message); err != nil {
		return false, false, err
	}
	if err := RefreshCopiedRowSecurityUnderOwners(ctx, tx, owners, "events",
		"t.type = 'role.undelivered' and t.payload ->> 'role' = $1 and t.payload ->> 'event_id' in (select event_id::text from unnest($2::bigint[]) event_id)",
		sourceRole, ids); err != nil {
		return false, false, err
	}
	return true, role == nil, nil
}
