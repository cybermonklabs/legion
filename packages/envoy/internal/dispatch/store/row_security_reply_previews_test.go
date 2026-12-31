package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const answeredWords = "Is this still running?"

func appendMessageEvent(t *testing.T, database *Store, kind, message, answered, preview string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(t.Context(), `insert into events (type, actor, payload, notify, seq)
		select $1::text, author, jsonb_build_object('id', id, 'body', body, 'in_reply_to', nullif($3::text, ''))
			|| case when $4::text = '' then '{}' else jsonb_build_object('reply_body', $4::text) end, false, 1
		from messages where id = $2::uuid returning id::text`, kind, message, answered, preview).Scan(&id); err != nil {
		t.Fatalf("append the %s of %s: %v", kind, message, err)
	}
	return id
}

// TestTheEventOfAReplyIsHiddenFromWhoeverMayNotReadTheAnsweredMessage: the event of a reply holds the first words of the
// message that it answers, also where the reply quotes nothing and so belongs to its own project alone. The reply holds
// none of those words, so it stays readable, and so does an event that holds none, as that of a deletion or of an edit after
// the answered message was deleted. The tables' owner appends the events, as a server does for a session that answers a
// message which it received and may not read. A text that is no id refuses no event.
func TestTheEventOfAReplyIsHiddenFromWhoeverMayNotReadTheAnsweredMessage(t *testing.T) {
	t.Parallel()
	database, request := openMessageRecipientStore(t)
	const (
		hiddenAgent  = `{"kind":"session","id":"recipient-hidden"}`
		visibleAgent = `{"kind":"session","id":"recipient-visible"}`
		carol        = `{"kind":"user","id":"carol"}`
	)
	asks := Viewer{Session: "recipient-hidden", HeldTo: "RECPRIV", Sees: []string{"RECPRIV"}}
	answers := Viewer{Session: "recipient-visible", HeldTo: "RECPUB", Sees: []string{"RECPUB"}}
	outsider := Viewer{Person: "dave", Sees: []string{"RECPUB"}}
	open := Viewer{Person: "dave", Sees: []string{"RECPUB"}, Open: true}
	insider := Viewer{Person: "dave", Sees: []string{"RECPUB", "RECPRIV"}}

	private := sendMessage(t, request, asks, hiddenAgent, "session:recipient-visible", nil)
	var quoting string
	if err := database.Pool.QueryRow(t.Context(), `insert into messages (author, target, body, in_reply_to, replies_to_quote)
		values ('{"kind":"session","id":"recipient-visible"}', 'session:recipient-visible', 'You asked: is this still running?', $1::uuid, 'still running')
		returning id::text`, private).Scan(&quoting); err != nil {
		t.Fatal(err)
	}
	owned := sendMessage(t, request, Viewer{Person: "carol", Sees: []string{"RECPUB"}}, carol, "session:recipient-unplaced", nil)
	near := sendMessage(t, request, answers, visibleAgent, "session:recipient-visible", nil)
	requireRecipientMessage(t, database, private, `{"project_key":"RECPRIV","target_project_keys":[]}`)
	requireRecipientMessage(t, database, quoting, `{"project_key":"RECPUB","target_project_keys":["RECPRIV"]}`)
	requireRecipientMessage(t, database, owned, `{"project_key":null,"owner":"person:carol","parties":["person:carol"]}`)

	for _, answered := range []struct {
		name, id string
		reads    map[string]bool
	}{
		{"a message of a private project", private, map[string]bool{"insider": true}},
		{"a message that quotes one", quoting, map[string]bool{"insider": true}},
		{"a person's message of no project", owned, map[string]bool{"party": true, "open": true}},
		{"a message of the reply's own project", near, map[string]bool{"outsider": true, "open": true, "insider": true, "party": true}},
	} {
		t.Run(answered.name, func(t *testing.T) {
			reply := sendMessage(t, request, answers, visibleAgent, "session:recipient-visible", answered.id)
			requireRecipientMessage(t, database, reply, `{"project_key":"RECPUB","target_project_keys":[],"target_owner_required":false}`)
			readers := map[string]Viewer{"outsider": outsider, "open": open, "insider": insider, "party": {Person: "carol", Sees: []string{"RECPUB"}}}
			for name, reader := range readers {
				requireRecipientReads(t, request, reader, "messages", reply, true)
				for _, kind := range []string{"message.answered", "message.created", "message.edited"} {
					shows := appendMessageEvent(t, database, kind, reply, answered.id, answeredWords)
					requireRecipientReads(t, request, reader, "events", shows, answered.reads[name])
				}
				for _, kind := range []string{"message.deleted", "message.edited"} {
					requireRecipientReads(t, request, reader, "events", appendMessageEvent(t, database, kind, reply, answered.id, ""), true)
				}
			}
		})
	}
	requireRecipientReads(t, request, insider, "events", appendMessageEvent(t, database, "message.answered", quoting, "no id", answeredWords), true)
}

