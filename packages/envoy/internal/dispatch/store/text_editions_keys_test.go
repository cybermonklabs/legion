//go:build testhooks

package store

import "testing"

// TestAnEditionThatIsCopiedBeforeItsTextHasKeysTakesThemInTheKeyFill: the copy of text_editions and the key
// fill run beside each other, so the copy can reach a text first. Its edition then has no keys, and nobody
// reads it. The fill that gives the text its keys gives them to the edition too.
func TestAnEditionThatIsCopiedBeforeItsTextHasKeysTakesThemInTheKeyFill(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, 'SEEDB', true, 'bob')`, agentOfPrivate)
	carol := map[string]any{"kind": "user", "id": "carol"}
	for _, text := range []struct {
		table, column, id string
		row               map[string]any
	}{
		{"comments", "comment_id", firstKeysOne, map[string]any{"issue_key": "KEYCASE-1", "body": "words"}},
		{"comments", "comment_id", firstKeysTwo, map[string]any{"direct_session_id": agentOfPrivate, "body": "words"}},
		{"asks", "ask_id", firstKeysOne, map[string]any{"issue_key": "KEYCASE-1", "question": "Words?", "state": "open"}},
	} {
		text.row["id"], text.row["author"] = text.id, carol
		plant(t, database, text.table, text.row)
		changeRow(t, database, `insert into text_editions (`+text.column+`, place, words_in) values ($1::uuid, 1, 'lost')`, text.id)
	}
	requireFilled(t, database, "text_editions", 0)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	requireFilled(t, database, "text_editions", 3)
	requireRowSecurityExpectedKeys(t, database, []string{"asks", "comments", "text_editions"})
	for _, id := range []string{firstKeysOne, firstKeysTwo} {
		if got, want := keysHeldIn(t, database, "text_editions", "comment_id = $1::uuid", id), keysHeldIn(t, database, "comments", "id = $1::uuid", id); got != want {
			t.Errorf("the edition of the comment %s holds %s, want the comment's %s", id, got, want)
		}
	}
}

func TestTheKeysOfTheEditionsAreAnUnfinishedStepOfTheKeyFill(t *testing.T) {
	t.Parallel()
	before := migrationBefore(t, 20270102062101)
	database := openMigratedTestStore(t, before)
	migrateAbove(t, database, before, 20270102062101)
	if open := countRowSecurityRows(t, database, "key_fills", "t.table_name = 'text_editions' and t.started_at is null and t.done_at is null"); open != 1 {
		t.Errorf("key_fills holds %d unfinished rows of text_editions, want 1", open)
	}
}
