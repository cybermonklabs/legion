package linequery_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/linequery"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func TestTheFanOutNumbersOfNativeDaySevenCandidateDays(t *testing.T) {
	clean := make([]linequery.NativeRead, 0, 18)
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
	exactLookback := control{"exclude exact lookback boundary", []edit{{"started_at >= day_start - INTERVAL '72 hours'", "started_at > day_start - INTERVAL '72 hours'"}}}
	headLookback := control{"ignore native lookback", []edit{{"bool_or(accepted AND heads > 0) AS has_head", "bool_or(accepted AND heads > 0 AND started_at >= day_start) AS has_head"}}}
	exactEnd := control{"include candidate exact end", []edit{{"started_at < day_start + INTERVAL '24 hours'", "started_at <= day_start + INTERVAL '24 hours'"}}}
	cases := []struct {
		name, at string
		flagged  []string
		controls []control
	}{
		{"December 4 lower minus microsecond", "2026-11-30T23:59:59.999999Z", nil, nil},
		{"December 4 lower exactly", "2026-12-01T00:00:00Z", []string{"2026-12-04"}, []control{exactLookback}},
		{"December 4 lower plus microsecond", "2026-12-01T00:00:00.000001Z", []string{"2026-12-04"}, []control{headLookback}},
		{"December 5 lower minus microsecond", "2026-12-01T23:59:59.999999Z", []string{"2026-12-04"}, nil},
		{"December 5 lower exactly", "2026-12-02T00:00:00Z", []string{"2026-12-04", "2026-12-05"}, nil},
		{"December 5 lower plus microsecond", "2026-12-02T00:00:00.000001Z", []string{"2026-12-04", "2026-12-05"}, nil},
		{"December 6 lower minus microsecond", "2026-12-02T23:59:59.999999Z", []string{"2026-12-04", "2026-12-05"}, nil},
		{"December 6 lower exactly", "2026-12-03T00:00:00Z", []string{"2026-12-04", "2026-12-05", "2026-12-06"}, nil},
		{"December 6 lower plus microsecond", "2026-12-03T00:00:00.000001Z", []string{"2026-12-04", "2026-12-05", "2026-12-06"}, nil},
		{"December 7 lower minus microsecond", "2026-12-03T23:59:59.999999Z", []string{"2026-12-04", "2026-12-05", "2026-12-06"}, nil},
		{"December 7 lower exactly", "2026-12-04T00:00:00Z", []string{"2026-12-04", "2026-12-05", "2026-12-06", "2026-12-07"}, nil},
		{"December 7 lower plus microsecond", "2026-12-04T00:00:00.000001Z", []string{"2026-12-04", "2026-12-05", "2026-12-06", "2026-12-07"}, nil},
		{"December 4 upper and December 8 lower minus microsecond", "2026-12-04T23:59:59.999999Z", []string{"2026-12-04", "2026-12-05", "2026-12-06", "2026-12-07"}, nil},
		{"December 4 upper and December 8 lower exactly", "2026-12-05T00:00:00Z", []string{"2026-12-05", "2026-12-06", "2026-12-07", "2026-12-08"}, []control{exactEnd}},
		{"December 4 upper and December 8 lower plus microsecond", "2026-12-05T00:00:00.000001Z", []string{"2026-12-05", "2026-12-06", "2026-12-07", "2026-12-08"}, nil},
		{"December 5 upper and December 9 lower minus microsecond", "2026-12-05T23:59:59.999999Z", []string{"2026-12-05", "2026-12-06", "2026-12-07", "2026-12-08"}, nil},
		{"December 5 upper and December 9 lower exactly", "2026-12-06T00:00:00Z", []string{"2026-12-06", "2026-12-07", "2026-12-08", "2026-12-09"}, nil},
		{"December 5 upper and December 9 lower plus microsecond", "2026-12-06T00:00:00.000001Z", []string{"2026-12-06", "2026-12-07", "2026-12-08", "2026-12-09"}, nil},
		{"December 6 upper and December 10 lower minus microsecond", "2026-12-06T23:59:59.999999Z", []string{"2026-12-06", "2026-12-07", "2026-12-08", "2026-12-09"}, nil},
		{"December 6 upper and December 10 lower exactly", "2026-12-07T00:00:00Z", []string{"2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10"}, nil},
		{"December 6 upper and December 10 lower plus microsecond", "2026-12-07T00:00:00.000001Z", []string{"2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10"}, nil},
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
		rows := append([]linequery.NativeRead(nil), clean...)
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

func TestTheFanOutNumbersOfNativeDayTerminalAndGapRules(t *testing.T) {
	clean := nativeCleanRows()
	terminal := nativeCleanTerminal()[0]
	terminal.CompletedAt = terminal.StartedAt
	row := func(id, at string) linequery.NativeRead { return nativeRow(id, at, nativeAnswer("fixture", false)) }
	withTerminal := func(rows ...linequery.NativeRead) []linequery.NativeRead { return append(rows, terminal) }
	withClean := func(rows ...linequery.NativeRead) []linequery.NativeRead {
		return append(append([]linequery.NativeRead(nil), clean...), rows...)
	}
	late := terminal
	late.CompletedAt = nativeTime("2026-12-05T00:01:00.000001Z")
	onTime := terminal
	onTime.CompletedAt = nativeTime("2026-12-05T00:01:00Z")
	early := terminal
	early.StartedAt = nativeTime("2026-12-04T23:59:59.999999Z")
	early.CompletedAt = nativeTime("2026-12-05T00:00:01Z")
	unread := row("unread", "2026-12-03T12:00:00Z")
	unread.Result, unread.Response = "timeout", nil
	headTerminal := terminal
	headTerminal.Response = nativeAnswer("fixture", true)
	rowsHidden := []linequery.NativeRead{row("before hidden head", "2026-12-01T00:00:00Z")}
	for i := 1; i <= 72; i++ {
		at := nativeTime("2026-12-01T00:00:00Z").Add(time.Duration(i) * time.Hour)
		rowsHidden = append(rowsHidden, nativeRow(fmt.Sprintf("unread hour %d", i), at.Format(time.RFC3339Nano), nativeAnswer("", true)))
	}
	rowsHidden = append(rowsHidden, row("after hidden head", "2026-12-04T00:00:00.000001Z"), terminal)
	firstSlow := row("first slow read", "2026-12-03T23:59:59Z")
	firstSlow.CompletedAt = nativeTime("2026-12-04T00:00:00Z")
	laterSlow := row("later slow read", "2026-12-03T23:59:59Z")
	laterSlow.CompletedAt = nativeTime("2026-12-04T00:00:00Z")
	earlierSlow := row("earlier long request", "2026-12-01T00:00:00Z")
	earlierSlow.CompletedAt = nativeTime("2026-12-01T01:00:00Z")
	gapless := func(rows ...linequery.NativeRead) []linequery.NativeRead {
		return append([]linequery.NativeRead{row("middle", "2026-12-02T12:00:00Z")}, rows...)
	}
	otherStream := terminal
	otherStream.Response = json.RawMessage(`{"config":{"name":"KV_other"},"cluster":{"leader":"fixture"},"state":{}}`)
	successWithError := terminal
	successWithError.Response = json.RawMessage(`{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"fixture"},"state":{},"error":{"code":503,"err_code":10008,"description":"temporarily unavailable"}}`)
	missingWithCluster := terminal
	missingWithCluster.Response = json.RawMessage(`{"error":{"code":404,"err_code":10059,"description":"stream not found"},"cluster":{"leader":"fixture"}}`)
	backwards := terminal
	backwards.StartedAt = nativeTime("2026-12-05T00:00:00.000001Z")
	undeclaredStore := terminal
	undeclaredStore.StoreAccount = natslayout.JetStreamAccount
	secondTerminal := terminal
	secondTerminal.ReadID = "second terminal"
	otherDay := terminal
	otherDay.Day = "2026-12-03"
	pair := []linequery.NativeRead{nativePairRow(natslayout.JetStreamAccount), nativePairRow(natslayout.StoreAccount)}
	earlyPair := nativeTerminal(pair)
	earlyPair[0].StartedAt = nativeTime("2026-12-04T23:59:59.999999Z")
	latePair := nativeTerminal(pair)
	latePair[1].CompletedAt = nativeTime("2026-12-05T00:01:00.000001Z")
	jetstreamReaderAtStore := nativeTerminal(pair)
	jetstreamReaderAtStore[0].StoreAccount = natslayout.StoreAccount
	storeReaderAtJetStream := nativeTerminal(pair)
	storeReaderAtJetStream[1].StoreAccount = natslayout.JetStreamAccount
	jetstreamByClients := nativeTerminal(pair)
	jetstreamByClients[0].Account = natslayout.ClientsAccount
	storeByClients := nativeTerminal(pair)
	storeByClients[1].Account = natslayout.ClientsAccount
	cases := []struct {
		name     string
		rows     []linequery.NativeRead
		flagged  bool
		controls []control
	}{
		{"no ordinary rows", []linequery.NativeRead{terminal}, true, []control{{"accept an empty ordinary interval", []edit{{"coalesce(g.has_gap, false)", "coalesce(g.has_gap, false) AND EXISTS (SELECT 1 FROM selected r WHERE r.day_start = d.day_start AND kind = 'ordinary')"}}}}},
		{"no terminal observation", clean, true, []control{{"allow no terminal observation", []edit{{"coalesce(s.terminal_reads, 0) <> 1", "false"}}}}},
		{"only final ordinary read before midnight", []linequery.NativeRead{row("lookback", "2026-12-01T00:00:00Z"), row("middle", "2026-12-03T00:00:00Z"), row("last only", "2026-12-04T23:59:59.999999Z")}, true,
			[]control{{"take a last ordinary read before midnight for the terminal observation", []edit{{"count(*) FILTER (WHERE kind = 'terminal' AND accepted) AS terminal_reads", "count(*) FILTER (WHERE (kind = 'terminal' OR started_at >= day_start + INTERVAL '23 hours 59 minutes') AND accepted) AS terminal_reads"}}}}},
		{"head created after final ordinary read", withClean(headTerminal), true, []control{nativeLastOrdinary}},
		{"terminal exactly midnight through sixty seconds", withClean(onTime), false, nil},
		{"terminal completes microsecond late", withClean(late), true, []control{{"ignore terminal completion", []edit{{"completed_at <= day_start + INTERVAL '24 hours 60 seconds'", "true"}}}}},
		{"terminal starts microsecond before midnight", withClean(early), true, []control{{"allow terminal before midnight", []edit{{"started_at >= day_start + INTERVAL '24 hours'", "true"}}}}},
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
		{"terminal success names another stream", gapless(otherStream), true, []control{{"accept a success that names any stream", []edit{{"well_formed AND response->>'$.config.name' = 'KV_envoy_context_records'\n", "well_formed\n"}}}}},
		{"terminal success holds an error object", gapless(successWithError), true, []control{{"accept a success that holds an error object", []edit{{"            AND (response->'$.error') IS NULL\n", ""}}}}},
		{"terminal stream-not-found holds a cluster object", gapless(missingWithCluster), true, []control{{"accept a stream-not-found that holds a cluster object", []edit{{"\n            AND (response->'$.cluster') IS NULL, false) AS missing", ", false) AS missing"}}}}},
		{"one request of a terminal pair starts microsecond before midnight", gapless(earlyPair...), true, []control{{"start a pair at its latest request", []edit{{"min(started_at) AS started_at", "max(started_at) AS started_at"}}}}},
		{"one answer of a terminal pair completes microsecond late", gapless(latePair...), true, []control{{"complete a pair at its earliest answer", []edit{{"max(completed_at) AS completed_at", "min(completed_at) AS completed_at"}}}}},
		{"terminal completes microsecond before its start", gapless(backwards), true, []control{{"accept a completion before the start", []edit{{"completed_at >= started_at AND ", ""}}}}},
		{"terminal reaches an undeclared store account", gapless(undeclaredStore), true, []control{{"accept an undeclared store account", []edit{{" AND list_contains(store_accounts, store_account)\n            AND (account", "\n            AND (account"}}}}},
		{"JETSTREAM reader of a terminal pair reaches STORE", gapless(jetstreamReaderAtStore...), true, []control{{"accept any store the JETSTREAM reader reaches", []edit{{"\n            AND (account IS DISTINCT FROM reader_accounts->>'$.JETSTREAM' OR store_account = 'JETSTREAM')", ""}}}}},
		{"STORE reader of a terminal pair reaches JETSTREAM", gapless(storeReaderAtJetStream...), true, []control{{"accept any store the STORE reader reaches", []edit{{"\n            AND (account IS DISTINCT FROM reader_accounts->>'$.STORE' OR store_account = 'STORE')", ""}}}}},
		{"account other than its reader reads JETSTREAM in a terminal pair", gapless(jetstreamByClients...), true, []control{{"accept any account that reads JETSTREAM", []edit{{"WHERE account = reader_accounts->>'$.JETSTREAM') = 1", "WHERE store_account = 'JETSTREAM') = 1"}}}}},
		{"account other than its reader reads STORE in a terminal pair", gapless(storeByClients...), true, []control{{"accept any account that reads STORE", []edit{{"WHERE account = reader_accounts->>'$.STORE') = 1", "WHERE store_account = 'STORE') = 1"}}}}},
		{"two accepted terminal observations for one day", gapless(terminal, secondTerminal), true, []control{{"accept more than one terminal observation", []edit{{"coalesce(s.terminal_reads, 0) <> 1", "coalesce(s.terminal_reads, 0) = 0"}}}}},
		{"terminal observation labelled for another day", gapless(otherDay), true, []control{{"ignore the day of a terminal observation", []edit{{"kind = 'terminal' AND day = strftime(day_start, '%Y-%m-%d')", "kind = 'terminal'"}}}}},
	}
	for _, c := range cases {
		runCases(t, "native_day_flags.sql", []queryCase{{name: c.name, in: nativeOneDay(c.rows), want: nativeWant(c.flagged), controls: c.controls}})
	}
}
