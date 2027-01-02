//go:build testhooks

package store

import (
	"strings"
	"testing"
)

func finishPostsAtOnce(t *testing.T, database *Store) {
	t.Helper()
	text, err := RowSecurityClasses.stampSQL("comments")
	if err != nil {
		t.Fatal(err)
	}
	const waiting = `if not exists (select from public.key_fills fill where fill.table_name = 'comments' and fill.started_at is not null) then`
	if strings.Count(text, waiting) != 1 {
		t.Fatalf("the stamp of comments asks %d times whether its fill has started, want once: %s", strings.Count(text, waiting), text)
	}
	changeRow(t, database, strings.Replace(text, waiting, `if false then`, 1))
}

// TestAPostToAnUnrecordedAgentWaitsForTheFill: a direct post takes the project of the agent that it is for, and its event
// copies the post's keys. While nobody has recorded the agent, both stay open, and the fill gives the post its keys
// before it comes to the event. The control's stamp decides both at once and for good.
func TestAPostToAnUnrecordedAgentWaitsForTheFill(t *testing.T) {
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
			seedContentProjects(t, database)
			fillClock(t, database)
			if !stamp.waits {
				finishPostsAtOnce(t, database)
			}
			changeRow(t, database, `delete from key_fills`)
			posts := map[string]string{"an agent placed later": "9f000000-0000-4000-8000-000000000031", "an agent of no project": "9f000000-0000-4000-8000-000000000032"}
			for agent, id := range posts {
				changeRow(t, database, `insert into comments (id, direct_session_id, author, body) values ($1, $2, '{"kind":"user","id":"carol"}', 'a word to an agent')`, id, agent)
				changeRow(t, database, `insert into events (type, actor, payload, notify, seq) values ('comment.created', '{"kind":"user","id":"carol"}', jsonb_build_object('id', $1::text), false, 1)`, id)
			}
			require := func(when, agent, want string) {
				t.Helper()
				var post, event string
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(m.project_key, '-') || ' ' || coalesce(m.owner, '-'), coalesce(e.subject_project, '-') || ' ' || coalesce(e.owner, '-')
					from comments m join events e on e.type = 'comment.created' and e.payload ->> 'id' = m.id::text where m.id = $1`, posts[agent]).Scan(&post, &event); err != nil || post != want || event != want {
					t.Errorf("%s the post to %s holds %q and its event %q (%v), want %q on both", when, agent, post, event, err, want)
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
			if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
				t.Errorf("KeyFillsDone answers %t (%v), want true: neither a post nor an event is left without its keys", done, err)
			}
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
			seedContentProjects(t, database)
			fillClock(t, database)
			if !stamp.waits {
				finishPostsAtOnce(t, database)
			}
			send := func(id, session string) string {
				t.Helper()
				changeRow(t, database, `insert into comments (id, direct_session_id, author, body)
					values ($1, 's-reader', jsonb_build_object('kind', 'session', 'id', $2::text), 'a direct post')`, id, session)
				return id
			}
			require := func(when, id, want string) {
				t.Helper()
				var keys string
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(project_key, '-') || ' ' || coalesce(owner, '-') from comments where id = $1`, id).Scan(&keys); err != nil || keys != want {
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
			if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
				t.Errorf("KeyFillsDone answers %t (%v), want true: no entry is left without its keys", done, err)
			}
		})
	}
}
