//go:build testhooks

package store

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"

	"github.com/sjawhar/envoy/internal/testwait"
)

// storeWithoutKeys writes as the release before the direct posts did, whose rows have no key but the defaults of the columns.
func storeWithoutKeys(t *testing.T, database *Store, statement string, args ...any) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		written, err := tx.Exec(t.Context(), statement, args...)
		if err == nil && written.RowsAffected() == 0 {
			return fmt.Errorf("no row")
		}
		return err
	}); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func requireDirectPostsStep(t *testing.T, database *Store, when string, done bool) {
	t.Helper()
	var ended bool
	if err := database.Pool.QueryRow(t.Context(), `select done_at is not null from key_fills where table_name = 'direct_posts'`).Scan(&ended); err != nil || ended != done {
		t.Errorf("%s the step direct_posts has ended %t (%v), want %t", when, ended, err, done)
	}
	if all, err := keyFillsLeft(t.Context(), database.Pool); err != nil || slices.ContainsFunc(all, func(left string) bool { return strings.Contains(left, "direct_posts") }) == done {
		t.Errorf("%s the key fill lacks %v (%v), want direct_posts among it %t", when, all, err, !done)
	}
}

const (
	olderBroadcast = "d3000000-0000-4000-8000-000000000001"
	olderPost      = "d3000000-0000-4000-8000-000000000002"
	olderRequest   = "d3000000-0000-4000-8000-000000000003"
)

// writeOlderDirectPosts writes a broadcast, its copy to an agent of a private project, and rows that name the two, through
// the stamps of the schema before the direct posts.
func writeOlderDirectPosts(t *testing.T, database *Store) {
	t.Helper()
	for _, row := range []struct {
		insert string
		args   []any
	}{
		{`insert into broadcasts (id, author, body, delivery) values ($1::uuid, $2, 'For all.', 'btw')`, []any{olderBroadcast, carolWrites}},
		{`insert into comments (id, author, body, direct_session_id, broadcast_id, broadcast_position) values ($1::uuid, $2, 'For all.', $3, $4::uuid, 0)`, []any{olderPost, carolWrites, agentOfPrivate, olderBroadcast}},
		{`insert into events (type, actor, payload, notify, seq) values
			('comment.created', $1, jsonb_build_object('id', $2::text), false, 1), ('comment.edited', $1, jsonb_build_object('id', $2::text), false, 2),
			('comment.accepted', $1, jsonb_build_object('comment_id', $2::text, 'attempt', 1, 'target', 'session:direct-private'), false, 3)`, []any{carolWrites, olderPost}},
		{`insert into request_keys (login, idempotency_key, request_digest, method, path, recovery) values
			('carol', 'broadcast', 'digest', 'POST', '/api/v2/broadcasts', jsonb_build_object('broadcast_id', $1::text)),
			('carol', 'post', 'digest', 'POST', '/api/v2/comments', jsonb_build_object('comment_id', $2::text))`, []any{olderBroadcast, olderPost}},
		{`insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1::uuid, 'session:direct-private', 1, 'btw', 'sent')`, []any{olderPost}},
		{`insert into delivery_intents (post_kind, post_id, target, attempt, addressee, dedupe_id, reason, delivery)
			values ('comment', $1::uuid, 'session:direct-private', 1, 'direct-private', 'older', 'direct', 'btw')`, []any{olderPost}},
		{`insert into post_body_history (comment_id, body, edited_by) values ($1::uuid, 'older words', $2)`, []any{olderPost, carolWrites}},
		{`insert into going_requests (id, author, project, words, ends_at) values ($1::uuid, $2, 'DIRPUB', 'words', now() + interval '1 hour')`, []any{olderRequest, carolWrites}},
		{`insert into going_request_posts (request_id, comment_id) values ($1::uuid, $2::uuid)`, []any{olderRequest, olderPost}},
		{`insert into going_events (request_id, sequence, name, data) values ($1::uuid, 1, 'text', '{"text":"made from the post"}')`, []any{olderRequest}},
	} {
		facts.Exec(t, database.Pool, row.insert, row.args...)
	}
}

