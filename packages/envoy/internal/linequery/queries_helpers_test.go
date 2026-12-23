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

func (l lifetime) deregistration(n int, clock, result, caller string, callerGone bool) linequery.Entry {
	return l.line(n, clock, "envoy.deregistration", "result", result, "caller", caller, "caller_gone", callerGone)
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
