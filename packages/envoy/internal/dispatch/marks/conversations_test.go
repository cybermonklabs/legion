package marks

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var (
	posted = time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)
	sooner = posted.Add(time.Hour)
	later  = sooner.Add(time.Hour)
)

type conversationWrite func(tx pgx.Tx, root string) (string, error)

func stamp(at *time.Time) *string {
	if at == nil {
		return nil
	}
	return new(at.Format(time.RFC3339Nano))
}

func dismissConversation(t *testing.T, through *time.Time, uncovered ...string) conversationWrite {
	return func(tx pgx.Tx, root string) (string, error) {
		dismissed, err := DismissConversations(t.Context(), tx, "bob", stamp(through), []string{root}, slices.Repeat([]string{root}, len(uncovered)), uncovered)
		if err != nil || len(dismissed) == 0 {
			return "nothing", err
		}
		return strings.ReplaceAll(fmt.Sprintf("dismissed %s", dismissed), root, "root"), nil
	}
}

func restoreConversation(t *testing.T, through *time.Time) conversationWrite {
	return func(tx pgx.Tx, root string) (string, error) {
		restored, err := RestoreConversations(t.Context(), tx, "bob", stamp(through), []string{root})
		if err != nil || len(restored) == 0 {
			return "nothing", err
		}
		return strings.ReplaceAll(fmt.Sprintf("restored %s", restored), root, "root"), nil
	}
}

func readConversation(t *testing.T, at time.Time, unread ...string) conversationWrite {
	return func(tx pgx.Tx, root string) (string, error) {
		rows, err := tx.Query(t.Context(), ReadConversationsSQL(`select $2::uuid as root_id, 's1'::text as session_id, $3::timestamptz as at, $4::uuid[] as passed_unread_replies`), "bob", root, at, unread)
		if err != nil {
			return "", err
		}
		moved, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			var conversation, session string
			err := row.Scan(&conversation, &session)
			return strings.ReplaceAll("read "+conversation+" of "+session, root, "root"), err
		})
		if err != nil || len(moved) == 0 {
			return "nothing", err
		}
		return strings.Join(moved, ", "), nil
	}
}

