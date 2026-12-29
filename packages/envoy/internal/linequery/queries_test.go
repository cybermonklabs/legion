package linequery_test

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/linequery"
)

// The TestTheQueryFiles tests run each query file of packages/envoy/docs/queries over hand-made
// entries and reads, one case for each of its counting and window rules. Each case's controls run a
// copy of the file with one rule taken out or changed, and each copy must answer other than the case
// wants. The files are split between tests so that each Bazel part of them stays short.
func TestTheQueryFilesOfRecipients(t *testing.T) {
	runQueryFiles(t, []queryFile{
		{"stored_messages.sql", storedMessagesCases},
		{"recipients.sql", recipientsCases},
	})
}

func TestTheQueryFilesOfDeliveries(t *testing.T) {
	runQueryFiles(t, []queryFile{
		{"fanout_bytes.sql", fanoutBytesCases},
		{"deliveries.sql", deliveriesCases},
	})
}

func TestTheQueryFilesOfDurableAcksAndWebhooks(t *testing.T) {
	runQueryFiles(t, []queryFile{
		{"durable_acks.sql", durableAcksCases},
		{"webhooks.sql", webhooksCases},
	})
}

func TestTheQueryFilesOfSessions(t *testing.T) {
	runQueryFiles(t, []queryFile{
		{"registrations_accepted.sql", registrationsAcceptedCases},
		{"topics_per_session.sql", topicsPerSessionCases},
		{"live_sessions.sql", liveSessionsCases},
	})
}

func TestTheQueryFilesOfSessionEnds(t *testing.T) {
	runQueryFiles(t, []queryFile{
		{"empty_instance.sql", emptyInstanceCases},
		{"deregistrations.sql", deregistrationsCases},
		{"session_starts_ends.sql", sessionStartsEndsCases},
	})
}

func TestTheQueryFilesOfRoles(t *testing.T) {
	runQueryFiles(t, []queryFile{
		{"roles_held.sql", rolesHeldCases},
		{"role_sends.sql", roleSendsCases},
	})
}

func TestTheQueryFilesOfJetStreamAPIErrors(t *testing.T) {
	runQueryFiles(t, []queryFile{{"jetstream_api_errors.sql", jetstreamAPIErrorsCases}})
}

func TestTheQueryFilesOfLines(t *testing.T) {
	runQueryFiles(t, []queryFile{
		{"absent_population.sql", absentPopulationCases},
		{"line_gaps.sql", lineGapsCases},
		{"record_gaps_tails.sql", recordGapsTailsCases},
	})
}

type queryFile struct {
	name  string
	cases func() []queryCase
}

func runQueryFiles(t *testing.T, files []queryFile) {
	for _, file := range files {
		t.Run(file.name, func(t *testing.T) { runCases(t, file.name, file.cases()) })
	}
}

func storedMessagesCases() []queryCase {
	in := func(rows ...linequery.StoredMessage) linequery.Input {
		in := window()
		in.Stream = rows
		return in
	}
	return []queryCase{
		{
			name: "each family's stored messages and data bytes in the window, by each message's stored time",
			in: in(
				stored(1, "09:59:59", "notifications.agent.session-a", "agent", 10),
				stored(2, "10:00:00", "notifications.agent.session-a", "agent", 100),
				stored(3, "10:30:00", "notifications.issue.p.1", "issue", 50),
				stored(4, "10:59:59.999", "notifications.agent.session-b", "agent", 30),
				stored(5, "11:00:00", "notifications.issue.p.1", "issue", 70),
			),
			want: []string{
				`{"family":"agent","messages":2,"data_bytes":130}`,
				`{"family":"issue","messages":1,"data_bytes":50}`,
			},
			controls: []control{noWindow("s.time >= window_start AND s.time < window_end")},
		},
		{
			name: "a message the stream read holds twice counts once",
			in: in(
				stored(2, "10:00:00", "notifications.agent.session-a", "agent", 100),
				stored(2, "10:00:00", "notifications.agent.session-a", "agent", 100),
				stored(3, "10:30:00", "notifications.issue.p.1", "issue", 50),
			),
			want: []string{
				`{"family":"agent","messages":1,"data_bytes":100}`,
				`{"family":"issue","messages":1,"data_bytes":50}`,
			},
			controls: []control{{"count each row of the read", []edit{{"SELECT DISTINCT ON (s.seq)", "SELECT"}}}},
		},
	}
}

var (
	holderAdded = control{"add the holder's consumer of a forward to a role, so the forward counts twice",
		[]edit{{"WHEN is_own_subject(m.subject, m.session) AND m.seq IN", "WHEN false AND m.seq IN"}}}
	holderByFilter = control{"know the holder by its consumer's own filter, so one that a followed topic covers counts beside the role", []edit{{
		"WHEN is_own_subject(m.subject, m.session) AND m.seq IN",
		"WHEN EXISTS (SELECT 1 FROM consumers c WHERE c.name = m.name AND list_contains(c.filters, 'notifications.dispatch.agent.*.' || m.session)) AND m.seq IN",
	}}}
	linesInWindow = control{"apply the window to the lines as well, so a delivery after the window's end drops", []edit{{
		"FROM entries\n    WHERE payload->>'event' IN ('envoy.delivery', 'envoy.durable_ack')",
		"FROM entries, window_bounds\n    WHERE written_at >= window_start AND written_at < window_end AND payload->>'event' IN ('envoy.delivery', 'envoy.durable_ack')",
	}}}
	storedWindow = noWindow("s.time >= window_start AND s.time < window_end")
)

var followsDispatch = []string{"notifications.dispatch.>", "notifications.agent.session-h", "notifications.agent.*.session-h"}

func recipientsRow(family, kind string, messages, recipients int) string {
	return fmt.Sprintf(`{"part":"recipients","family":%q,"recipient_kind":%q,"messages":%d,"recipients":%d,"consumer":null,"reason":null}`,
		family, kind, messages, recipients)
}

func leftOutRow(consumer, reason string, messages int) string {
	return fmt.Sprintf(`{"part":"left_out","family":null,"recipient_kind":null,"messages":%d,"recipients":null,"consumer":%q,"reason":%q}`,
		messages, consumer, reason)
}

