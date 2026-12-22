package linequery_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/linequery"
)

// TestTheQueryFiles runs each query file of packages/envoy/docs/queries over hand-made entries and
// reads, one case for each of its counting and window rules. Each case's controls run a copy of the
// file with one rule taken out or changed, and each copy must answer other than the case wants.
func TestTheQueryFiles(t *testing.T) {
	for _, file := range []struct {
		name  string
		cases func() []queryCase
	}{
		{"stored_messages.sql", storedMessagesCases},
		{"recipients.sql", recipientsCases},
		{"fanout_bytes.sql", fanoutBytesCases},
		{"deliveries.sql", deliveriesCases},
		{"durable_acks.sql", durableAcksCases},
		{"webhooks.sql", webhooksCases},
		{"registrations_accepted.sql", registrationsAcceptedCases},
		{"topics_per_session.sql", topicsPerSessionCases},
		{"live_sessions.sql", liveSessionsCases},
		{"empty_instance.sql", emptyInstanceCases},
		{"deregistrations.sql", deregistrationsCases},
		{"session_starts_ends.sql", sessionStartsEndsCases},
		{"roles_held.sql", rolesHeldCases},
		{"role_sends.sql", roleSendsCases},
		{"jetstream_api_errors.sql", jetstreamAPIErrorsCases},
		{"absent_population.sql", absentPopulationCases},
		{"line_gaps.sql", lineGapsCases},
		{"record_gaps_tails.sql", recordGapsTailsCases},
	} {
		t.Run(file.name, func(t *testing.T) { runCases(t, file.name, file.cases()) })
	}
}

// queryCase is one rule of a file: what the file answers over in, and the copies of the file that
// must answer otherwise.
type queryCase struct {
	name     string
	in       linequery.Input
	want     []string
	controls []control
}

// control is a copy of the file with each edit's text, which occurs exactly once in the file,
// replaced.
type control struct {
	name  string
	edits []edit
}

type edit struct{ from, to string }

func runCases(t *testing.T, file string, cases []queryCase) {
	text := linequery.Query(t, file)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := linequery.Run(t, file, c.in); !slices.Equal(got, c.want) {
				t.Errorf("%s answers\n%s\nwant\n%s", file, strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
			for _, ctl := range c.controls {
				t.Run("control: "+ctl.name, func(t *testing.T) {
					sql := text
					for _, e := range ctl.edits {
						if n := strings.Count(sql, e.from); n != 1 {
							t.Fatalf("the control's text %q occurs %d times in %s, not once", e.from, n, file)
						}
						sql = strings.Replace(sql, e.from, e.to, 1)
					}
					rows, err := linequery.Rows(t, sql, c.in)
					if err != nil {
						t.Fatalf("the control's copy of %s does not run: %v", file, err)
					}
					if slices.Equal(rows, c.want) {
						t.Errorf("the control's copy of %s answers what the case wants, so the case cannot tell the rule is there:\n%s",
							file, strings.Join(rows, "\n"))
					}
				})
			}
		})
	}
}

// The controls every file that reads entries shares, each the copy of a reading rule.
var (
	topLevel = control{"read the keys at the top level of the entry, not under jsonPayload",
		[]edit{{"e.jsonPayload AS payload", "to_json(e) AS payload"}}}
	receiveTime = control{"take the time Logging received each entry for the time it was written", []edit{
		{"timestamp: 'TIMESTAMPTZ'", "receiveTimestamp: 'TIMESTAMPTZ'"},
		{"e.timestamp AS written_at", "e.receiveTimestamp AS written_at"},
	}}
	sampled = control{"take the schema DuckDB works out from a sample of the entries", []edit{
		{"columns = {timestamp: 'TIMESTAMPTZ', severity: 'VARCHAR', jsonPayload: 'JSON'}", "auto_detect = true"},
	}}
	written = noWindow("written_at >= window_start AND written_at < window_end")
)

func noWindow(predicate string) control {
	return control{"ignore the window's bounds", []edit{{predicate, "true"}}}
}

