package store

import (
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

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

func TestCopyKeysLeavesATableThatLeavesAsItIs(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedLeavingRows(t, database)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx,
			`update asks set issue_key = 'BETA-1', project_key = 'BETA'`,
			`update going_requests set project = 'BETA', project_key = 'BETA'`)
	}); err != nil {
		t.Fatal(err)
	}
	for parent, id := range map[string]string{"asks": leavingQuestion, "going_requests": leavingRequest} {
		if err := CopyKeys(t.Context(), database.Pool, parent, map[string]string{"id": id}); err != nil {
			t.Fatalf("copy the keys of %s: %v", parent, err)
		}
	}
	wantLeavingProjects(t, database, "after CopyKeys", map[string]string{"ask_followers": "ALPHA", "user_ask_snooze": "BETA", "going_events": "ALPHA", "going_request_sources": "BETA"})
}
