//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"testing"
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
	requireRecipientMessage(t, database, owned, `{"project_key":null,"owner":"person:carol","parties":["conversation:session:recipient-unplaced","person:bob","person:carol"]}`)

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
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, messageBridgeOffForTest)
	fillClock(t, database)
	turnRowSecurityOnForTest(t, database)
	request, err := OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	before, err := eventsStampSQL("", beforeReplyPreviews(RowSecurityClasses))
	if err != nil {
		t.Fatal(err)
	}
	after, err := eventsStampSQL("", RowSecurityClasses)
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
		t.Fatalf("without the edge the events hold %q, want the keys of the replies alone: %q", held, own)
	}
	outsider := Viewer{Person: "erin", Sees: []string{"SEEDA"}}
	hidden := readNames(t, database.Pool, `select id::text from events where seq = 1`)[0]
	requireRecipientReads(t, request, outsider, "events", hidden, true)

	conn := keyCountConn(t, database)
	counted := func(when string, want int64) {
		t.Helper()
		if count, err := testKeyCounter().Count(t.Context(), conn, "events"); err != nil || count.Differs != want || count.Wrong() != (want != 0) {
			t.Errorf("%s the count of the keys says %s (%v), want %d with other keys and nothing else", when, count.Found(), err, want)
		}
	}
	changeRow(t, database, after)
	counted("before the fill", 4)
	stood := places()
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	counted("after the fill", 0)
	requireRecipientReads(t, request, outsider, "events", hidden, false)
	if held := places(); !slices.Equal(held, stood) {
		t.Errorf("the fill moves the events that need nothing from %q to %q", stood, held)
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
}