// marksCounted is the copy of a file that counts every stamped line, the marks among them, in
// place of the lines of its own event.
func marksCounted(eventPredicate string) control {
	return control{"count every stamped line, the marks among them, not the file's own event alone",
		[]edit{{eventPredicate, "payload->>'line' IS NOT NULL"}}}
}

func noLineDedupe() control {
	return control{"count each entry, not each pair of lifetime id and line number",
		[]edit{{"SELECT DISTINCT ON (payload->>'lifetime_id', (payload->>'line')::UBIGINT)", "SELECT"}}}
}

func noRecordDedupe() control {
	return control{"count each entry, not each pair of lifetime id and record sequence number",
		[]edit{{"SELECT DISTINCT ON (payload->>'lifetime_id', (payload->>'record_seq')::UBIGINT)", "SELECT"}}}
}

// refusedCounted is the copy of an R10 file that reads every registration record, the refused and
// the uncommitted among them.
var refusedCounted = control{"count every registration record, not the accepted alone",
	[]edit{{"AND (payload->>'committed')::BOOLEAN AND (payload->>'status')::INTEGER = 200", ""}}}

// day is the date of every case's times.
const day = "2026-12-01"

// at is clock (15:04:05, with a fraction where it has one) on day, UTC.
func at(clock string) time.Time {
	when, err := time.Parse(time.RFC3339Nano, day+"T"+clock+"Z")
	if err != nil {
		panic(err)
	}
	return when
}

// window is an input of entries over the window 10:00 to 11:00.
func window(entries ...linequery.Entry) linequery.Input {
	return linequery.Input{WindowStart: at("10:00:00"), WindowEnd: at("11:00:00"), Entries: entries}
}

func received(e linequery.Entry, clock string) linequery.Entry {
	e.Received = at(clock)
	return e
}

type lifetime struct {
	program, replica, id string
	start                time.Time
}

var (
	listenerA = lifetime{"listener", "listener-a", strings.Repeat("1", 32), at("09:00:00")}
	listenerB = lifetime{"listener", "listener-b", strings.Repeat("2", 32), at("09:00:00")}
	dispatchA = lifetime{"dispatch", "dispatch-0", strings.Repeat("3", 32), at("09:00:00")}
	dispatchB = lifetime{"dispatch", "dispatch-1", strings.Repeat("4", 32), at("09:00:00")}
	receiverA = lifetime{"intake-receiver", "intake-receiver-0", strings.Repeat("5", 32), at("09:00:00")}
	daemonA   = lifetime{"daemon", "daemon-0", strings.Repeat("6", 32), at("09:00:00")}
)

// line is one line as eventline's handler writes it: the handler's keys, the stamp, the line
// number, then keys, names and values in turn.
func (l lifetime) line(n int, clock, event string, keys ...any) linequery.Entry {
	payload := map[string]any{
		"time":           at(clock).Format(time.RFC3339Nano),
		"severity":       "INFO",
		"message":        event,
		"event":          event,
		"program":        l.program,
		"replica":        l.replica,
		"lifetime_id":    l.id,
		"lifetime_start": l.start.Format(time.RFC3339),
		"line":           n,
	}
	return entry(payload, keys)
}

// record is one of R10's records as the listener's logger writes it, then keys.
func (l lifetime) record(seq int, clock, kind string, keys ...any) linequery.Entry {
	payload := map[string]any{
		"time":           at(clock).Format(time.RFC3339Nano),
		"level":          "INFO",
		"msg":            "envoy census record",
		"kind":           kind,
		"record_seq":     seq,
		"replica":        l.replica,
		"lifetime_id":    l.id,
		"lifetime_start": l.start.Format(time.RFC3339),
	}
	return entry(payload, keys)
}

