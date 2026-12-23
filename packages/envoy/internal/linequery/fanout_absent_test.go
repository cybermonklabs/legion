package linequery_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/linequery"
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

func recordAt(e linequery.Entry, when time.Time) linequery.Entry {
	var payload map[string]any
	if err := json.Unmarshal([]byte(e.Line), &payload); err != nil {
		panic(err)
	}
	payload["time"] = when.Format(time.RFC3339Nano)
	return entry(payload, nil)
}

// registryKeeps is how long the session bucket keeps an entry after its last registration,
// session.BucketMaxAge, which this package does not import.
const registryKeeps = 2 * time.Hour

// registryReads is the registry read each minute from from to to: each session's entry with its
// latest update at or before the read, while the bucket keeps it.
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

func fanOutAbsentPopulation(t *testing.T) {
	start := at("00:00:00")
	live := lifetime{"listener", "live", "live-records", start.Add(-73 * time.Hour)}
	ended := lifetime{"listener", "ended", "ended-records", start.Add(-time.Hour)}
	gap := lifetime{"listener", "gap", "gap-records", start.Add(-time.Hour)}
	reg := func(l lifetime, seq int, before time.Duration, session string) linequery.Entry {
		return recordAt(l.registration(seq, "00:00:00", 200, session, 1, false), start.Add(-before))
	}
	record := func(l lifetime, seq int, offset time.Duration, kind string, keys ...any) linequery.Entry {
		return recordAt(l.record(seq, "00:00:00", kind, keys...), start.Add(offset))
	}
	registryAt := func(session string, before time.Duration) linequery.RegistryEntry {
		return linequery.RegistryEntry{ReadTime: start, SessionID: session, UpdatedAt: start.Add(-before)}
	}
	measured := linequery.Input{
		WindowStart: start,
		WindowEnd:   start.Add(24 * time.Hour),
		Entries: []linequery.Entry{
			reg(live, 1, 72*time.Hour+time.Second, "outside-72-hours"),
			reg(live, 2, 48*time.Hour, "seen-48-hours-ago"),
			record(live, 3, -30*time.Minute, "relay_socket_opened", "session_id", "open-socket", "pairing", 1),
			record(live, 4, -29*time.Minute, "relay_socket_opened", "session_id", "closed-socket", "pairing", 2),
			reg(live, 5, 301*time.Second, "registration-301"),
			reg(live, 6, 300*time.Second, "registration-300"),
			reg(live, 7, 299*time.Second, "registration-299"),
			record(live, 8, -time.Second, "relay_socket_closed", "session_id", "closed-socket", "pairing", 2, "ended_by", "client_or_connection"),
			record(live, 9, 24*time.Hour+time.Minute, "process"),
			record(ended, 1, -30*time.Minute, "relay_socket_opened", "session_id", "ended-process-socket", "pairing", 1),
			record(ended, 2, -time.Second, "process"),
			reg(gap, 1, 20*time.Minute, "registry-fresh"),
			reg(gap, 2, 20*time.Minute, "registry-stale"),
			record(gap, 3, -10*time.Minute, "process"),
			record(gap, 5, 5*time.Minute, "process"),
			record(gap, 6, 24*time.Hour+time.Minute, "stopping", "shutdown_completed", true, "serves_relay_sockets", false),
		},
		// The registry holds each session's registrations: the accepted ones above, and in the gap
		// lifetime's unproven span the later ones of registry-fresh and registry-stale and the one
		// of registry-only, which no kept record shows.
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
	minute := linequery.Input{
		WindowStart: start,
		WindowEnd:   start.Add(time.Minute),
		Entries: []linequery.Entry{
			reg(gap, 1, 20*time.Minute, "registry-fresh"),
			reg(gap, 2, 20*time.Minute, "registry-stale"),
			record(gap, 3, -10*time.Minute, "process"),
			record(gap, 5, 5*time.Minute, "process"),
		},
	}
	refreshed, registryOnly := minute, minute
	refreshed.Registry = []linequery.RegistryEntry{registryAt("registry-fresh", 2*time.Minute), registryAt("registry-stale", 10*time.Minute)}
	registryOnly.Registry = []linequery.RegistryEntry{registryAt("registry-only", 10*time.Minute)}
	// probe is a window of 7 minutes over records and registry entries.
	probe := func(records []linequery.Entry, registry ...linequery.RegistryEntry) linequery.Input {
		return linequery.Input{WindowStart: start, WindowEnd: start.Add(7 * time.Minute), Entries: records, Registry: registry}
	}
	gapNext := lifetime{"listener", "gap", "gap-next-records", start.Add(-5 * time.Minute)}
	proved := lifetime{"listener", "proved", "proved-records", start.Add(-time.Hour)}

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
				{"ignore whether the socket's process records still run", []edit{{"AND p.written_at >= m.minute", ""}}},
				{"look back 24 hours instead of 72", []edit{{"r.written_at >= m.minute - INTERVAL 72 HOUR", "r.written_at >= m.minute - INTERVAL 24 HOUR"}}},
				{"ignore the 72-hour seen bound", []edit{{"r.written_at >= m.minute - INTERVAL 72 HOUR", "true"}}},
				readNoRegistry,
				registryPresenceAlone,
			},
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
			in:       probe([]linequery.Entry{record(gap, 2, 5*time.Minute, "process")}, registryAt("registry-only", 10*time.Minute)),
			want:     absentRows(start, absentRun{7, 1}),
			controls: []control{readNoRegistry},
		},
		{
			// The killed lifetime's tail ends where its replica's next lifetime starts, 5 minutes
			// before the window, so the entry updated 3 minutes before it is not in the tail.
			name: "a killed process's tail takes the registry's entries up to its replica's next lifetime",
			in: probe([]linequery.Entry{
				record(gap, 1, -20*time.Minute, "process"),
				record(gapNext, 1, -5*time.Minute, "process"),
				record(gapNext, 2, 8*time.Minute, "process"),
			}, registryAt("registry-only", 10*time.Minute), registryAt("after-the-next-start", 3*time.Minute)),
			want:     absentRows(start, absentRun{7, 1}),
			controls: []control{readNoRegistry, tailAtWindowEnd},
		},
		{
			name: "a tail after an incomplete stopping record takes the registry's entries for 60 seconds",
			in: probe([]linequery.Entry{
				record(gap, 1, -20*time.Minute, "process"),
				record(gap, 2, -30*time.Second, "stopping", "shutdown_completed", false, "serves_relay_sockets", false),
			}, registryAt("registry-only", 10*time.Second)),
			want:     absentRows(start, absentRun{5, 0}, absentRun{2, 1}),
			controls: []control{readNoRegistry, tailAtStop},
		},
		{
			name: "a proved span ignores registry entries",
			in: linequery.Input{
				WindowStart: start,
				WindowEnd:   start.Add(time.Minute),
				Entries: []linequery.Entry{
					reg(proved, 1, 20*time.Minute, "stale"),
					record(proved, 2, time.Minute, "stopping", "shutdown_completed", true, "serves_relay_sockets", false),
				},
				Registry: []linequery.RegistryEntry{registryAt("stale", 2*time.Minute)},
			},
			want: absentRows(start, absentRun{1, 1}),
			controls: []control{{"substitute every registry entry", []edit{{
				"WHERE EXISTS (\n        SELECT 1 FROM spans s",
				"WHERE true OR EXISTS (\n        SELECT 1 FROM spans s",
			}}}},
		},
	})
}
