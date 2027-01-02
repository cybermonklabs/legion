//go:build testhooks

package writes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keepTheirNotification are the channels whose message carries data, and those that close an access at once.
var keepTheirNotification = []string{
	"dispatch_access_changed", "dispatch_block_index_owed", "dispatch_delivery_settled", "dispatch_event_commits",
	"dispatch_session_access_changed", "dispatch_workflow_runs",
}

// notifyUntilEachServerWakesOnEvents are the channels whose loop waits for nothing else in legion-envoy-v102.6. That
// release serves beside this one during a deploy.
var notifyUntilEachServerWakesOnEvents = []string{"dispatch_backlink_marks", "dispatch_check_states_owed", "dispatch_edit_notices"}

const noticesEnd = "commit_notifications_end"

type commitNotices struct {
	conn     *pgx.Conn
	database *store.Store
}

// listenToTheDatabase listens on each channel that a function of the database names.
func listenToTheDatabase(t *testing.T, database *store.Store) commitNotices {
	t.Helper()
	ctx := testwait.Context(t)
	rows, err := database.Pool.Query(ctx, `
		select distinct named[1] from pg_proc p cross join lateral regexp_matches(p.prosrc, 'pg_notify\s*\(\s*''([a-z_]+)''', 'g') named
		where p.pronamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatalf("read the channels that the database's functions name: %v", err)
	}
	channels, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the channels that the database's functions name: %v", err)
	}
	conn, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open the listener's connection: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	for _, channel := range append(channels, noticesEnd) {
		if _, err := conn.Exec(ctx, "listen "+pgx.Identifier{channel}.Sanitize()); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	return commitNotices{conn, database}
}

// heard is the channels that the commits since the last call notified, in order.
func (n commitNotices) heard(t *testing.T) []string {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := n.database.Pool.Exec(ctx, `select pg_notify($1, '')`, noticesEnd); err != nil {
		t.Fatalf("notify behind every other commit: %v", err)
	}
	var channels []string
	for {
		notice, err := n.conn.WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("wait for the notification behind every other commit: %v", err)
		}
		if notice.Channel == noticesEnd {
			return channels
		}
		channels = append(channels, notice.Channel)
	}
}

// Each write leaves its work in the tables that its loops read, and its commit notifies none of these loops: a commit
// that notifies holds one lock of the whole PostgreSQL instance until its WAL is flushed.
//
// Fault: a trigger of the write notifies the channel of such a loop. In the tree before 20270102071500 the title
// notifies dispatch_upkeep, the comment dispatch_delivery_intents, and the result dispatch_merge_window.
func TestAnOrdinaryWriteNotifiesNoLoopThatItsEventWakes(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "QUIET", "Quiet writes", "The spec.\n")
	const check = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe server takes the write.\n:::\n"
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", check)
	ask := apitest.CreateIssueAsk(t, handler, issue.Key, "Which way?")
	apitest.SeedExec(t, database, "the switch of search to its upkeep",
		`update search_upkeep_state set marking = true, activated_at = now(), ages_filled_at = now() where id`)
	apitest.SeedExec(t, database, "a repository of the merge window",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ('acme/quiet', 'main', 'base', '{}', now())`)
	queued := func(table string) (rows int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from `+pgx.Identifier{table}.Sanitize()).Scan(&rows); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
		return rows
	}
	took := func(what string, response *httptest.ResponseRecorder, status int) {
		t.Helper()
		if response.Code != status {
			t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
		}
	}
	patch := func(what string, body map[string]any) {
		t.Helper()
		took(what, apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, body, "alice"), http.StatusOK)
	}
	notices := listenToTheDatabase(t, database)

	for _, write := range []struct {
		name  string
		owes  []string
		write func(what string)
	}{
		{"a comment that mentions a session and links a question", []string{"delivery_intents", "backlink_pending", "backlink_marks"}, func(string) {
			apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "See [the question](dispatch://" + issue.Key + "/ask/" + ask + ").", "mentions": []map[string]any{{"target": "session:s1"}},
			}))
		}},
		{"a message", []string{"backlink_pending"}, func(string) {
			apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Who owns this?"}, "alice")
		}},
		{"a question", []string{"backlink_marks", "backlink_pending"}, func(string) { apitest.CreateIssueAsk(t, handler, issue.Key, "Which other way?") }},
		{"its answer", nil, func(what string) {
			took(what, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"selected": []string{"Yes"}}, "alice"), http.StatusOK)
		}},
		{"a title", []string{"search_upkeep_marks"}, func(what string) { patch(what, map[string]any{"title": "Quieter writes"}) }},
		{"a status", nil, func(what string) { patch(what, map[string]any{"status": "in_progress"}) }},
		{"a version that a person names", []string{"document_edit_notices", "search_upkeep_marks"}, func(what string) {
			if _, err := apitest.ReplaceDocumentText(database, deps.Docs, issue.PrimaryArtifactID, "A revised spec.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("%s: revise the document: %v", what, err)
			}
			took(what, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/versions", map[string]string{"summary": "revised"}, "alice"), http.StatusCreated)
		}},
		{"a version of the Verification document", []string{"search_upkeep_marks"}, func(string) {
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", check+"\nA note.\n")
		}},
		{"a check's result", []string{"check_states_owed", "merge_window_dispatch_changes", "search_upkeep_marks"}, func(what string) {
			took(what, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results",
				apitest.ResultBody("dispatch://"+issue.Key+"/artifact/verification-md#b-k1", "pass", apitest.HeadCommit, nil), "alice"), http.StatusCreated)
		}},
	} {
		before := map[string]int{}
		for _, table := range write.owes {
			before[table] = queued(table)
		}
		notices.heard(t)
		write.write(write.name)
		heard := notices.heard(t)
		for _, table := range write.owes {
			if queued(table) <= before[table] {
				t.Errorf("%s left no row in %s, so this test does not show that the row goes without a notification", write.name, table)
			}
		}
		for _, channel := range heard {
			if !slices.Contains(keepTheirNotification, channel) && !slices.Contains(notifyUntilEachServerWakesOnEvents, channel) {
				t.Errorf("%s notified %s, and its commit took the notification lock of the whole instance", write.name, channel)
			}
		}
	}
}

// A row with no event of its own commit has nothing else that wakes its loop, so its write still notifies: an event of an
// earlier commit wakes nobody again. An older server writes such rows too.
//
// Fault: a trigger of 20270102071501 or 20270102071502 that notifies for no row. An answer is stored with no attempt, so its
// first Retry is attempt 1 under an old event: a trigger that is silent for each attempt 1 leaves it unannounced.
func TestAWriteWithNoEventStillNotifiesItsLoop(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "ALONE", "Writes alone", "The spec.\n")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Please look.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	notices := listenToTheDatabase(t, database)
	const (
		change = `insert into merge_window_dispatch_changes (issue, kind, source_id, changed_at) values ($1, `
		intent = `insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason, delivery, connected_only, dedupe_id)
			select post_kind, post_id, target, `
	)
	for _, row := range []struct {
		name, statement, argument, channel string
		notifies                           bool
	}{
		{"a result's change", change + `'result', '17', now())`, issue.Key, "dispatch_merge_window", false},
		{"a design gate's change", change + `'design_gate', '17', now())`, issue.Key, "dispatch_merge_window", true},
		{"a change of an issue's role holders", change + `'result', 'issue-role-holders', now())`, issue.Key, "dispatch_merge_window", true},
		{"a result's change beside a design gate's", change + `'result', '18', now()), ($1, 'design_gate', '18', now())`, issue.Key, "dispatch_merge_window", true},
		{"a first try in the commit of its event", `with event as (
				insert into events (issue_key, seq, type, actor, payload, notify)
				select issue_key, max(seq) + 1, 'decision.kept', '{"kind":"system","id":"test"}'::jsonb, '{}'::jsonb, false from events
				where 'issue:' || issue_key = (select event_owner from delivery_intents where post_id = $1) group by issue_key
				returning id, seq) ` + intent + `1, event.id, event_owner, event.seq, 'session:s4', reason, delivery, connected_only, dedupe_id || '/s4'
			from event, (select post_kind, post_id, 'session:s4' as target, event_owner, reason, delivery, connected_only, dedupe_id
				from delivery_intents where post_id = $1) first`, comment.ID, "dispatch_delivery_intents", false},
		{"the first Retry of an answer", intent + `1, event_id, event_owner, event_seq, 'session:s2', reason, delivery, connected_only, dedupe_id || '/s2'
			from (select post_kind, post_id, 'session:s2' as target, event_id, event_owner, event_seq, reason, delivery, connected_only, dedupe_id
				from delivery_intents where post_id = $1 and attempt = 1 and target = 'session:s1') first`, comment.ID, "dispatch_delivery_intents", true},
		{"a retry", intent + `2, event_id, event_owner, event_seq, addressee, reason, delivery, connected_only, dedupe_id || '/2'
			from delivery_intents where post_id = $1 and attempt = 1 and target = 'session:s1'`, comment.ID, "dispatch_delivery_intents", true},
		{"a retry that finds its row", intent + `attempt, event_id, event_owner, event_seq, addressee, reason, delivery, connected_only, dedupe_id
			from delivery_intents where post_id = $1 and attempt = 2 on conflict (post_kind, post_id, target, attempt) do nothing`, comment.ID, "dispatch_delivery_intents", true},
		{"a first try with no event", intent + `1, null, event_owner, null, 'session:s3', reason, delivery, connected_only, dedupe_id || '/s3'
			from (select post_kind, post_id, 'session:s3' as target, event_owner, reason, delivery, connected_only, dedupe_id
				from delivery_intents where post_id = $1 and attempt = 1 and target = 'session:s1') first`, comment.ID, "dispatch_delivery_intents", true},
	} {
		notices.heard(t)
		apitest.SeedExec(t, database, row.name, row.statement, row.argument)
		if heard := slices.Contains(notices.heard(t), row.channel); heard != row.notifies {
			t.Errorf("%s notified %s: %t, want %t", row.name, row.channel, heard, row.notifies)
		}
	}
}