// TestTheKeyFillGivesTheEventOfAnOlderReplyTheKeysOfTheAnsweredMessage: an event from before the rule has whole keys, so
// the step of events passes over it. The step before that one adds what the stamp gives a new event. It stores no event
// again whose keys keep out whoever may not read the answered message, as that of a reply within one project, and none
// without words of that message. An event whose answered message lacks a source takes the mark of a missing source.
func TestTheKeyFillGivesTheEventOfAnOlderReplyTheKeysOfTheAnsweredMessage(t *testing.T) {
	t.Parallel()
	for _, fill := range []struct {
		name string
		step bool
	}{{"the fill", true}, {"control: the fill without the step", false}} {
		t.Run(fill.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedContentProjects(t, database)
			fillClock(t, database)
			turnRowSecurityOnForTest(t, database)
			request, err := OpenRequestPool(t.Context(), database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			before, err := RowSecurityReplyPreviewsDownSQL()
			if err != nil {
				t.Fatal(err)
			}
			after, err := RowSecurityReplyPreviewsSQL()
			if err != nil {
				t.Fatal(err)
			}
			for _, statement := range []string{
				`insert into messages (id, author, target, body) values
					('9e000000-0000-4000-8000-000000000001', '{"kind":"session","id":"asker","project":"SEEDB"}', 'session:answerer', 'of a hidden project'),
					('9e000000-0000-4000-8000-000000000003', '{"kind":"user","id":"carol"}', 'person:dave', 'of two persons'),
					('9e000000-0000-4000-8000-000000000004', '{"kind":"session","id":"neighbour","project":"SEEDA"}', 'session:answerer', 'of the same project')`,
				`insert into messages (id, author, target, body, in_reply_to, replies_to_quote) values
					('9e000000-0000-4000-8000-000000000002', '{"kind":"session","id":"neighbour","project":"SEEDA"}', 'session:answerer', 'quoting a hidden project',
						'9e000000-0000-4000-8000-000000000001', 'hidden')`,
				`insert into messages (id, issue_key, author, body) values
					('9e000000-0000-4000-8000-000000000005', 'KEYCASE-1', '{"kind":"system","id":"dispatch-reviewer"}', 'Write question ` + lostItem + ` again, so that a reader understands it.')`,
				`insert into messages (id, author, target, body, in_reply_to)
					select ('9f000000-0000-4000-8000-00000000000' || n)::uuid, '{"kind":"session","id":"answerer","project":"SEEDA"}', 'session:answerer', 'an answer',
						('9e000000-0000-4000-8000-00000000000' || n)::uuid from generate_series(1, 5) n`,
			} {
				contentExec(t, database, statement)
			}
			appendEvents := func(from int) {
				t.Helper()
				contentExec(t, database, `insert into events (type, seq, actor, payload, notify)
					select kind, $1::int + row_number() over (order by reply.id, kind), reply.author, jsonb_strip_nulls(jsonb_build_object('id', reply.id, 'in_reply_to', reply.in_reply_to,
						'reply_body', case kind when 'message.deleted' then null else left(answered.body, 24) end)), false
					from messages reply join messages answered on answered.id = reply.in_reply_to, unnest(array['message.answered', 'message.deleted']) kind
					where reply.id::text like '9f%'`, from)
			}
			keys := func(from int) []string {
				t.Helper()
				return readNames(t, database.Pool, fmt.Sprintf(`select concat_ws(' ', coalesce(payload ->> 'reply_body', type) || ':', subject_project,
					coalesce(target_project_keys::text, 'unfinished'), case when target_owner_required then target_parties end)
					from events where seq > %[1]d and seq <= %[1]d + 10 order by seq`, from))
			}
			places := func() []string {
				t.Helper()
				return readNames(t, database.Pool, `select ctid::text from events where seq <= 10 and (payload ->> 'reply_body' = 'of the same project' or type = 'message.deleted') order by seq`)
			}
			own := []string{"of a hidden project: SEEDA {}", "message.deleted: SEEDA {}", "quoting a hidden project: SEEDA {}", "message.deleted: SEEDA {}",
				"of two persons: SEEDA {}", "message.deleted: SEEDA {}", "of the same project: SEEDA {}", "message.deleted: SEEDA {}",
				"Write question 6e000000-: SEEDA {}", "message.deleted: SEEDA {}"}
			changeRow(t, database, before)
			appendEvents(0)
			if held := keys(0); !slices.Equal(held, slices.Sorted(slices.Values(own))) {
				t.Fatalf("control: without the edge the events hold %q, want the keys of the replies alone: %q", held, own)
			}
			outsider := Viewer{Person: "erin", Sees: []string{"SEEDA"}}
			hidden := readNames(t, database.Pool, `select id::text from events where seq = 1`)[0]
			requireRecipientReads(t, request, outsider, "events", hidden, true)

			changeRow(t, database, after)
			changeRow(t, database, unpauseKeyFill)
			stood := places()
			steps := slices.DeleteFunc(rowSecurityKeyFills(), func(step keyFill) bool { return !fill.step && step.progress == replyPreviewsStep })
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, steps); err != nil {
				t.Fatal(err)
			}
			requireRecipientReads(t, request, outsider, "events", hidden, !fill.step)
			if held := places(); !slices.Equal(held, stood) {
				t.Errorf("the fill moves the events that need nothing from %q to %q", stood, held)
			}
			if !fill.step {
				if held := keys(0); !slices.Equal(held, slices.Sorted(slices.Values(own))) {
					t.Errorf("control: without its step the fill leaves %q, want what stood: %q", held, own)
				}
				return
			}
			want := slices.Clone(own)
			want[0], want[2], want[4], want[8] = "of a hidden project: SEEDA {SEEDB}", "quoting a hidden project: SEEDA {SEEDA,SEEDB}",
				"of two persons: SEEDA {} {person:carol,person:dave}", "Write question 6e000000-: SEEDA {!,SEEDA}"
			if held := keys(0); !slices.Equal(held, slices.Sorted(slices.Values(want))) {
				t.Errorf("the fill leaves %q, want %q", held, want)
			}
			appendEvents(10)
			want[6] = "of the same project: SEEDA {SEEDA}"
			if held := keys(10); !slices.Equal(held, slices.Sorted(slices.Values(want))) {
				t.Errorf("new events of the same replies hold %q, want %q", held, want)
			}
		})
	}
}