var namesDirectPost = []struct{ name, table, where string }{
	{"the post", "comments", "id = '" + olderPost + "'"},
	{"its broadcast", "broadcasts", "id = '" + olderBroadcast + "'"},
	{"its event", "events", "type = 'comment.created' and payload ->> 'id' = '" + olderPost + "'"},
	{"the event of its edit", "events", "type = 'comment.edited' and payload ->> 'id' = '" + olderPost + "'"},
	{"the event of its taking", "events", "type = 'comment.accepted' and payload ->> 'comment_id' = '" + olderPost + "'"},
	{"its attempt", "comment_deliveries", "comment_id = '" + olderPost + "'"},
	{"its intent", "delivery_intents", "post_id = '" + olderPost + "'"},
	{"its older words", "post_body_history", "comment_id = '" + olderPost + "'"},
	{"the answer kept for the broadcast", "request_keys", "idempotency_key = 'broadcast'"},
	{"the answer kept for the post", "request_keys", "idempotency_key = 'post'"},
	{"the request's post", "going_request_posts", "request_id = '" + olderRequest + "'"},
	{"the request", "going_requests", "id = '" + olderRequest + "'"},
	{"the request's event", "going_events", "request_id = '" + olderRequest + "'"},
}

// TestTheFillRepairsTheDirectPostsFromBeforeWhereItHadEnded: the fill had ended before the release that adds its steps of
// the direct posts (requireDirectPostsRepaired).
func TestTheFillRepairsTheDirectPostsFromBeforeWhereItHadEnded(t *testing.T) {
	t.Parallel()
	requireDirectPostsRepaired(t, true, map[string][]string{
		directPostBroadcastsStep:  {"its event", "the event of its edit", "the event of its taking"},
		directPostRequestKeysStep: {"the answer kept for the broadcast", "its event", "the event of its edit", "the event of its taking"},
		directPostsStep:           {"its event", "the event of its edit", "the event of its taking"},
	})
}

// TestTheFillRepairsTheDirectPostsFromBeforeWhereItHadNotBegun: the release that adds the steps of the direct posts finds a
// fill that has not begun (requireDirectPostsRepaired).
func TestTheFillRepairsTheDirectPostsFromBeforeWhereItHadNotBegun(t *testing.T) {
	t.Parallel()
	requireDirectPostsRepaired(t, false, map[string][]string{
		directPostBroadcastsStep:  {"its broadcast", "the answer kept for the broadcast"},
		directPostRequestKeysStep: {"the answer kept for the broadcast"},
	})
}

