package refs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedReplayRun(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor) string {
	t.Helper()
	author, err := json.Marshal(who.Recorded())
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := q.QueryRow(ctx, `insert into going_requests (author, project, words, ends_at)
		values ($1, '', 'retained replay question', now() + interval '1 hour') returning id::text`, author).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestShortCardReplayChecksEveryRetainedArmUnderTheCallerRole(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full')
		on conflict (email) do update set member_kind = excluded.member_kind`); err != nil {
		t.Fatal(err)
	}
	createReferenceProject(t, tx, "INPUT")
	createReferenceProject(t, tx, "OTHER")
	createReferenceIssue(t, tx, "INPUT-1", "INPUT")
	document, _ := createReferenceArtifact(t, tx, "INPUT-1", "INPUT", "spec")
	comment := createReferenceComment(t, tx, "INPUT-1")
	var ask, message string
	if err := tx.QueryRow(ctx, `insert into asks (issue_key, author, question)
		values ('INPUT-1', '{"kind":"user","id":"alice"}', 'input question') returning id::text`).Scan(&ask); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `insert into messages (issue_key, author, body)
		values ('INPUT-1', '{"kind":"user","id":"alice"}', 'input message') returning id::text`).Scan(&message); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into agent_sessions (id, project_key, placed_by_broker) values ('replay-claimant', 'INPUT', true)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database)
	author := replayReader(t, ctx, database.Pool, model.BrowserActor("alice"))
	type sourceCase struct {
		name, arm, kind string
		id              any
		readable        bool
	}
	cases := []sourceCase{
		{"uncited issue", "source", "issue", "INPUT-1", true},
		{"uncited document", "source", "document", document, true},
		{"uncited ask", "source", "ask", ask, true},
		{"uncited comment", "source", "comment", comment, true},
		{"uncited message", "source", "message", message, true},
		{"earlier writer citation", "item", "issue", "INPUT-1", true},
		{"earlier writer comment post", "post", "comment", comment, true},
		{"earlier writer message post", "post", "message", message, true},
		{"claimant session", "source", "session", "replay-claimant", true},
		{"claimant project", "source", "project", "INPUT", true},
		{"unknown kind", "source", "artifact", document, false},
		{"missing issue", "source", "issue", "INPUT-404", false},
		{"missing document", "source", "document", "99000000-0000-4000-8000-000000000001", false},
		{"missing ask", "source", "ask", "99000000-0000-4000-8000-000000000002", false},
		{"missing comment", "source", "comment", "99000000-0000-4000-8000-000000000003", false},
		{"missing message", "source", "message", "99000000-0000-4000-8000-000000000004", false},
		{"malformed document", "source", "document", "not-a-uuid", false},
		{"malformed ask", "source", "ask", "not-a-uuid", false},
		{"malformed comment", "source", "comment", "not-a-uuid", false},
		{"malformed message", "source", "message", "not-a-uuid", false},
		{"null citation id", "item", "document", nil, false},
		{"source free", "none", "", nil, true},
	}
	for _, one := range cases {
		t.Run(one.name, func(t *testing.T) {
			err = nil
			run := seedReplayRun(t, ctx, database.Pool, author)
			switch one.arm {
			case "source":
				_, err = database.Pool.Exec(ctx, `insert into going_request_sources (request_id, kind, item_id) values ($1, $2, $3)`, run, one.kind, one.id)
			case "item":
				_, err = database.Pool.Exec(ctx, `insert into going_events (request_id, sequence, name, data)
					values ($1, 1, 'item', jsonb_build_object('kind', $2::text, 'id', $3::text))`, run, one.kind, one.id)
			case "post":
				_, err = database.Pool.Exec(ctx, `insert into going_request_posts (request_id, comment_id, message_id)
					values ($1, case when $2 = 'comment' then $3::uuid end, case when $2 = 'message' then $3::uuid end)`, run, one.kind, one.id)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `insert into going_events (request_id, sequence, name, data) values
				($1, 2, 'text', '{"text":"retained answer words"}'), ($1, 3, 'end', '{"words":3,"items":0}')`, run); err != nil {
				t.Fatal(err)
			}
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				_, err := graphstore.WriteRun(ctx, tx, run)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			check := func(readable bool) []model.GraphFrame {
				t.Helper()
				reader := replayReader(t, ctx, database.Pool, model.BrowserActor("alice"))
				readCtx := store.WithViewer(ctx, store.Viewer{Person: "alice", Sees: reader.Viewer.Sees, Open: reader.Viewer.Open})
				readCtx = store.WithOwnerRules(readCtx, "replay test", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerReadsGoingReplayEvidence})
				if got, err := ShortCardSourcesReadable(readCtx, requests.Pool, reader, run); err != nil || got != readable {
					t.Fatalf("readable=%t error=%v, want %t", got, err, readable)
				}
				frames, err := interactionFrames(readCtx, requests.Pool, reader, run)
				if err != nil {
					t.Fatal(err)
				}
				encoded, err := json.Marshal(frames)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(encoded), "retained answer words") != readable || (readable && strings.Contains(string(encoded), "ANSWER_WITHDRAWN")) {
					t.Fatalf("answered=%t frames=%s", readable, encoded)
				}
				if !readable && len(frames) != 0 && (len(frames) != 1 || !strings.Contains(string(encoded), "ANSWER_WITHDRAWN")) {
					t.Fatalf("denied source frames=%s, want no answer or one withdrawal", encoded)
				}
				return frames
			}
			whilePrivate := func(project string, readable bool) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private', owner = 'bob' where key = $1`, project); err != nil {
					t.Fatal(err)
				}
				check(readable)
				if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'public' where key = $1`, project); err != nil {
					t.Fatal(err)
				}
			}
			if frames := check(one.readable); len(frames) == 0 {
				t.Fatal("with every project public the run's own person reads no frame, want its answer or the withdrawal")
			}
			whilePrivate("OTHER", one.readable)
			if one.readable && one.arm != "none" {
				whilePrivate("INPUT", false)
			}
		})
	}
}

var errReplayEnumeration = errors.New("retained evidence read failed")

type failedReplayTx struct {
	pgx.Tx
	cancel context.CancelFunc
}

func (q failedReplayTx) WithOwnerReads(ctx context.Context, rule store.OwnerRule, read func(store.Queryer) error) error {
	if rule == store.OwnerReadsGoingReplayEvidence {
		if q.cancel != nil {
			q.cancel()
			return ctx.Err()
		}
		return errReplayEnumeration
	}
	return store.AsOwnerIn(ctx, q.Tx, rule, read)
}

func TestShortCardReplayRefusesFailedEnumerationAndUnresolvedCredentials(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	requests := storetest.Request(t, database)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		createReferenceProject(t, tx, "HIDDEN")
		_, err := tx.Exec(ctx, `update projects set visibility = 'private', owner = 'bob' where key = 'HIDDEN'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	who := replayReader(t, ctx, database.Pool, model.BrowserActor("alice"))
	run := seedReplayRun(t, ctx, database.Pool, who)
	readCtx := store.WithViewer(ctx, store.Viewer{Person: who.Viewer.Person, Sees: who.Viewer.Sees, Open: who.Viewer.Open})
	readCtx = store.WithOwnerRules(readCtx, "replay failures", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerReadsGoingReplayEvidence})
	for _, cancelled := range []bool{false, true} {
		tx, err := requests.Pool.BeginTx(readCtx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		local, cancel := context.WithCancel(readCtx)
		decorated := failedReplayTx{Tx: tx}
		want := errReplayEnumeration
		if cancelled {
			decorated.cancel, want = cancel, context.Canceled
		}
		if got, err := ShortCardSourcesReadable(local, decorated, who, run); got || !errors.Is(err, want) {
			t.Errorf("failed evidence readable=%t error=%v, want false/%v", got, err, want)
		}
		if frames, err := interactionFrames(local, decorated, who, run); len(frames) != 0 || !errors.Is(err, want) {
			t.Errorf("failed evidence frames=%+v error=%v, want none/%v", frames, err, want)
		}
		cancel()
		_ = tx.Rollback(context.WithoutCancel(ctx))
	}
	unresolved := who
	unresolved.Viewer = nil
	if readable, err := ShortCardSourcesReadable(readCtx, requests.Pool, unresolved, run); readable || !errors.Is(err, ErrNoViewer) {
		t.Fatalf("nil viewer readable=%t error=%v", readable, err)
	}
	unresolved = who
	unresolved.Credential = nil
	if readable, err := ShortCardSourcesReadable(readCtx, requests.Pool, unresolved, run); readable || !errors.Is(err, access.ErrUnresolvedActor) {
		t.Fatalf("nil credential readable=%t error=%v", readable, err)
	}
	if readable, err := ShortCardSourcesReadable(ctx, database.Pool, who, run); !readable || err != nil {
		t.Fatalf("explicit counterfactual owner transport readable=%t error=%v", readable, err)
	}
	if readable, err := ShortCardSourcesReadable(readCtx, requests.Pool, who, "99000000-0000-4000-8000-000000000001"); readable || err != nil {
		t.Fatalf("missing run readable=%t error=%v", readable, err)
	}
	other := replayReader(t, ctx, database.Pool, model.BrowserActor("bob"))
	if readable, err := ShortCardSourcesReadable(readCtx, requests.Pool, other, run); readable || err != nil {
		t.Fatalf("other credential readable=%t error=%v", readable, err)
	}
	if got, err := interactionFrames(readCtx, requests.Pool, who, run); err != nil || len(got) != 0 {
		t.Fatalf("source-free frameless run=%+v error=%v", got, err)
	}
}