func entry(payload map[string]any, keys []any) linequery.Entry {
	if len(keys)%2 != 0 {
		panic(fmt.Sprintf("keys %v are no list of names and values", keys))
	}
	for i := 0; i < len(keys); i += 2 {
		payload[keys[i].(string)] = keys[i+1]
	}
	text, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return linequery.Entry{Line: string(text)}
}

func (l lifetime) delivery(n int, clock string, seq int, family, kind, recipient, outcome string) linequery.Entry {
	return l.line(n, clock, "envoy.delivery", "stream_seq", seq, "subject_family", family,
		"recipient_kind", kind, "recipient", recipient, "outcome", outcome, "delivery_count", 1)
}

// expired is R3's line over many messages: a gone session's owed messages, which names no sequence.
func (l lifetime) expired(n int, clock, session string, messages int) linequery.Entry {
	return l.line(n, clock, "envoy.delivery", "messages", messages, "recipient_kind", "session",
		"recipient", session, "outcome", "expired", "reason", "session_gone")
}

func (l lifetime) durableAck(n int, clock, durable string, seq int, family, outcome string) linequery.Entry {
	return l.line(n, clock, "envoy.durable_ack", "durable", durable, "stream_seq", seq,
		"subject_family", family, "outcome", outcome, "delivery_count", 1)
}

// mark is a mark line, then keys: the listener's carries roles_held.
func (l lifetime) mark(n int, clock string, keys ...any) linequery.Entry {
	return l.line(n, clock, "envoy.mark", append([]any{"last_line", n - 1}, keys...)...)
}

// webhook is R4's webhook line; an empty observation is no key at all.
func (l lifetime) webhook(n int, clock, route, event, action, hook, result string, bodyBytes int, observation string) linequery.Entry {
	keys := []any{"route", route, "webhook_event", event, "action", action, "hook", hook, "result", result, "body_bytes", bodyBytes}
	if observation != "" {
		keys = append(keys, "observation", observation)
	}
	return l.line(n, clock, "envoy.webhook", keys...)
}

func (l lifetime) deregistration(n int, clock, result, caller string) linequery.Entry {
	return l.line(n, clock, "envoy.deregistration", "result", result, "caller", caller)
}

func (l lifetime) sessionStart(n int, clock, session string) linequery.Entry {
	return l.line(n, clock, "envoy.session_start", "session", session, "how", "registered")
}

func (l lifetime) sessionEnd(n int, clock, session, how string) linequery.Entry {
	return l.line(n, clock, "envoy.session_end", "session", session, "how", how)
}

func (l lifetime) roleSend(n int, clock, path, role, class, caller string) linequery.Entry {
	return l.line(n, clock, "envoy.role_send", "path", path, "role", role, "caller_class", class, "caller", caller)
}

// outbox is Dispatch's role-send line for the role route route of event, whose role is route.
func (l lifetime) outbox(n int, clock, event, route string) linequery.Entry {
	return l.line(n, clock, "envoy.role_send", "path", "outbox", "role", route, "caller_class", "dispatch",
		"caller", "dispatch", "event_id", event, "role_route", route, "actor", "session-x")
}

func (l lifetime) apiError(n int, clock, family string, code int, caller string) linequery.Entry {
	return l.line(n, clock, "envoy.jetstream_api_error", "family", family, "code", code, "caller", caller)
}

// registration is R10's registration record of a decoded body that status answered.
func (l lifetime) registration(seq int, clock string, status int, session string, topics int, emptyInstance bool) linequery.Entry {
	keys := []any{"committed", true, "status", status, "body", "decoded", "session_id", session,
		"plugin", "pi-envoy", "plugin_version", "1.0.0", "topics", topics, "resume", false,
		"client_instance_id_empty", emptyInstance}
	if status != 200 {
		keys = append(keys, "refusal_code", "SESSION_BINDING")
	}
	return l.record(seq, clock, "registration", keys...)
}

func (l lifetime) undecoded(seq int, clock string) linequery.Entry {
	return l.record(seq, clock, "registration", "committed", true, "status", 400, "body", "undecoded")
}

