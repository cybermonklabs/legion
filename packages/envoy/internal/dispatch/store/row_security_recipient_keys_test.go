package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

var recipientKeyFamilies = []eventKeyFamily{
	{"dispatch_recipient_event_keys", "text, timestamptz, timestamptz, boolean", "event_recipients_session",
		"comment.created", eventByPerson, eventOfItem, "", []string{"session_id", "since", "through", "added_later"},
		"r.addressee = session_id", "r.addressee || '' = session_id", "addressee ="},
	{"dispatch_recipient_event_keys_among", "text, timestamptz, bigint[]", "event_recipients_key",
		"comment.created", eventByPerson, eventOfItem, "", []string{"session_id", "since", "event_ids"},
		"r.event_id = any(event_ids)", "r.event_id + 0 = any(event_ids)", "event_id ="},
}

const (
	knownAgent   = "agent-of-a-shown-project"
	hiddenAgent  = "agent-of-a-hidden-project"
	rowlessAgent = "agent-without-a-row"
)

// seedRecipients writes three events, each of which went to each of the three agents: one that the readers of SEEDA see,
// one of SEEDB, and one whose rows came an hour after its write, when it was published. It gives their labels by id.
func seedRecipients(t *testing.T, database *Store) map[int64]string {
	t.Helper()
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	contentExec(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, 'SEEDA', true, 'carol'), ($2, 'SEEDB', true, 'carol')`,
		knownAgent, hiddenAgent)
	labels := map[int64]string{}
	for _, event := range []struct{ label, columns string }{
		{"hidden", eventHidden},
		{"late", eventSeenByAll + ", published_at = created_at + interval '1 hour'"},
		{"seen", eventSeenByAll},
	} {
		id := recipientKeyFamilies[0].write(t, database, []string{"words that are " + event.label}, event.columns)[0]
		labels[id] = event.label
		contentExec(t, database, `insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
			select e.id, 'session', agent, 'route', 1, true, $2, e.created_at from events e cross join unnest($3::text[]) agent where e.id = $1`,
			id, event.label != "late", []string{knownAgent, hiddenAgent, rowlessAgent})
	}
	return labels
}

func labelsOf(t *testing.T, tx pgx.Tx, labels map[int64]string, from string) []string {
	t.Helper()
	got := []string{}
	for _, id := range readEventIDs(t, tx, from) {
		got = append(got, labels[id])
	}
	slices.Sort(got)
	return got
}

func TestTheEventsOfAnAgentAreFoundOnlyByAReaderWhoMayKnowIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	labels := seedRecipients(t, database)
	ids := make([]string, 0, len(labels))
	for id := range labels {
		ids = append(ids, fmt.Sprint(id))
	}
	every, shown, none := []string{"hidden", "late", "seen"}, []string{"late", "seen"}, []string{}
	for _, reader := range []struct {
		name                   string
		viewer                 Viewer
		asOwner                bool
		known, hidden, rowless []string
	}{
		{"a full member of the private project", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, false, every, every, every},
		{"a full member outside it", Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, false, shown, none, shown},
		{"a limited member", Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, false, shown, none, none},
		{"the hidden agent itself, whose person no longer sees its project", Viewer{Sees: []string{"SEEDA"}, Person: "dave", Session: hiddenAgent}, false, shown, shown, none},
		{"no viewer", Viewer{}, false, none, none, none},
		{"the owner's work", Viewer{}, true, every, every, every},
	} {
		t.Run(reader.name, func(t *testing.T) {
			readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
				if reader.asOwner {
					if _, err := tx.Exec(t.Context(), switchToOwnerSQL); err != nil {
						t.Fatal(err)
					}
				}
				for agent, want := range map[string][]string{knownAgent: reader.known, hiddenAgent: reader.hidden, rowlessAgent: reader.rowless} {
					for name, from := range map[string]string{
						"by time":      "public.dispatch_recipient_event_keys('" + agent + "', '-infinity', 'infinity', false) found",
						"among events": "public.dispatch_recipient_event_keys_among('" + agent + "', '-infinity', array[" + strings.Join(ids, ", ") + "]::bigint[]) found",
					} {
						if got := labelsOf(t, tx, labels, from); !slices.Equal(got, want) {
							t.Errorf("%s finds the events %v of %s %s, want %v", reader.name, got, agent, name, want)
						}
					}
				}
			})
		})
	}
}

func TestARowThatCameAfterItsEventCountsFromThePublication(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	labels := seedRecipients(t, database)
	var newest time.Time
	if err := database.Pool.QueryRow(t.Context(), `select max(created_at) from events`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	readAsTextSearcher(t, database, Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, func(tx pgx.Tx) {
		for _, read := range []struct {
			name, since, through string
			addedLater           bool
			want                 []string
		}{
			{"before the publication", "-infinity", newest.Add(30 * time.Minute).Format(time.RFC3339Nano), false, []string{"seen"}},
			{"after the publication", "-infinity", newest.Add(2 * time.Hour).Format(time.RFC3339Nano), false, []string{"late", "seen"}},
			{"at the present", "-infinity", "infinity", false, []string{"late", "seen"}},
			{"at the present, the rows that came later", "-infinity", "infinity", true, []string{"late"}},
			{"from a time after both events", newest.Add(time.Second).Format(time.RFC3339Nano), "infinity", false, []string{}},
		} {
			from := fmt.Sprintf("public.dispatch_recipient_event_keys('%s', '%s', '%s', %t) found", knownAgent, read.since, read.through, read.addedLater)
			if got := labelsOf(t, tx, labels, from); !slices.Equal(got, read.want) {
				t.Errorf("%s the function finds %v, want %v", read.name, got, read.want)
			}
		}
	})
}

// The keys of these receipts are the ones that a write gives them.
func TestAHiddenPostHasNoReceipt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	posts := map[string]string{}
	for name, issue := range map[string]string{"shown": "KEYCASE-1", "hidden": "KEYCASE-2"} {
		var post string
		if err := database.Pool.QueryRow(t.Context(), `insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"carol"}', 'A post with a receipt.') returning id::text`,
			issue).Scan(&post); err != nil {
			t.Fatal(err)
		}
		posts[name] = post
		contentExec(t, database, `insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, 9000, 'comment.delivery', '{"kind":"system","id":"relay"}', jsonb_build_object('comment_id', $2::text, 'state', 'sent'), false)`, issue, post)
	}
	for _, reader := range []struct {
		name   string
		viewer Viewer
		hidden int
	}{
		{"a member of the private project", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, 1},
		{"a full member outside it", Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, 0},
		{"a limited member outside it", Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, 0},
	} {
		readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
			for name, want := range map[string]int{"shown": 1, "hidden": reader.hidden} {
				from := "public.dispatch_delivery_receipt_event_keys(array['" + posts[name] + "'], 0, 9223372036854775807) found"
				if got := readEventIDs(t, tx, from); len(got) != want {
					t.Errorf("%s finds %d receipts of the %s post, want %d", reader.name, len(got), name, want)
				}
			}
		})
	}
}