// TestTheStepForReplyPreviewsReadsNoTableWhole: a batch has half a second. The control takes the hint about the number of
// rows away, and the planner then starts from the events of all messages, whatever the batch holds.
func TestTheStepForReplyPreviewsReadsNoTableWhole(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	contentExec(t, database, `insert into messages (id, author, target, body)
		select ('9e000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, '{"kind":"user","id":"carol"}', 'person:dave', 'words' from generate_series(1, 2000) n`)
	contentExec(t, database, `insert into messages (id, author, target, body, in_reply_to)
		select ('9f000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, '{"kind":"user","id":"dave"}', 'person:carol', 'an answer',
			('9e000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid from generate_series(1, 2000) n`)
	contentExec(t, database, `insert into events (type, seq, actor, payload, notify)
		select 'message.answered', row_number() over (), author, jsonb_build_object('id', id, 'in_reply_to', in_reply_to, 'reply_body', 'words'), false
		from messages where in_reply_to is not null`)
	plantSilentEntries(t, database, "a busy session", 20000)
	changeRow(t, database, `analyze events, messages`)
	plan := func(statement string) string {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), `explain (costs off) `+strings.NewReplacer("$1", "'(0,0)'", "$2", "'(4,0)'").Replace(statement))
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(lines, "\n")
	}
	statement := RowSecurityClasses.replyPreviews().statement
	held := plan(statement)
	if !strings.Contains(held, "using events_message_state on events") || !strings.Contains(held, "Tid Range Scan on messages reply") || strings.Contains(held, "Seq Scan") {
		t.Errorf("the step finds the events of a reply without their index, or a reply without its place:\n%s", held)
	}
	if estimated := plan(strings.Replace(statement, plannedAsFewRows("reply"), "true", 1)); strings.Contains(estimated, "Tid Range Scan on messages reply") {
		t.Errorf("control: with the planner's own estimate the step starts from the batch's messages too:\n%s", estimated)
	}
}

