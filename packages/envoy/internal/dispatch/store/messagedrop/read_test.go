package messagedrop_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/messagedrop"
)

func inReplica(t *testing.T, database *store.Store, work func(pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	execIn(t, tx, `set local session_replication_role = replica`)
	work(tx)
}

func execIn(t *testing.T, tx pgx.Tx, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func readAll(t *testing.T, tx pgx.Tx) (lines [][2]string) {
	t.Helper()
	for statement := range strings.SplitAfterSeq(strings.TrimSuffix(messagedrop.CompareSQL, "\n"), ";\n") {
		rows, err := tx.Query(t.Context(), statement)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (line [2]string, err error) {
			return line, row.Scan(&line[0], &line[1])
		})
		if err != nil {
			t.Fatalf("%.80s: %v", statement, err)
		}
		lines = append(lines, answer...)
	}
	if len(lines) == 0 || lines[len(lines)-1][0] != "ended" {
		t.Fatalf("the read has no last line: %v", lines)
	}
	return lines
}

func valuesOf(lines [][2]string, name string) (values []string) {
	for _, line := range lines {
		if line[0] == name {
			values = append(values, line[1])
		}
	}
	return values
}

func TestALimitedLoginGetsNoNumber(t *testing.T) {
	t.Parallel()
	for schema, open := range schemas {
		t.Run(schema, func(t *testing.T) {
			t.Parallel()
			database := open(t, "release_one_rows.sql")
			for _, login := range []string{"dispatch_app", "dispatch_open"} {
				inReplica(t, database, func(tx pgx.Tx) {
					execIn(t, tx, `set local role `+login)
					got, err := messagedrop.Compare(t.Context(), tx)
					var refused *pgconn.PgError
					if !errors.As(err, &refused) || refused.Code != pgerrcode.InvalidTextRepresentation || got.Messages != 0 || got.Differences != nil {
						t.Errorf("%s: the comparison gives %+v, %v, want only the refusal of its first statement", login, got, err)
					}
				})
			}
			inReplica(t, database, func(tx pgx.Tx) {
				execIn(t, tx, `create role reads_most nologin nosuperuser nobypassrls`, `grant usage on schema public to reads_most`,
					`grant dispatch_reader to reads_most`, `grant reads_most to current_user with set true, inherit false`, `set local role reads_most`)
				lines := readAll(t, tx)
				for _, line := range lines {
					unseen := line[0] == "differences, send request key" || line[0] == "differences, going request"
					if unseen != (line[1] == "not seen") {
						t.Errorf("the read login gets %v", line)
					}
				}
				if got := valuesOf(lines, "messages"); !slices.Equal(got, []string{"44"}) {
					t.Errorf("the read login counts %v messages, want 44", got)
				}
				if got, err := messagedrop.Compare(t.Context(), tx); err == nil || got.Messages != 0 {
					t.Errorf("for a login that does not see everything the comparison gives %+v, %v", got, err)
				}
			})
		})
	}
	guard, rest, found := strings.Cut(messagedrop.CompareSQL, "judged as (")
	if !found {
		t.Fatal("the first statement does not judge the tables")
	}
	for _, table := range regexp.MustCompile(`public\.([a-z_]+)\b[^(]`).FindAllStringSubmatch(rest, -1) {
		if !strings.Contains(guard, "('"+table[1]+"')") {
			t.Errorf("the first statement does not ask whether the login sees every row of %s", table[1])
		}
	}
}

const liveServer = `insert into server_processes (instance, commit, owner_lock_protocol) values (gen_random_uuid(), '%s', 1)`

func TestTheReadPrintsNoWords(t *testing.T) {
	t.Parallel()
	words := []string{"Zinnia", "Quagga", "wombat"}
	value := regexp.MustCompile(`^(\d+|[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|[0-9a-f]{40}|\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(\.\d+)?[+-]\d\d(:\d\d)?|yes|no|none|not seen)$`)
	for schema, open := range schemas {
		t.Run(schema, func(t *testing.T) {
			t.Parallel()
			database := open(t, "release_one_rows.sql")
			id := idOf(t, database, failedPost)
			inReplica(t, database, func(tx pgx.Tx) {
				execIn(t, tx, fmt.Sprintf(liveServer, strings.Repeat("ab", 20)), fmt.Sprintf(liveServer, ""))
				execIn(t, tx, forPost([]string{
					`update issues set title = 'Quagga'`,
					`update messages set body = 'Zinnia', author = '{"kind": "user", "id": "wombat"}', recipient_person = 'wombat' where id = $1`,
					`update comments set body = 'Zinnia, later.' where id = $1`,
					`update message_deliveries set error = 'Zinnia', requested_by = '{"kind": "user", "id": "wombat"}', error_author = requested_by where message_id = $1`,
					`update user_agent_thread_dismissed set login = 'wombat', message_id = $1`,
					`insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ($1, 'wombat', '2020-01-01')`,
					`insert into post_body_history (message_id, body, edited_by, edited_at) values ($1, 'Zinnia', '{"kind": "user", "id": "wombat"}', now())`,
					`update item_person_mentions set login = 'wombat' where message_id is not null`,
				}, id)...)
				lines := readAll(t, tx)
				for _, line := range lines {
					for _, word := range words {
						if strings.Contains(strings.Join(line[:], " "), word) {
							t.Errorf("the line %q holds a word of the post, a title or a login", line)
						}
					}
					if !value.MatchString(line[1]) && line[0] != "database" {
						t.Errorf("the value of the line %q is no number, time, id, build or word of the script", line)
					}
				}
				for _, reason := range []string{"author", "text", "facts", "attempt", "dismissal", "earlier text"} {
					if !slices.Contains(valuesOf(lines, "difference, "+reason), id) {
						t.Errorf("the post with the words is not named for %q, so its line shows nothing here", reason)
					}
				}
				if got := valuesOf(lines, "build of a live process"); !slices.Contains(got, strings.Repeat("ab", 20)) || !slices.Contains(got, "none") {
					t.Errorf("the builds of the live processes are %v", got)
				}
			})
		})
	}
}

func TestTheReadCountsTheMessageEventsStillToPublish(t *testing.T) {
	t.Parallel()
	for schema, open := range schemas {
		t.Run(schema, func(t *testing.T) {
			t.Parallel()
			database := open(t, "release_one_rows.sql")
			inReplica(t, database, func(tx pgx.Tx) {
				execIn(t, tx, `update event_delivery_state set published_at = now()`,
					`update event_delivery_state set published_at = null where id = (
						select min(id) from events where type like 'message.%' and (payload ->> 'pending') is distinct from 'true')`)
				if got := valuesOf(readAll(t, tx), "message events not published"); !slices.Equal(got, []string{"1"}) {
					t.Errorf("with one message event still to publish, the read counts %v, want 1", got)
				}
			})
		})
	}
}

func TestTheReadNamesTheNodesWithoutPeople(t *testing.T) {
	t.Parallel()
	for schema, open := range schemas {
		t.Run(schema, func(t *testing.T) {
			t.Parallel()
			database := open(t, "release_one_rows.sql")
			missing, answer, filled, refused := idOf(t, database, answeredPost), idOf(t, database, `body = 'The session''s answer.'`), idOf(t, database, waitingPost), idOf(t, database, commandPost)
			inReplica(t, database, func(tx pgx.Tx) {
				execIn(t, tx,
					`update comments set node_kind = 'comment', node_address = id::text where direct_session_id is not null`,
					`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
						select node_kind, node_address, 'comment', 'project', 'live', created_at, author, 1,
							case when id::text not in ('`+missing+`', '`+answer+`', '`+refused+`') then array['person:carol', 'session:s-moved-two'] end
						from comments where direct_session_id is not null`,
					`update comments set author = '{"kind": "user", "id": " pat smith "}' where id = '`+refused+`'`,
					`update comments set author = '{"kind": "user", "id": " pat "}' where id = '`+missing+`'`,
					`update comments set author = '{"kind": "session", "id": "s moved"}' where id = '`+answer+`'`)
				lines := readAll(t, tx)
				want := []string{missing, answer}
				slices.Sort(want)
				got := valuesOf(lines, "node without people")
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("the nodes without people are %v, want %v, and not %s, which has them", got, want, filled)
				}
				if got := valuesOf(lines, "node that refuses its people"); !slices.Equal(got, []string{refused}) {
					t.Errorf("the nodes that refuse their people are %v, want %s", got, refused)
				}
			})
		})
	}
}
