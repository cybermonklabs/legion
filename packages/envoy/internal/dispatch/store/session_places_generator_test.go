//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func finishMessagesAtOnce(t *testing.T, database *Store) {
	t.Helper()
	text, err := RowSecurityClasses.stampSQL("messages")
	if err != nil {
		t.Fatal(err)
	}
	const waiting = `if not exists (select from public.key_fills fill where fill.table_name = 'messages' and fill.started_at is not null) then`
	if strings.Count(text, waiting) != 1 {
		t.Fatalf("the stamp of messages asks %d times whether its fill has started, want once: %s", strings.Count(text, waiting), text)
	}
	changeRow(t, database, strings.Replace(text, waiting, `if false then`, 1))
}

// requireDoneOnceTheReleasePassRan asks a database in which a fill has run. Each message has its comment there, and a comment
// that was made before this release can lack what its message knows about the writer. Only the release pass brings that, so
// the last step waits for it, and no project can become private before.
func requireDoneOnceTheReleasePassRan(t *testing.T, database *Store) {
	t.Helper()
	requireLeft := func(when string, want ...string) {
		t.Helper()
		left, err := keyFillsLeft(t.Context(), database.Pool)
		done, doneErr := database.KeyFillsDone(t.Context())
		if err != nil || doneErr != nil || !slices.Equal(left, want) || done != (len(want) == 0) {
			t.Errorf("%s the key fill lacks %q (%v) and KeyFillsDone answers %t (%v), want it to lack %q", when, left, err, done, doneErr, want)
		}
	}
	requireLeft("before the release pass", "the key fill of "+directPostsStep+" has not ended")
	copyMovedPostWriters(t, database, 0)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	requireLeft("after the release pass and a fill")
}

// TestAMessageToAnUnrecordedAgentWaitsForTheFill: a message without an issue takes the project of the agent that it is
// for, and its event copies the message's keys. While nobody has recorded the agent, both stay open, and the fill gives
// the message its keys before it comes to the event. The control's stamp decides both at once and for good.
func TestAMessageToAnUnrecordedAgentWaitsForTheFill(t *testing.T) {
	t.Parallel()
	for _, stamp := range []struct {
		name          string
		waits         bool
		before, after string
	}{
		{"the stamp waits", true, "- -", "SEEDB -"},
		{"control: a stamp that does not wait", false, "- person:carol", "- person:carol"},
	} {
		t.Run(stamp.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			facts.LetRowsDiffer(t, database.Pool)
			seedContentProjects(t, database)
			fillClock(t, database)
			if !stamp.waits {
				finishMessagesAtOnce(t, database)
			}
			changeRow(t, database, `delete from key_fills`)
			messages := map[string]string{"an agent placed later": "9f000000-0000-4000-8000-000000000031", "an agent of no project": "9f000000-0000-4000-8000-000000000032"}
			for agent, id := range messages {
				changeRow(t, database, `insert into messages (id, target, author, body) values ($1, 'session:' || $2::text, '{"kind":"user","id":"carol"}', 'a word to an agent')`, id, agent)
				changeRow(t, database, `insert into events (type, actor, payload, notify, seq) values ('message.created', '{"kind":"user","id":"carol"}', jsonb_build_object('id', $1::text), false, 1)`, id)
			}
			require := func(when, agent, want string) {
				t.Helper()
				var message, event string
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(m.project_key, '-') || ' ' || coalesce(m.owner, '-'), coalesce(e.subject_project, '-') || ' ' || coalesce(e.owner, '-')
					from messages m join events e on e.type = 'message.created' and e.payload ->> 'id' = m.id::text where m.id = $1`, messages[agent]).Scan(&message, &event); err != nil || message != want || event != want {
					t.Errorf("%s the message to %s holds %q and its event %q (%v), want %q on both", when, agent, message, event, err, want)
				}
			}
			require("before the fill", "an agent placed later", stamp.before)
			require("before the fill", "an agent of no project", stamp.before)
			plantEntries(t, database, "an agent placed later", "SEEDB")
			plantEntries(t, database, "an agent of no project", "")

			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
				t.Fatal(err)
			}
			require("after the fill", "an agent placed later", stamp.after)
			require("after the fill", "an agent of no project", "- person:carol")
			requireDoneOnceTheReleasePassRan(t, database)
		})
	}
}

// TestAnEntryOfAnUnrecordedSessionWaitsForTheFillOfItsTable: only a session's row says its project where an entry names
// none, and before the fill nobody may have recorded the session. Once the fill of the entry's table has started, each
// session with an entry has its row, so an entry without one belongs to its session alone. The control's stamp finishes
// the entry at once, and the fill then passes by it.
func TestAnEntryOfAnUnrecordedSessionWaitsForTheFillOfItsTable(t *testing.T) {
	t.Parallel()
	for _, stamp := range []struct {
		name                       string
		waits                      bool
		before, beforeAlone, after string
	}{
		{"the stamp waits", true, "- -", "- -", "SEEDB -"},
		{"control: a stamp that does not wait", false, "- session:placed later", "- session:of no project", "- session:placed later"},
	} {
		t.Run(stamp.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			facts.LetRowsDiffer(t, database.Pool)
			seedContentProjects(t, database)
			fillClock(t, database)
			if !stamp.waits {
				finishMessagesAtOnce(t, database)
			}
			send := func(id, session string) string {
				t.Helper()
				changeRow(t, database, `insert into messages (id, target, author, body)
					values ($1, 'session:s-reader', jsonb_build_object('kind', 'session', 'id', $2::text), 'a direct message')`, id, session)
				return id
			}
			require := func(when, id, want string) {
				t.Helper()
				var keys string
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(project_key, '-') || ' ' || coalesce(owner, '-') from messages where id = $1`, id).Scan(&keys); err != nil || keys != want {
					t.Errorf("%s the entry holds %q (%v), want %q", when, keys, err, want)
				}
			}
			changeRow(t, database, `delete from key_fills`)
			placed, alone := send("9f000000-0000-4000-8000-000000000021", "placed later"), send("9f000000-0000-4000-8000-000000000022", "of no project")
			plantEntries(t, database, "placed later", "SEEDB")
			plantEntries(t, database, "of no project", "")
			require("before the fill", placed, stamp.before)
			require("before the fill", alone, stamp.beforeAlone)

			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
				t.Fatal(err)
			}
			require("after the fill", placed, stamp.after)
			require("after the fill", alone, "- session:of no project")
			require("after the start of its table's fill", send("9f000000-0000-4000-8000-000000000023", "never recorded"), "- session:never recorded")
			requireDoneOnceTheReleasePassRan(t, database)
		})
	}
}
