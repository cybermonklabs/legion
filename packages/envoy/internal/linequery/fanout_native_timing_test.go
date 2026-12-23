package linequery_test

import (
	"fmt"
	"testing"
	"time"
)

func fanOutNativeBoundaries(t *testing.T) {
	clean := make([]nativeRead, 0, 18)
	for i := range 11 {
		at := nativeTime("2026-12-01T00:00:00Z").Add(time.Duration(i) * 24 * time.Hour)
		clean = append(clean, nativeRow(fmt.Sprintf("ordinary %d", i), at.Format(time.RFC3339Nano), nativeAnswer("fixture", false)))
	}
	for i := range 7 {
		at := nativeTime("2026-12-05T00:00:00Z").Add(time.Duration(i) * 24 * time.Hour)
		row := nativeRow(fmt.Sprintf("terminal %d", i), at.Format(time.RFC3339Nano), nativeAnswer("fixture", false))
		row.Kind, row.Day = "terminal", at.Add(-24*time.Hour).Format(time.DateOnly)
		row.CompletedAt = at.Add(time.Second)
		clean = append(clean, row)
	}
	cases := []struct {
		name, at string
		flagged  []string
		controls []control
	}{
		{"lower boundary minus microsecond", "2026-11-30T23:59:59.999999Z", nil, nil},
		{"lower boundary exactly", "2026-12-01T00:00:00Z", []string{"2026-12-04"}, []control{{"exclude exact lookback boundary", []edit{{"started_at >= day_start - INTERVAL '72 hours'", "started_at > day_start - INTERVAL '72 hours'"}}}}},
		{"lower boundary plus microsecond", "2026-12-01T00:00:00.000001Z", []string{"2026-12-04"}, []control{{"ignore native lookback", []edit{{"started_at >= day_start - INTERVAL '72 hours'", "started_at >= day_start"}}}}},
		{"upper boundary minus microsecond", "2026-12-04T23:59:59.999999Z", []string{"2026-12-04", "2026-12-05", "2026-12-06", "2026-12-07"}, nil},
		{"upper boundary exactly", "2026-12-05T00:00:00Z", []string{"2026-12-05", "2026-12-06", "2026-12-07", "2026-12-08"}, []control{{"include candidate exact end", []edit{{"started_at < day_start + INTERVAL '24 hours'", "started_at <= day_start + INTERVAL '24 hours'"}}}}},
		{"upper boundary plus microsecond", "2026-12-05T00:00:00.000001Z", []string{"2026-12-05", "2026-12-06", "2026-12-07", "2026-12-08"}, nil},
		{"December 5 lower minus microsecond", "2026-12-01T23:59:59.999999Z", []string{"2026-12-04"}, nil},
		{"December 5 lower exactly", "2026-12-02T00:00:00Z", []string{"2026-12-04", "2026-12-05"}, nil},
		{"December 5 lower plus microsecond", "2026-12-02T00:00:00.000001Z", []string{"2026-12-04", "2026-12-05"}, nil},
		{"December 6 lower minus microsecond", "2026-12-02T23:59:59.999999Z", []string{"2026-12-04", "2026-12-05"}, nil},
		{"December 6 lower exactly", "2026-12-03T00:00:00Z", []string{"2026-12-04", "2026-12-05", "2026-12-06"}, nil},
		{"December 6 lower plus microsecond", "2026-12-03T00:00:00.000001Z", []string{"2026-12-04", "2026-12-05", "2026-12-06"}, nil},
		{"December 7 lower minus microsecond", "2026-12-03T23:59:59.999999Z", []string{"2026-12-04", "2026-12-05", "2026-12-06"}, nil},
		{"December 7 lower exactly", "2026-12-04T00:00:00Z", []string{"2026-12-04", "2026-12-05", "2026-12-06", "2026-12-07"}, nil},
		{"December 7 lower plus microsecond", "2026-12-04T00:00:00.000001Z", []string{"2026-12-04", "2026-12-05", "2026-12-06", "2026-12-07"}, nil},
		{"December 8 lower minus microsecond", "2026-12-04T23:59:59.999999Z", []string{"2026-12-04", "2026-12-05", "2026-12-06", "2026-12-07"}, nil},
		{"December 8 lower exactly", "2026-12-05T00:00:00Z", []string{"2026-12-05", "2026-12-06", "2026-12-07", "2026-12-08"}, nil},
		{"December 8 lower plus microsecond", "2026-12-05T00:00:00.000001Z", []string{"2026-12-05", "2026-12-06", "2026-12-07", "2026-12-08"}, nil},
		{"December 9 lower minus microsecond", "2026-12-05T23:59:59.999999Z", []string{"2026-12-05", "2026-12-06", "2026-12-07", "2026-12-08"}, nil},
		{"December 9 lower exactly", "2026-12-06T00:00:00Z", []string{"2026-12-06", "2026-12-07", "2026-12-08", "2026-12-09"}, nil},
		{"December 9 lower plus microsecond", "2026-12-06T00:00:00.000001Z", []string{"2026-12-06", "2026-12-07", "2026-12-08", "2026-12-09"}, nil},
		{"December 10 lower minus microsecond", "2026-12-06T23:59:59.999999Z", []string{"2026-12-06", "2026-12-07", "2026-12-08", "2026-12-09"}, nil},
		{"December 10 lower exactly", "2026-12-07T00:00:00Z", []string{"2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10"}, nil},
		{"December 10 lower plus microsecond", "2026-12-07T00:00:00.000001Z", []string{"2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10"}, nil},
		{"December 5 upper minus microsecond", "2026-12-05T23:59:59.999999Z", []string{"2026-12-05", "2026-12-06", "2026-12-07", "2026-12-08"}, nil},
		{"December 5 upper exactly", "2026-12-06T00:00:00Z", []string{"2026-12-06", "2026-12-07", "2026-12-08", "2026-12-09"}, nil},
		{"December 5 upper plus microsecond", "2026-12-06T00:00:00.000001Z", []string{"2026-12-06", "2026-12-07", "2026-12-08", "2026-12-09"}, nil},
		{"December 6 upper minus microsecond", "2026-12-06T23:59:59.999999Z", []string{"2026-12-06", "2026-12-07", "2026-12-08", "2026-12-09"}, nil},
		{"December 6 upper exactly", "2026-12-07T00:00:00Z", []string{"2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10"}, nil},
		{"December 6 upper plus microsecond", "2026-12-07T00:00:00.000001Z", []string{"2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10"}, nil},
		{"December 7 upper minus microsecond", "2026-12-07T23:59:59.999999Z", []string{"2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10"}, nil},
		{"December 7 upper exactly", "2026-12-08T00:00:00Z", []string{"2026-12-08", "2026-12-09", "2026-12-10"}, nil},
		{"December 7 upper plus microsecond", "2026-12-08T00:00:00.000001Z", []string{"2026-12-08", "2026-12-09", "2026-12-10"}, nil},
		{"December 8 upper minus microsecond", "2026-12-08T23:59:59.999999Z", []string{"2026-12-08", "2026-12-09", "2026-12-10"}, nil},
		{"December 8 upper exactly", "2026-12-09T00:00:00Z", []string{"2026-12-09", "2026-12-10"}, nil},
		{"December 8 upper plus microsecond", "2026-12-09T00:00:00.000001Z", []string{"2026-12-09", "2026-12-10"}, nil},
		{"December 9 upper minus microsecond", "2026-12-09T23:59:59.999999Z", []string{"2026-12-09", "2026-12-10"}, nil},
		{"December 9 upper exactly", "2026-12-10T00:00:00Z", []string{"2026-12-10"}, nil},
		{"December 9 upper plus microsecond", "2026-12-10T00:00:00.000001Z", []string{"2026-12-10"}, nil},
		{"December 10 upper minus microsecond", "2026-12-10T23:59:59.999999Z", []string{"2026-12-10"}, nil},
		{"December 10 upper exactly", "2026-12-11T00:00:00Z", nil, nil},
		{"December 10 upper plus microsecond", "2026-12-11T00:00:00.000001Z", nil, nil},
	}
	for _, c := range cases {
		rows := append([]nativeRead(nil), clean...)
		rows = append(rows, nativeRow("boundary head", c.at, nativeAnswer("fixture", true)))
		want := []string{
			`{"day":"2026-12-04","native":false}`,
			`{"day":"2026-12-05","native":false}`,
			`{"day":"2026-12-06","native":false}`,
			`{"day":"2026-12-07","native":false}`,
			`{"day":"2026-12-08","native":false}`,
			`{"day":"2026-12-09","native":false}`,
			`{"day":"2026-12-10","native":false}`,
		}
		for _, d := range c.flagged {
			for i := range want {
				if want[i] == fmt.Sprintf(`{"day":%q,"native":false}`, d) {
					want[i] = fmt.Sprintf(`{"day":%q,"native":true}`, d)
				}
			}
		}
		runCases(t, "native_day_flags.sql", []queryCase{{name: c.name, in: nativeInput("2026-12-04T00:00:00Z", "2026-12-11T00:00:00Z", rows), want: want, controls: c.controls}})
	}
}