// requireDirectPostsRepaired runs the fill over direct posts from the release before: its stamps give them no keys, and their
// broadcast looks finished without the project of the agent. ended says whether the fill had ended by then, or had not begun.
// The controls leave out one step of the direct posts, and lacks names the rows that then keep their gap: the last step waits
// for the other two.
func requireDirectPostsRepaired(t *testing.T, ended bool, lacks map[string][]string) {
	t.Helper()
	before := versionBeforeDirectPosts(t)
	prepared := openMigratedTestStore(t, before)
	changeRow(t, prepared, `insert into projects (key, name, default_assignee) values ('DIRPUB', 'direct public', 'alice'), ('DIRPRIV', 'direct private', 'alice')`)
	changeRow(t, prepared, `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, 'DIRPRIV', true)`, agentOfPrivate)
	if ended {
		changeRow(t, prepared, `insert into key_fills (table_name, started_at, done_at) select case step when 'agreements' then 'answer_agreements' else step end, now(), now() from unnest($1::text[]) step on conflict (table_name) do nothing`, stepsOfTheReleaseBefore())
	}
	changeRow(t, prepared, unpauseKeyFill)
	writeOlderDirectPosts(t, prepared)
	migrateAbove(t, prepared, before, latestVersion)
	contentWant(t, prepared, `select paused::text from key_fill_control`, strconv.FormatBool(ended))
	changeRow(t, prepared, unpauseKeyFill)
	template := prepared.Pool.Config().ConnConfig.Database
	prepared.Pool.Close()
	for _, without := range []string{"no step", directPostBroadcastsStep, directPostRequestKeysStep, directPostsStep} {
		t.Run("without "+without, func(t *testing.T) {
			t.Parallel()
			database := openTemplateCopy(t, adminDatabaseURL(t), template)
			fills := slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool { return fill.progress == without })
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills); err != nil {
				t.Fatal(err)
			}
			for _, row := range namesDirectPost {
				var held bool
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(to_jsonb(t) ->> 'subject_project', to_jsonb(t) ->> 'project_key', '') = 'DIRPRIV' or coalesce(to_jsonb(t) -> 'target_project_keys', '[]') ? 'DIRPRIV'
				from public.`+row.table+` t where `+row.where).Scan(&held); err != nil {
					t.Fatalf("read %s: %v", row.name, err)
				}
				if lacking := slices.Contains(lacks[without], row.name); held == lacking {
					t.Errorf("%s has the private project %t, want %t", row.name, held, !lacking)
				}
			}
			if without != directPostsStep {
				requireDirectPostsStep(t, database, "without "+without, without == "no step")
			}
			if without == "no step" {
				requireRowSecurityExpectedKeys(t, database, []string{"broadcasts", "comment_deliveries", "comments", "delivery_intents", "events", "going_events", "going_request_posts", "going_requests", "post_body_history", "request_keys"})
				if written := passAgain(t, database, rowSecurityKeyFills()); written != 0 {
					t.Errorf("a second pass over every step writes %d rows, want none", written)
				}
			}
		})
	}
}

// passAgain runs the steps from their beginning and answers how many rows they write. The step that places sessions counts
// those that it looks at. A step that writes a row whose keys are right finds it again in each walk and never ends, so the
// steps have a minute.
func passAgain(t *testing.T, database *Store, fills []keyFill) (written int64) {
	t.Helper()
	changeRow(t, database, `update key_fills set done_at = null, next_block = 0, stale = 0, filled = 0`)
	ctx, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	if err := database.fillKeys(ctx, discardLog, RowSecurityClasses, fills); err != nil {
		t.Fatalf("the pass does not end by itself: %v", err)
	}
	for _, fill := range fills {
		if fill.places == "" {
			written += readKeyFill(t, database, cmp.Or(fill.progress, fill.table)).filled
		}
	}
	return written
}

// TestAPostIsFilledOnceTheMessagesAreGone: a table is filled after each table that it takes keys from, so a step that names one
// that is gone would wait for it.
func TestAPostIsFilledOnceTheMessagesAreGone(t *testing.T) {
	t.Parallel()
	database, _ := openDirectPostStore(t)
	fillClock(t, database)
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		for _, source := range RowSecurityClasses.takesKeysFrom(name) {
			if slices.Contains(messageTables, source) {
				t.Errorf("the step of %s waits for %s, which is gone", name, source)
			}
		}
	}
	id := agentPost{author: carolWrites, session: agentOfPrivate, body: "Words."}.store(t, database.Pool, nil)
	changeRow(t, database, `insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1, 'session:' || $2::text, 1, 'btw', 'sent')`, id, agentOfPrivate)
	rows := map[string]string{"comments": "id = $1::uuid", "comment_deliveries": "comment_id = $1::uuid"}
	stored := map[string]string{}
	for table, where := range rows {
		if stored[table] = keysHeldIn(t, database, table, where, id); !strings.Contains(stored[table], directPrivate) {
			t.Fatalf("control: the row of %s is stored with %s, want the agent's project", table, stored[table])
		}
		storeWithoutKeys(t, database, `update `+table+` set project_key = null, owner = null, parties = null, target_project_keys = null`)
	}
	changeRow(t, database, `delete from key_fills`)
	if err := database.fillKeys(testwait.Context(t), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatalf("the fill does not end: %v", err)
	}
	if left, err := keyFillsLeft(t.Context(), database.Pool); err != nil || len(left) != 0 {
		t.Errorf("the fill lacks %q (%v), want nothing", left, err)
	}
	for table, where := range rows {
		if got := keysHeldIn(t, database, table, where, id); got != stored[table] {
			t.Errorf("after the fill the row of %s holds %s, want %s", table, got, stored[table])
		}
	}
}

// TestAPassLeavesACommentThatWaitsAsItStands: a comment on a file of a conversation has no keys while the file has none,
// and the keys that the pass works out for it have the same form. In another form, a pass would write it without end. The
// control stores such a form.
func TestAPassLeavesACommentThatWaitsAsItStands(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `insert into agent_sessions (id, person) values ('waiting', 'bob')`)
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by) values ('d6000000-0000-4000-8000-000000000001', 'waiting', 'notes', 'Notes', 'file', $1)`, carolWrites)
	changeRow(t, database, `insert into comments (artifact_id, author, body) values ('d6000000-0000-4000-8000-000000000001', $1, 'Words.')`, carolWrites)
	if waiting := countRowSecurityRows(t, database, "comments", RowSecurityClasses.unfilledRow("comments", "t")); waiting != 1 {
		t.Fatalf("%d comments wait for their keys, want the one on the file, or the pass has nothing to leave", waiting)
	}
	comments := []keyFill{{table: "comments"}}
	for _, pass := range []string{"first", "second"} {
		if written := passAgain(t, database, comments); written != 0 {
			t.Errorf("the %s pass writes %d rows, want none", pass, written)
		}
	}
	storeWithoutKeys(t, database, `update comments set parties = '{}'`)
	if written := passAgain(t, database, comments); written != 1 {
		t.Errorf("control: a pass over a comment without parties, stored in another form, writes %d rows, want 1", written)
	}
}

