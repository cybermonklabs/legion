package textversions

import (
	"context"
	"io"
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

var rulesVersion1 = newRuleSet(1, rulesBefore(2), map[string]postBodyRead{
	kindComment: withoutHistory(postBodyReadOf("comments", "comment_id", "comment.edited")),
	kindMessage: withoutHistory(postBodyReadOf("messages", "message_id")),
})

func withoutHistory(read postBodyRead) postBodyRead {
	read.history = `
		select ''::text
		  from (select $1::text, $2::text, $3::uuid, $4::integer, $5::text[], $6::text, $7::integer) asked
		 where false`
	return read
}

func rulesBefore(version int) map[string]rule {
	rules := maps.Clone(versionRules)
	for _, eventType := range rulesAdded[version] {
		delete(rules, eventType)
	}
	return rules
}

func TestTheReReadLeavesTheRowsAFillOfThisBuildAloneWrites(t *testing.T) {
	t.Parallel()
	for _, eventType := range rulesAdded[2] {
		if _, ok := versionRules[eventType]; !ok {
			t.Fatalf("rules version 2 adds %s, which versionRules does not read", eventType)
		}
	}
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	ctx := t.Context()
	horizon := events.NewHorizon(database.Pool)
	older := testFiller(database, horizon, io.Discard)
	older.rules = &rulesVersion1
	this := testFiller(database, horizon, io.Discard)
	fill := func(f *filler, what string, want int) {
		t.Helper()
		if err := f.toHorizon(ctx); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got := readCursorRow(t, database).rules; got != want {
			t.Fatalf("after %s the cursor row holds rules version %d, want %d", what, got, want)
		}
	}

	createIssue(t, database, broker, 1, "Rotate the signing keys", "The brown fox jumps")
	retitle := textversionstest.Project + "-1"
	textversionstest.CommitEvents(t, database, broker, model.IssueUpdated.New(model.Event{IssueKey: &retitle},
		model.Actor{Kind: "user", ID: "alice"}, model.IssueEventPayload{Issue: model.Issue{Key: retitle, Title: "Rotate the signing keys, then audit"}}))
	long := longCommentBody()
	comment := writePost(t, database, broker, kindComment, long)
	correctPost(t, database, broker, kindComment, comment.id, "The rotation moved to the spec.", false)
	correctPost(t, database, broker, kindComment, comment.id, "", true)
	message := writePost(t, database, broker, kindMessage, long)
	correctPost(t, database, broker, kindMessage, message.id, "Can the rotation wait for Friday?", false)
	correctPost(t, database, broker, kindMessage, message.id, "", true)
	edited := writePost(t, database, broker, kindMessage, "The edited message's first plan.\n\n"+long)
	correctPost(t, database, broker, kindMessage, edited.id, "The edited message's second plan.\n\n"+long, false)

	fill(older, "a fill of rules version 1", 1)
	if body := createdBody(t, database, message.event); body == long {
		t.Fatal("the message's created row the fill of rules version 1 wrote holds its whole first body, so the check of the redo cannot fail")
	}
	fill(this, "a fill of this build after rules version 1's", RulesVersion)
	sweep := func(what string) {
		t.Helper()
		if _, err := SweepToEnd(ctx, database); err != nil {
			t.Fatalf("sweep %s: %v", what, err)
		}
	}
	sweep("the rows of the first two fills")

	correctPost(t, database, broker, kindMessage, edited.id, "Friday is fine.", false)
	correctPost(t, database, broker, kindMessage, edited.id, "", true)
	third := writePost(t, database, broker, kindMessage, "The third message's plan.\n\n"+long)
	correctPost(t, database, broker, kindMessage, third.id, "The third plan moved to the spec.", false)
	fill(older, "a second fill of rules version 1", 1)
	fill(this, "a second fill of this build", RulesVersion)
	got := keywordRows(t, database)
	requireMarksNameIssueRows(t, database)

	if _, err := database.Pool.Exec(ctx, `delete from search_text_versions_spec; delete from search_text_versions; delete from search_text_versions_fill`); err != nil {
		t.Fatalf("empty the keyword table: %v", err)
	}
	fill(testFiller(database, events.NewHorizon(database.Pool), io.Discard), "a fill of this build alone", RulesVersion)
	sweep("the rows of a fill of this build alone")
	want := keywordRows(t, database)
	if len(want) == 0 {
		t.Fatal("the fill of this build alone wrote no row")
	}
	wanted := make(map[string]bool, len(want))
	for _, row := range want {
		wanted[row] = true
	}
	held := make(map[string]bool, len(got))
	for _, row := range got {
		held[row] = true
		if !wanted[row] {
			t.Errorf("the table holds a row a fill of this build alone does not write:\n\t%s", row)
		}
	}
	for _, row := range want {
		if !held[row] {
			t.Errorf("the table lacks a row a fill of this build alone writes:\n\t%s", row)
		}
	}
}

func createdBody(t *testing.T, database *store.Store, event int64) string {
	t.Helper()
	var body string
	if err := database.Pool.QueryRow(t.Context(), `select body from search_text_versions where event_id = $1`, event).Scan(&body); err != nil {
		t.Fatalf("read the row of event %d: %v", event, err)
	}
	return body
}

func keywordRows(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select format('%s %s seq %s event %s issue %s project %s at %s body %s (%s bytes) from %s spec %s/%s search %s (%s bytes)',
		              kind, id, event_seq, event_id, coalesce(issue_key, '-'), project_key, started_at, md5(body), octet_length(body),
		              body_from, coalesce(spec_artifact_id::text, '-'), coalesce(spec_version::text, '-'),
		              md5(search::text), octet_length(search::text))
		  from search_text_versions
		 order by kind, id, event_seq`)
	if err != nil {
		t.Fatalf("read the keyword rows: %v", err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the keyword rows: %v", err)
	}
	return lines
}