func recipientsCases() []queryCase {
	issue10 := stored(10, "10:10:00", "notifications.issue.p.7", "issue", 100)
	with := func(in linequery.Input, rows []linequery.StoredMessage, consumers ...linequery.Consumer) linequery.Input {
		in.Stream, in.Consumers = rows, consumers
		return in
	}
	holder := []string{"notifications.issue.p.>", "notifications.agent.session-h", "notifications.agent.*.session-h", "notifications.dispatch.agent.*.session-h",
		"notifications.github._._.merge_state.session-h.>", "notifications.envoy.brokerwake.session-h", "notifications.envoy.notice.*.session-h"}
	return []queryCase{
		{
			name: "a message's recipients are the distinct recipients of its delivery and acknowledgement lines, by kind",
			in: with(window(
				listenerA.delivery(1, "10:10:01", 10, "issue", "session", "session-a", "sent"),
				listenerA.delivery(2, "10:10:02", 10, "issue", "session", "session-a", "received"),
				listenerA.delivery(3, "10:10:03", 10, "issue", "session", "session-a", "done"),
				listenerA.delivery(4, "10:10:04", 10, "issue", "role", "reviewer", "sent"),
				dispatchA.durableAck(1, "10:10:05", "delivery-events", 10, "issue", "nak"),
				dispatchA.durableAck(2, "10:10:06", "delivery-events", 10, "issue", "ack"),
				listenerA.mark(5, "10:11:00", "roles_held", 2),
				listenerA.expired(6, "10:12:00", "session-b", 3),
			), []linequery.StoredMessage{issue10}),
			want: []string{
				recipientsRow("issue", "durable", 1, 1),
				recipientsRow("issue", "role", 1, 1),
				recipientsRow("issue", "session", 1, 1),
			},
			controls: []control{
				{"count each line, not each recipient once", []edit{
					{"SELECT DISTINCT\n        (payload->>'stream_seq')::UBIGINT AS seq,", "SELECT\n        (payload->>'stream_seq')::UBIGINT AS seq,"},
					{"    UNION\n    SELECT seq,", "    UNION ALL\n    SELECT seq,"},
				}},
				topLevel,
			},
		},
		{
			name: "the CI lanes of the copies and receipts streams name no stored message, and the notification lane does",
			in: with(window(
				dispatchA.durableAck(1, "10:10:05", "dispatch-ci", 10, "issue", "ack"),
				dispatchA.durableAck(2, "10:10:06", "dispatch-ci-receipts", 10, "issue", "ack"),
				dispatchA.durableAck(3, "10:10:07", "dispatch-ci-notifications", 10, "issue", "ack"),
			), []linequery.StoredMessage{issue10}),
			want: []string{recipientsRow("issue", "durable", 1, 1)},
			controls: []control{
				{"count the lines of every CI lane", []edit{{"AND payload->>'durable' IN ('dispatch-ci', 'dispatch-ci-receipts')", "AND false"}}},
			},
		},
		{
			name: "a consumer whose filters match the message's subject and that has no line for it is a recipient",
			in: with(window(
				listenerA.delivery(1, "10:10:02", 10, "issue", "session", "session-a", "received"),
				dispatchA.durableAck(1, "10:10:05", "delivery-events", 10, "issue", "ack"),
			), []linequery.StoredMessage{issue10},
				consumer("10:10:30", "s-session-a", 10, []string{"notifications.issue.>"}, nil),
				consumer("10:10:30", "s-session-b", 5, []string{"notifications.issue.p.>"}, nil),
				consumer("10:10:30", "session~x1", 0, []string{"notifications.issue.*.7"},
					map[string]string{"envoy.session_id": "session-c", "envoy.logical": "session-c"}),
				consumer("10:10:30", "delivery-events~q1", 3, []string{"notifications.issue.>"},
					map[string]string{"envoy.logical": "delivery-events"}),
				consumer("10:10:30", "clickhouse-notifications", 20, nil, nil),
				consumer("10:10:30", "s-session-e", 0, []string{"notifications.agent.session-e", "notifications.agent.*.session-e"}, nil),
			),
			want: []string{
				recipientsRow("issue", "durable", 1, 2),
				recipientsRow("issue", "session", 1, 3),
			},
			controls: []control{
				{"add no consumer", []edit{{"FROM judged\n    WHERE left_out IS NULL", "FROM judged\n    WHERE false"}}},
				{"judge a consumer that has a line for the message as one with none", []edit{{"WHERE NOT EXISTS (", "WHERE true OR NOT EXISTS ("}}},
			},
		},
		{
			name: "a consumer made after the message, or listed only in another minute's read, is no recipient",
			in: with(window(
				listenerA.delivery(1, "10:10:02", 10, "issue", "session", "session-a", "received"),
			), []linequery.StoredMessage{issue10},
				consumer("10:10:30", "s-session-a", 10, []string{"notifications.issue.>"}, nil),
				func() linequery.Consumer {
					c := consumer("10:10:30", "s-session-b", 0, []string{"notifications.issue.>"}, nil)
					c.Created = at("10:10:20")
					return c
				}(),
				consumer("10:09:30", "s-session-f", 0, []string{"notifications.issue.>"}, nil),
			),
			want: []string{recipientsRow("issue", "session", 1, 1)},
			controls: []control{
				{"count a consumer made after the message", []edit{{"AND c.created <= s.time", ""}}},
				{"match each message against every read", []edit{{"ON date_trunc('minute', c.read_time) = date_trunc('minute', s.time) AND", "ON"}}},
			},
		},
		{
			name: "a durable that nothing reads is left out on a row of its own: the retention durable by its name, and one whose reads never reach the message",
			in: with(window(), []linequery.StoredMessage{
				issue10,
				stored(11, "10:20:00", "notifications.issue.p.8", "issue", 100),
			},
				consumer("10:10:30", "keep-to-max-age-g3", 0, nil, nil),
				consumer("10:10:30", "ossv-find-builder", 4, []string{"notifications.issue.>"}, nil),
				consumer("10:10:30", "clickhouse-notifications", 10, nil, nil),
				consumer("10:20:30", "keep-to-max-age-g3", 0, nil, nil),
				consumer("10:20:30", "ossv-find-builder", 4, []string{"notifications.issue.>"}, nil),
				consumer("10:20:30", "clickhouse-notifications", 10, nil, nil),
				consumer("10:40:30", "clickhouse-notifications", 30, nil, nil),
			),
			want: []string{
				leftOutRow("keep-to-max-age-g3", "retention_durable", 2),
				leftOutRow("ossv-find-builder", "never_delivered", 2),
				recipientsRow("issue", "durable", 2, 2),
			},
			controls: []control{
				{"keep the retention durable", []edit{{"WHEN m.name LIKE 'keep-to-max-age-g%' THEN 'retention_durable'", "WHEN false THEN NULL"}}},
				{"count a durable whose reads never reach the message", []edit{{"WHEN m.session IS NULL AND f.delivered < m.seq THEN 'never_delivered'", "WHEN false THEN NULL"}}},
			},
		},
		{
			name: "the sender's own consumer, which delivers its message on a topic it follows, is among the recipients",
			in: with(window(
				listenerA.delivery(1, "10:30:01", 12, "issue", "session", "session-a", "sent"),
				listenerA.delivery(2, "10:30:02", 12, "issue", "session", "session-a", "received"),
				listenerA.delivery(3, "10:30:03", 12, "issue", "session", "session-a", "done"),
				listenerA.delivery(4, "10:30:04", 12, "issue", "session", "session-b", "received"),
			), []linequery.StoredMessage{stored(12, "10:30:00", "notifications.issue.p.9", "issue", 100)}),
			want: []string{recipientsRow("issue", "session", 1, 2)},
			controls: []control{{"leave the sender's own consumer out", []edit{{
				"GROUP BY s.family, r.recipient_kind, fm.messages",
				"WHERE r.recipient <> 'session-a'\nGROUP BY s.family, r.recipient_kind, fm.messages",
			}}}},
		},
		{
			name: "a forward to a role leaves out its holder's consumer, matched by its own agent subject, and adds any other matching consumer",
			in: with(window(
				listenerA.delivery(1, "10:40:01", 20, "agent", "role", "reviewer", "received"),
				listenerA.delivery(2, "10:41:01", 21, "agent", "role", "reviewer", "received"),
			), []linequery.StoredMessage{
				stored(20, "10:40:00", "notifications.agent.session-h", "agent", 40),
				stored(21, "10:41:00", "notifications.agent.p.session-h", "agent", 40),
			},
				consumer("10:40:30", "s-session-h", 0, holder, nil),
				consumer("10:40:30", "s-session-w", 0, []string{"notifications.agent.>"}, nil),
				consumer("10:41:30", "s-session-h", 0, holder, nil),
				consumer("10:41:30", "s-session-w", 0, []string{"notifications.agent.>"}, nil),
			),
			want: []string{
				leftOutRow("s-session-h", "role_holder", 2),
				recipientsRow("agent", "role", 2, 2),
				recipientsRow("agent", "session", 2, 2),
			},
			controls: []control{
				holderAdded,
				{"leave out every session consumer of a sequence that has a role line, so the second consumer drops",
					[]edit{{"WHEN is_own_subject(m.subject, m.session) AND m.seq IN", "WHEN m.session IS NOT NULL AND m.seq IN"}}},
			},
		},
		{
			name: "a role's message stored on one of its holder's four per-session forms leaves out the holder's consumer",
			in: with(window(
				listenerA.delivery(1, "10:42:01", 22, "dispatch", "role", "reviewer", "received"),
				listenerA.delivery(2, "10:42:01", 23, "github", "role", "reviewer", "received"),
				listenerA.delivery(3, "10:42:01", 24, "envoy_other", "role", "reviewer", "received"),
				listenerA.delivery(4, "10:42:01", 25, "envoy_other", "role", "reviewer", "received"),
			), []linequery.StoredMessage{
				stored(22, "10:42:00", "notifications.dispatch.agent.P.session-h", "dispatch", 40),
				stored(23, "10:42:00", "notifications.github._._.merge_state.session-h.o.r.7", "github", 40),
				stored(24, "10:42:00", "notifications.envoy.brokerwake.session-h", "envoy_other", 40),
				stored(25, "10:42:00", "notifications.envoy.notice.P.session-h", "envoy_other", 40),
			}, consumer("10:42:30", "s-session-h", 0, holder, nil)),
			want: []string{
				leftOutRow("s-session-h", "role_holder", 4),
				recipientsRow("dispatch", "role", 1, 1),
				recipientsRow("envoy_other", "role", 2, 2),
				recipientsRow("github", "role", 1, 1),
			},
			controls: []control{
				{"add the holder's consumer of Dispatch's form", []edit{{"    OR subject_matches(subject, 'notifications.dispatch.agent.*.' || session)\n", ""}}},
				{"add the holder's consumer of the merge-state form", []edit{{"    OR subject_matches(subject, 'notifications.github._._.merge_state.' || session || '.>')\n", ""}}},
				{"add the holder's consumer of the broker's wake", []edit{{"    OR subject_matches(subject, 'notifications.envoy.brokerwake.' || session)\n", ""}}},
				{"add the holder's consumer of the listener's notice", []edit{{"\n    OR subject_matches(subject, 'notifications.envoy.notice.*.' || session);", ";"}}},
			},
		},
		{
			name: "a role's message on its holder's own form leaves out the holder's consumer where a followed topic's filter covers the form",
			in: with(window(
				listenerA.delivery(1, "10:43:01", 26, "dispatch", "role", "reviewer", "received"),
			), []linequery.StoredMessage{stored(26, "10:43:00", "notifications.dispatch.agent.P.session-h", "dispatch", 40)},
				consumer("10:43:30", "s-session-h", 0, followsDispatch, nil)),
			want:     []string{leftOutRow("s-session-h", "role_holder", 1), recipientsRow("dispatch", "role", 1, 1)},
			controls: []control{holderByFilter},
		},
		{
			name: "the window holds the messages stored in it, with every kept line of each, a line after the window's end among them",
			in: with(window(
				listenerA.delivery(1, "10:00:10", 30, "issue", "session", "session-a", "received"),
				listenerA.delivery(2, "11:00:20", 31, "issue", "session", "session-b", "received"),
			), []linequery.StoredMessage{
				stored(30, "09:59:30", "notifications.issue.p.1", "issue", 100),
				stored(31, "10:59:50", "notifications.issue.p.2", "issue", 100),
			}),
			want:     []string{recipientsRow("issue", "session", 1, 1)},
			controls: []control{storedWindow, linesInWindow},
		},
		rare(with(window(
			dispatchA.durableAck(1, "10:50:01", "delivery-events", 40, "issue", "ack"),
		), []linequery.StoredMessage{stored(40, "10:50:00", "notifications.issue.p.4", "issue", 100)}),
			recipientsRow("issue", "durable", 1, 1)),
	}
}

