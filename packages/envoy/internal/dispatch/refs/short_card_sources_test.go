package refs

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func replayReader(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor) model.Actor {
	t.Helper()
	viewer, err := access.Resolve(ctx, q, who)
	if err != nil {
		t.Fatal(err)
	}
	who.Viewer = &viewer
	return who
}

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

// TestShortCardReplayChecksEverySourceArmAndRefusesUnknownSources: a run's node answers its saved frames only while each
// source of the run exists, and otherwise the withdrawal alone, also to a reader who sees every row. A source that Dispatch
// does not know when the run stores it closes the run (store.NobodyTarget), so nobody finds it while a project is private.
func TestShortCardReplayChecksEverySourceArmAndRefusesUnknownSources(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	const input = `insert into going_request_sources (request_id, kind, item_id) values ($1, $2, $3)`
	const citation = `insert into going_events (request_id, sequence, name, data)
		values ($1, 1, 'item', jsonb_build_object('kind', $2::text, 'id', $3::text))`
	const post = `insert into going_request_posts (request_id, comment_id, message_id)
		values ($1, case when $2::text = 'comment' then $3::uuid end,
			case when $2::text = 'message' then $3::uuid end)`
	const missing = "acce5500-0000-4000-8000-000000000999"
	for _, one := range []struct {
		name, statement string
		kind, id        any
		stands, closed  bool
	}{
		{"uncited issue", input, "issue", "PRIV-1", true, false},
		{"uncited document", input, "document", accessPrivateDocument, true, false},
		{"uncited ask", input, "ask", accessPrivateAsk, true, false},
		{"uncited comment", input, "comment", accessPrivateComment, true, false},
		{"uncited message", input, "message", accessPrivateMessage, true, false},
		{"citation alone", citation, "issue", "PRIV-1", true, false},
		{"comment post alone", post, "comment", accessPrivateComment, true, false},
		{"message post alone", post, "message", accessPrivateMessage, true, false},
		{"unknown source kind", citation, "artifact", accessPublicDocument, false, false},
		{"null source kind", citation, nil, accessPublicDocument, false, false},
		{"null source id", citation, "document", nil, false, false},
		{"malformed uuid", citation, "document", "not-a-uuid", false, false},
		{"malformed ask uuid", citation, "ask", "not-a-uuid", false, false},
		{"malformed comment uuid", citation, "comment", "not-a-uuid", false, false},
		{"malformed message uuid", citation, "message", "not-a-uuid", false, false},
		{"missing issue", input, "issue", "PUB-404", false, true},
		{"missing document", input, "document", missing, false, true},
		{"missing ask", input, "ask", missing, false, true},
		{"missing comment", input, "comment", missing, false, true},
		{"missing message", input, "message", missing, false, true},
	} {
		t.Run(one.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			run := seedReplayRun(t, ctx, tx, model.BrowserActor("alice"))
			if _, err := tx.Exec(ctx, one.statement, run, one.kind, one.id); err != nil {
				t.Fatalf("record its source: %v", err)
			}
			if _, err := tx.Exec(ctx, input, run, "issue", accessIssue); err != nil {
				t.Fatalf("record the independently readable source: %v", err)
			}
			if _, err := tx.Exec(ctx, `insert into going_events (request_id, sequence, name, data) values
				($1, 2, 'text', '{"text":"saved source-arm data"}'),
				($1, 3, 'end', '{"words":3,"items":0}')`, run); err != nil {
				t.Fatal(err)
			}
			if written, err := graphstore.WriteRun(ctx, tx, run); err != nil || !written.Held {
				t.Fatalf("write the source-arm interaction and frames: %+v, error %v", written, err)
			}
			want := []model.GraphFrame{{Sequence: 3, Name: "error", Data: map[string]any{"code": "ANSWER_WITHDRAWN"}}}
			if one.stands {
				want = []model.GraphFrame{
					{Sequence: 2, Name: "text", Data: map[string]any{"text": "saved source-arm data"}},
					{Sequence: 3, Name: "end", Data: map[string]any{"words": json.Number("3"), "items": json.Number("0")}},
				}
				if one.statement == citation {
					want = append([]model.GraphFrame{{Sequence: 1, Name: "item", Data: map[string]any{"kind": one.kind, "id": one.id}}}, want...)
				}
			}
			check := func(name string, viewer *model.Viewer, want []model.GraphFrame) {
				t.Helper()
				reader := model.BrowserActor("alice")
				reader.Viewer = viewer
				if got, err := ShortCardSourcesReadable(ctx, tx, reader, run); err != nil || got != one.stands {
					t.Errorf("%s: the stream's rule finds the sources readable %t, error %v, want %t", name, got, err, one.stands)
				}
				if got, err := interactionFrames(ctx, tx, reader, run); err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("%s: frames %+v, error %v, want %+v", name, got, err, want)
				}
				node, found, err := Node(ctx, tx, reader, graphstore.KindInteraction, run, false)
				if err != nil || found != (want != nil) || !reflect.DeepEqual(node.Frames, want) {
					t.Errorf("%s: the node is found %t with frames %+v, error %v, want %+v", name, found, node.Frames, err, want)
				}
			}
			private := want
			if one.closed {
				private = nil
			}
			check("as a member of the private project", accessInsider.Viewer, private)
			if _, err := tx.Exec(ctx, `update projects set visibility = 'public' where key = 'PRIV'`); err != nil {
				t.Fatal(err)
			}
			check("with every project public", &model.Viewer{Person: "alice", Open: true, Sees: []string{"PRIV", "PUB"}}, want)
		})
	}
	for _, one := range []struct{ kind, table, id string }{
		{"comment", "comments", accessPublicComment},
		{"message", "messages", accessPublicMessage},
	} {
		t.Run("deleted "+one.kind, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			run := seedReplayRun(t, ctx, tx, accessOutsider)
			for _, source := range []string{input, post} {
				if _, err := tx.Exec(ctx, source, run, one.kind, one.id); err != nil {
					t.Fatalf("record the %s as given to the model: %v", one.kind, err)
				}
			}
			requireReadable := func(when string, want bool) {
				t.Helper()
				for _, viewer := range []model.Viewer{{Person: "bob", Open: true, AnyPrivate: true, Sees: []string{"PUB"}}, {Person: "bob", Open: true}} {
					who := model.BrowserActor("bob")
					who.Viewer = &viewer
					if got, err := ShortCardSourcesReadable(ctx, tx, who, run); err != nil || got != want {
						t.Errorf("%s the delete of the %s its model was given, the run is readable %t to the viewer %+v, error %v, want %t",
							when, one.kind, got, viewer, err, want)
					}
				}
			}
			requireReadable("before", true)
			deleted := time.Now()
			markPrefixPost(t, tx, one.table, one.id, nil, &deleted)
			requireReadable("after", false)
		})
	}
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
	if readable, err := ShortCardSourcesReadable(readCtx, requests.Pool, unresolved, run); readable || !errors.Is(err, store.ErrNoViewer) {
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
	if got, err := interactionFrames(readCtx, requests.Pool, who, run); err != nil || !reflect.DeepEqual(got, []model.GraphFrame(nil)) {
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

// TestClaimantSourcesKeepPublicReplayAndRequireTheirProjectsInPrivate: the source identities protect the answer
// without appearing among its item frames. An unplaced claimant cannot authorize a private replay.
func TestClaimantSourcesKeepPublicReplayAndRequireTheirProjectsInPrivate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `insert into agent_sessions (id, project_key, placed_by_broker) values
		('known-public', 'PUB', true), ('known-hidden', 'PRIV', true), ('unplaced-claimant', null, true)`); err != nil {
		t.Fatal(err)
	}
	for _, source := range []struct {
		name, kind, id    string
		outsider, insider bool
	}{
		{"public session", "session", "known-public", true, true},
		{"hidden session", "session", "known-hidden", false, true},
		{"unplaced session", "session", "unplaced-claimant", false, false},
		{"unknown session", "session", "unknown-claimant", false, false},
		{"public project", "project", "PUB", true, true},
		{"hidden project", "project", "PRIV", false, true},
		{"unknown project", "project", "UNKNOWN", false, false},
	} {
		t.Run(source.name, func(t *testing.T) {
			run := seedReplayRun(t, ctx, tx, accessInsider)
			if _, err := tx.Exec(ctx, `insert into going_request_sources (request_id, kind, item_id) values ($1, $2, $3)`,
				run, source.kind, source.id); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `insert into going_events (request_id, sequence, name, data) values
				($1, 1, 'text', '{"text":"saved replay source data"}'), ($1, 2, 'end', '{"words":4,"items":0}')`, run); err != nil {
				t.Fatal(err)
			}
			if written, err := graphstore.WriteRun(ctx, tx, run); err != nil || !written.Held {
				t.Fatalf("write the saved run's interaction and frame tuples: %+v, error %v", written, err)
			}
			frames := []model.GraphFrame{
				{Sequence: 1, Name: "text", Data: map[string]any{"text": "saved replay source data"}},
				{Sequence: 2, Name: "end", Data: map[string]any{"words": json.Number("4"), "items": json.Number("0")}},
			}
			for _, reader := range []struct {
				name   string
				viewer model.Viewer
				want   bool
			}{
				{"public deployment", model.Viewer{Person: "alice", Open: true}, true},
				{"server", *model.ServerViewer, true},
				{"outsider", model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"PUB"}}, source.outsider},
				{"insider", model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"PUB", "PRIV"}}, source.insider},
				{"limited outsider", model.Viewer{Person: "alice", Restricted: true, AnyPrivate: true, Sees: []string{"PUB"}}, source.outsider},
			} {
				who := model.BrowserActor("alice")
				who.Viewer = &reader.viewer
				if got, err := ShortCardSourcesReadable(ctx, tx, who, run); err != nil || got != reader.want {
					t.Errorf("%s replays %s: %t, %v, want %t", reader.name, source.name, got, err, reader.want)
				}
			}
			public := model.BrowserActor("alice")
			public.Viewer = &model.Viewer{Person: "alice", Open: true}
			if got, err := interactionFrames(ctx, tx, public, run); err != nil || !reflect.DeepEqual(got, frames) {
				t.Errorf("public frames are %+v, %v, want unchanged %+v with no claimant source item", got, err, frames)
			}
		})
	}
}
