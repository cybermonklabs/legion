package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const issueRoleHoldersText = "holders, Legion's six roles in workflow order and then each other role, a " +
	"role the issue's plan defines, by name, [] when no session holds a role"

func (s *server) putIssueRoleHoldersV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[issueRoleHoldersInput](r)
	putIssueRoleHoldersFrom(s, w, r, body.asSetInput(), v1RoleHolderShape, true)
}

func (s *server) putIssueRoleHolderSessionSet(w http.ResponseWriter, r *http.Request) {
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[issueRoleHolderSetInput](r)
	putIssueRoleHoldersFrom(s, w, r, body, sessionRoleHolderShape, true)
}

func roleHolderSetUnchanged[A roleHolderAnswer[A]](ctx context.Context, s *server, key string, sent issueRoleHolderSetInput, daemonProven bool, shape roleHolderShape[A]) (bool, A, error) {
	var zero A
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return false, zero, err
	}
	defer tx.Rollback(ctx)
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return false, zero, err
	}
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, key).Scan(&held); err != nil {
		return false, zero, fmt.Errorf("read whether the issue exists: %w", err)
	}
	if !held {
		return false, zero, errorf(apicode.IssueNotFound, "no issue %s", key)
	}
	storedSession, found, err := readIssueRoleHolderSet(ctx, tx, key)
	if err != nil || !found {
		return false, zero, err
	}
	if !putChangesNothing(sent.sorted(), storedSession.asInput(sent.Actor), noSetterRecorded, "") {
		return false, zero, nil
	}
	if slices.ContainsFunc(storedSession.Holders, func(holder issueRoleHolderSetRecord) bool {
		return holder.daemonProven != daemonProven
	}) {
		return false, zero, nil
	}
	copied, err := readLegacyRoleHolders(ctx, tx, key)
	if err != nil {
		return false, zero, err
	}
	fold := foldRoleHolders(storedSession.Holders)
	if !sameRoleHolders(copied, fold) {
		return false, zero, nil
	}
	if err := tx.Rollback(ctx); err != nil {
		return false, zero, err
	}
	answer, err := visibleRoleHolderAnswer(ctx, s, viewer, shape.answer(storedSession.Issue, fold, storedSession.Holders))
	return err == nil, answer, err
}