func TestAReceiptIsFoundOnlyBetweenItsBounds(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	receipts := eventKeyFamilyOf(t, "dispatch_delivery_receipt_event_keys").write(t, database, []string{"post", "post", "post"}, eventSeenByAll)
	readAsTextSearcher(t, database, Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, func(tx pgx.Tx) {
		from := fmt.Sprintf("public.dispatch_delivery_receipt_event_keys(array['post', 'post', 'another'], %d, %d) found", receipts[0], receipts[1])
		if got := readEventIDs(t, tx, from); !slices.Equal(got, receipts[1:2]) {
			t.Errorf("after %d and up to %d the function finds %v, want the second receipt once", receipts[0], receipts[1], got)
		}
	})
}

func TestARequestMayOnlyMarkAnEventAndReadTheCatchUpCursor(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, role := range []string{RequestRole, OpenRole} {
		got := readNames(t, database.Pool, `select c.relname || '/' || held.privilege
			from pg_catalog.pg_class c cross join unnest(array['SELECT', 'INSERT', 'UPDATE', 'DELETE']) held(privilege)
			where c.oid in ('public.event_recipients'::regclass, 'public.event_recipients_written'::regclass, 'public.event_recipients_catch_up'::regclass)
				and case when held.privilege = 'DELETE' then has_table_privilege('`+role+`', c.oid, 'DELETE')
					else has_any_column_privilege('`+role+`', c.oid, held.privilege) end`)
		if want := []string{"event_recipients_catch_up/SELECT", "event_recipients_written/INSERT"}; !slices.Equal(got, want) {
			t.Errorf("%s holds the rights %v, want %v", role, got, want)
		}
	}
}

func TestRecipientKeyMigrationMatchesItsGenerator(t *testing.T) {
	up, err := RowSecurityRecipientKeySQL(RowSecurityClasses)
	if err != nil {
		t.Fatal(err)
	}
	matchContentMigration(t, "migrations/20261229031500_recipient_event_keys.up.sql", up)
	matchContentMigration(t, "migrations/20261229031500_recipient_event_keys.down.sql", RowSecurityRecipientKeyDownSQL())
}