// TestTheMigrationOfReplyPreviewsPausesAKeyFillThatHasBegun: its step then waits for somebody who watches it. The files are
// run alone here, since a migrated database holds what they make already.
func TestTheMigrationOfReplyPreviewsPausesAKeyFillThatHasBegun(t *testing.T) {
	t.Parallel()
	up, err := RowSecurityReplyPreviewsSQL()
	if err != nil {
		t.Fatal(err)
	}
	down, err := RowSecurityReplyPreviewsDownSQL()
	if err != nil {
		t.Fatal(err)
	}
	for _, fill := range []struct{ name, steps, want string }{
		{"a fill that has ended", `insert into key_fills (table_name, started_at, done_at) values ('messages', now(), now())`, "true"},
		{"a fill whose steps are only named", `insert into key_fills (table_name) values ('messages')`, "false"},
	} {
		t.Run(fill.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			changeRow(t, database, unpauseKeyFill)
			changeRow(t, database, fill.steps)
			changeRow(t, database, up)
			contentWant(t, database, `select paused::text from key_fill_control`, fill.want)
			if err := database.NameKeyFillSteps(t.Context()); err != nil {
				t.Fatal(err)
			}
			contentWant(t, database, `select count(*)::text from key_fills where table_name = 'messages_reply_previews'`, "1")
			changeRow(t, database, down)
			contentWant(t, database, `select count(*)::text from key_fills where table_name = 'messages_reply_previews'`, "0")
			contentWant(t, database, `select paused::text from key_fill_control`, fill.want)
		})
	}
}

// TestAKeyFillThatHasEndedCorrectsTheEventsOfRepliesOnceItGoesOn: the migration pauses such a fill, and its one new step is
// enough. The step writes the event itself, and the triggers pass the event's keys on to a question from it, so the step of
// neither table begins again.
func TestAKeyFillThatHasEndedCorrectsTheEventsOfRepliesOnceItGoesOn(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	fillClock(t, database)
	down, err := RowSecurityReplyPreviewsDownSQL()
	if err != nil {
		t.Fatal(err)
	}
	up, err := RowSecurityReplyPreviewsSQL()
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, down)
	for _, statement := range []string{
		`insert into messages (id, author, target, body) values
			('9e000000-0000-4000-8000-000000000001', '{"kind":"session","id":"asker","project":"SEEDB"}', 'session:answerer', 'of a hidden project')`,
		`insert into messages (id, author, target, body, in_reply_to) values
			('9f000000-0000-4000-8000-000000000001', '{"kind":"session","id":"answerer","project":"SEEDA"}', 'session:answerer', 'an answer', '9e000000-0000-4000-8000-000000000001')`,
		`insert into events (type, seq, actor, payload, notify)
			select 'message.answered', 1, author, jsonb_build_object('id', id, 'in_reply_to', in_reply_to, 'reply_body', 'of a hidden project'), false from messages where in_reply_to is not null`,
		`insert into word_questions (person, source, event_id, text_key, written_at, day) select 'carol', 'event', id, 'gap', now(), current_date from events where seq = 1`,
	} {
		contentExec(t, database, statement)
	}
	steps := slices.DeleteFunc(rowSecurityKeyFills(), func(step keyFill) bool { return step.progress == replyPreviewsStep })
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, steps); err != nil {
		t.Fatalf("run the whole fill of the release before: %v", err)
	}
	changeRow(t, database, unpauseKeyFill)
	const (
		keys    = `select concat_ws(' ', e.subject_project, e.target_project_keys, q.subject_project, q.target_project_keys) from events e join word_questions q on q.event_id = e.id where e.seq = 1`
		waiting = `select count(*)::text from key_fills where done_at is null`
		ended   = `select string_agg(table_name || ' ' || done_at, ', ' order by table_name) from key_fills where table_name in ('events', 'messages', 'word_questions')`
	)
	contentWant(t, database, waiting, "0")
	contentWant(t, database, keys, "SEEDA {} SEEDA {}")
	before := readNames(t, database.Pool, ended)

	changeRow(t, database, up)
	contentWant(t, database, `select paused::text from key_fill_control`, "true")
	contentWant(t, database, keys, "SEEDA {} SEEDA {}")
	changeRow(t, database, unpauseKeyFill)
	if done, err := database.KeyFillsDone(t.Context()); err != nil || done {
		t.Errorf("KeyFillsDone answers %t (%v) before the new step has run, want false", done, err)
	}
	fillRowSecurityKeys(t, database)
	contentWant(t, database, keys, "SEEDA {SEEDB} SEEDA {SEEDB}")
	if after := readNames(t, database.Pool, ended); !slices.Equal(after, before) {
		t.Errorf("the ended steps ran again: %q, want them as they ended: %q", after, before)
	}
}
