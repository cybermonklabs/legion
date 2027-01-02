package marks

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func coversQuestion(tx pgx.Tx, lock store.OwnerLock, project, question string) error {
	if err := lock.Covers(tx, store.ProjectOwner(project)); err != nil {
		return fmt.Errorf("the question %s: %w", question, err)
	}
	return nil
}

const putAside = `
	with previous as (
		select snoozed_until from user_threads where login = $1 and thread_id = $2::uuid
	), place as (
		select key as issue_key, null::uuid as artifact_id, project_key from issues where key = $3
		union all
		select null, id, project_key from artifacts where id = $4::uuid
	), snoozed as (
		insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, snoozed_until)
		select $1, $2::uuid, 'ask', project_key, issue_key, artifact_id, $5::timestamptz from place
		on conflict (login, thread_id) do update set snoozed_until = excluded.snoozed_until
		returning snoozed_until
	)
	select snoozed_until, (select snoozed_until from previous) from snoozed`

// Snooze puts the question aside for the person until a time. lock is the lock of the question's project, and stands the
// issue or the document that the question stands on. It returns the stored time, and the one that was stored before, or
// nil. It fails with pgx.ErrNoRows where there is no such issue or document.
func Snooze(
	ctx context.Context, tx pgx.Tx, lock store.OwnerLock, project, login, question string, stands store.Owner, until time.Time,
) (stored time.Time, previous *time.Time, err error) {
	if err := coversQuestion(tx, lock, project, question); err != nil {
		return time.Time{}, nil, err
	}
	var issue, document *string
	switch stands.Kind {
	case store.OwnerIssue:
		issue = &stands.Key
	case store.OwnerArtifact:
		document = &stands.Key
	}
	err = tx.QueryRow(ctx, putAside, login, question, issue, document, until).Scan(&stored, &previous)
	return stored, previous, err
}

const (
	takeBackAlone = `delete from user_threads where login = $1 and thread_id = $2 and read_through is null`
	takeBack      = `update user_threads set snoozed_until = null where login = $1 and thread_id = $2 and snoozed_until is not null`
)

// Unsnooze ends the person's snooze of the question, and says whether there was one. lock is the lock of the question's
// project.
//
// It is two statements. A row that gives no part goes, and a mention can give the row a part while the first one waits for
// it: one statement would then leave the snooze.
func Unsnooze(ctx context.Context, tx pgx.Tx, lock store.OwnerLock, project, login, question string) (bool, error) {
	if err := coversQuestion(tx, lock, project, question); err != nil {
		return false, err
	}
	ended := false
	for _, statement := range []string{takeBackAlone, takeBack} {
		changed, err := tx.Exec(ctx, statement, login, question)
		if err != nil {
			return false, err
		}
		ended = ended || changed.RowsAffected() > 0
	}
	return ended, nil
}
