package linequery_test

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/linequery"
)

type absentRun struct {
	minutes int
	absent  int
}

func absentRows(start time.Time, runs ...absentRun) []string {
	var rows []string
	for _, run := range runs {
		for range run.minutes {
			rows = append(rows, fmt.Sprintf(`{"minute":%q,"absent":%d}`, start.UTC().Format("2006-01-02 15:04:05+00"), run.absent))
			start = start.Add(time.Minute)
		}
	}
	return rows
}

const registryKeeps = 2 * time.Hour

func registryReads(from, to time.Time, updates map[string][]time.Time) []linequery.RegistryEntry {
	var rows []linequery.RegistryEntry
	for read := from; read.Before(to); read = read.Add(time.Minute) {
		for _, session := range slices.Sorted(maps.Keys(updates)) {
			var latest time.Time
			for _, at := range updates[session] {
				if !at.After(read) && at.After(latest) {
					latest = at
				}
			}
			if !latest.IsZero() && read.Before(latest.Add(registryKeeps)) {
				rows = append(rows, linequery.RegistryEntry{ReadTime: read, SessionID: session, UpdatedAt: latest})
			}
		}
	}
	return rows
}

func TestTheFanOutNumbersOfAbsentPopulation(t *testing.T) {
	start := at("00:00:00")
	live := lifetime{"listener", "live", "live-records", start.Add(-73 * time.Hour)}
	ended := lifetime{"listener", "ended", "ended-records", start.Add(-time.Hour)}
	gap := lifetime{"listener", "gap", "gap-records", start.Add(-time.Hour)}
	record := func(l lifetime, seq int, offset time.Duration, kind string, keys ...any) linequery.Entry {
		return l.recordAt(seq, start.Add(offset), kind, keys...)
	}
	reg := func(l lifetime, seq int, offset time.Duration, session string) linequery.Entry {
		return l.registrationAt(seq, start.Add(offset), 200, session, 1, false)
	}
	registryAt := func(session string, offset time.Duration) linequery.RegistryEntry {
		return linequery.RegistryEntry{ReadTime: start, SessionID: session, UpdatedAt: start.Add(offset)}
	}
	gapRecords := []linequery.Entry{
		reg(gap, 1, -20*time.Minute, "registry-fresh"),
		reg(gap, 2, -20*time.Minute, "registry-stale"),
		record(gap, 3, -10*time.Minute, "process"),
		record(gap, 5, 5*time.Minute, "process"),
	}
	measured := linequery.Input{
		WindowStart: start,
		WindowEnd:   start.Add(24 * time.Hour),
		Entries: slices.Concat([]linequery.Entry{
			reg(live, 1, -72*time.Hour-time.Second, "outside-72-hours"),
			reg(live, 2, -48*time.Hour, "seen-48-hours-ago"),
			record(live, 3, -30*time.Minute, "relay_socket_opened", "session_id", "open-socket", "pairing", 1),
			record(live, 4, -29*time.Minute, "relay_socket_opened", "session_id", "closed-socket", "pairing", 2),
			reg(live, 5, -301*time.Second, "registration-301"),
			reg(live, 6, -300*time.Second, "registration-300"),
			reg(live, 7, -299*time.Second, "registration-299"),
			record(live, 8, -time.Second, "relay_socket_closed", "session_id", "closed-socket", "pairing", 2, "ended_by", "client_or_connection"),
			record(live, 9, 24*time.Hour+time.Minute, "process"),
			record(ended, 1, -30*time.Minute, "relay_socket_opened", "session_id", "ended-process-socket", "pairing", 1),
			record(ended, 2, -time.Second, "process"),
		}, gapRecords, []linequery.Entry{
			record(gap, 6, 24*time.Hour+time.Minute, "stopping", "shutdown_completed", true, "serves_relay_sockets", false),
		}),
		Registry: registryReads(start.Add(-72*time.Hour), start.Add(24*time.Hour), map[string][]time.Time{
			"outside-72-hours":  {start.Add(-72*time.Hour - time.Second)},
			"seen-48-hours-ago": {start.Add(-48 * time.Hour)},
			"registration-301":  {start.Add(-301 * time.Second)},
			"registration-300":  {start.Add(-300 * time.Second)},
			"registration-299":  {start.Add(-299 * time.Second)},
			"registry-fresh":    {start.Add(-20 * time.Minute), start.Add(-2 * time.Minute)},
			"registry-stale":    {start.Add(-20 * time.Minute), start.Add(-10 * time.Minute)},
			"registry-only":     {start.Add(-10 * time.Minute)},
		}),
	}
	minute := linequery.Input{WindowStart: start, WindowEnd: start.Add(time.Minute), Entries: gapRecords}
	refreshed, registryOnly := minute, minute
	refreshed.Registry = []linequery.RegistryEntry{registryAt("registry-fresh", -2*time.Minute), registryAt("registry-stale", -10*time.Minute)}
	registryOnly.Registry = []linequery.RegistryEntry{registryAt("registry-only", -10*time.Minute)}
	probe := func(records []linequery.Entry, registry ...linequery.RegistryEntry) linequery.Input {
		return linequery.Input{WindowStart: start, WindowEnd: start.Add(7 * time.Minute), Entries: records, Registry: registry}
	}
	gapNext := lifetime{"listener", "gap", "gap-next-records", start.Add(-5 * time.Minute)}
	proved := lifetime{"listener", "proved", "proved-records", start.Add(-time.Hour)}
	closing := lifetime{"listener", "closing", "closing-records", start.Add(-time.Hour)}
	twice := lifetime{"listener", "twice", "twice-records", start.Add(-73 * time.Hour)}

	readNoRegistry := control{"read no registry read", []edit{{"WHERE EXISTS (\n        SELECT 1 FROM spans s", "WHERE false AND EXISTS (\n        SELECT 1 FROM spans s"}}}
	registryPresenceAlone := control{"use registry updated_at for presence alone", []edit{{
		"FROM registrations\n    UNION\n    SELECT written_at, session_id\n    FROM records",
		"FROM accepted\n    UNION\n    SELECT written_at, session_id\n    FROM records",
	}}}
	runCases(t, "absent_population.sql", []queryCase{
		{
			name: "each minute counts seen sessions without a live registration or running socket",
			in:   measured,
			want: absentRows(start, absentRun{1, 6}, absentRun{3, 8}, absentRun{1436, 9}),
			controls: []control{
				{"take presence from relay sockets alone", []edit{{"WHERE written_at <= minute", "WHERE false AND written_at <= minute"}}},
				{"count any earlier registration as present", []edit{{"AND written_at >= minute - INTERVAL 300 SECOND", ""}}},
				{"take the live window as under 300 seconds", []edit{{"written_at >= minute - INTERVAL 300 SECOND", "written_at > minute - INTERVAL 300 SECOND"}}},
				{"ignore whether the socket's lifetime still runs", []edit{{"AND p.written_at >= m.minute", ""}}},
				{"look back 24 hours instead of 72", []edit{{"written_at + INTERVAL 72 HOUR AS seen_to", "written_at + INTERVAL 24 HOUR AS seen_to"}}},
				{"ignore the 72-hour seen bound", []edit{{"written_at + INTERVAL 72 HOUR AS seen_to", "'infinity'::TIMESTAMPTZ AS seen_to"}}},
				readNoRegistry,
				registryPresenceAlone,
			},
		},
		{
			name: "an open socket whose closed record after the minute is its lifetime's last kept record keeps its session present to the close",
			in: probe([]linequery.Entry{
				record(closing, 1, -20*time.Second, "process"),
				record(closing, 2, -10*time.Second, "relay_socket_opened", "session_id", "closed-after-the-minute", "pairing", 1),
				record(closing, 3, 10*time.Second, "relay_socket_closed", "session_id", "closed-after-the-minute", "pairing", 1, "ended_by", "client_or_connection"),
			}),
			want: absentRows(start, absentRun{1, 0}, absentRun{6, 1}),
			controls: []control{{"take only a process or stopping record to show the socket's lifetime still runs", []edit{{
				"p.lifetime_id = o.lifetime_id AND p.written_at >= m.minute",
				"p.lifetime_id = o.lifetime_id AND p.kind IN ('process', 'stopping') AND p.written_at >= m.minute",
			}}}},
		},
		{
			name: "a socket closed at the minute itself keeps its session present at that minute",
			in: probe([]linequery.Entry{
				record(closing, 1, -20*time.Second, "process"),
				record(closing, 2, -10*time.Second, "relay_socket_opened", "session_id", "closed-at-the-minute", "pairing", 1),
				record(closing, 3, 0, "relay_socket_closed", "session_id", "closed-at-the-minute", "pairing", 1, "ended_by", "client_or_connection"),
				record(closing, 4, 8*time.Minute, "process"),
			}),
			want:     absentRows(start, absentRun{1, 0}, absentRun{6, 1}),
			controls: []control{{"take a socket closed at the minute as closed before it", []edit{{"c.written_at < m.minute", "c.written_at <= m.minute"}}}},
		},
		{
			name: "an event line after a lifetime's last kept record does not show that its socket still runs",
			in: probe([]linequery.Entry{
				record(closing, 1, -20*time.Second, "process"),
				record(closing, 2, -10*time.Second, "relay_socket_opened", "session_id", "last-record-before-the-minute", "pairing", 1),
				closing.line(1, "00:02:00", "envoy.mark", "last_line", 0),
			}),
			want: absentRows(start, absentRun{7, 1}),
			controls: []control{{"read an event line of the copy as a census record", []edit{{
				"\n    WHERE payload->>'msg' = 'envoy census record'", "",
			}}}},
		},
		{
			name: "a session goes unseen from 72 hours after a record to its next record",
			in: probe([]linequery.Entry{
				reg(twice, 1, -72*time.Hour+30*time.Second, "seen-twice"),
				reg(twice, 2, 90*time.Second, "seen-twice"),
			}),
			want: absentRows(start, absentRun{1, 1}, absentRun{6, 0}),
			controls: []control{{"join each session's records into one period", []edit{{
				"max(seen_to) OVER (PARTITION BY session_id ORDER BY seen_from ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) < seen_from", "false",
			}}}},
		},
		{
			name: "a session seen before the window and again inside it is seen from its earlier record",
			in: probe([]linequery.Entry{
				reg(twice, 1, -time.Hour, "seen-before-and-inside"),
				reg(twice, 2, 3*time.Minute, "seen-before-and-inside"),
			}),
			want: absentRows(start, absentRun{3, 1}, absentRun{4, 0}),
			controls: []control{{"start each merged period at its last record", []edit{{
				"min(seen_from) AS seen_from", "max(seen_from) AS seen_from",
			}}}},
		},
		{
			name:     "registry refresh in an unproven span restores presence but stale entries remain absent",
			in:       refreshed,
			want:     absentRows(start, absentRun{1, 1}),
			controls: []control{readNoRegistry},
		},
		{
			name:     "a stale session seen only by the registry is absent",
			in:       registryOnly,
			want:     absentRows(start, absentRun{1, 3}),
			controls: []control{registryPresenceAlone},
		},
		{
			name:     "an unproven start takes the registry's entries",
			in:       probe([]linequery.Entry{record(gap, 2, 5*time.Minute, "process")}, registryAt("registry-only", -10*time.Minute)),
			want:     absentRows(start, absentRun{7, 1}),
			controls: []control{readNoRegistry},
		},
		{
			name: "a killed process's tail takes the registry's entries up to its replica's next lifetime",
			in: probe([]linequery.Entry{
				record(gap, 1, -20*time.Minute, "process"),
				record(gapNext, 1, -5*time.Minute, "process"),
				record(gapNext, 2, 8*time.Minute, "process"),
			}, registryAt("registry-only", -10*time.Minute), registryAt("after-the-next-start", -3*time.Minute)),
			want:     absentRows(start, absentRun{7, 1}),
			controls: []control{readNoRegistry, tailAtWindowEnd},
		},
		{
			name: "a killed process's tail within the second of its replica's next start takes the registry's entries",
			in: probe([]linequery.Entry{
				record(gap, 1, -5*time.Minute+200*time.Millisecond, "process"),
				record(gapNext, 1, -5*time.Minute+800*time.Millisecond, "process"),
				record(gapNext, 2, 8*time.Minute, "process"),
			}, registryAt("lost-registration", -5*time.Minute+400*time.Millisecond)),
			want:     absentRows(start, absentRun{1, 0}, absentRun{6, 1}),
			controls: []control{readNoRegistry, tailAtNextStartRounded},
		},
		{
			name: "a tail after an incomplete stopping record takes the registry's entries for 60 seconds",
			in: probe([]linequery.Entry{
				record(gap, 1, -20*time.Minute, "process"),
				record(gap, 2, -30*time.Second, "stopping", "shutdown_completed", false, "serves_relay_sockets", false),
			}, registryAt("registry-only", -10*time.Second)),
			want:     absentRows(start, absentRun{5, 0}, absentRun{2, 1}),
			controls: []control{readNoRegistry, tailAtStop, noTailAtFailedShutdown},
		},
		{
			name: "a stopping record whose Shutdown completed with no relay socket open leaves no tail for the registry's entries",
			in: probe([]linequery.Entry{
				record(gap, 1, -20*time.Minute, "process"),
				record(gap, 2, -30*time.Second, "stopping", "shutdown_completed", true, "serves_relay_sockets", false),
			}, registryAt("registry-only", -10*time.Second)),
			want:     absentRows(start, absentRun{7, 0}),
			controls: []control{tailAtEveryStop},
		},
		{
			name: "a gap whose later kept neighbour carries the earlier time takes the registry's entries between the two times",
			in: probe([]linequery.Entry{
				record(gap, 1, -20*time.Minute, "process"),
				record(gap, 2, -8*time.Second, "process"),
				record(gap, 4, -12*time.Second, "process"),
				record(gap, 5, 10*time.Minute, "process"),
			}, registryAt("registry-only", -10*time.Second)),
			want:     absentRows(start, absentRun{5, 0}, absentRun{2, 1}),
			controls: []control{readNoRegistry, neighboursInRecordOrder, gapOfOneLost},
		},
		{
			name: "a proved span ignores registry entries",
			in: linequery.Input{
				WindowStart: start,
				WindowEnd:   start.Add(time.Minute),
				Entries: []linequery.Entry{
					reg(proved, 1, -20*time.Minute, "stale"),
					record(proved, 2, time.Minute, "stopping", "shutdown_completed", true, "serves_relay_sockets", false),
				},
				Registry: []linequery.RegistryEntry{registryAt("stale", -2*time.Minute)},
			},
			want: absentRows(start, absentRun{1, 1}),
			controls: []control{gapAtEveryNeighbour, {"substitute every registry entry", []edit{{
				"WHERE EXISTS (\n        SELECT 1 FROM spans s",
				"WHERE true OR EXISTS (\n        SELECT 1 FROM spans s",
			}}}},
		},
		{
			name: "another replica's start during a killed process's tail does not end the tail",
			in: probe([]linequery.Entry{
				record(ended, 1, -20*time.Minute, "process"),
				record(gapNext, 1, 8*time.Minute, "process"),
			}, registryAt("after-the-other-start", -3*time.Minute)),
			want:     absentRows(start, absentRun{3, 0}, absentRun{4, 1}),
			controls: []control{{"end a tail at the next start of any replica", []edit{{"n.replica = l.replica AND ", ""}}}},
		},
		{
			name:     "a registry entry from before an unproven span is not taken",
			in:       probe([]linequery.Entry{record(gap, 1, -20*time.Minute, "process")}, registryAt("before-the-tail", -30*time.Minute)),
			want:     absentRows(start, absentRun{7, 0}),
			controls: []control{{"take the registry's entries from before an unproven span too", []edit{{"AND r.updated_at >= s.span_start ", ""}}}},
		},
		{
			name: "a relay socket opened over 72 hours ago and closed since shows its session as seen by its closed record",
			in: probe([]linequery.Entry{
				record(live, 1, -72*time.Hour-time.Minute, "relay_socket_opened", "session_id", "closed-since", "pairing", 1),
				record(live, 2, -10*time.Minute, "relay_socket_closed", "session_id", "closed-since", "pairing", 1, "ended_by", "client_or_connection"),
			}),
			want: absentRows(start, absentRun{7, 1}),
			controls: []control{{"take a relay socket's session as seen by its opened record alone", []edit{{
				"IN ('relay_socket_opened', 'relay_socket_closed')", "= 'relay_socket_opened'",
			}}}},
		},
		{
			name:     "a session last seen exactly 72 hours before a minute counts as seen at that minute",
			in:       probe([]linequery.Entry{reg(live, 1, -72*time.Hour, "seen-72-hours-ago")}),
			want:     absentRows(start, absentRun{1, 1}, absentRun{6, 0}),
			controls: []control{{"take the seen window as under 72 hours", []edit{{"m.minute <= p.seen_to", "m.minute < p.seen_to"}}}},
		},
		{
			name: "a relay socket that opens after a minute leaves its session absent at that minute",
			in: probe([]linequery.Entry{
				reg(proved, 1, -10*time.Minute, "opens-later"),
				record(proved, 2, 6*time.Minute+30*time.Second, "relay_socket_opened", "session_id", "opens-later", "pairing", 1),
			}),
			want:     absentRows(start, absentRun{7, 1}),
			controls: []control{{"take a relay socket as open before its opened record", []edit{{" AND o.written_at <= m.minute", ""}}}},
		},
		{
			name: "another process's closed record with the same pairing number leaves a relay socket open",
			in: probe([]linequery.Entry{
				record(proved, 1, -10*time.Minute, "relay_socket_opened", "session_id", "open-socket", "pairing", 1),
				record(proved, 2, 8*time.Minute, "process"),
				record(live, 2, -5*time.Minute, "relay_socket_closed", "session_id", "open-socket", "pairing", 1, "ended_by", "client_or_connection"),
			}),
			want:     absentRows(start, absentRun{7, 0}),
			controls: []control{{"pair opened and closed records by pairing number alone", []edit{{" AND c.lifetime_id = o.lifetime_id\n", "\n"}}}},
		},
		{
			name: "a stopping record whose Shutdown completed with a relay socket open leaves a tail for the registry's entries",
			in: probe([]linequery.Entry{
				record(gap, 1, -10*time.Minute-30*time.Second, "stopping", "shutdown_completed", true, "serves_relay_sockets", true, "relay_sockets_open", 1),
			}, registryAt("registry-only", -10*time.Minute)),
			want: absentRows(start, absentRun{7, 1}),
			controls: []control{{"start no tail at a stopping record with a relay socket open", []edit{{
				"(NOT serves_relay_sockets OR relay_sockets_open = 0)", "true",
			}}}},
		},
		{
			name: "an unproven start takes no registry entry from before its process started",
			in:   probe([]linequery.Entry{record(gap, 2, 5*time.Minute, "process")}, registryAt("before-the-start", -70*time.Minute)),
			want: absentRows(start, absentRun{7, 0}),
			controls: []control{{"start each unproven start 72 hours before the window alone", []edit{{
				"greatest(window_start - INTERVAL 72 HOUR, lifetime_start), first_kept_at", "window_start - INTERVAL 72 HOUR, first_kept_at",
			}}}},
		},
		{
			name: "a tail after an incomplete stopping record ends where its replica's next lifetime starts",
			in: probe([]linequery.Entry{
				record(gap, 1, -5*time.Minute-10*time.Second, "stopping", "shutdown_completed", false, "serves_relay_sockets", false),
				record(gapNext, 1, 8*time.Minute, "process"),
			}, registryAt("after-the-next-start", -5*time.Minute+20*time.Second)),
			want: absentRows(start, absentRun{7, 0}),
			controls: []control{{"end a stopping record's tail 60 seconds after it alone", []edit{{
				"least(s.stopped_at + INTERVAL 60 SECOND, n.next_start)", "s.stopped_at + INTERVAL 60 SECOND",
			}}}},
		},
	})
}