// stopping is R10's stopping record.
func (l lifetime) stopping(seq int, clock string, shutdownCompleted, servesRelaySockets bool, open int) linequery.Entry {
	keys := []any{"shutdown_completed", shutdownCompleted, "serves_relay_sockets", servesRelaySockets}
	if servesRelaySockets {
		keys = append(keys, "relay_sockets_open", open)
	}
	return l.record(seq, clock, "stopping", keys...)
}

func stored(seq uint64, clock, subject, family string, dataBytes uint64) linequery.StoredMessage {
	return linequery.StoredMessage{Seq: seq, Time: at(clock), Subject: subject, Family: family, DataBytes: dataBytes}
}

func consumer(read, name string, delivered uint64, filters []string, metadata map[string]string) linequery.Consumer {
	return linequery.Consumer{ReadTime: at(read), Name: name, Created: at("09:00:00"), Filters: filters,
		Metadata: metadata, DeliveredStreamSeq: delivered}
}

// fillerFile is the entries in each of the copy's first 32 files in a rare case: 20,512 in all,
// past the 20,480 records of the first 32 files that DuckDB samples to work out a schema.
const fillerFile = 641

// fillers are 32 files of the copy's other entries: production listener lines in slog's form,
// as the captured entry holds one, that no query file counts.
var fillers = sync.OnceValue(func() []linequery.Entry {
	line := linequery.Entry{Line: `{"time":"` + day + `T10:00:01Z","level":"INFO","msg":"<msg>","instance":"<instance>",` +
		`"machine_id":"<machine_id>","outcome":"<outcome>","status":0,"ts":"` + day + `T10:00:01Z"}`}
	entries := make([]linequery.Entry, 32*fillerFile)
	for i := range entries {
		entries[i] = line
	}
	return entries
})

