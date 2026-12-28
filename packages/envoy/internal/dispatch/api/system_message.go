package api

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

func (s *server) postSystemMessage(ctx context.Context, actor model.Actor, message model.SystemMessage) (string, error) {
	ctx = asServer(ctx)
	if actor.Kind != "system" || actor.ID == "" {
		return "", fmt.Errorf("a system message's author must be a system actor, not %q %q", actor.Kind, actor.ID)
	}
	if message.ID == "" {
		return "", errors.New("a system message needs the id it is stored under")
	}
	if (message.UndeliveredRole == "") != (len(message.UndeliveredEventIDs) == 0) {
		return "", errors.New("an undelivered message needs both its role and every source event id")
	}
	if len(message.UndeliveredEventIDs) != 0 {
		message.UndeliveredEventIDs = slices.Clone(message.UndeliveredEventIDs)
		slices.Sort(message.UndeliveredEventIDs)
		for index, id := range message.UndeliveredEventIDs {
			if id <= 0 || index > 0 && id == message.UndeliveredEventIDs[index-1] {
				return "", errors.New("an undelivered message needs distinct positive source event ids")
			}
		}
	}
	if posted, err := s.systemMessagePosted(ctx, actor, message); err != nil || posted {
		return message.ID, err
	}
	input := createMessageInput{
		Body: message.Body, undeliveredRole: message.UndeliveredRole, undeliveredEventIDs: message.UndeliveredEventIDs,
	}
	delivery, err := validateCreateMessage(&input)
	if err != nil {
		return "", err
	}
	issueKey := message.IssueKey
	stored, _, err := s.createStoredMessage(poolguard.WithTransactionTracking(ctx), message.ID, &issueKey, input, delivery, false, actor)
	if isUniqueViolation(err) {
		if posted, readErr := s.systemMessagePosted(ctx, actor, message); readErr != nil || posted {
			return message.ID, readErr
		}
	}
	if err != nil {
		return "", fmt.Errorf("post a message on %s: %w", message.IssueKey, err)
	}
	return stored.ID, nil
}

func validateUndeliveredMessageSources(ctx context.Context, tx pgx.Tx, message model.SystemMessage) error {
	if len(message.UndeliveredEventIDs) == 0 {
		return nil
	}
	tag, err := store.ExecLockWaitTag(ctx, tx, `
		select n.event_id from outbox_role_undelivered_notes n
		join events e on e.id = n.event_id
		where n.role = $1 and n.issue_key = $2 and n.event_id = any($3::bigint[])
		  and (n.message_id is null or n.message_id = $4::uuid)
		for key share of n, e
	`, message.UndeliveredRole, message.IssueKey, message.UndeliveredEventIDs, message.ID)
	if err != nil {
		return fmt.Errorf("read message %s's undelivered sources: %w", message.ID, err)
	}
	if tag.RowsAffected() != int64(len(message.UndeliveredEventIDs)) {
		return fmt.Errorf("message %s needs distinct stored source notes for its role on %s", message.ID, message.IssueKey)
	}
	return nil
}

func (s *server) systemMessagePosted(ctx context.Context, actor model.Actor, message model.SystemMessage) (bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	owners := []store.Owner{store.IssueOwner(message.IssueKey)}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return false, err
	}
	if err := lockDeliveredMessage(ctx, tx, message.ID); err != nil {
		return false, fmt.Errorf("lock message %s: %w", message.ID, err)
	}
	var issue *string
	var kind, id, role string
	var sourceIDs []int64
	err = tx.QueryRow(ctx, `
		select issue_key, coalesce(author ->> 'kind', ''), coalesce(author ->> 'id', ''),
		       coalesce(undelivered_role, ''), undelivered_event_ids
		from messages where id = $1::uuid
	`, message.ID).Scan(&issue, &kind, &id, &role, &sourceIDs)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, validateUndeliveredMessageSources(ctx, tx, message)
	}
	if err != nil {
		return false, fmt.Errorf("read message %s: %w", message.ID, err)
	}
	if issue == nil || *issue != message.IssueKey || kind != actor.Kind || id != actor.ID {
		return false, fmt.Errorf("message %s is not %s's post on %s", message.ID, actor.ID, message.IssueKey)
	}
	slices.Sort(sourceIDs)
	if role != "" || len(sourceIDs) != 0 {
		if role != message.UndeliveredRole || !slices.Equal(sourceIDs, message.UndeliveredEventIDs) {
			return false, fmt.Errorf("message %s has different undelivered sources", message.ID)
		}
	}
	if err := validateUndeliveredMessageSources(ctx, tx, message); err != nil {
		return false, err
	}
	if len(message.UndeliveredEventIDs) == 0 {
		return true, nil
	}
	if role == "" {
		if _, err := tx.Exec(ctx, `update messages set undelivered_role = $2, undelivered_event_ids = $3::bigint[]
			where id = $1::uuid`, message.ID, message.UndeliveredRole, message.UndeliveredEventIDs); err != nil {
			return false, fmt.Errorf("attach message %s's undelivered sources: %w", message.ID, err)
		}
	}
	if err := store.RefreshCopiedRowSecurityUnderOwners(ctx, tx, owners, "messages", "t.id = $1::uuid", message.ID); err != nil {
		return false, fmt.Errorf("refresh message %s's copied protection: %w", message.ID, err)
	}
	if err := store.RefreshCopiedRowSecurityUnderOwners(ctx, tx, owners, "events",
		"t.type like 'message.%' and coalesce(t.payload ->> 'message_id', t.payload ->> 'id') = $1", message.ID); err != nil {
		return false, fmt.Errorf("refresh message %s's copied events: %w", message.ID, err)
	}
	if err := store.RefreshCopiedRowSecurityUnderOwners(ctx, tx, owners, "events",
		"t.type = 'role.undelivered' and t.payload ->> 'role' = $1 and t.payload ->> 'event_id' in (select event_id::text from unnest($2::bigint[]) event_id)",
		message.UndeliveredRole, message.UndeliveredEventIDs); err != nil {
		return false, fmt.Errorf("refresh message %s's undelivered records: %w", message.ID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit message %s's source protection: %w", message.ID, err)
	}
	return true, nil
}
