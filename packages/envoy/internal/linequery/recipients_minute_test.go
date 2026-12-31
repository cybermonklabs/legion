package linequery_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/linequery"
)

// TestRecipientsAcrossMinutes runs recipients.sql over consumer-list reads of two minutes, one read
// in each: a consumer first listed in the read of the minute after a message's is no recipient of
// it, though it was made before the message, and a durable's furthest delivered sequence over all
// its reads, not the one the read of the message's minute shows, decides whether it was delivered
// the message.
func TestRecipientsAcrossMinutes(t *testing.T) {
	with := func(rows []linequery.StoredMessage, consumers ...linequery.Consumer) linequery.Input {
		in := window()
		in.Stream, in.Consumers = rows, consumers
		return in
	}
	made := func(c linequery.Consumer, clock string) linequery.Consumer {
		c.Created = at(clock)
		return c
	}
	issues := []string{"notifications.issue.>"}
	runCases(t, "recipients.sql", []queryCase{
		{
			name: "a consumer first listed in the read of the minute after the message's is no recipient of it, though made before the message",
			in: with([]linequery.StoredMessage{stored(20, "10:20:40", "notifications.issue.p.7", "issue", 100)},
				made(consumer("10:20:20", "s-session-a", 19, issues, nil), "10:20:10"),
				made(consumer("10:21:20", "s-session-a", 20, issues, nil), "10:20:10"),
				made(consumer("10:21:20", "s-session-b", 20, issues, nil), "10:20:30"),
			),
			want: []string{histogramRow("issue", 1, 1), recipientsRow("issue", "session", 1, 1)},
			controls: []control{
				{"match each message against every read, so a consumer first listed in the next minute's read counts",
					[]edit{{"date_trunc('minute', c.read_time) = date_trunc('minute', s.time) AND ", ""}}},
			},
		},
		{
			name: "a durable whose later read reaches the message is a recipient of it, and one whose reads never reach it is left out",
			in: with([]linequery.StoredMessage{stored(20, "10:30:10", "notifications.issue.p.7", "issue", 100)},
				consumer("10:30:20", "clickhouse-notifications", 19, []string{"notifications.>"}, nil),
				consumer("10:30:20", "ossv-find-builder", 18, issues, nil),
				consumer("10:31:20", "clickhouse-notifications", 20, []string{"notifications.>"}, nil),
				consumer("10:31:20", "ossv-find-builder", 19, issues, nil),
			),
			want: []string{
				histogramRow("issue", 0, 1),
				leftOutRow("ossv-find-builder", "never_delivered", 1),
				recipientsRow("issue", "durable", 1, 1),
			},
			controls: []control{
				{"judge a durable by its least delivered sequence, the one the read of the message's minute shows, not its furthest",
					[]edit{{"max(delivered_stream_seq) AS delivered", "min(delivered_stream_seq) AS delivered"}}},
				{"count a durable whose reads never reach the message",
					[]edit{{"WHEN m.session IS NULL AND f.delivered < m.seq THEN 'never_delivered'", "WHEN false THEN NULL"}}},
			},
		},
	})
}