func fanoutBytesCases() []queryCase {
	with := func(in linequery.Input, rows []linequery.StoredMessage, consumers ...linequery.Consumer) linequery.Input {
		in.Stream, in.Consumers = rows, consumers
		return in
	}
	return []queryCase{
		{
			name: "β_f sums each message's data bytes times its session recipients, by family",
			in: with(window(
				listenerA.delivery(1, "10:10:02", 10, "issue", "session", "session-a", "received"),
				listenerA.delivery(2, "10:10:03", 10, "issue", "session", "session-b", "done"),
				dispatchA.durableAck(1, "10:10:05", "delivery-events", 10, "issue", "ack"),
			), []linequery.StoredMessage{
				stored(10, "10:10:00", "notifications.issue.p.7", "issue", 100),
				stored(11, "10:20:00", "notifications.issue.p.8", "issue", 50),
				stored(12, "10:30:00", "notifications.agent.session-z", "agent", 7),
			},
				consumer("10:20:30", "s-session-c", 11, []string{"notifications.issue.>"}, nil),
			),
			want: []string{
				`{"family":"agent","messages":1,"data_bytes":7,"session_recipients":0,"bytes_times_recipients":0}`,
				`{"family":"issue","messages":2,"data_bytes":150,"session_recipients":3,"bytes_times_recipients":250}`,
			},
			controls: []control{
				{"count a durable among the session recipients", []edit{{"WHERE recipient_kind IN ('session', 'role')", "WHERE true"}}},
				topLevel,
			},
		},
		{
			name: "a forward to a role counts once, as one session recipient of the forward's bytes",
			in: with(window(
				listenerA.delivery(1, "10:40:01", 20, "agent", "role", "reviewer", "received"),
			), []linequery.StoredMessage{stored(20, "10:40:00", "notifications.agent.session-h", "agent", 40)},
				consumer("10:40:30", "s-session-h", 0,
					[]string{"notifications.issue.p.>", "notifications.agent.session-h", "notifications.agent.*.session-h"}, nil),
			),
			want: []string{`{"family":"agent","messages":1,"data_bytes":40,"session_recipients":1,"bytes_times_recipients":40}`},
			controls: []control{
				holderAdded,
				{"count a role recipient as no session recipient", []edit{{"WHERE recipient_kind IN ('session', 'role')", "WHERE recipient_kind = 'session'"}}},
			},
		},
		{
			name: "a role's message on its holder's own form counts once where the holder's filter on a followed topic covers the form",
			in: with(window(
				listenerA.delivery(1, "10:43:01", 26, "dispatch", "role", "reviewer", "received"),
			), []linequery.StoredMessage{stored(26, "10:43:00", "notifications.dispatch.agent.P.session-h", "dispatch", 40)},
				consumer("10:43:30", "s-session-h", 0, followsDispatch, nil)),
			want:     []string{`{"family":"dispatch","messages":1,"data_bytes":40,"session_recipients":1,"bytes_times_recipients":40}`},
			controls: []control{holderByFilter},
		},
		{
			name: "the window holds the messages stored in it, with every kept line of each",
			in: with(window(
				listenerA.delivery(1, "10:00:10", 30, "issue", "session", "session-a", "received"),
				listenerA.delivery(2, "11:00:20", 31, "issue", "session", "session-b", "received"),
			), []linequery.StoredMessage{
				stored(30, "09:59:30", "notifications.issue.p.1", "issue", 100),
				stored(31, "10:59:50", "notifications.issue.p.2", "issue", 60),
			}),
			want:     []string{`{"family":"issue","messages":1,"data_bytes":60,"session_recipients":1,"bytes_times_recipients":60}`},
			controls: []control{storedWindow, linesInWindow},
		},
		rare(with(window(
			listenerA.delivery(1, "10:50:01", 40, "issue", "session", "session-a", "received"),
		), []linequery.StoredMessage{stored(40, "10:50:00", "notifications.issue.p.4", "issue", 100)}),
			`{"family":"issue","messages":1,"data_bytes":100,"session_recipients":1,"bytes_times_recipients":100}`),
	}
}