// TestAnOpenPassOverTheWritersHoldsNoStepOfTheDirectPosts: the release before opens the row moved_post_writers of key_fills, and
// nothing in this one ends it before the server runs.
func TestAnOpenPassOverTheWritersHoldsNoStepOfTheDirectPosts(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	requireDirectPostsStep(t, database, "after the migrations", false)
	changeRow(t, database, `insert into comments (author, body, direct_session_id) values ($1, 'Words.', 'direct-unknown')`, carolWrites)
	changeRow(t, database, `insert into key_fills (table_name) values ('moved_post_writers') on conflict (table_name) do update set done_at = null`)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	requireDirectPostsStep(t, database, "beside a direct post and an open pass", true)
}

func stepsOfTheReleaseBefore() []string {
	steps := slices.DeleteFunc(keyFillSteps(), func(step string) bool { return strings.HasPrefix(step, "direct_posts") })
	return slices.Concat(steps, stepsThatLeft(), StepsOfMessages())
}

func stepsThatLeft() []string {
	var steps []string
	for name, table := range withLeftTables(RowSecurityClasses, droppedTables) {
		if table.Leaving != "" {
			steps = append(steps, name)
		}
	}
	return steps
}

// setKeyFillSteps stores how far the steps of a key fill have come, beside the row that a server gives each step at its
// start. Of those that have begun, the walk goes on at block next.
func setKeyFillSteps(t *testing.T, database *Store, begun []string, next int, ended []string) {
	t.Helper()
	changeRow(t, database, `insert into key_fills (table_name) select unnest($1::text[]) on conflict (table_name) do nothing`, stepsOfTheReleaseBefore())
	changeRow(t, database, `insert into key_fills (table_name, started_at, next_block) select unnest($1::text[]), now(), $2::int
		on conflict (table_name) do update set started_at = now(), next_block = excluded.next_block, done_at = null`, begun, next)
	changeRow(t, database, `insert into key_fills (table_name, started_at, done_at) select unnest($1::text[]), now(), now()
		on conflict (table_name) do update set started_at = now(), done_at = now()`, ended)
}

