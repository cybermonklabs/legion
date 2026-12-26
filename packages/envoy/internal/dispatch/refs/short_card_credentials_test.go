package refs

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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
		statement := `select ` + shortCardSourcesReadable("$1::uuid", `'[]'`, "$2", "$3")
		err := tx.QueryRow(readCtx, statement, run, VisibilityArg(limited), access.VisibilityArgument(*limited.Viewer)).Scan(&filtered)
		if err == nil && !filtered {
			t.Error("empty filtered evidence did not pass the control; denied-row regression would not distinguish lost evidence")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestShortCardReplayKeepsSameProjectItemAndCopiedReaderRestrictions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	var comment string
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		createReferenceProject(t, tx, "LOCAL")
		createReferenceIssue(t, tx, "LOCAL-1", "LOCAL")
		comment = createReferenceComment(t, tx, "LOCAL-1")
		_, err := tx.Exec(ctx, `insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full')
			on conflict (email) do update set member_kind=excluded.member_kind`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database)
	author := replayReader(t, ctx, database.Pool, model.BrowserActor("bob"))
	run := seedReplayRun(t, ctx, database.Pool, author)
	if _, err := database.Pool.Exec(ctx, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'comment', $2)`, run, comment); err != nil {
		t.Fatal(err)
	}
	readCtx := store.WithViewer(ctx, store.Viewer{Person: author.Viewer.Person, Sees: author.Viewer.Sees, Open: author.Viewer.Open})
	if got, err := ShortCardSourcesReadable(readCtx, requests.Pool, author, run); !got || err != nil {
		t.Fatalf("same-project positive readable=%t error=%v", got, err)
	}
	if _, err := database.Pool.Exec(ctx, `update comments set reader_person='alice', copied_reader_people=array['alice'] where id=$1`, comment); err != nil {
		t.Fatal(err)
	}
	if got, err := ShortCardSourcesReadable(readCtx, requests.Pool, author, run); got || err != nil {
		t.Fatalf("same-project reserved item readable=%t error=%v", got, err)
	}
	var seesProject bool
	if err := requests.Pool.QueryRow(readCtx, `select exists(select from projects where key='LOCAL')`).Scan(&seesProject); err != nil || !seesProject {
		t.Fatalf("item control lost its project=%t (%v)", seesProject, err)
	}
	copiedRun := seedReplayRun(t, ctx, database.Pool, author)
	if _, err := database.Pool.Exec(ctx, `insert into going_events (request_id, sequence, name, data)
		values ($1, 1, 'item', jsonb_build_object('kind','comment','id',$2::text))`, copiedRun, comment); err != nil {
		t.Fatal(err)
	}
	otherRun := seedReplayRun(t, ctx, database.Pool, replayReader(t, ctx, database.Pool, model.BrowserActor("alice")))
	if _, err := database.Pool.Exec(ctx, `insert into going_events (request_id, sequence, name, data)
		values ($1, 1, 'item', jsonb_build_object('kind','comment','id',$2::text))`, otherRun, comment); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, err := graphstore.WriteRun(ctx, tx, otherRun)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	alice := replayReader(t, ctx, database.Pool, model.BrowserActor("alice"))
	aliceCtx := store.WithViewer(ctx, store.Viewer{Person: alice.Viewer.Person, Sees: alice.Viewer.Sees, Open: alice.Viewer.Open})
	if got, err := ShortCardSourcesReadable(aliceCtx, requests.Pool, alice, otherRun); !got || err != nil {
		t.Fatalf("authorized same-project reader readable=%t error=%v", got, err)
	}
	if _, err := database.Pool.Exec(ctx, `update comments set reader_person=null, copied_reader_people='{}' where id=$1`, comment); err != nil {
		t.Fatal(err)
	}
	var copied []string
	if err := database.Pool.QueryRow(ctx, `select copied_reader_people from going_events where request_id=$1`, otherRun).Scan(&copied); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(copied, []string{"alice"}) {
		t.Fatalf("copied item reader lost historical restriction: %v", copied)
	}
	var readableComment bool
	if err := requests.Pool.QueryRow(readCtx, `select exists(select from comments where id=$1)`, comment).Scan(&readableComment); err != nil || !readableComment {
		t.Fatalf("widened current comment readable=%t (%v), want true", readableComment, err)
	}
	if got, err := ShortCardSourcesReadable(readCtx, requests.Pool, author, copiedRun); got || err != nil {
		t.Fatalf("historically reserved evidence readable=%t error=%v, want false", got, err)
	}
	if got, err := ShortCardSourcesReadable(readCtx, requests.Pool, author, run); !got || err != nil {
		t.Fatalf("unreserved original evidence readable=%t error=%v, want true", got, err)
	}
}