func deliveriesCases() []queryCase {
	l := listenerA
	return []queryCase{
		{
			name: "a delivery counts once for each recipient and stream sequence, by its first received line or a done line with no received line before it",
			in: window(
				l.delivery(1, "10:01:00", 1, "issue", "session", "session-a", "sent"),
				l.delivery(2, "10:02:00", 1, "issue", "session", "session-a", "received"),
				l.delivery(3, "10:03:00", 1, "issue", "session", "session-a", "done"),
				l.delivery(4, "10:01:30", 1, "issue", "session", "session-b", "sent"),
				l.delivery(5, "10:04:00", 1, "issue", "session", "session-b", "done"),
				l.delivery(6, "10:05:00", 2, "issue", "session", "session-a", "sent"),
				l.delivery(7, "10:05:10", 2, "issue", "session", "session-a", "nak"),
				l.delivery(8, "10:05:20", 2, "issue", "session", "session-a", "redelivered"),
				l.delivery(9, "10:06:00", 2, "issue", "session", "session-a", "received"),
				l.delivery(10, "10:07:00", 2, "issue", "session", "session-a", "received"),
				l.delivery(11, "10:08:00", 2, "issue", "session", "session-a", "done"),
				l.delivery(12, "10:05:30", 2, "issue", "session", "session-c", "sent"),
				l.delivery(13, "10:10:00", 4, "issue", "session", "session-d", "done"),
				l.delivery(14, "10:11:00", 4, "issue", "session", "session-d", "received"),
				l.delivery(15, "10:09:00", 3, "agent", "role", "reviewer", "received"),
				l.mark(16, "10:12:00", "roles_held", 1),
			),
			want: []string{
				`{"subject_family":"agent","recipient_kind":"role","deliveries":1}`,
				`{"subject_family":"issue","recipient_kind":"session","deliveries":4}`,
			},
			controls: []control{
				{"count every received and done line", []edit{{"GROUP BY recipient_kind, recipient, stream_seq", "GROUP BY recipient_kind, recipient, stream_seq, written_at"}}},
				topLevel,
			},
		},
		{
			name: "a delivery counts in the window that holds its first received or done line's own timestamp",
			in: window(
				l.delivery(1, "09:59:59", 5, "issue", "session", "session-a", "received"),
				l.delivery(2, "10:00:30", 5, "issue", "session", "session-a", "done"),
				l.delivery(3, "10:59:59", 6, "issue", "session", "session-a", "received"),
				l.delivery(4, "11:00:30", 6, "issue", "session", "session-a", "done"),
				received(l.delivery(5, "10:30:00", 7, "issue", "session", "session-b", "received"), "11:00:05"),
				l.delivery(6, "11:00:00", 8, "issue", "session", "session-b", "received"),
			),
			want: []string{`{"subject_family":"issue","recipient_kind":"session","deliveries":2}`},
			controls: []control{
				noWindow("received_at >= window_start AND received_at < window_end"),
				receiveTime,
				{"apply the window before taking each delivery's first line", []edit{{
					"FROM entries\n    WHERE payload->>'event' = 'envoy.delivery'",
					"FROM entries, window_bounds\n    WHERE written_at >= window_start AND written_at < window_end AND payload->>'event' = 'envoy.delivery'",
				}}},
			},
		},
		rare(window(l.delivery(1, "10:30:00", 9, "issue", "session", "session-a", "received")),
			`{"subject_family":"issue","recipient_kind":"session","deliveries":1}`),
	}
}

func durableAcksCases() []queryCase {
	d := dispatchA
	return []queryCase{
		{
			name: "acknowledgements count for each durable, with no nak, term or give-up",
			in: window(
				d.durableAck(1, "10:01:00", "delivery-events", 1, "issue", "ack"),
				d.durableAck(2, "10:02:00", "delivery-events", 2, "issue", "nak"),
				d.durableAck(3, "10:03:00", "delivery-events", 2, "issue", "ack"),
				d.durableAck(4, "10:04:00", "delivery-events", 3, "issue", "give_up"),
				d.durableAck(5, "10:05:00", "delivery-jobs", 1, "issue", "term"),
				d.durableAck(6, "10:06:00", "legion-state-events", 4, "state", "ack"),
				d.mark(7, "10:06:30"),
				daemonA.durableAck(1, "10:07:00", "legion-go-p-intake", 9, "agent", "ack"),
				daemonA.durableAck(2, "10:08:00", "legion-go-p-intake", 10, "agent", "give_up"),
			),
			want: []string{
				`{"durable":"delivery-events","subject_family":"issue","acks":2}`,
				`{"durable":"legion-go-p-intake","subject_family":"agent","acks":1}`,
				`{"durable":"legion-state-events","subject_family":"state","acks":1}`,
			},
			controls: []control{
				{"count the give_up lines as acknowledgements", []edit{{"payload->>'outcome' = 'ack'", "payload->>'outcome' IN ('ack', 'give_up')"}}},
				topLevel,
			},
		},
		{
			name: "two acknowledgement lines of one durable and stream sequence count once",
			in: window(
				dispatchA.durableAck(1, "10:05:00", "delivery-events", 5, "issue", "ack"),
				dispatchB.durableAck(1, "10:06:00", "delivery-events", 5, "issue", "ack"),
			),
			want:     []string{`{"durable":"delivery-events","subject_family":"issue","acks":1}`},
			controls: []control{{"count each line", []edit{{"GROUP BY durable, stream_seq", "GROUP BY durable, stream_seq, written_at"}}}},
		},
		{
			name: "an acknowledgement counts in the window that holds its first acknowledgement line's own timestamp",
			in: window(
				dispatchA.durableAck(1, "09:59:59", "delivery-events", 6, "issue", "ack"),
				dispatchB.durableAck(1, "10:00:10", "delivery-events", 6, "issue", "ack"),
				received(dispatchA.durableAck(2, "10:30:00", "delivery-events", 7, "issue", "ack"), "11:00:05"),
				dispatchA.durableAck(3, "11:00:00", "delivery-events", 8, "issue", "ack"),
			),
			want: []string{`{"durable":"delivery-events","subject_family":"issue","acks":1}`},
			controls: []control{
				noWindow("acked_at >= window_start AND acked_at < window_end"),
				receiveTime,
				{"apply the window before taking each acknowledgement's first line", []edit{{
					"FROM entries\n    WHERE payload->>'event' = 'envoy.durable_ack'",
					"FROM entries, window_bounds\n    WHERE written_at >= window_start AND written_at < window_end AND payload->>'event' = 'envoy.durable_ack'",
				}}},
			},
		},
		rare(window(d.durableAck(1, "10:30:00", "delivery-events", 11, "issue", "ack")),
			`{"durable":"delivery-events","subject_family":"issue","acks":1}`),
	}
}

