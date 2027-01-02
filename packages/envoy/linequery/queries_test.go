package linequery_test

import (
	"testing"

	"github.com/sjawhar/envoy/linequery"
)

func TestTheQueryFilesOfRecipients(t *testing.T) {
	runQueryFiles(t, []queryFile{
		{"stored_messages.sql", storedMessagesCases},
		{"recipients.sql", recipientsCases},
	})
}

func TestTheQueryFilesOfDurableAcksAndWebhooks(t *testing.T) {
	runQueryFiles(t, []queryFile{
		{"durable_acks.sql", durableAcksCases},
		{"webhooks.sql", webhooksCases},
	})
}

func TestTheQueryFilesOfRoles(t *testing.T) {
	runQueryFiles(t, []queryFile{{"role_sends.sql", roleSendsCases}})
}

func TestTheQueryFilesOfJetStreamAPIErrors(t *testing.T) {
	runQueryFiles(t, []queryFile{{"jetstream_api_errors.sql", jetstreamAPIErrorsCases}})
}

func TestTheQueryFilesOfLines(t *testing.T) {
	runQueryFiles(t, []queryFile{{"line_gaps.sql", lineGapsCases}})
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
				l.mark(7, "10:07:00"),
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

func roleSendsCases() []queryCase {
	l := listenerA
	return []queryCase{
		{
			name: "role sends by path, role, caller class and caller",
			in: window(
				l.roleSend(1, "10:01:00", "publish", "reviewer", "session", "session-a"),
				l.roleSend(2, "10:02:00", "publish", "reviewer", "session", "session-a"),
				l.roleSend(3, "10:03:00", "publish", "reviewer", "shared_token", "session-b"),
				dispatchA.outbox(1, "10:04:00", "event-1", "reviewer"),
				l.mark(4, "10:06:00"),
			),
			want: []string{
				`{"path":"outbox","role":"reviewer","caller_class":"dispatch","caller":"dispatch","sends":1}`,
				`{"path":"publish","role":"reviewer","caller_class":"session","caller":"session-a","sends":2}`,
				`{"path":"publish","role":"reviewer","caller_class":"shared_token","caller":"session-b","sends":1}`,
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
				l.mark(4, "10:04:00"),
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
