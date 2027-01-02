//go:build testhooks

package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	reviewsLeave = "20990101000000_reviews_leave"
	countsLeave  = "20990102000000_counts_leave"
)

func leavingBy(migrations map[string]string) RowSecurityList {
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	for name, migration := range migrations {
		table := classes[name]
		table.Leaving = migration
		classes[name] = table
	}
	return classes
}

func TestALaterMigrationLeavesOutTheTablesOfAnEarlierOne(t *testing.T) {
	t.Parallel()
	render := func(classes RowSecurityList, migration string) string {
		t.Helper()
		left := contentLeftThrough(classes, migration)
		sql, err := left.propagateSQL("artifacts", activePropagationTables(left))
		if err != nil {
			t.Fatal(err)
		}
		return sql
	}
	both := leavingBy(map[string]string{"artifact_reviews": reviewsLeave, "artifact_version_counts": countsLeave})
	first, second := render(both, reviewsLeave), render(both, countsLeave)
	for _, file := range []struct {
		name, sql       string
		reviews, counts bool
	}{{"the first", first, false, true}, {"the second", second, false, false}} {
		reviews := strings.Contains(file.sql, "update public.artifact_reviews t set")
		counts := strings.Contains(file.sql, "update public.artifact_version_counts t set")
		if reviews != file.reviews || counts != file.counts {
			t.Errorf("%s migration passes the keys of a document on to its reviews: %t, and to its count: %t, want %t and %t", file.name, reviews, counts, file.reviews, file.counts)
		}
	}
	if render(leavingBy(map[string]string{"artifact_reviews": reviewsLeave}), reviewsLeave) != first {
		t.Error("the later migration changes the text of the earlier one")
	}
	if render(leavingBy(map[string]string{"artifact_version_counts": countsLeave}), countsLeave) == second {
		t.Error("the later migration has one text with the earlier one and without it, so no test fails where it puts the table of the earlier one back")
	}
}

const (
	leavingQuestion = "98000000-0000-4000-8000-000000000001"
	leavingRequest  = "98000000-0000-4000-8000-000000000002"
	leavingDocument = "98000000-0000-4000-8000-000000000003"
	leavingComment  = "98000000-0000-4000-8000-000000000004"
	leavingMessage  = "98000000-0000-4000-8000-000000000005"
)

var outOfTheFill = []string{"ask_followers", "going_events"}

// seedLeavingRows stores, all in the project ALPHA, a question that one session follows and one person snoozes, and a
// request whose short answer names a document, a comment, a message and the question.
func seedLeavingRows(t *testing.T, database *Store) {
	t.Helper()
	facts.LoadHandWrittenRows(t, database.Pool)
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
		plant(t, database, "issues", map[string]any{"key": project + "-1", "project_key": project, "number": 1})
	}
	const carol = `{"kind":"user","id":"carol"}`
	changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1, 'ALPHA', 'plan', 'Plan', 'doc', $2)`, leavingDocument, carol)
	changeRow(t, database, `insert into comments (id, issue_key, author, body) values ($1, 'ALPHA-1', $2, 'A comment.')`, leavingComment, carol)
	changeRow(t, database, `insert into messages (id, issue_key, author, body) values ($1, 'ALPHA-1', $2, 'A message.')`, leavingMessage, carol)
	changeRow(t, database, `insert into asks (id, issue_key, author, question) values ($1, 'ALPHA-1', $2, 'Which project?')`, leavingQuestion, carol)
	facts.FollowAsk(t, database.Pool, leavingQuestion, "s1")
	changeRow(t, database, `insert into user_ask_snooze (login, ask_id, snoozed_until) values ('carol', $1, now())`, leavingQuestion)
	facts.Exec(t, database.Pool, `insert into going_requests (id, author, project, words, ends_at)
		values ($1, $2, 'ALPHA', 'what is late?', now() + interval '1 hour')`, leavingRequest, carol)
	for kind, id := range map[string]string{"document": leavingDocument, "comment": leavingComment, "message": leavingMessage, "ask": leavingQuestion} {
		changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, $2, $3)`, leavingRequest, kind, id)
		changeRow(t, database, `insert into going_events (request_id, sequence, name, data)
			select $1, 1 + count(*), 'item', jsonb_build_object('kind', $2::text, 'id', $3::text) from going_events`, leavingRequest, kind, id)
	}
	wantLeavingProjects(t, database, "at first", map[string]string{"ask_followers": "ALPHA", "user_ask_snooze": "ALPHA", "going_events": "ALPHA", "going_request_sources": "ALPHA"})
}

func wantLeavingProjects(t *testing.T, database *Store, when string, want map[string]string) {
	t.Helper()
	held := map[string]string{}
	for table := range want {
		var projects string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(distinct coalesce(project_key, 'none'), ' '), 'no row') from `+table).Scan(&projects); err != nil {
			t.Fatalf("read the projects of %s: %v", table, err)
		}
		held[table] = projects
	}
	if !maps.Equal(held, want) {
		t.Errorf("%s the rows hold the projects %v, want %v", when, held, want)
	}
}

func TestTheKeyFillHasNoStepForATableThatLeaves(t *testing.T) {
	t.Parallel()
	filled := map[string]bool{}
	for _, fill := range rowSecurityKeyFills() {
		filled[fill.table] = true
	}
	for _, table := range outOfTheFill {
		if filled[table] {
			t.Errorf("the key fill has a step for %s, which a later release drops", table)
		}
	}
	for _, table := range []string{"user_ask_snooze", "going_request_sources"} {
		if !filled[table] {
			t.Errorf("control: the key fill has no step for %s, which stays", table)
		}
	}
}

func TestNoPropagationWritesATableThatLeaves(t *testing.T) {
	t.Parallel()
	written := map[string]bool{}
	installed := activePropagationTables(RowSecurityClasses)
	for _, parent := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		for _, step := range RowSecurityClasses.propagationSteps(parent, installed) {
			written[step.table] = true
			if slices.Contains(outOfTheFill, step.table) {
				t.Errorf("a change of %s writes %s, which a later release drops", parent, step.table)
			}
		}
	}
	for _, table := range []string{"user_ask_snooze", "going_request_sources"} {
		if !written[table] {
			t.Errorf("control: no change writes the keys of %s, which stays", table)
		}
	}
}