func webhooksCases() []queryCase {
	l := listenerA
	return []queryCase{
		{
			name: "webhook deliveries by program, route, event, action, hook, result and observation, with their body bytes",
			in: window(
				l.webhook(1, "10:01:00", "github", "check_run", "completed", "1234", "stored", 1000, "new"),
				l.webhook(2, "10:02:00", "github", "check_run", "completed", "1234", "stored", 500, "new"),
				l.webhook(3, "10:03:00", "github", "check_run", "completed", "1234", "stored", 1200, "change"),
				l.webhook(4, "10:04:00", "github", "check_run", "completed", "1234", "duplicate", 1200, "redelivery"),
				l.webhook(5, "10:05:00", "github", "issue_comment", "created", "1234", "refused", 300, ""),
				l.webhook(6, "10:06:00", "slack", "message", "", "", "ignored", 50, ""),
				l.mark(7, "10:07:00", "roles_held", 1),
				receiverA.webhook(1, "10:08:00", "github", "issue_comment", "created", "1234", "stored", 300, ""),
			),
			want: []string{
				`{"program":"intake-receiver","route":"github","webhook_event":"issue_comment","action":"created","hook":"1234","result":"stored","observation":null,"deliveries":1,"body_bytes":300}`,
				`{"program":"listener","route":"github","webhook_event":"check_run","action":"completed","hook":"1234","result":"duplicate","observation":"redelivery","deliveries":1,"body_bytes":1200}`,
				`{"program":"listener","route":"github","webhook_event":"check_run","action":"completed","hook":"1234","result":"stored","observation":"change","deliveries":1,"body_bytes":1200}`,
				`{"program":"listener","route":"github","webhook_event":"check_run","action":"completed","hook":"1234","result":"stored","observation":"new","deliveries":2,"body_bytes":1500}`,
				`{"program":"listener","route":"github","webhook_event":"issue_comment","action":"created","hook":"1234","result":"refused","observation":null,"deliveries":1,"body_bytes":300}`,
				`{"program":"listener","route":"slack","webhook_event":"message","action":"","hook":"","result":"ignored","observation":null,"deliveries":1,"body_bytes":50}`,
			},
			controls: []control{marksCounted("payload->>'event' = 'envoy.webhook'"), topLevel},
		},
		{
			name: "a webhook line the copy holds twice counts once, by its lifetime id and line number",
			in: window(
				l.webhook(1, "10:01:00", "github", "push", "", "1234", "stored", 700, ""),
				l.webhook(1, "10:01:00", "github", "push", "", "1234", "stored", 700, ""),
			),
			want:     []string{`{"program":"listener","route":"github","webhook_event":"push","action":"","hook":"1234","result":"stored","observation":null,"deliveries":1,"body_bytes":700}`},
			controls: []control{noLineDedupe()},
		},
		{
			name: "a webhook delivery counts in the window that holds its line's own timestamp",
			in: window(
				l.webhook(1, "09:59:59", "github", "push", "", "1234", "stored", 700, ""),
				received(l.webhook(2, "10:30:00", "github", "push", "", "1234", "stored", 700, ""), "11:00:05"),
				l.webhook(3, "11:00:00", "github", "push", "", "1234", "stored", 700, ""),
			),
			want:     []string{`{"program":"listener","route":"github","webhook_event":"push","action":"","hook":"1234","result":"stored","observation":null,"deliveries":1,"body_bytes":700}`},
			controls: []control{written, receiveTime},
		},
		rare(window(l.webhook(1, "10:30:00", "github", "push", "", "1234", "stored", 700, "")),
			`{"program":"listener","route":"github","webhook_event":"push","action":"","hook":"1234","result":"stored","observation":null,"deliveries":1,"body_bytes":700}`),
	}
}

func registrationsAcceptedCases() []queryCase {
	l := listenerA
	return []queryCase{
		{
			name: "an accepted registration is a committed registration record with status 200",
			in: window(
				l.record(1, "10:00:30", "process"),
				l.registration(2, "10:01:00", 200, "session-a", 3, false),
				l.registration(3, "10:02:00", 403, "session-b", 1, false),
				l.record(4, "10:03:00", "registration", "committed", false, "body", "decoded", "session_id", "session-c",
					"plugin", "pi-envoy", "plugin_version", "1.0.0", "topics", 1, "resume", false, "client_instance_id_empty", false),
				l.undecoded(5, "10:04:00"),
				l.registration(6, "10:05:00", 200, "session-d", 2, true),
				l.sessionStart(1, "10:06:00", "session-a"),
			),
			want:     []string{`{"accepted":2}`},
			controls: []control{refusedCounted, topLevel},
		},
		{
			name:     "a record the copy holds twice counts once, by its lifetime id and record sequence number",
			in:       window(l.registration(2, "10:01:00", 200, "session-a", 3, false), l.registration(2, "10:01:00", 200, "session-a", 3, false)),
			want:     []string{`{"accepted":1}`},
			controls: []control{noRecordDedupe()},
		},
		{
			name: "a registration counts in the window that holds its record's own timestamp",
			in: window(
				l.registration(1, "09:59:59", 200, "session-a", 3, false),
				received(l.registration(2, "10:30:00", 200, "session-a", 3, false), "11:00:05"),
				l.registration(3, "11:00:00", 200, "session-a", 3, false),
			),
			want:     []string{`{"accepted":1}`},
			controls: []control{written, receiveTime},
		},
		rare(window(l.registration(1, "10:30:00", 200, "session-a", 3, false)), `{"accepted":1}`),
	}
}

