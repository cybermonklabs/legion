package linequery_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/linequery"
)

func histogramRow(family string, recipients, messages int) string {
	return fmt.Sprintf(`{"part":"histogram","family":%q,"recipient_kind":null,"messages":%d,"recipients":%d,"consumer":null,"reason":null}`,
		family, messages, recipients)
}

type delivery struct {
	seq uint64
	at  time.Time
}

type consumerLife struct {
	name       string
	created    time.Time
	filters    []string
	deliveries []delivery
}

func consumerReads(from, to time.Time, lives ...consumerLife) []linequery.Consumer {
	var rows []linequery.Consumer
	for minute := from; minute.Before(to); minute = minute.Add(time.Minute) {
		read := minute.Add(30 * time.Second)
		for _, l := range lives {
			if read.Before(l.created) {
				continue
			}
			c := linequery.Consumer{ReadTime: read, Name: l.name, Created: l.created, Filters: l.filters}
			for _, d := range l.deliveries {
				if !d.at.After(read) {
					c.DeliveredStreamSeq = d.seq
				}
			}
			rows = append(rows, c)
		}
	}
	return rows
}

// The TestTheFanOutNumbers tests run the fan-out files over a measured day and the 72 hours before
// it: recipients.sql's histogram and fanout_bytes.sql with the notices to a sender,
// absent_population.sql, and native_day_flags.sql, which the TestTheQueryFiles tests do not run,
// over recorded answer classes and live head reads. Each case's controls run copies as the
// TestTheQueryFiles tests' do. The cases are split between tests so that each Bazel part of them
// stays short.
func TestTheFanOutNumbersOfHistogramAndNotices(t *testing.T) {
	start := at("00:00:00")
	end := start.Add(24 * time.Hour)
	reads := func(lives ...consumerLife) []linequery.Consumer {
		return consumerReads(start.Add(-72*time.Hour), end.Add(2*time.Minute), lives...)
	}
	in := linequery.Input{
		WindowStart: start,
		WindowEnd:   end,
		Stream: []linequery.StoredMessage{
			stored(1, "10:10:00", "notifications.github.o.repo.pr.1", "github", 10),
			stored(2, "10:10:01", "notifications.github.o.repo.pr.2", "github", 20),
			stored(3, "10:10:02", "notifications.slack.channel.1", "slack", 30),
			stored(4, "10:10:03", "notifications.slack.channel.2", "slack", 40),
			stored(5, "10:10:04", "notifications.agent.holder", "agent", 40),
			stored(6, "10:10:05", "notifications.agent.sender", "agent", 700),
			stored(7, "10:10:06", "notifications.legion.p.reports", "legion", 30),
			stored(8, "10:10:07", "notifications.agent.direct", "agent", 50),
			stored(9, "10:10:08", "notifications.agent.wake", "agent", 60),
		},
		Entries: []linequery.Entry{
			listenerA.delivery(1, "10:10:02", 2, "github", "session", "github-a", "received"),
			listenerA.delivery(2, "10:10:03", 2, "github", "session", "github-a", "done"),
			listenerA.delivery(3, "10:10:04", 3, "slack", "session", "slack-a", "received"),
			listenerA.delivery(4, "10:10:05", 4, "slack", "session", "slack-a", "received"),
			listenerA.delivery(5, "10:10:06", 5, "agent", "role", "reviewer", "received"),
			listenerA.delivery(6, "10:10:07", 6, "agent", "session", "sender", "received"),
			daemonA.durableAck(1, "10:10:08", "legion-reports", 7, "legion", "ack"),
			listenerA.delivery(7, "10:10:09", 8, "agent", "session", "direct", "received"),
			listenerA.delivery(8, "10:10:10", 9, "agent", "session", "wake", "received"),
		},
		Consumers: reads(
			consumerLife{"s-github-b", start.Add(-50 * time.Hour), []string{"notifications.github.o.repo.pr.2"}, []delivery{{2, at("10:10:01")}}},
			consumerLife{"s-holder", start.Add(-time.Hour), []string{"notifications.agent.holder"}, []delivery{{5, at("10:10:04")}}},
			consumerLife{"s-observer", start.Add(-time.Hour), []string{"notifications.agent.holder"}, []delivery{{5, at("10:10:04")}}},
			consumerLife{"keep-to-max-age-g1", start.Add(-80 * time.Hour), nil, nil},
		),
	}
	in.Stream[5].SenderNotice = "dead_letter"
	in.Stream[6].SenderNotice = "receipt"
	late := linequery.Input{
		WindowStart: start,
		WindowEnd:   end,
		Stream:      []linequery.StoredMessage{stored(1, "23:59:50", "notifications.github.o.repo.pr.3", "github", 10)},
		Consumers:   reads(consumerLife{"clickhouse-notifications", start.Add(-80 * time.Hour), nil, []delivery{{1, end.Add(5 * time.Second)}}}),
	}

	notDeadLetter := "coalesce(s.sender_notice, '') <> 'dead_letter'"
	keepDeadLetter := control{"keep the dead letter", []edit{{notDeadLetter, "true"}}}
	dropEnvoyAgent := control{"drop source-envoy messages on the agent family", []edit{{notDeadLetter, notDeadLetter + " AND NOT (s.family = 'agent' AND s.seq IN (6, 8, 9))"}}}
	dropReceipt := control{"drop the receipt", []edit{{notDeadLetter, "coalesce(s.sender_notice, '') NOT IN ('dead_letter', 'receipt')"}}}

	t.Run("recipients.sql", func(t *testing.T) {
		runCases(t, "recipients.sql", []queryCase{{
			name: "equal means retain different spreads and notices preserve eligible recipients",
			in:   in,
			want: []string{
				histogramRow("agent", 1, 3),
				histogramRow("github", 0, 1),
				histogramRow("github", 2, 1),
				histogramRow("legion", 0, 1),
				histogramRow("slack", 1, 2),
				leftOutRow("keep-to-max-age-g1", "retention_durable", 9),
				leftOutRow("s-holder", "role_holder", 1),
				recipientsRow("agent", "role", 4, 1),
				recipientsRow("agent", "session", 4, 4),
				recipientsRow("github", "session", 2, 2),
				recipientsRow("legion", "durable", 1, 1),
				recipientsRow("slack", "session", 2, 2),
			},
			controls: []control{
				{"build the histogram from each family's mean", []edit{{
					"SELECT family, recipients, count(*) AS messages\n    FROM message_sessions\n    GROUP BY family, recipients",
					"SELECT family, (sum(recipients) / count(*))::BIGINT AS recipients, count(*) AS messages\n    FROM message_sessions\n    GROUP BY family",
				}}},
				{"drop messages with zero session recipients", []edit{{
					"LEFT JOIN recipients r ON r.seq = s.seq AND r.recipient_kind = 'session'",
					"JOIN recipients r ON r.seq = s.seq AND r.recipient_kind = 'session'",
				}}},
				{"count role recipients as session recipients", []edit{{
					"r.seq = s.seq AND r.recipient_kind = 'session'",
					"r.seq = s.seq AND r.recipient_kind IN ('session', 'role')",
				}}},
				keepDeadLetter,
				{"drop the dead letter from the recipients part", []edit{{
					"GROUP BY s.family, r.recipient_kind, fm.messages",
					"WHERE coalesce(s.sender_notice, '') <> 'dead_letter'\nGROUP BY s.family, r.recipient_kind, fm.messages",
				}}},
				dropEnvoyAgent,
				dropReceipt,
			},
		}, {
			name: "a durable whose delivery of a message stored late in the day shows only in a read after the day is its recipient",
			in:   late,
			want: []string{histogramRow("github", 0, 1), recipientsRow("github", "durable", 1, 1)},
			controls: []control{{"take each durable's furthest delivery from the day's reads alone", []edit{{
				"FROM consumers\n    GROUP BY name",
				"FROM consumers, window_bounds\n    WHERE read_time < window_end\n    GROUP BY name",
			}}}},
		}})
	})
	t.Run("fanout_bytes.sql", func(t *testing.T) {
		runCases(t, "fanout_bytes.sql", []queryCase{{
			name: "only session copies count and only dead letters are excluded",
			in:   in,
			want: []string{
				`{"family":"agent","messages":3,"data_bytes":150,"session_recipients":3,"bytes_times_recipients":150}`,
				`{"family":"github","messages":2,"data_bytes":30,"session_recipients":2,"bytes_times_recipients":40}`,
				`{"family":"legion","messages":1,"data_bytes":30,"session_recipients":0,"bytes_times_recipients":0}`,
				`{"family":"slack","messages":2,"data_bytes":70,"session_recipients":2,"bytes_times_recipients":70}`,
			},
			controls: []control{
				{"count role recipients as session recipients", []edit{{"WHERE recipient_kind = 'session'", "WHERE recipient_kind IN ('session', 'role')"}}},
				keepDeadLetter,
				dropEnvoyAgent,
				dropReceipt,
			},
		}})
	})
}
