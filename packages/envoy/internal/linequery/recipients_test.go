package linequery_test

import (
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/linequery"
)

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

func ownSubjectsCase(want ...string) queryCase {
	const holder, other = "session-h", "session-x"
	in := window()
	in.Consumers = []linequery.Consumer{consumer("10:42:30", "s-"+holder, 0, []string{"notifications.>"}, nil)}
	controls := []control{holderAdded, holderByFilter,
		{"leave out the holder's consumer of another session's message", []edit{{"WHEN is_own_subject(m.subject, m.session) AND m.seq IN", "WHEN m.session IS NOT NULL AND m.seq IN"}}}}
	for i, own := range bus.SessionOwnSubjects(holder) {
		mine := strings.NewReplacer("*", "P", ">", "o.r.7").Replace(own)
		for j, subject := range []string{mine, strings.Replace(mine, holder, other, 1)} {
			seq := 2*i + j + 1
			in.Entries = append(in.Entries, listenerA.delivery(seq, "10:42:01", seq, "agent", "role", "reviewer", "received"))
			in.Stream = append(in.Stream, stored(uint64(seq), "10:42:00", subject, "agent", 40))
		}
		before, after, _ := strings.Cut(own, holder)
		pattern := "'" + before + "' || session"
		if after != "" {
			pattern += " || '" + after + "'"
		}
		controls = append(controls, control{"forget " + own, []edit{{"subject_matches(subject, " + pattern + ")", "false"}}})
	}
	return queryCase{
		name:     "a role's message on any subject of bus.SessionOwnSubjects counts no copy for that session, and one on another session's does",
		in:       in,
		want:     want,
		controls: controls,
	}
}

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
	holder := []string{"notifications.issue.p.>", "notifications.agent.session-h", "notifications.agent.*.session-h"}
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
				histogramRow("issue", 1, 1),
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
			want: []string{histogramRow("issue", 0, 1), recipientsRow("issue", "durable", 1, 1)},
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
				histogramRow("issue", 3, 1),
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
			want: []string{histogramRow("issue", 1, 1), recipientsRow("issue", "session", 1, 1)},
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
				histogramRow("issue", 0, 2),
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
			want: []string{histogramRow("issue", 2, 1), recipientsRow("issue", "session", 1, 2)},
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
				histogramRow("agent", 1, 2),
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
		ownSubjectsCase(
			histogramRow("agent", 0, 6),
			histogramRow("agent", 1, 6),
			leftOutRow("s-session-h", "role_holder", 6),
			recipientsRow("agent", "role", 12, 12),
			recipientsRow("agent", "session", 12, 6),
		),
		{
			name: "the window holds the messages stored in it, with every kept line of each, a line after the window's end among them",
			in: with(window(
				listenerA.delivery(1, "10:00:10", 30, "issue", "session", "session-a", "received"),
				listenerA.delivery(2, "11:00:20", 31, "issue", "session", "session-b", "received"),
			), []linequery.StoredMessage{
				stored(30, "09:59:30", "notifications.issue.p.1", "issue", 100),
				stored(31, "10:59:50", "notifications.issue.p.2", "issue", 100),
			}),
			want:     []string{histogramRow("issue", 1, 1), recipientsRow("issue", "session", 1, 1)},
			controls: []control{storedWindow, linesInWindow},
		},
		rare(with(window(
			dispatchA.durableAck(1, "10:50:01", "delivery-events", 40, "issue", "ack"),
		), []linequery.StoredMessage{stored(40, "10:50:00", "notifications.issue.p.4", "issue", 100)}),
			histogramRow("issue", 0, 1), recipientsRow("issue", "durable", 1, 1)),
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
				{"count a durable among the session recipients", []edit{{"WHERE recipient_kind = 'session'", "WHERE true"}}},
				topLevel,
			},
		},
		{
			name: "a role recipient belongs to role copies, not session copies",
			in: with(window(
				listenerA.delivery(1, "10:40:01", 20, "agent", "role", "reviewer", "received"),
			), []linequery.StoredMessage{stored(20, "10:40:00", "notifications.agent.session-h", "agent", 40)},
				consumer("10:40:30", "s-session-h", 0,
					[]string{"notifications.issue.p.>", "notifications.agent.session-h", "notifications.agent.*.session-h"}, nil),
			),
			want: []string{`{"family":"agent","messages":1,"data_bytes":40,"session_recipients":0,"bytes_times_recipients":0}`},
			controls: []control{
				holderAdded,
				{"count a role recipient as a session recipient", []edit{{"WHERE recipient_kind = 'session'", "WHERE recipient_kind IN ('session', 'role')"}}},
			},
		},
		ownSubjectsCase(`{"family":"agent","messages":12,"data_bytes":480,"session_recipients":6,"bytes_times_recipients":240}`),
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