func topicsPerSessionCases() []queryCase {
	l := listenerA
	return []queryCase{
		{
			name: "a session's topics are those of its latest accepted registration",
			in: window(
				l.registration(1, "10:01:00", 200, "session-a", 2, false),
				l.registration(2, "10:20:00", 200, "session-a", 5, false),
				l.registration(3, "10:40:00", 200, "session-a", 4, false),
				l.registration(4, "10:50:00", 403, "session-a", 9, false),
				l.registration(5, "10:10:00", 200, "session-b", 1, false),
				l.undecoded(6, "10:15:00"),
			),
			want: []string{`{"session_id":"session-a","topics":4}`, `{"session_id":"session-b","topics":1}`},
			controls: []control{
				refusedCounted,
				{"take the session's first registration", []edit{{"arg_max(topics, written_at)", "arg_min(topics, written_at)"}}},
				topLevel,
			},
		},
		{
			name: "a session's latest registration is its latest whose record's own timestamp lies in the window",
			in: window(
				l.registration(1, "09:59:00", 200, "session-a", 7, false),
				received(l.registration(2, "10:30:00", 200, "session-a", 3, false), "11:00:05"),
				l.registration(3, "11:00:00", 200, "session-a", 8, false),
			),
			want:     []string{`{"session_id":"session-a","topics":3}`},
			controls: []control{written, receiveTime},
		},
		rare(window(l.registration(1, "10:30:00", 200, "session-a", 3, false)), `{"session_id":"session-a","topics":3}`),
	}
}

func liveSessionsCases() []queryCase {
	l := listenerA
	quarter := func(entries ...linequery.Entry) linequery.Input {
		return linequery.Input{WindowStart: at("10:00:00"), WindowEnd: at("10:15:00"), Entries: entries}
	}
	return []queryCase{
		{
			name: "live sessions are the distinct sessions of each 5-minute window's accepted registrations",
			in: quarter(
				l.registration(1, "10:00:10", 200, "session-a", 1, false),
				l.registration(2, "10:01:50", 200, "session-a", 1, false),
				l.registration(3, "10:04:59", 200, "session-b", 1, false),
				l.registration(4, "10:05:00", 200, "session-a", 1, false),
				l.registration(5, "10:06:00", 403, "session-c", 1, false),
			),
			want: []string{
				`{"bucket_start":"2026-12-01 10:00:00+00","live_sessions":2}`,
				`{"bucket_start":"2026-12-01 10:05:00+00","live_sessions":1}`,
				`{"bucket_start":"2026-12-01 10:10:00+00","live_sessions":0}`,
			},
			controls: []control{
				{"count registrations, not sessions", []edit{{"count(DISTINCT session_id)", "count(session_id)"}}},
				refusedCounted,
				topLevel,
			},
		},
		{
			name: "a registration counts in the 5-minute window that holds its record's own timestamp",
			in: quarter(
				l.registration(1, "09:59:59", 200, "session-a", 1, false),
				received(l.registration(2, "10:14:59", 200, "session-b", 1, false), "10:15:05"),
				l.registration(3, "10:15:00", 200, "session-c", 1, false),
			),
			want: []string{
				`{"bucket_start":"2026-12-01 10:00:00+00","live_sessions":0}`,
				`{"bucket_start":"2026-12-01 10:05:00+00","live_sessions":0}`,
				`{"bucket_start":"2026-12-01 10:10:00+00","live_sessions":1}`,
			},
			controls: []control{written, receiveTime},
		},
		rare(quarter(l.registration(1, "10:07:00", 200, "session-a", 1, false)),
			`{"bucket_start":"2026-12-01 10:00:00+00","live_sessions":0}`,
			`{"bucket_start":"2026-12-01 10:05:00+00","live_sessions":1}`,
			`{"bucket_start":"2026-12-01 10:10:00+00","live_sessions":0}`),
	}
}

func emptyInstanceCases() []queryCase {
	l := listenerA
	return []queryCase{
		{
			name: "accepted registrations and their sessions, by whether the trimmed client instance id is empty",
			in: window(
				l.registration(1, "10:01:00", 200, "session-a", 1, true),
				l.registration(2, "10:02:00", 200, "session-a", 1, true),
				l.registration(3, "10:03:00", 200, "session-b", 1, true),
				l.registration(4, "10:04:00", 200, "session-c", 1, false),
				l.registration(5, "10:05:00", 403, "session-d", 1, true),
				l.undecoded(6, "10:06:00"),
			),
			want: []string{
				`{"client_instance_id_empty":false,"registrations":1,"sessions":1}`,
				`{"client_instance_id_empty":true,"registrations":3,"sessions":2}`,
			},
			controls: []control{refusedCounted, topLevel},
		},
		{
			name:     "a record the copy holds twice counts once, by its lifetime id and record sequence number",
			in:       window(l.registration(1, "10:01:00", 200, "session-a", 1, true), l.registration(1, "10:01:00", 200, "session-a", 1, true)),
			want:     []string{`{"client_instance_id_empty":true,"registrations":1,"sessions":1}`},
			controls: []control{noRecordDedupe()},
		},
		{
			name: "a registration counts in the window that holds its record's own timestamp",
			in: window(
				l.registration(1, "09:59:59", 200, "session-a", 1, true),
				received(l.registration(2, "10:30:00", 200, "session-b", 1, true), "11:00:05"),
				l.registration(3, "11:00:00", 200, "session-c", 1, true),
			),
			want:     []string{`{"client_instance_id_empty":true,"registrations":1,"sessions":1}`},
			controls: []control{written, receiveTime},
		},
		rare(window(l.registration(1, "10:30:00", 200, "session-a", 1, true)),
			`{"client_instance_id_empty":true,"registrations":1,"sessions":1}`),
	}
}

func deregistrationsCases() []queryCase {
	l := listenerA
	return []queryCase{
		{
			name: "deregistrations by result and caller",
			in: window(
				l.deregistration(1, "10:01:00", "deleted", "session", false),
				l.deregistration(2, "10:02:00", "deleted", "session", false),
				l.deregistration(3, "10:03:00", "kept_another_instance", "session", false),
				l.deregistration(4, "10:04:00", "deleted", "daemon_clean_stop", false),
				l.deregistration(5, "10:05:00", "unavailable", "session", false),
				l.mark(6, "10:06:00", "roles_held", 1),
			),
			want: []string{
				`{"result":"deleted","caller":"daemon_clean_stop","deregistrations":1}`,
				`{"result":"deleted","caller":"session","deregistrations":2}`,
				`{"result":"kept_another_instance","caller":"session","deregistrations":1}`,
				`{"result":"unavailable","caller":"session","deregistrations":1}`,
			},
			controls: []control{marksCounted("payload->>'event' = 'envoy.deregistration'"), topLevel},
		},
		{
			name: "a deregistration whose caller had gone before its answer counts under the route's result and caller",
			in: window(
				l.deregistration(1, "10:01:00", "deleted", "session", false),
				l.deregistration(2, "10:02:00", "deleted", "session", true),
				l.deregistration(3, "10:03:00", "refused", "session", true),
			),
			want: []string{
				`{"result":"deleted","caller":"session","deregistrations":2}`,
				`{"result":"refused","caller":"session","deregistrations":1}`,
			},
			controls: []control{{"leave out the lines whose caller had gone", []edit{{
				"WHERE payload->>'event' = 'envoy.deregistration'",
				"WHERE payload->>'event' = 'envoy.deregistration' AND NOT (payload->>'caller_gone')::BOOLEAN",
			}}}},
		},
		{
			name:     "a deregistration line the copy holds twice counts once, by its lifetime id and line number",
			in:       window(l.deregistration(1, "10:01:00", "deleted", "session", false), l.deregistration(1, "10:01:00", "deleted", "session", false)),
			want:     []string{`{"result":"deleted","caller":"session","deregistrations":1}`},
			controls: []control{noLineDedupe()},
		},
		{
			name: "a deregistration counts in the window that holds its line's own timestamp",
			in: window(
				l.deregistration(1, "09:59:59", "deleted", "session", false),
				received(l.deregistration(2, "10:30:00", "deleted", "session", false), "11:00:05"),
				l.deregistration(3, "11:00:00", "deleted", "session", false),
			),
			want:     []string{`{"result":"deleted","caller":"session","deregistrations":1}`},
			controls: []control{written, receiveTime},
		},
		rare(window(l.deregistration(1, "10:30:00", "deleted", "session", false)),
			`{"result":"deleted","caller":"session","deregistrations":1}`),
	}
}