// rare is the case of in's entries placed after the fillers, in the copy's 33rd file.
func rare(in linequery.Input, want ...string) queryCase {
	in.Entries = append(slices.Clone(fillers()), in.Entries...)
	in.EntriesPerFile = fillerFile
	return queryCase{
		name:     "an entry of a rare kind after more than 20,480 others, in the copy's 33rd file, is read",
		in:       in,
		want:     want,
		controls: []control{sampled},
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

// The edits of the copies of recipients.sql and fanout_bytes.sql, which work out the recipients
// alike.
var (
	holderAdded = control{"add the holder's consumer of a forward to a role, so the forward counts twice",
		[]edit{{"WHEN m.session IS NOT NULL AND m.by_own_agent_subject AND m.seq IN", "WHEN false AND m.seq IN"}}}
	linesInWindow = control{"apply the window to the lines as well, so a delivery after the window's end drops", []edit{{
		"FROM entries\n    WHERE payload->>'event' IN ('envoy.delivery', 'envoy.durable_ack')",
		"FROM entries, window_bounds\n    WHERE written_at >= window_start AND written_at < window_end AND payload->>'event' IN ('envoy.delivery', 'envoy.durable_ack')",
	}}}
	storedWindow = noWindow("s.time >= window_start AND s.time < window_end")
)

// recipientsRow is recipients.sql's row of a family and a recipient kind.
func recipientsRow(family, kind string, messages, recipients int) string {
	return fmt.Sprintf(`{"part":"recipients","family":%q,"recipient_kind":%q,"messages":%d,"recipients":%d,"consumer":null,"reason":null}`,
		family, kind, messages, recipients)
}

// leftOutRow is recipients.sql's row of a consumer left out for messages messages.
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
					[]edit{{"m.session IS NOT NULL AND m.by_own_agent_subject AND m.seq IN", "m.session IS NOT NULL AND m.seq IN"}}},
			},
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
				l.deregistration(1, "10:01:00", "deleted", "session"),
				l.deregistration(2, "10:02:00", "deleted", "session"),
				l.deregistration(3, "10:03:00", "kept_another_instance", "session"),
				l.deregistration(4, "10:04:00", "deleted", "daemon_clean_stop"),
				l.deregistration(5, "10:05:00", "abandoned", "session"),
				l.mark(6, "10:06:00", "roles_held", 1),
			),
			want: []string{
				`{"result":"abandoned","caller":"session","deregistrations":1}`,
				`{"result":"deleted","caller":"daemon_clean_stop","deregistrations":1}`,
				`{"result":"deleted","caller":"session","deregistrations":2}`,
				`{"result":"kept_another_instance","caller":"session","deregistrations":1}`,
			},
			controls: []control{marksCounted("payload->>'event' = 'envoy.deregistration'"), topLevel},
		},
		{
			name:     "a deregistration line the copy holds twice counts once, by its lifetime id and line number",
			in:       window(l.deregistration(1, "10:01:00", "deleted", "session"), l.deregistration(1, "10:01:00", "deleted", "session")),
			want:     []string{`{"result":"deleted","caller":"session","deregistrations":1}`},
			controls: []control{noLineDedupe()},
		},
		{
			name: "a deregistration counts in the window that holds its line's own timestamp",
			in: window(
				l.deregistration(1, "09:59:59", "deleted", "session"),
				received(l.deregistration(2, "10:30:00", "deleted", "session"), "11:00:05"),
				l.deregistration(3, "11:00:00", "deleted", "session"),
			),
			want:     []string{`{"result":"deleted","caller":"session","deregistrations":1}`},
			controls: []control{written, receiveTime},
		},
		rare(window(l.deregistration(1, "10:30:00", "deleted", "session")),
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

// gapRow is line_gaps.sql's row of the lost lines first to last of l, between its kept lines at
// from and to, within the window.
func gapRow(l lifetime, first, last int, from, to string) string {
	return fmt.Sprintf(`{"program":%q,"replica":%q,"lifetime_id":%q,"first_missing":%d,"last_missing":%d,"span_start":"%s %s+00","span_end":"%s %s+00"}`,
		l.program, l.replica, l.id, first, last, day, from, day, to)
}

func lineGapsCases() []queryCase {
	l := listenerA
	return []queryCase{
		{
			name: "a lost line is a gap in its lifetime's sequence, which runs through every kind of line and the marks",
			in: window(
				l.delivery(1, "10:01:00", 1, "issue", "session", "session-a", "received"),
				l.webhook(2, "10:02:00", "github", "push", "", "1234", "stored", 700, ""),
				l.mark(3, "10:03:00", "roles_held", 1),
				l.roleSend(5, "10:05:00", "publish", "reviewer", "session", "session-a"),
				l.mark(6, "10:06:00", "roles_held", 1),
				l.sessionStart(9, "10:09:00", "session-a"),
				l.record(1, "10:04:00", "process"),
				listenerB.deregistration(1, "10:01:00", "deleted", "session"),
				listenerB.mark(2, "10:02:00", "roles_held", 1),
				listenerB.apiError(3, "10:03:00", "CONSUMER.INFO", 10014, "bus.consumerInfo"),
				dispatchA.durableAck(1, "10:01:00", "delivery-events", 1, "issue", "ack"),
				dispatchA.outbox(3, "10:03:00", "event-1", "reviewer"),
			),
			want: []string{
				gapRow(dispatchA, 2, 2, "10:01:00", "10:03:00"),
				gapRow(l, 4, 4, "10:03:00", "10:05:00"),
				gapRow(l, 7, 8, "10:06:00", "10:09:00"),
			},
			controls: []control{{"leave the marks out of the sequence", []edit{{"        'envoy.mark',\n", ""}}}, topLevel},
		},
		{
			name: "a gap whose kept neighbours lie on both sides of a window bound is named, and one wholly outside the window is not",
			in: window(
				l.sessionStart(10, "09:56:00", "session-a"),
				l.mark(12, "09:58:00", "roles_held", 1),
				l.sessionStart(13, "09:59:00", "session-a"),
				l.sessionStart(15, "10:02:00", "session-a"),
				l.mark(16, "10:10:00", "roles_held", 1),
				l.sessionStart(17, "10:20:00", "session-a"),
				l.mark(18, "10:30:00", "roles_held", 1),
				l.sessionStart(19, "10:40:00", "session-a"),
				l.sessionStart(20, "10:58:00", "session-a"),
				l.mark(22, "11:01:00", "roles_held", 1),
				l.sessionStart(23, "11:02:00", "session-a"),
				l.sessionStart(25, "11:04:00", "session-a"),
			),
			want: []string{
				gapRow(l, 14, 14, "10:00:00", "10:02:00"),
				gapRow(l, 21, 21, "10:58:00", "11:00:00"),
			},
			controls: []control{
				{"look for gaps only between kept lines inside the window", []edit{{
					"FROM entries\n    WHERE payload->>'event' IN (",
					"FROM entries, window_bounds\n    WHERE written_at >= window_start AND written_at < window_end AND payload->>'event' IN (",
				}}},
				{"ignore the window's bounds", []edit{{"AND greatest(written_at, window_start) < least(next_written_at, window_end)", ""}}},
			},
		},
		rare(window(
			l.delivery(1, "10:01:00", 1, "issue", "session", "session-a", "received"),
			l.expired(3, "10:30:00", "session-b", 3),
			l.delivery(4, "10:31:00", 2, "issue", "session", "session-a", "received"),
		), gapRow(l, 2, 2, "10:01:00", "10:30:00")),
	}
}

// spanRow is record_gaps_tails.sql's row of an unproven span of l within the window.
func spanRow(kind string, l lifetime, from, to string) string {
	return fmt.Sprintf(`{"kind":%q,"replica":%q,"lifetime_id":%q,"first_missing":null,"last_missing":null,"span_start":"%s %s+00","span_end":"%s %s+00"}`,
		kind, l.replica, l.id, day, from, day, to)
}

func recordGapsTailsCases() []queryCase {
	listener := func(replica, id, start string) lifetime {
		return lifetime{"listener", replica, strings.Repeat(id, 16), at(start)}
	}
	l1, l2, l3, l4, l5 := listener("listener-1", "a1", "09:50:00"), listener("listener-2", "a2", "09:30:00"),
		listener("listener-3", "a3", "10:10:00"), listener("listener-4", "a4", "11:02:00"), listener("listener-5", "a5", "09:00:00")
	l6, l7, l7next := listener("listener-6", "b6", "09:00:00"), listener("listener-7", "b7", "09:00:00"), listener("listener-7", "c7", "10:45:20")
	l8, l9 := listener("listener-8", "b8", "09:00:00"), listener("listener-9", "b9", "09:00:00")
	l10, l10next := listener("listener-10", "d1", "09:00:00"), listener("listener-10", "d2", "10:20:00")
	l11 := listener("listener-11", "e1", "09:00:00")
	return []queryCase{
		{
			name: "a lost record is a gap, and a lifetime's start with none of it kept before the window is unproven from the later of the window's start and its own",
			in: window(
				l1.record(10, "09:56:00", "process"),
				l1.registration(11, "09:58:00", 200, "session-a", 1, false),
				l1.record(13, "10:20:00", "process"),
				l1.sessionStart(1, "10:30:00", "session-a"),
				l1.record(14, "10:59:00", "process"),
				l1.record(15, "11:01:00", "process"),
				l2.record(40, "10:05:00", "process"),
				l2.record(41, "10:30:00", "process"),
				l2.record(42, "11:02:00", "process"),
				l3.record(2, "10:11:00", "process"),
				l3.record(3, "10:40:00", "process"),
				l3.record(4, "11:03:00", "process"),
				l4.record(2, "11:03:00", "process"),
				l5.record(100, "09:58:00", "process"),
				l5.record(101, "10:30:00", "process"),
			),
			want: []string{
				fmt.Sprintf(`{"kind":"gap","replica":"listener-1","lifetime_id":%q,"first_missing":12,"last_missing":12,"span_start":"%s 10:00:00+00","span_end":"%s 10:20:00+00"}`,
					l1.id, day, day),
				spanRow("unproven_start", l2, "10:00:00", "10:05:00"),
				spanRow("unproven_start", l3, "10:10:00", "10:11:00"),
				spanRow("unproven_tail", l5, "10:30:00", "11:00:00"),
			},
			controls: []control{
				{"drop the entries after the window before reading gaps and tails", []edit{{
					"FROM entries\n    WHERE payload->>'msg' = 'envoy census record'",
					"FROM entries, window_bounds\n    WHERE written_at < window_end AND payload->>'msg' = 'envoy census record'",
				}}},
				{"drop the entries before the window before reading gaps and tails", []edit{{
					"FROM entries\n    WHERE payload->>'msg' = 'envoy census record'",
					"FROM entries, window_bounds\n    WHERE written_at >= window_start AND payload->>'msg' = 'envoy census record'",
				}}},
				{"start each unproven span at the window's start alone", []edit{{"greatest(window_start, lifetime_start)", "window_start"}}},
				{"take a lifetime's first kept record in the window as its start", []edit{{"greatest(window_start, lifetime_start)", "first_kept_at"}}},
				topLevel,
			},
		},
		{
			name: "a stopping record starts a tail of 60 seconds, or to the replica's next lifetime, unless Shutdown completed with no relay socket open",
			in: window(
				l6.record(18, "09:59:00", "process"),
				l6.record(19, "10:39:00", "process"),
				l6.stopping(20, "10:40:00", true, true, 1),
				l6.record(21, "10:40:05", "relay_socket_closed", "pairing", 1, "session_id", "session-a", "ended_by", "listener", "code", 1001, "reason", "stopping"),
				l7.record(28, "09:59:00", "process"),
				l7.record(29, "10:44:00", "process"),
				l7.stopping(30, "10:45:00", false, false, 0),
				l7next.record(1, "10:45:21", "process"),
				l7next.record(2, "11:02:00", "process"),
				l8.record(48, "09:59:00", "process"),
				l8.record(49, "10:49:00", "process"),
				l8.stopping(50, "10:50:00", true, false, 0),
				l9.record(58, "09:59:00", "process"),
				l9.record(59, "10:54:00", "process"),
				l9.stopping(60, "10:55:00", true, true, 0),
			),
			want: []string{
				spanRow("unproven_tail", l6, "10:40:00", "10:41:00"),
				spanRow("unproven_tail", l7, "10:45:00", "10:45:20"),
			},
			controls: []control{
				{"start a tail at every stopping record", []edit{{"shutdown_completed AND (NOT serves_relay_sockets OR relay_sockets_open = 0)", "false"}}},
				{"start no tail at a stopping record whose Shutdown failed", []edit{{
					"shutdown_completed AND (NOT serves_relay_sockets OR relay_sockets_open = 0)", "(NOT serves_relay_sockets OR relay_sockets_open = 0)",
				}}},
				{"end each tail at its stopping record", []edit{{"s.stopped_at + INTERVAL 60 SECOND", "s.stopped_at"}}},
			},
		},
		{
			name: "a lifetime with no kept stopping record is unproven from its last kept record to the start of its replica's next lifetime, or the window's end",
			in: window(
				l10.record(4, "09:59:30", "process"),
				l10.record(5, "10:00:30", "process"),
				l10next.record(1, "10:20:01", "process"),
				l10next.record(2, "11:01:00", "process"),
			),
			want:     []string{spanRow("unproven_tail", l10, "10:00:30", "10:20:00")},
			controls: []control{{"end a tail at the window's end alone", []edit{{"coalesce(n.next_start, window_end)", "window_end"}}}},
		},
		rare(window(
			l11.record(1, "09:59:00", "process"),
			l11.stopping(2, "10:30:00", false, false, 0),
		), spanRow("unproven_tail", l11, "10:30:00", "10:31:00")),
	}
}