// TestTheReleaseBeginsTheStepsOfCommentsAgainWhereOneIsUnfinished: a step passes by a direct post that is stored already, or
// that was made from a message without keys. Where neither can be, the steps that have ended stay so. The fill is paused
// wherever a step begins again.
func TestTheReleaseBeginsTheStepsOfCommentsAgainWhereOneIsUnfinished(t *testing.T) {
	t.Parallel()
	before := versionBeforeDirectPosts(t)
	whole, again := stepsOfTheReleaseBefore(), RowSecurityClasses.stepsThatBeginAgain()
	for _, state := range []struct {
		name         string
		begun, ended []string
		post         bool
		again        []string
	}{
		{name: "the fill had ended beside a direct post", ended: whole, post: true, again: again},
		{name: "the fill had ended without a direct post", ended: whole},
		{name: "the fill had ended the comments and not begun the messages", ended: []string{"artifact_versions", "artifacts", "asks", "comments"}, again: []string{"comments"}},
		{name: "the fill was under way in the comments", begun: []string{"comments"}, ended: []string{"artifact_versions", "artifacts", "asks"}, post: true, again: []string{"comments"}},
		{name: "the fill had not begun", post: true},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, before)
			setKeyFillSteps(t, database, state.begun, 1, state.ended)
			changeRow(t, database, unpauseKeyFill)
			if state.post {
				changeRow(t, database, `insert into comments (author, body, direct_session_id) values ($1, 'Words.', 'direct-unknown')`, carolWrites)
			}
			migrateAbove(t, database, before, migrationBefore(t, 20270101160000))
			if begun := readNames(t, database.Pool, `select table_name from key_fills where done_at is null and started_at is not null and next_block = 0 order by table_name`); !slices.Equal(begun, state.again) {
				t.Errorf("the steps %v begin again, want %v", begun, state.again)
			}
			contentWant(t, database, `select paused::text from key_fill_control`, strconv.FormatBool(len(state.again) != 0))
			requireDirectPostsStep(t, database, "after the migration", false)
		})
	}
}

// TestTheFillFindsTheAuthorOfAnErrorInTheMessagesEvent: an attempt from before error_author has its author in the event that
// was written about the message. The control reads the events of comments alone, and then nobody but a reader of every project
// reads an error of a public one.
func TestTheFillFindsTheAuthorOfAnErrorInTheMessagesEvent(t *testing.T) {
	t.Parallel()
	for _, own := range []bool{false, true} {
		t.Run(fmt.Sprintf("events of comments alone %t", own), func(t *testing.T) {
			t.Parallel()
			database, _ := openDirectPostStore(t)
			id := agentPost{author: carolWrites, session: agentOfPublic, body: "Words."}.store(t, database.Pool, nil)
			changeRow(t, database, `insert into events (type, actor, payload, notify, seq) values ('message.delivery', '{"kind":"session","id":"direct-public"}',
				jsonb_build_object('message_id', $1::text, 'attempt', 1, 'target', 'session:direct-public', 'state', 'failed', 'error', 'No reason.'), false, 1)`, id)
			storeWithoutKeys(t, database, `insert into comment_deliveries (comment_id, target, attempt, delivery, state, error) values ($1::uuid, 'session:direct-public', 1, 'btw', 'failed', 'No reason.')`, id)
			receipt := errorReceipts["comment_deliveries"]
			if own {
				receipt.events = []string{"comment.delivery"}
			}
			fills := []keyFill{receipt.authorsIn("comment_deliveries"), {table: "comment_deliveries"}}
			if err := database.fillKeys(context.WithoutCancel(t.Context()), discardLog, RowSecurityClasses, fills); err != nil {
				t.Fatal(err)
			}
			want := `{"error_author":{"kind":"session","id":"direct-public"},"target_project_keys":["DIRPUB"]}`
			if own {
				want = `{"error_author":null,"target_project_keys":["*"]}`
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comment_deliveries t where comment_id = $1::uuid`, id), want)
		})
	}
}

// TestTheMigrationOfDirectPostsBeginsEachStepThatNeedsIt: the file is written once, and the steps follow the registry.
func TestTheMigrationOfDirectPostsBeginsEachStepThatNeedsIt(t *testing.T) {
	t.Parallel()
	_, named, found := strings.Cut(directPostMigration(t, "direct_posts_fill"), "table_name in (")
	named, _, closed := strings.Cut(named, ")")
	if want := QuoteLiterals(RowSecurityClasses.stepsThatBeginAgain()); !found || !closed || named != want {
		t.Errorf("the file begins the steps %s again, want %s", named, want)
	}
}