func sessionStartsEndsCases() []queryCase {
	l := listenerA
	return []queryCase{
		{
			name: "session starts and ends by how each started or ended",
			in: window(
				l.sessionStart(1, "10:01:00", "session-a"),
				l.sessionStart(2, "10:02:00", "session-b"),
				l.sessionEnd(3, "10:03:00", "session-a", "clean_stop"),
				l.sessionEnd(4, "10:04:00", "session-c", "reaped"),
				l.mark(5, "10:05:00", "roles_held", 1),
				listenerB.sessionEnd(1, "10:06:00", "session-d", "lapsed"),
			),
			want: []string{
				`{"event":"envoy.session_end","how":"clean_stop","lines":1}`,
				`{"event":"envoy.session_end","how":"lapsed","lines":1}`,
				`{"event":"envoy.session_end","how":"reaped","lines":1}`,
				`{"event":"envoy.session_start","how":"registered","lines":2}`,
			},
			controls: []control{marksCounted("payload->>'event' IN ('envoy.session_start', 'envoy.session_end')"), topLevel},
		},
		{
			name:     "a session line the copy holds twice counts once, by its lifetime id and line number",
			in:       window(l.sessionStart(1, "10:01:00", "session-a"), l.sessionStart(1, "10:01:00", "session-a")),
			want:     []string{`{"event":"envoy.session_start","how":"registered","lines":1}`},
			controls: []control{noLineDedupe()},
		},
		{
			name: "a session start counts in the window that holds its line's own timestamp",
			in: window(
				l.sessionStart(1, "09:59:59", "session-a"),
				received(l.sessionStart(2, "10:30:00", "session-b"), "11:00:05"),
				l.sessionStart(3, "11:00:00", "session-c"),
			),
			want:     []string{`{"event":"envoy.session_start","how":"registered","lines":1}`},
			controls: []control{written, receiveTime},
		},
		rare(window(l.sessionStart(1, "10:30:00", "session-a")), `{"event":"envoy.session_start","how":"registered","lines":1}`),
	}
}

func rolesHeldCases() []queryCase {
	return []queryCase{
		{
			name: "each minute's roles held are those of the latest listener mark in it, never a sum across listeners",
			in: window(
				listenerA.mark(1, "10:05:10", "roles_held", 4),
				listenerB.mark(1, "10:05:40", "roles_held", 5),
				dispatchA.mark(1, "10:05:50"),
				listenerA.mark(2, "10:06:10", "roles_held", 4),
			),
			want: []string{
				`{"minute":"2026-12-01 10:05:00+00","roles_held":5,"replica":"listener-b"}`,
				`{"minute":"2026-12-01 10:06:00+00","roles_held":4,"replica":"listener-a"}`,
			},
			controls: []control{
				{"sum each listener's latest mark of the minute", []edit{
					{"PARTITION BY date_trunc('minute', written_at)", "PARTITION BY date_trunc('minute', written_at), replica"},
					{"SELECT minute, roles_held, replica FROM latest ORDER BY minute;",
						"SELECT minute, sum(roles_held)::BIGINT AS roles_held, NULL AS replica FROM latest GROUP BY minute ORDER BY minute;"},
				}},
				{"take the latest mark of any program", []edit{{"AND payload->>'program' = 'listener'", ""}}},
				topLevel,
			},
		},
		{
			name: "a mark counts in the minute of the window that holds its line's own timestamp",
			in: window(
				listenerA.mark(1, "09:59:50", "roles_held", 3),
				received(listenerA.mark(2, "10:59:50", "roles_held", 4), "11:00:05"),
				listenerA.mark(3, "11:00:10", "roles_held", 5),
			),
			want:     []string{`{"minute":"2026-12-01 10:59:00+00","roles_held":4,"replica":"listener-a"}`},
			controls: []control{written, receiveTime},
		},
		rare(window(listenerA.mark(1, "10:30:10", "roles_held", 2)),
			`{"minute":"2026-12-01 10:30:00+00","roles_held":2,"replica":"listener-a"}`),
	}
}