func fanOutNativeTiming(t *testing.T) {
	clean := nativeCleanRows()
	terminal := nativeTerminal([]nativeRead{nativeRow("", "2026-12-05T00:00:00Z", nativeAnswer("fixture", false))})[0]
	terminal.CompletedAt = terminal.StartedAt
	row := func(id, at string) nativeRead { return nativeRow(id, at, nativeAnswer("fixture", false)) }
	withTerminal := func(rows ...nativeRead) []nativeRead { return append(rows, terminal) }
	late := terminal
	late.CompletedAt = nativeTime("2026-12-05T00:01:00.000001Z")
	onTime := terminal
	onTime.CompletedAt = nativeTime("2026-12-05T00:01:00Z")
	early := terminal
	early.StartedAt = nativeTime("2026-12-04T23:59:59.999999Z")
	unread := row("unread", "2026-12-03T12:00:00Z")
	unread.Result, unread.Response, unread.MatchedHeads = "timeout", nil, nil
	headTerminal := terminal
	headTerminal.Response = nativeAnswer("fixture", true)
	n := 1
	headTerminal.MatchedHeads = &n
	rowsHidden := []nativeRead{row("before hidden head", "2026-12-01T00:00:00Z")}
	for i := 1; i <= 72; i++ {
		r := unread
		r.Result, r.Response = "response", nativeAnswer("", true)
		r.MatchedHeads = &n
		r.ReadID = fmt.Sprintf("unread hour %d", i)
		r.StartedAt = nativeTime("2026-12-01T00:00:00Z").Add(time.Duration(i) * time.Hour)
		r.CompletedAt = r.StartedAt
		rowsHidden = append(rowsHidden, r)
	}
	rowsHidden = append(rowsHidden, row("after hidden head", "2026-12-04T00:00:00.000001Z"), terminal)
	firstSlow := row("first slow read", "2026-12-03T23:59:59Z")
	firstSlow.CompletedAt = nativeTime("2026-12-04T00:00:00Z")
	laterSlow := row("later slow read", "2026-12-03T23:59:59Z")
	laterSlow.CompletedAt = nativeTime("2026-12-04T00:00:00Z")
	earlierSlow := row("earlier long request", "2026-12-01T00:00:00Z")
	earlierSlow.CompletedAt = nativeTime("2026-12-01T01:00:00Z")
	cases := []struct {
		name     string
		rows     []nativeRead
		flagged  bool
		controls []control
	}{
		{"no ordinary rows", []nativeRead{terminal}, true, []control{{"accept an empty ordinary interval", []edit{{"coalesce(g.has_gap, false)", "coalesce(g.has_gap, false) AND EXISTS (SELECT 1 FROM selected r WHERE r.day_start = d.day_start AND kind = 'ordinary')"}}}}},
		{"no terminal observation", clean, true, []control{{"allow no terminal observation", []edit{{"coalesce(s.terminal_reads, 0) <> 1", "false"}}}}},
		{"only final ordinary read before midnight", []nativeRead{row("last only", "2026-12-04T23:59:59.999999Z")}, true, nil},
		{"head created after final ordinary read", append(append([]nativeRead(nil), clean...), headTerminal), true, []control{{"use last ordinary instead of terminal head", []edit{{"bool_or(accepted AND heads > 0) AS has_head", "bool_or(accepted AND heads > 0 AND kind = 'ordinary') AS has_head"}}}}},
		{"terminal exactly midnight through sixty seconds", append(append([]nativeRead(nil), clean...), onTime), false, nil},
		{"terminal completes microsecond late", append(append([]nativeRead(nil), clean...), late), true, []control{{"ignore terminal completion", []edit{{"completed_at <= day_start + INTERVAL '24 hours 60 seconds'", "true"}}}}},
		{"terminal starts microsecond before midnight", append(append([]nativeRead(nil), clean...), early), true, []control{{"allow terminal before midnight", []edit{{"started_at >= day_start + INTERVAL '24 hours'", "true"}}}}},
		{"accepted reads exactly seventy two hours apart", withTerminal(row("first", "2026-12-01T00:00:00Z"), row("second", "2026-12-04T00:00:00Z")), true, []control{{"skip gap test", []edit{{"coalesce(g.has_gap, false)", "false"}}}}},
		{"accepted reads seventy two hours minus microsecond apart", withTerminal(row("first", "2026-12-01T00:00:00Z"), row("second", "2026-12-03T23:59:59.999999Z")), false, nil},
		{"first accepted read exactly candidate start", withTerminal(row("first at D", "2026-12-04T00:00:00Z")), true, []control{{"measure first gap from first read", []edit{{"day_start - INTERVAL '72 hours') AS earlier_start", "started_at) AS earlier_start"}}}}},
		{"last ordinary exactly seventy two hours before terminal", withTerminal(row("lookback", "2026-12-01T00:00:00Z"), row("last", "2026-12-02T00:00:00Z")), true, nil},
		{"last ordinary seventy three hours before terminal", withTerminal(row("lookback", "2026-12-01T00:00:00Z"), row("last", "2026-12-01T23:00:00Z")), true, []control{{"omit terminal from gap test", []edit{{"FROM selected WHERE accepted", "FROM selected WHERE accepted AND kind = 'ordinary'"}}}}},
		{"one unread ordinary read between accepted reads", append(withTerminal(clean...), unread), false, []control{{"flag every unread ordinary read", []edit{{"coalesce(s.has_head, false)", "(coalesce(s.has_head, false) OR EXISTS (SELECT 1 FROM selected r WHERE r.day_start = d.day_start AND kind = 'ordinary' AND NOT accepted))"}}}}},
		{"head stands behind seventy two hours of unread reads", rowsHidden, true, []control{{"accept unread ordinary as no head", []edit{{"FROM selected WHERE accepted", "FROM selected WHERE accepted OR kind = 'ordinary'"}}}}},
		{"first gap includes request completion", withTerminal(firstSlow), true, []control{{"measure gap to later request start", []edit{{"completed_at - earlier_start >= INTERVAL '72 hours'", "started_at - earlier_start >= INTERVAL '72 hours'"}}}}},
		{"between gap includes later completion", withTerminal(row("first", "2026-12-01T00:00:00Z"), laterSlow), true, []control{{"measure between gap to later request start", []edit{{"completed_at - earlier_start >= INTERVAL '72 hours'", "started_at - earlier_start >= INTERVAL '72 hours'"}}}}},
		{"between gap starts at earlier request start", withTerminal(earlierSlow, row("later", "2026-12-04T00:00:00Z")), true, []control{{"measure gap from earlier completion", []edit{{"lag(started_at) OVER", "lag(completed_at) OVER"}}}}},
	}
	for _, c := range cases {
		want := nativeClear
		if c.flagged {
			want = nativeFlagged
		}
		runCases(t, "native_day_flags.sql", []queryCase{{name: c.name, in: nativeOneDay(c.rows), want: want, controls: c.controls}})
	}
}