func TestMarksOnAConversation(t *testing.T) {
	database := storetest.Open(t)
	future := time.Now().AddDate(1, 0, 0)
	const (
		first  = "00000000-0000-4000-8000-000000000001"
		second = "00000000-0000-4000-8000-000000000002"
		third  = "00000000-0000-4000-8000-000000000003"
	)
	const held = `select format('%s %s %s, project %s, issue %s, document %s, reply %s, last %s, unread %s', kind, login, agent_session_id,
		project_key, issue_key, artifact_id, replied_at, last_reply_id, unread), read_through, dismissed_at, array_to_string(uncovered, ' '),
		array_to_string(passed_unread_replies, ' ') from user_threads where thread_id = $1 order by login`
	const conversationOf = `comment %[1]s s1, project , issue , document , reply , last , unread f`

	for _, marked := range []struct {
		name    string
		writes  []conversationWrite
		answers []string
		want    string
	}{
		{"a dismissal", []conversationWrite{dismissConversation(t, &sooner)}, []string{"dismissed [root]"}, "read at the post, dismissed sooner"},
		{"the same dismissal again", []conversationWrite{dismissConversation(t, &sooner), dismissConversation(t, &sooner)},
			[]string{"dismissed [root]", "dismissed [root]"}, "read at the post, dismissed sooner"},
		{"a later dismissal", []conversationWrite{dismissConversation(t, &sooner), dismissConversation(t, &later)},
			[]string{"dismissed [root]", "dismissed [root]"}, "read at the post, dismissed later"},
		{"an earlier dismissal", []conversationWrite{dismissConversation(t, &later), dismissConversation(t, &sooner)},
			[]string{"dismissed [root]", "dismissed [root]"}, "read at the post, dismissed later"},
		{"a dismissal that leaves replies out", []conversationWrite{dismissConversation(t, &sooner, first, second)},
			[]string{"dismissed [root]"}, "read at the post, dismissed sooner, without first second"},
		{"a later dismissal that leaves another reply out", []conversationWrite{dismissConversation(t, &sooner, first, second), dismissConversation(t, &later, second, third)},
			[]string{"dismissed [root]", "dismissed [root]"}, "read at the post, dismissed later, without second"},
		{"a later dismissal that leaves out what the one before covers", []conversationWrite{dismissConversation(t, &sooner, first), dismissConversation(t, &later, second)},
			[]string{"dismissed [root]", "dismissed [root]"}, "read at the post, dismissed later"},
		{"a dismissal beside one of every reply", []conversationWrite{dismissConversation(t, &sooner), dismissConversation(t, &later, second)},
			[]string{"dismissed [root]", "dismissed [root]"}, "read at the post, dismissed later"},
		{"a restore of one that leaves a reply out", []conversationWrite{dismissConversation(t, &sooner, first), restoreConversation(t, nil)},
			[]string{"dismissed [root]", "restored [root]"}, "read at the post, dismissed never"},
		{"a dismissal after that restore", []conversationWrite{dismissConversation(t, &sooner, first), restoreConversation(t, nil), dismissConversation(t, &later, second)},
			[]string{"dismissed [root]", "restored [root]", "dismissed [root]"}, "read at the post, dismissed later, without second"},
		{"a dismissal in the future", []conversationWrite{dismissConversation(t, &future)}, []string{"dismissed [root]"}, "read at the post, dismissed at write 1"},
		{"a dismissal without a time", []conversationWrite{dismissConversation(t, nil)}, []string{"dismissed [root]"}, "read at the post, dismissed at write 1"},
		{"a restore", []conversationWrite{dismissConversation(t, &sooner), restoreConversation(t, nil)},
			[]string{"dismissed [root]", "restored [root]"}, "read at the post, dismissed never"},
		{"a restore up to the dismissal", []conversationWrite{dismissConversation(t, &sooner), restoreConversation(t, &sooner)},
			[]string{"dismissed [root]", "restored [root]"}, "read at the post, dismissed never"},
		{"a restore up to a time before the dismissal", []conversationWrite{dismissConversation(t, &later), restoreConversation(t, &sooner)},
			[]string{"dismissed [root]", "nothing"}, "read at the post, dismissed later"},
		{"a dismissal after a restore", []conversationWrite{dismissConversation(t, &sooner), restoreConversation(t, nil), dismissConversation(t, &later)},
			[]string{"dismissed [root]", "restored [root]", "dismissed [root]"}, "read at the post, dismissed later"},
		{"a restore of a conversation without a mark", []conversationWrite{restoreConversation(t, nil)}, []string{"nothing"}, ""},
		{"a restore of one that is not dismissed", []conversationWrite{readConversation(t, sooner), restoreConversation(t, nil)},
			[]string{"read root of s1", "nothing"}, "read sooner, dismissed never"},
		{"a read", []conversationWrite{readConversation(t, sooner)}, []string{"read root of s1"}, "read sooner, dismissed never"},
		{"a later read", []conversationWrite{readConversation(t, sooner), readConversation(t, later)},
			[]string{"read root of s1", "read root of s1"}, "read later, dismissed never"},
		{"an earlier read", []conversationWrite{readConversation(t, later), readConversation(t, sooner)},
			[]string{"read root of s1", "nothing"}, "read later, dismissed never"},
		{"a dismissal, then a read", []conversationWrite{dismissConversation(t, &later), readConversation(t, sooner)},
			[]string{"dismissed [root]", "read root of s1"}, "read sooner, dismissed later"},
		{"a read, then a dismissal", []conversationWrite{readConversation(t, sooner), dismissConversation(t, &later)},
			[]string{"read root of s1", "dismissed [root]"}, "read sooner, dismissed later"},
		{"a read past two replies", []conversationWrite{readConversation(t, later, first, second)}, []string{"read root of s1"},
			"read later, dismissed never, unread first second"},
		{"the same read past two replies again", []conversationWrite{readConversation(t, later, first, second), readConversation(t, later, first, second)},
			[]string{"read root of s1", "nothing"}, "read later, dismissed never, unread first second"},
		{"a read of one of them", []conversationWrite{readConversation(t, later, first, second), readConversation(t, sooner, second)},
			[]string{"read root of s1", "read root of s1"}, "read later, dismissed never, unread second"},
		{"a read of both", []conversationWrite{readConversation(t, later, first, second), readConversation(t, later)},
			[]string{"read root of s1", "read root of s1"}, "read later, dismissed never"},
		{"a dismissal that leaves one of them out", []conversationWrite{readConversation(t, later, first, second), dismissConversation(t, &later, second, third)},
			[]string{"read root of s1", "dismissed [root]"}, "read later, dismissed later, without second third, unread second"},
		{"a dismissal of both", []conversationWrite{readConversation(t, later, first, second), dismissConversation(t, &later)},
			[]string{"read root of s1", "dismissed [root]"}, "read later, dismissed later"},
		{"a dismissal that leaves one out, then a restore", []conversationWrite{readConversation(t, later, first), dismissConversation(t, &later, first), restoreConversation(t, nil)},
			[]string{"read root of s1", "dismissed [root]", "restored [root]"}, "read later, dismissed never, unread first"},
	} {
		t.Run(marked.name, func(t *testing.T) {
			var root string
			if err := database.Pool.QueryRow(t.Context(), `insert into comments (direct_session_id, author, body, created_at)
				values ('s1', '{"kind":"user","id":"bob"}', 'A question.', $1) returning id::text`, posted).Scan(&root); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(t.Context(), `insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
				values ('carol', $1, 'comment', 's1', $2, $3)`, root, posted, sooner); err != nil {
				t.Fatal(err)
			}
			names := map[time.Time]string{posted: "at the post", sooner: "sooner", later: "later"}
			for index, write := range marked.writes {
				var answer string
				if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) (err error) {
					var at time.Time
					if err := tx.QueryRow(t.Context(), `select now()`).Scan(&at); err != nil {
						return err
					}
					names[at.UTC()] = fmt.Sprintf("at write %d", index+1)
					answer, err = write(tx, root)
					return err
				}); err != nil {
					t.Fatalf("write %d: %v", index+1, err)
				}
				if answer != marked.answers[index] {
					t.Errorf("write %d answers %q, want %q", index+1, answer, marked.answers[index])
				}
			}

			rows, err := database.Pool.Query(t.Context(), held, root)
			if err != nil {
				t.Fatal(err)
			}
			stands, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
				var said string
				var read, dismissed *time.Time
				var uncovered, unread *string
				if err := row.Scan(&said, &read, &dismissed, &uncovered, &unread); err != nil {
					return "", err
				}
				list := func(what string, replies *string) string {
					if replies == nil {
						return ""
					}
					return ", " + what + " " + strings.NewReplacer(first, "first", second, "second", third, "third").Replace(*replies)
				}
				name := func(at *time.Time) string {
					if at == nil {
						return "never"
					}
					return names[at.UTC()]
				}
				return said + ": read " + name(read) + ", dismissed " + name(dismissed) + list("without", uncovered) + list("unread", unread), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{fmt.Sprintf(conversationOf, "carol") + ": read at the post, dismissed sooner"}
			if marked.want != "" {
				want = slices.Insert(want, 0, fmt.Sprintf(conversationOf, "bob")+": "+marked.want)
			}
			if !slices.Equal(stands, want) {
				t.Errorf("user_threads holds\n%s\nwant\n%s", strings.Join(stands, "\n"), strings.Join(want, "\n"))
			}
			if apart := storetest.ConversationsApart(t, database); len(apart) != 0 {
				t.Errorf("the older tables differ from user_threads for %q", apart)
			}
		})
	}
}