func roleSendsCases() []queryCase {
	l := listenerA
	return []queryCase{
		{
			name: "role sends by path, role, caller class and caller",
			in: window(
				l.roleSend(1, "10:01:00", "publish", "reviewer", "session", "session-a"),
				l.roleSend(2, "10:02:00", "publish", "reviewer", "session", "session-a"),
				l.roleSend(3, "10:03:00", "publish", "reviewer", "shared_token", "session-b"),
				l.roleSend(4, "10:04:00", "core_lane", "reviewer", "core_unverified", "session-c"),
				l.roleSend(5, "10:05:00", "send", "reviewer", "session", "session-d"),
				l.mark(6, "10:06:00", "roles_held", 1),
			),
			want: []string{
				`{"path":"core_lane","role":"reviewer","caller_class":"core_unverified","caller":"session-c","sends":1}`,
				`{"path":"publish","role":"reviewer","caller_class":"session","caller":"session-a","sends":2}`,
				`{"path":"publish","role":"reviewer","caller_class":"shared_token","caller":"session-b","sends":1}`,
				`{"path":"send","role":"reviewer","caller_class":"session","caller":"session-d","sends":1}`,
			},
			controls: []control{marksCounted("payload->>'event' = 'envoy.role_send'"), topLevel},
		},
		{
			name: "an outbox role route counts once for each event id, whatever passes wrote it",
			in: window(
				dispatchA.outbox(1, "10:01:00", "event-1", "reviewer"),
				dispatchA.outbox(2, "10:02:00", "event-1", "reviewer"),
				dispatchB.outbox(1, "10:03:00", "event-1", "reviewer"),
				dispatchA.outbox(3, "10:04:00", "event-1", "tester"),
				dispatchA.outbox(4, "10:05:00", "event-2", "reviewer"),
			),
			want: []string{
				`{"path":"outbox","role":"reviewer","caller_class":"dispatch","caller":"dispatch","sends":2}`,
				`{"path":"outbox","role":"tester","caller_class":"dispatch","caller":"dispatch","sends":1}`,
			},
			controls: []control{{"count every outbox line", []edit{{
				"WHEN 'outbox' THEN ['outbox', payload->>'event_id', payload->>'role_route']",
				"WHEN 'outbox' THEN ['line', payload->>'lifetime_id', payload->>'line']",
			}}}},
		},
		{
			name:     "a role-send line the copy holds twice counts once, by its lifetime id and line number",
			in:       window(l.roleSend(1, "10:01:00", "publish", "reviewer", "session", "session-a"), l.roleSend(1, "10:01:00", "publish", "reviewer", "session", "session-a")),
			want:     []string{`{"path":"publish","role":"reviewer","caller_class":"session","caller":"session-a","sends":1}`},
			controls: []control{{"count each entry", []edit{{"ELSE ['line', payload->>'lifetime_id', payload->>'line']", "ELSE [uuid()::VARCHAR]"}}}},
		},
		{
			name: "a role send counts in the window that holds its first line's own timestamp",
			in: window(
				dispatchA.outbox(1, "09:59:59", "event-1", "reviewer"),
				dispatchA.outbox(2, "10:00:30", "event-1", "reviewer"),
				received(l.roleSend(1, "10:30:00", "publish", "reviewer", "session", "session-a"), "11:00:05"),
				l.roleSend(2, "11:00:00", "publish", "reviewer", "session", "session-a"),
			),
			want: []string{`{"path":"publish","role":"reviewer","caller_class":"session","caller":"session-a","sends":1}`},
			controls: []control{
				noWindow("sent_at >= window_start AND sent_at < window_end"),
				receiveTime,
				{"apply the window before taking each send's first line", []edit{{
					"FROM entries\n    WHERE payload->>'event' = 'envoy.role_send'",
					"FROM entries, window_bounds\n    WHERE written_at >= window_start AND written_at < window_end AND payload->>'event' = 'envoy.role_send'",
				}}},
			},
		},
		rare(window(l.roleSend(1, "10:30:00", "publish", "reviewer", "session", "session-a")),
			`{"path":"publish","role":"reviewer","caller_class":"session","caller":"session-a","sends":1}`),
	}
}

func jetstreamAPIErrorsCases() []queryCase {
	l := listenerA
	return []queryCase{
		{
			name: "JetStream API errors by program, family, code and caller",
			in: window(
				l.apiError(1, "10:01:00", "CONSUMER.INFO", 10014, "bus.consumerInfo"),
				l.apiError(2, "10:02:00", "CONSUMER.INFO", 10014, "bus.consumerInfo"),
				l.apiError(3, "10:03:00", "STREAM.MSG.GET", 10037, "store.read"),
				l.mark(4, "10:04:00", "roles_held", 1),
				dispatchA.apiError(1, "10:05:00", "CONSUMER.INFO", 10014, "delivery.intake"),
			),
			want: []string{
				`{"program":"dispatch","family":"CONSUMER.INFO","code":10014,"caller":"delivery.intake","errors":1}`,
				`{"program":"listener","family":"CONSUMER.INFO","code":10014,"caller":"bus.consumerInfo","errors":2}`,
				`{"program":"listener","family":"STREAM.MSG.GET","code":10037,"caller":"store.read","errors":1}`,
			},
			controls: []control{marksCounted("payload->>'event' = 'envoy.jetstream_api_error'"), topLevel},
		},
		{
			name:     "an error line the copy holds twice counts once, by its lifetime id and line number",
			in:       window(l.apiError(1, "10:01:00", "CONSUMER.INFO", 10014, "bus.consumerInfo"), l.apiError(1, "10:01:00", "CONSUMER.INFO", 10014, "bus.consumerInfo")),
			want:     []string{`{"program":"listener","family":"CONSUMER.INFO","code":10014,"caller":"bus.consumerInfo","errors":1}`},
			controls: []control{noLineDedupe()},
		},
		{
			name: "an error counts in the window that holds its line's own timestamp",
			in: window(
				l.apiError(1, "09:59:59", "CONSUMER.INFO", 10014, "bus.consumerInfo"),
				received(l.apiError(2, "10:30:00", "CONSUMER.INFO", 10014, "bus.consumerInfo"), "11:00:05"),
				l.apiError(3, "11:00:00", "CONSUMER.INFO", 10014, "bus.consumerInfo"),
			),
			want:     []string{`{"program":"listener","family":"CONSUMER.INFO","code":10014,"caller":"bus.consumerInfo","errors":1}`},
			controls: []control{written, receiveTime},
		},
		rare(window(l.apiError(1, "10:30:00", "CONSUMER.INFO", 10014, "bus.consumerInfo")),
			`{"program":"listener","family":"CONSUMER.INFO","code":10014,"caller":"bus.consumerInfo","errors":1}`),
	}
}

func absentPopulationCases() []queryCase {
	l := listenerA
	return []queryCase{
		{
			name: "each session that registered in the window, with its accepted registrations and the first and last of them",
			in: window(
				l.registration(1, "10:01:00", 200, "session-a", 1, false),
				l.registration(2, "10:20:00", 200, "session-a", 1, false),
				l.registration(3, "10:30:00", 200, "session-b", 1, false),
				l.registration(4, "10:40:00", 403, "session-c", 1, false),
			),
			want: []string{
				`{"session_id":"session-a","registrations":2,"first_registered":"2026-12-01 10:01:00+00","last_registered":"2026-12-01 10:20:00+00"}`,
				`{"session_id":"session-b","registrations":1,"first_registered":"2026-12-01 10:30:00+00","last_registered":"2026-12-01 10:30:00+00"}`,
			},
			controls: []control{refusedCounted, topLevel},
		},
		{
			name: "a record the copy holds twice counts once, by its lifetime id and record sequence number",
			in:   window(l.registration(1, "10:01:00", 200, "session-a", 1, false), l.registration(1, "10:01:00", 200, "session-a", 1, false)),
			want: []string{
				`{"session_id":"session-a","registrations":1,"first_registered":"2026-12-01 10:01:00+00","last_registered":"2026-12-01 10:01:00+00"}`,
			},
			controls: []control{noRecordDedupe()},
		},
		{
			name: "a registration counts in the window that holds its record's own timestamp",
			in: window(
				l.registration(1, "09:59:59", 200, "session-a", 1, false),
				received(l.registration(2, "10:30:00", 200, "session-a", 1, false), "11:00:05"),
				l.registration(3, "11:00:00", 200, "session-a", 1, false),
			),
			want: []string{
				`{"session_id":"session-a","registrations":1,"first_registered":"2026-12-01 10:30:00+00","last_registered":"2026-12-01 10:30:00+00"}`,
			},
			controls: []control{written, receiveTime},
		},
		rare(window(l.registration(1, "10:30:00", 200, "session-a", 1, false)),
			`{"session_id":"session-a","registrations":1,"first_registered":"2026-12-01 10:30:00+00","last_registered":"2026-12-01 10:30:00+00"}`),
	}
}
