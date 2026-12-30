package api

import (
	"context"

	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const issueRoleHoldersText = "holders, Legion's six roles in workflow order and then each other role, a " +
	"role the issue's plan defines, by name, [] when no session holds a role"

func (s *server) putIssueRoleHoldersV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[issueRoleHoldersInput](r)
	putIssueRoleHoldersFrom(s, w, r, body.asSetInput(), v1RoleHolderShape, true)
}

func (s *server) putIssueRoleHolderSessionSet(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[core.IssueRoleHolderSetInput](r)
	putIssueRoleHoldersFrom(s, w, r, body, sessionRoleHolderShape, true)
}

func roleHolderSetUnchanged[A any](ctx context.Context, s *server, key string, sent core.IssueRoleHolderSetInput, daemonProven bool, shape roleHolderShape[A]) (bool, A, error) {
	var zero A
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return false, zero, err
	}
	defer tx.Rollback(ctx)
	var storedSession core.IssueRoleHolderSet
	read := func(q store.Queryer) error {
		var found bool
		if storedSession, found, err = core.ReadIssueRoleHolderSet(ctx, q, key); err == nil && !found {
			err = core.Errorf(apicode.IssueNotFound, "no issue %s", key)
		}
		return err
	}
	if listed := core.AdmittedIssueWriteProject(ctx); listed != "" && core.LegionProjectOf(key) == listed {
		err = store.AsOwnerIn(ctx, tx, store.OwnerRecordsIssueWrites, read)
	} else {
		err = read(tx)
	}
	if err != nil {
		return false, zero, err
	}
	if !apiform.ChangesNothing(sent.Sorted(), storedSession.AsInput(sent.Actor), apiform.NoSetterRecorded, "") {
		return false, zero, nil
	}
	if slices.ContainsFunc(storedSession.Holders, func(holder core.IssueRoleHolderSetRecord) bool {
		return holder.DaemonProven != daemonProven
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
	return true, shape.answer(storedSession.Issue, fold, storedSession.Holders), nil
}
