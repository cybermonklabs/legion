package refs

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestShortCardReplayUsesTheActingCredentialAndRetainedDeniedRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		createReferenceProject(t, tx, "CRED")
		createReferenceIssue(t, tx, "CRED-1", "CRED")
		_, err := tx.Exec(ctx, `insert into people (email, member_kind) values ('alice', 'full')
			on conflict (email) do update set member_kind=excluded.member_kind;
			update projects set visibility='private', owner='alice' where key='CRED'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database)
	owner := "alice"
	actor := model.Actor{Kind: "session", Owner: &owner, Credential: &model.Credential{Projects: []string{"CRED"}}}
	actor = replayReader(t, ctx, database.Pool, actor)
	run := seedReplayRun(t, ctx, database.Pool, actor)
	if _, err := database.Pool.Exec(ctx, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'issue', 'CRED-1')`, run); err != nil {
		t.Fatal(err)
	}
	read := func(who model.Actor, want bool) {
		t.Helper()
		readCtx := store.WithViewer(ctx, store.Viewer{Person: who.Viewer.Person, Sees: who.Viewer.Sees, Open: who.Viewer.Open})
		if got, err := ShortCardSourcesReadable(readCtx, requests.Pool, who, run); got != want || err != nil {
			t.Fatalf("credential projects=%v readable=%t error=%v want=%t", who.Credential.Projects, got, err, want)
		}
		if got, err := ShortCardSourcesReadable(ctx, database.Pool, who, run); got != want || err != nil {
			t.Fatalf("original owner-connected transport projects=%v readable=%t error=%v want=%t", who.Credential.Projects, got, err, want)
		}
	}
	read(actor, true)
	limited := actor
	limited.Credential = &model.Credential{}
	limited = replayReader(t, ctx, database.Pool, limited)
	read(limited, false)
	read(replayReader(t, ctx, database.Pool, model.BrowserActor("alice")), false)
	var visible, retained int
	readCtx := store.WithViewer(ctx, store.Viewer{Person: limited.Viewer.Person, Sees: limited.Viewer.Sees, Open: limited.Viewer.Open})
	if err := requests.Pool.QueryRow(readCtx, `select count(*) from going_request_sources where request_id=$1`, run).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("viewer-filtered evidence=%d (%v), want empty", visible, err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from going_request_sources where request_id=$1`, run).Scan(&retained); err != nil || retained != 1 {
		t.Fatalf("owner retained evidence=%d (%v), want 1", retained, err)
	}
	if err := pgx.BeginFunc(readCtx, requests.Pool, func(tx pgx.Tx) error {
		// The deliberately filtered control loses the only reason to deny the run.
		var filtered bool
		statement := `select ` + shortCardSourcesReadable("$1::uuid", `'[]'`, "$2")
		err := tx.QueryRow(readCtx, statement, run, access.VisibilityArgument(*limited.Viewer)).Scan(&filtered)
		if err == nil && !filtered {
			t.Error("empty filtered evidence did not pass the control; denied-row regression would not distinguish lost evidence")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
