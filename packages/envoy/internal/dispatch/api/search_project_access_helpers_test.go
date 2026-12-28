package api

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var everyProjectViewer = *model.ServerViewer

func withoutViewer[T any](arguments []T) []T {
	return slices.Clone(arguments[:len(arguments)-1])
}

func seedMember(t *testing.T, database *store.Store, deps Deps, email, kind, project string) {
	t.Helper()
	seedExec(t, database, "member "+email, `insert into people (email, member_kind) values ($1, $2)
		on conflict (email) do update set member_kind = excluded.member_kind`, email, kind)
	if project == "" {
		return
	}
	ctx := context.Background()
	accessWrite(t, database, "name "+email+" on "+project+"'s access list", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, err := access.PersonPrincipal(email); err == nil {
			_, _, err := access.AddPrincipal(ctx, tx, deps.Events, project, access.PrincipalPerson, email, by)
			return err
		}
		if _, err := tx.Exec(ctx, `insert into project_access (project_key, principal_kind, principal, added_by)
			values ($1, 'person', $2, $3) on conflict do nothing`, project, email, by); err != nil {
			return err
		}
		return store.AnnounceAccessChange(ctx, tx)
	})
}

// accessWrite commits write in a transaction of its own. A write that hides rows is refused while row security is off,
// as released, so accessWrite turns it on, as an operator does before the first of them, and writes again until the
// transactions from before the switch have ended. A test that holds one open calls storetest.TurnRowSecurityOn before
// it begins it. Such writes share one lock until they commit, so a second one waits for good while the test holds the
// first open.
func accessWrite(t *testing.T, database *store.Store, what string, write func(tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, database.Pool, write)
	if errors.Is(err, store.ErrRowSecurityNotReady) {
		storetest.TurnRowSecurityOn(t, database)
		testwait.Eventually(t, "the transactions from before the switch to end, to "+what, func() bool {
			err = pgx.BeginFunc(ctx, database.Pool, write)
			return !errors.Is(err, store.ErrRowSecurityNotReady)
		})
	}
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func seedConversationFileComment(t *testing.T, database *store.Store) string {
	t.Helper()
	var file string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'photo-png', 'photo.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, conversationSession).Scan(&file); err != nil {
		t.Fatalf("store a conversation's file: %v", err)
	}
	const fileComment = "00000000-0000-4000-8000-000000000542"
	keylesstest.DropConstraints(t, database.Pool)
	seedExec(t, database, "a comment on the conversation's file", `
		insert into comments (id, artifact_id, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', 'Zebraquill wording here.')
	`, fileComment, file)
	return fileComment
}
