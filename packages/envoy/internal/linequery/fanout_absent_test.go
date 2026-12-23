package linequery_test

import (
	"encoding/json"
	"fmt"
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
	in := linequery.Input{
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
		Reads: map[string][]any{"registry": nil},
	}
	for minute := start.Add(-72 * time.Hour); minute.Before(in.WindowEnd); minute = minute.Add(time.Minute) {
		if minute.Before(start.Add(-10 * time.Minute)) {
			continue
		}
		for _, row := range []struct {
			session string
			before  time.Duration
		}{
			{"registry-fresh", 2 * time.Minute},
			{"registry-stale", 10 * time.Minute},
			{"registry-only", 10 * time.Minute},
		} {
			if start.Add(-row.before).After(minute) {
				continue
			}
			in.Reads["registry"] = append(in.Reads["registry"], map[string]any{
				"read_time": minute, "session_id": row.session, "updated_at": start.Add(-row.before),
			})
		}
	}
	runCases(t, "absent_population.sql", []queryCase{{
		name: "each minute counts seen sessions without a live registration or running socket",
		in:   in,
		want: absentRows(start, absentRun{1, 6}, absentRun{3, 8}, absentRun{1436, 9}),
		controls: []control{
			{"take presence from relay sockets alone", []edit{{"WHERE written_at <= minute", "WHERE false AND written_at <= minute"}}},
			{"count any earlier registration as present", []edit{{"AND written_at >= minute - INTERVAL 300 SECOND", ""}}},
			{"take the live window as under 300 seconds", []edit{{"written_at >= minute - INTERVAL 300 SECOND", "written_at > minute - INTERVAL 300 SECOND"}}},
			{"ignore whether the socket's process records still run", []edit{{
				"AND p.written_at >= m.minute",
				"",
			}}},
			{"look back 24 hours instead of 72", []edit{{"r.written_at >= m.minute - INTERVAL 72 HOUR", "r.written_at >= m.minute - INTERVAL 24 HOUR"}}},
			{"ignore the 72-hour seen bound", []edit{{"r.written_at >= m.minute - INTERVAL 72 HOUR", "true"}}},
			{"read no registry read", []edit{{"WHERE EXISTS (\n        SELECT 1 FROM spans s", "WHERE false AND EXISTS (\n        SELECT 1 FROM spans s"}}},
			{"use registry updated_at for presence alone", []edit{{
				"FROM registrations\n    UNION\n    SELECT written_at, session_id\n    FROM records",
				"FROM accepted\n    UNION\n    SELECT written_at, session_id\n    FROM records",
			}}},
		},
	}})

	registryMinute := in
	registryMinute.WindowEnd = start.Add(time.Minute)
	registryMinute.Entries = []linequery.Entry{
		reg(gap, 1, 20*time.Minute, "registry-fresh"),
		reg(gap, 2, 20*time.Minute, "registry-stale"),
		record(gap, 3, -10*time.Minute, "process"),
		record(gap, 5, 5*time.Minute, "process"),
	}
	registryMinute.Reads = map[string][]any{"registry": {
		map[string]any{"read_time": start, "session_id": "registry-fresh", "updated_at": start.Add(-2 * time.Minute)},
		map[string]any{"read_time": start, "session_id": "registry-stale", "updated_at": start.Add(-10 * time.Minute)},
	}}
	runCases(t, "absent_population.sql", []queryCase{{
		name: "registry refresh in an unproven span restores presence but stale entries remain absent",
		in:   registryMinute,
		want: absentRows(start, absentRun{1, 1}),
		controls: []control{{"read no registry read", []edit{{
			"WHERE EXISTS (\n        SELECT 1 FROM spans s",
			"WHERE false AND EXISTS (\n        SELECT 1 FROM spans s",
		}}}},
	}})
	registryMinute.Reads = map[string][]any{"registry": {
		map[string]any{"read_time": start, "session_id": "registry-only", "updated_at": start.Add(-10 * time.Minute)},
	}}
	runCases(t, "absent_population.sql", []queryCase{{
		name: "a stale session seen only by the registry is absent",
		in:   registryMinute,
		want: absentRows(start, absentRun{1, 3}),
		controls: []control{{"use registry updated_at for presence alone", []edit{{
			"FROM registrations\n    UNION\n    SELECT written_at, session_id\n    FROM records",
			"FROM accepted\n    UNION\n    SELECT written_at, session_id\n    FROM records",
		}}}},
	}})

	t.Run("unproven starts and tails use the same registry evidence", func(t *testing.T) {
		cases := []struct {
			name    string
			records []linequery.Entry
			updated time.Time
			want    []string
		}{
			{
				name: "unproven start", records: []linequery.Entry{record(gap, 2, 5*time.Minute, "process")},
				updated: start.Add(-10 * time.Minute), want: absentRows(start, absentRun{7, 1}),
			},
			{
				name: "killed process tail", records: []linequery.Entry{record(gap, 1, -20*time.Minute, "process")},
				updated: start.Add(-10 * time.Minute), want: absentRows(start, absentRun{7, 1}),
			},
			{
				name: "incomplete stopping tail",
				records: []linequery.Entry{
					record(gap, 1, -20*time.Minute, "process"),
					record(gap, 2, -30*time.Second, "stopping", "shutdown_completed", false, "serves_relay_sockets", false),
				},
				updated: start.Add(-10 * time.Second), want: absentRows(start, absentRun{5, 0}, absentRun{2, 1}),
			},
		}
		for _, c := range cases {
			probe := linequery.Input{
				WindowStart: start, WindowEnd: start.Add(7 * time.Minute), Entries: c.records,
				Reads: map[string][]any{"registry": {
					map[string]any{"read_time": start, "session_id": "registry-only", "updated_at": c.updated},
				}},
			}
			runCases(t, "absent_population.sql", []queryCase{{
				name: c.name, in: probe, want: c.want,
				controls: []control{{"read no registry read", []edit{{
					"WHERE EXISTS (\n        SELECT 1 FROM spans s",
					"WHERE false AND EXISTS (\n        SELECT 1 FROM spans s",
				}}}},
			}})
		}
	})

	t.Run("registry only substitutes inside unproven spans", func(t *testing.T) {
		l := lifetime{"listener", "proved", "proved-records", start.Add(-time.Hour)}
		proved := linequery.Input{
			WindowStart: start,
			WindowEnd:   start.Add(time.Minute),
			Entries: []linequery.Entry{
				reg(l, 1, 20*time.Minute, "stale"),
				record(l, 2, time.Minute, "stopping", "shutdown_completed", true, "serves_relay_sockets", false),
			},
			Reads: map[string][]any{"registry": {
				map[string]any{"read_time": start, "session_id": "stale", "updated_at": start.Add(-2 * time.Minute)},
			}},
		}
		runCases(t, "absent_population.sql", []queryCase{{
			name: "a proved span ignores registry entries",
			in:   proved,
			want: absentRows(start, absentRun{1, 1}),
			controls: []control{{"substitute every registry entry", []edit{{
				"WHERE EXISTS (\n        SELECT 1 FROM spans s",
				"WHERE true OR EXISTS (\n        SELECT 1 FROM spans s",
			}}}},
		}})
	})
}
