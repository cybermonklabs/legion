package linequery_test

import (
	"fmt"

	"github.com/sjawhar/envoy/linequery"
)

func recipientsRow(family string, messages, recipients int) string {
	return fmt.Sprintf(`{"part":"recipients","family":%q,"messages":%d,"recipients":%d,"consumer":null,"reason":null}`,
		family, messages, recipients)
}

func leftOutRow(consumer, reason string, messages int) string {
	return fmt.Sprintf(`{"part":"left_out","family":null,"messages":%d,"recipients":null,"consumer":%q,"reason":%q}`,
		messages, consumer, reason)
}

func recipientsCases() []queryCase {
	issue10 := stored(10, "10:10:00", "notifications.issue.p.7", "issue", 100)
	with := func(in linequery.Input, rows []linequery.StoredMessage, consumers ...linequery.Consumer) linequery.Input {
		in.Stream, in.Consumers = rows, consumers
		return in
	}
	return []queryCase{
		{
			name: "a message's recipients are the distinct durables of its acknowledgement lines",
			in: with(window(
				dispatchA.durableAck(1, "10:10:05", "delivery-events", 10, "issue", "nak"),
				dispatchA.durableAck(2, "10:10:06", "delivery-events", 10, "issue", "ack"),
				daemonA.durableAck(1, "10:10:07", "legion-go-p-intake", 10, "issue", "ack"),
				listenerA.mark(1, "10:11:00"),
			), []linequery.StoredMessage{issue10}),
			want: []string{recipientsRow("issue", 1, 2)},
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
			want: []string{recipientsRow("issue", 1, 1)},
			controls: []control{
				{"count the lines of every CI lane", []edit{{"AND payload->>'durable' NOT IN ('dispatch-ci', 'dispatch-ci-receipts')", ""}}},
			},
		},
		{
			name: "a consumer whose filters match the message's subject and that has no line for it is a recipient",
			in: with(window(
				dispatchA.durableAck(1, "10:10:05", "delivery-events", 10, "issue", "ack"),
			), []linequery.StoredMessage{issue10},
				consumer("10:10:30", "delivery-events~q1", 10, []string{"notifications.issue.>"},
					map[string]string{"envoy.logical": "delivery-events"}),
				consumer("10:10:30", "clickhouse-notifications", 20, nil, nil),
				consumer("10:10:30", "reader-of-seven", 10, []string{"notifications.issue.*.7"}, nil),
				consumer("10:10:30", "reader-of-agents", 20, []string{"notifications.agent.>", "notifications.issue.p"}, nil),
			),
			want: []string{recipientsRow("issue", 1, 3)},
			controls: []control{
				{"add no consumer", []edit{{"FROM judged\n    WHERE left_out IS NULL", "FROM judged\n    WHERE false"}}},
				{"know a durable by its consumer's name, so one with a line counts twice",
					[]edit{{"coalesce(c.metadata['envoy.logical'], c.name) AS logical", "c.name AS logical"}}},
				{"count a consumer with no matching filter", []edit{{"WHERE subject_matches(s.subject, f.filter)", "WHERE true"}}},
			},
		},
		{
			name: "a durable with a line for the message is a recipient, also where its reads never reach it",
			in: with(window(
				dispatchA.durableAck(1, "10:10:05", "delivery-events", 10, "issue", "ack"),
			), []linequery.StoredMessage{issue10},
				consumer("10:10:30", "delivery-events", 3, []string{"notifications.issue.>"}, nil),
			),
			want: []string{recipientsRow("issue", 1, 1)},
			controls: []control{
				{"judge a consumer that has a line for the message as one with none", []edit{{"WHERE NOT EXISTS (", "WHERE true OR NOT EXISTS ("}}},
			},
		},
		{
			name: "a consumer made after the message, or listed only in another minute's read, is no recipient",
			in: with(window(
				dispatchA.durableAck(1, "10:10:02", "delivery-events", 10, "issue", "ack"),
			), []linequery.StoredMessage{issue10},
				consumer("10:10:30", "delivery-events", 10, []string{"notifications.issue.>"}, nil),
				func() linequery.Consumer {
					c := consumer("10:10:30", "made-after", 10, []string{"notifications.issue.>"}, nil)
					c.Created = at("10:10:20")
					return c
				}(),
				consumer("10:09:30", "listed-before", 10, []string{"notifications.issue.>"}, nil),
			),
			want: []string{recipientsRow("issue", 1, 1)},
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
				recipientsRow("issue", 2, 2),
			},
			controls: []control{
				{"keep the retention durable", []edit{{"WHEN m.name LIKE 'keep-to-max-age-g%' THEN 'retention_durable'", "WHEN false THEN NULL"}}},
				{"count a durable whose reads never reach the message", []edit{{"WHEN f.delivered < m.seq THEN 'never_delivered'", "WHEN false THEN NULL"}}},
			},
		},
		{
			name: "the window holds the messages stored in it, with every kept line of each, a line after the window's end among them",
			in: with(window(
				dispatchA.durableAck(1, "10:00:10", "delivery-events", 30, "issue", "ack"),
				dispatchA.durableAck(2, "11:00:20", "delivery-events", 31, "issue", "ack"),
			), []linequery.StoredMessage{
				stored(30, "09:59:30", "notifications.issue.p.1", "issue", 100),
				stored(31, "10:59:50", "notifications.issue.p.2", "issue", 100),
			}),
			want: []string{recipientsRow("issue", 1, 1)},
			controls: []control{
				noWindow("s.time >= window_start AND s.time < window_end"),
				{"apply the window to the lines as well, so a delivery after the window's end drops", []edit{{
					"FROM entries\n    WHERE payload->>'event' = 'envoy.durable_ack'",
					"FROM entries, window_bounds\n    WHERE written_at >= window_start AND written_at < window_end AND payload->>'event' = 'envoy.durable_ack'",
				}}},
			},
		},
		rare(with(window(
			dispatchA.durableAck(1, "10:50:01", "delivery-events", 40, "issue", "ack"),
		), []linequery.StoredMessage{stored(40, "10:50:00", "notifications.issue.p.4", "issue", 100)}),
			recipientsRow("issue", 1, 1)),
	}
}