func TestShortCardMetadataRequiresItsCallerReadableRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		createReferenceProject(t, tx, "META")
		createReferenceProject(t, tx, "OTHER")
		_, err := tx.Exec(ctx, `insert into people (email, member_kind) values ('alice', 'full')
			on conflict (email) do update set member_kind=excluded.member_kind`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	author := model.BrowserActor("alice")
	run := seedReplayRun(t, ctx, database.Pool, author)
	if _, err := database.Pool.Exec(ctx, `update going_requests set project='META' where id=$1`, run); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, err := graphstore.WriteRun(ctx, tx, run)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database)
	target := Target{Kind: graphstore.KindInteraction, ID: run}
	check := func(want bool) {
		t.Helper()
		resolved := replayReader(t, ctx, database.Pool, author)
		readCtx := store.WithViewer(ctx, store.Viewer{Person: resolved.Viewer.Person,
			Sees: resolved.Viewer.Sees, Open: resolved.Viewer.Open})
		if _, err := Nodes(readCtx, requests.Pool, author, []Target{target}); !errors.Is(err, ErrNoViewer) {
			t.Fatalf("a reader without a viewer reads with the error %v, want ErrNoViewer", err)
		}
		for _, test := range []struct {
			name string
			q    store.Queryer
		}{
			{"request role", requests.Pool},
			{"owner transport", database.Pool},
		} {
			nodes, err := Nodes(readCtx, test.q, resolved, []Target{target})
			if err != nil {
				t.Fatalf("%s: %v", test.name, err)
			}
			node, found := nodes[target]
			if found != want {
				t.Fatalf("%s found=%t node=%+v, want %t", test.name, found, node, want)
			}
		}
	}
	check(true)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility='private', owner='bob' where key='META'`); err != nil {
		t.Fatal(err)
	}
	check(false)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility='public' where key='META'`); err != nil {
		t.Fatal(err)
	}
	check(true)
	if _, err := database.Pool.Exec(ctx, `delete from going_requests where id=$1`, run); err != nil {
		t.Fatal(err)
	}
	check(true)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility='private', owner='bob' where key='OTHER'`); err != nil {
		t.Fatal(err)
	}
	check(false)
}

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
