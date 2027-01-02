//go:build testhooks

package rest_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheSpecHeadPassWaitsForEveryProcessToServeThisBuild(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ('HEADS', 'Heads', 'alice')`)
	exec(`insert into issues (key, project_key, number, title, created_by, rank)
		values ('HEADS-1', 'HEADS', 1, 'The spec', '{"kind":"user","id":"alice"}', 'n')`)
	var comment string
	if err := database.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body)
		values ('HEADS-1', '{"kind":"user","id":"alice"}', 'Keep the order.') returning id::text`).Scan(&comment); err != nil {
		t.Fatalf("create the comment: %v", err)
	}
	who, at, id := model.BrowserActor("alice"), time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC), uuid.NewString()
	link := func(kind graphstore.LinkKind, toKind, toID string) graphstore.Tuple {
		return graphstore.Tuple{FromKind: graphstore.KindRequirement, FromID: id, Kind: kind, ToKind: toKind, ToID: toID,
			At: at, Who: who, SourceEvent: graphstore.NoEvent, Asserted: true}
	}
	requirement := graphstore.Node{Type: graphstore.TypeRequirement, ID: id,
		Visibility: graphstore.VisibilityProject, State: graphstore.StateSettled, Project: "HEADS", Attributes: graphstore.NoAttributes{},
		MadeAt: at, MadeBy: who, SourceEvent: graphstore.NoEvent, Changed: true}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{requirement}, []graphstore.Tuple{
			link(graphstore.LinkOfIssue, graphstore.KindIssue, "HEADS-1"),
			link(graphstore.LinkPartOf, graphstore.KindComment, comment),
			{FromKind: graphstore.KindRequirement, FromID: id, Attribute: graphstore.AttributeText, ToKind: graphstore.KindValue,
				ToID: "Writes keep their order.", At: at, Who: who, SourceEvent: graphstore.NoEvent, Asserted: true},
		})
	}); err != nil {
		t.Fatalf("write the requirement: %v", err)
	}
	const forgotten = "sha256:a-digest-no-record-has"
	stale := func() bool {
		t.Helper()
		digest, _, err := graphstoretest.CurrentValue(ctx, database.Pool, graphstore.KindIssue, "HEADS-1", specquery.ValueDigest)
		if err != nil {
			t.Fatalf("read the spec digest of HEADS-1: %v", err)
		}
		return digest == forgotten
	}
	forget := func() {
		t.Helper()
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{FromKind: graphstore.KindIssue, FromID: "HEADS-1",
				Attribute: specquery.ValueDigest, ToKind: graphstore.KindValue, ToID: forgotten,
				At: at, Who: who, SourceEvent: graphstore.NoEvent, Asserted: true}})
		}); err != nil {
			t.Fatalf("leave the spec digest of HEADS-1 stale: %v", err)
		}
	}
	earlierBuild := func() {
		exec(`insert into server_processes (instance, commit, signing_keys, heartbeat_at, owner_lock_protocol)
			values (gen_random_uuid(), 'a-build-before-the-heads', '{fingerprint}', now() + interval '1 hour', $1)`, store.OwnerLockProtocol)
	}
	earlierBuildGone := func() { exec(`delete from server_processes where commit = 'a-build-before-the-heads'`) }
	now := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	run := usecases.SpecHeadsPassForTest(database.Pool, "this-build", time.Minute, func() time.Time { return now })
	tick := func(periods int) {
		now = now.Add(time.Duration(periods) * time.Minute)
		run(ctx)
	}

	forget()
	earlierBuild()
	run(ctx)
	if !stale() {
		t.Fatal("the pass reconciled the spec digest while a process of another build serves")
	}
	earlierBuildGone()
	run(ctx)
	if stale() {
		t.Fatal("control: the pass left the spec digest stale once every process serves this build")
	}
	forget()
	tick(1)
	if !stale() {
		t.Error("the pass ran a second time while the same build serves alone")
	}
	earlierBuild()
	tick(1)
	earlierBuildGone()
	tick(1)
	if stale() {
		t.Error("the pass did not run again after a process of another build served")
	}
	forget()
	tick(1)
	if !stale() {
		t.Error("control: the pass ran again in the next period, with no period missed")
	}
	tick(2)
	if stale() {
		t.Error("the pass did not run again after this process missed a period, in which another process may have seen another build")
	}
}
