package main

import (
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	closesRoute = "/api/v1/issues/{key}"
	closesEntry = mixBoardMoveRoute + mixCloseSuffix
)

func closesRouteAt(perHour float64) mixRoute {
	r := plannedMixRoute(closesRoute, perHour)
	class := classifyRoute("PATCH", closesRoute)
	r.Method, r.Family, r.Kind = "PATCH", class.Family, class.Kind
	return r
}

func closesOf(seconds ...float64) []mixCloseSent {
	sent := make([]mixCloseSent, len(seconds))
	for i, s := range seconds {
		sent[i] = mixCloseSent{Key: fmt.Sprintf("FIXT-%d", i+1), Documents: i, At: winStart.Add(time.Duration(i) * time.Second), Status: 200, LatencyMs: s * 1000, Events: 1}
	}
	return sent
}

func repeatedSeconds(counts ...float64) []float64 {
	var out []float64
	for i := 0; i < len(counts); i += 2 {
		out = append(out, slices.Repeat([]float64{counts[i+1]}, int(counts[i]))...)
	}
	return out
}

// 2,500 requests an hour at ten times and a share of 8% are 2,000 closes in the hour.
func closesLoad(sent []mixCloseSent) judgeInput {
	in := tenfoldLoad()
	in.Plan.Doc.Routes = append(in.Plan.Doc.Routes, closesRouteAt(2500))
	in.Entries = append(in.Entries, replayEntryCounts{Entry: mixBoardMoveRoute, Method: "PATCH", Route: closesRoute, Offered: 23_000, Sent: 23_000},
		replayEntryCounts{Entry: closesEntry, Method: "PATCH", Route: closesRoute, Offered: 2000, Sent: 2000})
	if sent != nil {
		in.Closes = &mixCloseRecord{Share: 0.08, Source: mixClosesGiven, Sent: sent}
	}
	return in
}

func failedCloseLines(in judgeInput) []string {
	var failed []string
	for _, m := range runJudgeMeasures(in) {
		if m.Gated && m.State == measureFail && strings.HasPrefix(m.ID, "closes.") {
			failed = append(failed, m.ID)
		}
	}
	return failed
}

// TestEachLimitOfTheClosesFailsOneStepAboveItsBound: 2,000 closes are planned. The p95 is the
// 1,900th of them and may be 500 ms, the p99 the 1,980th and may be 2 s, 2 of 2,000 may have a 5xx
// answer or none, none may answer 200 without its event, and 2,000 - 4 x 44.7 = 1,821.1 is the
// fewest. Each line fails one step above, alone, with the floors and without them.
func TestEachLimitOfTheClosesFailsOneStepAboveItsBound(t *testing.T) {
	t.Parallel()
	atBounds := func() []mixCloseSent { return closesOf(repeatedSeconds(1900, 0.5, 80, 2, 20, 9)...) }
	edited := func(edit func([]mixCloseSent)) []mixCloseSent {
		sent := closesOf(repeatedSeconds(2000, 0.1)...)
		edit(sent)
		return sent
	}
	for _, c := range []struct {
		name   string
		sent   []mixCloseSent
		failed []string
	}{
		{"every line at its bound", atBounds(), nil},
		{"the 1,900th at 501 ms", closesOf(repeatedSeconds(1899, 0.5, 81, 0.501, 20, 9)...), []string{measureClosesP95}},
		{"the 1,980th at 2,001 ms", closesOf(repeatedSeconds(1979, 0.5, 21, 2.001)...), []string{measureClosesP99}},
		{"a 5xx answer and none", edited(func(s []mixCloseSent) { s[0].Status, s[0].Events, s[1].Status, s[1].Events = 503, 0, 0, 0 }), nil},
		{"two 5xx answers and none", edited(func(s []mixCloseSent) {
			s[0].Status, s[0].Events, s[1].Status, s[1].Events, s[2].Status, s[2].Events = 503, 0, 0, 0, 500, 0
		}), []string{measureCloses5xx}},
		{"one with no event", edited(func(s []mixCloseSent) { s[0].Events = 0 }), []string{measureClosesNoEvent}},
		{"1,822 closes", closesOf(repeatedSeconds(1822, 0.1)...), nil},
		{"1,821 closes", closesOf(repeatedSeconds(1821, 0.1)...), []string{measureClosesCount}},
		{"179 refused", edited(func(s []mixCloseSent) {
			for i := range 179 {
				s[i].Status, s[i].Code, s[i].Events = 409, "PARENT_STATUS_CONFLICT", 0
			}
		}), []string{measureClosesCount}},
	} {
		for _, floors := range []string{floorsTenfold, ""} {
			in := closesLoad(c.sent)
			in.Floors = floors
			if failed := failedCloseLines(in); !slices.Equal(failed, c.failed) {
				t.Errorf("%s, floors %q: the failed lines of the closes are %v, want %v", c.name, floors, failed, c.failed)
			}
		}
	}
	ms := runJudgeMeasures(closesLoad(atBounds()))
	for id, want := range map[string]float64{measureClosesCount: 2000, measureClosesP50: 0.5, measureClosesP95: 0.5, measureClosesP99: 2, measureClosesSlowest: 9, measureClosesRefused: 0} {
		if m := measureByID(t, ms, id); m.Value == nil || *m.Value != want {
			t.Errorf("%s is %+v, want %g", id, m, want)
		}
	}
	if m := measureByID(t, ms, measureClosesP99); !strings.Contains(m.Reason, "rests on 2000 closes, of which 20 were slower") {
		t.Errorf("the p99 says %q, want the number of closes it rests on", m.Reason)
	}
	if m := measureByID(t, ms, measureClosesCount); m.Limit == nil || !within(*m.Limit, 2000-4*math.Sqrt(2000), 1e-6) {
		t.Errorf("the count is %+v, want the limit 2,000 - 4 x 44.7", m)
	}
}

// TestARunThatTurnsItsClosesIntoTitleChangesFails: the route keeps its whole count, so its own line
// passes. The closes' line fails where each is a title change, which answers 200 and writes no
// issue.closed, and where the run has no closes at all.
func TestARunThatTurnsItsClosesIntoTitleChangesFails(t *testing.T) {
	t.Parallel()
	retitled := closesOf(repeatedSeconds(2000, 0.1)...)
	for i := range retitled {
		retitled[i].Events = 0
	}
	for name, sent := range map[string][]mixCloseSent{"title changes": retitled, "no closes": nil} {
		in := closesLoad(sent)
		if failed := failedLoadLines(in); len(failed) != 0 {
			t.Errorf("%s: the load lines %v fail, want the route at its count", name, failed)
		}
		ms := runJudgeMeasures(in)
		if m := measureByID(t, ms, measureClosesCount); m.State != measureFail || !m.Gated || m.Value == nil || *m.Value != 0 {
			t.Errorf("%s: the count is %+v, want a gated fail at 0", name, m)
		}
		if code, named := reportExit(ms); code != exitFailed || !slices.Contains(named, measureClosesCount) {
			t.Errorf("%s: the judge exits %d naming %v, want 1 naming %s", name, code, named, measureClosesCount)
		}
	}
}

// TestTheClosesAreJudgedOnlyWhereTheMixFilePlansThem: a file that says 0 gives no verdict, one that
// names no share fails, one whose hour has no such request has no line, and events that nobody read
// give no verdict.
func TestTheClosesAreJudgedOnlyWhereTheMixFilePlansThem(t *testing.T) {
	t.Parallel()
	state := func(in judgeInput) (measureState, string) {
		m := measureByID(t, runJudgeMeasures(in), measureClosesCount)
		if !m.Gated || m.Value != nil {
			t.Errorf("the count is %+v, want a gated line with no value", m)
		}
		return m.State, m.Reason
	}
	none := closesLoad(nil)
	none.Plan.Doc.Agents.Closes = &mixCloses{Source: mixClosesGiven}
	if got, why := state(none); got != measureUnmeasured || !strings.Contains(why, "decides nothing about the run at ten times") {
		t.Errorf("at a share of 0 the count is %s (%s), want unmeasured", got, why)
	}
	unnamed := closesLoad(nil)
	unnamed.Plan.Doc.Agents.Closes = nil
	if got, why := state(unnamed); got != measureFail || !strings.Contains(why, "-"+mixCloseShareFlag) {
		t.Errorf("with no share in the file the count is %s (%s), want a fail that names the flag", got, why)
	}
	unread := closesLoad(closesOf(repeatedSeconds(2000, 0.1)...))
	unread.Closes.EventsUnread = "connection refused"
	if got, why := state(unread); got != measureUnmeasured || !strings.Contains(why, "connection refused") {
		t.Errorf("with unread events the count is %s (%s), want unmeasured", got, why)
	}
	if ms := runJudgeMeasures(tenfoldLoad()); hasMeasure(ms, measureClosesCount) {
		t.Errorf("a mix without the route has the line %+v", measureByID(t, ms, measureClosesCount))
	}
}

// TestTheReportListsEachSlowCloseWithItsDocumentsAndGitHubCalls: the section gives the closes' own
// row, the reads of GitHub beside production's share, the dry run's refusals, and each close over
// 2 s, the slowest first.
func TestTheReportListsEachSlowCloseWithItsDocumentsAndGitHubCalls(t *testing.T) {
	t.Parallel()
	sent := closesOf(repeatedSeconds(1996, 0.25, 1, 2, 1, 2.5, 1, 7.25, 1, 0.1)...)
	for i := range sent {
		sent[i].GitHubCalls = new(0)
	}
	sent[1998].GitHubCalls, sent[1997].GitHubCalls = new(6), nil
	sent[1999].Status, sent[1999].Code, sent[1999].Events = 409, "ISSUE_CHECKS_NOT_PASSING", 0
	in := closesLoad(sent)
	in.Plan.Doc.Agents.Closes.GitHubShare = new(0.12)
	in.Closes.ClosedFrom, in.Closes.ClosedTo = winStart.Add(-8*mixDay), winStart.Add(-mixDay)
	in.Closes.DryRuns, in.Closes.LeftOut = 2240, map[string]int{"409 PARENT_STATUS_CONFLICT": 16}
	var b strings.Builder
	renderClosesMarkdown(&b, in.closesReport())
	text := b.String()
	for _, want := range []string{
		"| 1999 | 2000.0 | 0.250 s | 0.250 s | 0.250 s | 7.250 s | 0 | 0 | 1 of 409 ISSUE_CHECKS_NOT_PASSING | 1 |",
		"The p99 rests on 1999 closes. Production's share is 12%; 1 of the 2000 closes have no request line with the field github_calls.",
		"is sent as the day's other changes of an issue",
		"Dry runs before the window: 2240.",
		"| 409 PARENT_STATUS_CONFLICT | 16 |",
		"| FIXT-1999 | 7.250 s | 200 | 1998 | 6 |\n| FIXT-1998 | 2.500 s | 200 | 1997 | not known |\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the section does not hold %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "| FIXT-1997 |") {
		t.Errorf("the section lists a close of 2.000 s as over 2 s:\n%s", text)
	}
}

// TestTheGitHubCallsOfACloseComeFromItsRequestLine: the dry run's line, a read's line and a title
// change of another issue give a close none. A step without the pods' logs says so.
func TestTheGitHubCallsOfACloseComeFromItsRequestLine(t *testing.T) {
	t.Parallel()
	step := func(edit func(log string)) judgeInputJSON {
		dir := judgeInputFixture(t)
		edit(filepath.Join(dir, "final-metrics-pod.log"))
		writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{MixSHA256: "mixsha", CopySHA256: "copysha", CorpusMultiple: 10, RateMultiple: 1, SessionMultiple: 1,
			Entries: []mixEntryRecord{issueReadPlanned}, Closes: &mixCloseRecord{Share: 0.08, Source: mixClosesGiven, Sent: closesOf(0.1, 0.1, 0.1)}}})
		return readAssembledInput(t, dir)
	}
	const line = `time=2026-12-01T12:00:05.000Z level=INFO msg="dispatch: request" method=%s route=%s path=%s caller_kind=session caller=ses-1 host=h:8766 address=192.0.2.1 peer=192.0.2.1 user_agent="x" status=200 elapsed_ms=40 bytes=10 db_ms=21%s` + "\n"
	got := step(func(log string) {
		f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range [][4]string{
			{"PATCH", closesRoute, "/api/v1/issues/FIXT-1", " github_calls=4"},
			{"PATCH", "/api/v2/issues/{key}", "/api/v2/issues/FIXT-2", " github_calls=0"},
			{"PATCH", closesRoute, "/api/v1/issues/FIXT-3", ""},
			{"PATCH", closesRoute, "/api/v1/issues/FIXT-30", " github_calls=9"},
			{"GET", closesRoute, "/api/v1/issues/FIXT-3", " github_calls=9"},
			{"POST", "/api/v1/issues/{key}/status-change", "/api/v1/issues/FIXT-2/status-change", " github_calls=9"},
		} {
			if _, err := fmt.Fprintf(f, line, l[0], l[1], l[2], l[3]); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	})
	var calls []string
	for _, s := range got.Closes.Sent {
		if s.GitHubCalls == nil {
			calls = append(calls, s.Key+" not known")
			continue
		}
		calls = append(calls, fmt.Sprintf("%s %d", s.Key, *s.GitHubCalls))
	}
	if want := []string{"FIXT-1 4", "FIXT-2 0", "FIXT-3 not known"}; !slices.Equal(calls, want) {
		t.Errorf("the closes' calls to GitHub are %q, want %q", calls, want)
	}
	bare := step(func(log string) {
		if err := os.Remove(log); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(bare.Closes.GitHubUnread, "holds no final-metrics-<pod>.log") {
		t.Errorf("a step without the pods' logs says %q of the calls to GitHub", bare.Closes.GitHubUnread)
	}
}

func closesFile(day time.Time, hours map[time.Duration]int64) mixClosesFile {
	f := mixClosesFile{From: day.Add(-mixDay), To: day.Add(3 * mixDay), Hours: []mixClosesHour{}}
	for _, after := range slices.Sorted(func(yield func(time.Duration) bool) {
		for after := range hours {
			if !yield(after) {
				return
			}
		}
	}) {
		f.Hours = append(f.Hours, mixClosesHour{Hour: day.Add(after), Closes: hours[after]})
	}
	return f
}

// TestAWeekWithClosesPlansTheLargerOfTheirTwoShares: the hour that is sent has 100 changes of an
// issue and the one counted day 2,000. With 10 closes in the hour and 40 in the day the share is
// 10%; with 2 and 100 it is the day's 5%. The closes of the day that does not count are left out.
// The closes come out of the route's rate, which stays, and the plan draws them. A file that names
// no share, or one over 1, is refused.
//
//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestAWeekWithClosesPlansTheLargerOfTheirTwoShares(t *testing.T) {
	in := newAgentsTestInputs(t)
	changes := func(w *mixWeek) {
		w.Routes = append(w.Routes, mixWeekRoute{Method: "PATCH", Route: closesRoute, PeakRequests: 100, MeanDay: mixWeekMean{Requests: 2000, AgentsPerConnected: 2000.0 / 120}})
	}
	day := agentsTestHour.Truncate(mixDay)
	for _, c := range []struct {
		name         string
		inHour, rest int64
		share        float64
	}{
		{"the hour's share is larger", 10, 30, 0.1},
		{"the days' share is larger", 2, 98, 0.05},
	} {
		file := writeTestJSON(t, "closes.json", closesFile(day, map[time.Duration]int64{3 * time.Hour: c.rest, 22 * time.Hour: c.inHour, 30 * time.Hour: 5000}))
		path, err := in.derive(t, changes, "-closes", file)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		doc, _, err := readMixFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got := doc.Agents.Closes
		if got.Source != mixClosesCounted || got.SHA256 == "" || !within(got.Share, c.share, 1e-12) || got.Hour.Closes != float64(c.inHour) || got.Hour.Requests != 100 ||
			got.Days.Closes != float64(c.inHour+c.rest) || got.Days.Requests != 2000 {
			t.Errorf("%s: the file holds %+v (hour %+v, days %+v), want a share of %g", c.name, got, got.Hour, got.Days, c.share)
		}
		const route = 100 * agentsTestMultiple / 3600
		closes, err := doc.plannedCloses(nil, 1)
		if err != nil || !within(closes, route*c.share, 1e-9) {
			t.Errorf("%s: %g closes a second are planned (%v), want %g", c.name, closes, err, route*c.share)
		}
		if half, err := doc.plannedCloses(nil, 0.5); err != nil || !within(half, closes/2, 1e-9) {
			t.Errorf("%s: at half of the load %g closes a second are planned (%v), want half of %g", c.name, half, err, closes)
		}
		routes, err := doc.plannedRoutes(nil, 1)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(routes, func(r mixPlannedRoute) bool { return r.Method == "PATCH" && r.Route == closesRoute })
		if i < 0 || !within(routes[i].PerSecond, route, 1e-9) || !within(routes[i].RequiredPerSecond, route, 1e-9) {
			t.Errorf("%s: the routes %+v do not plan the route at its whole %g a second", c.name, routes, route)
		}
		p, err := mixReplayPlanOf([]string{"-source", "mix", "-mix", path, "-copy", copyFixtureFile, "-duration", "3m", "-schedule", mixScheduleFixture, "-rate-multiple", "190.75", "-session-multiple", "190.75"})
		if err != nil {
			t.Fatal(err)
		}
		drawn, rest := planEntry(t, p, closesEntry), planEntry(t, p, mixBoardMoveRoute)
		if !within(drawn.PerSecond, route*c.share, 1e-9) || !within(rest.PerSecond, route*(1-c.share), 1e-9) {
			t.Errorf("%s: replay-plan sends %g closes and %g other changes a second, want %g and %g", c.name, drawn.PerSecond, rest.PerSecond, route*c.share, route*(1-c.share))
		}
		expected := c.share * float64(drawn.Offered+rest.Offered)
		if drawn.Offered == 0 || !within(float64(drawn.Offered), expected, 5*math.Sqrt(expected)) {
			t.Errorf("%s: replay-plan draws %d closes and %d other changes, want about %.0f closes", c.name, drawn.Offered, rest.Offered, expected)
		}
		for want, closes := range map[string]*mixCloses{"names no closes": nil, "agents.closes.share 1.5": {Share: 1.5, Source: mixClosesGiven}} {
			doc.Agents.Closes = closes
			if _, _, err := readMixFile(writeTestJSON(t, "mix.json", doc)); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: a mix file with the closes %+v gave %v, want a refusal with %q", c.name, closes, err, want)
			}
		}
	}
}

// TestTheShareOfTheClosesIsRefusedWhereItsInputsDoNotFit: a span that lacks a counted day, more
// closes than requests, and a share above 0 in an hour with no request of the route are refused.
func TestTheShareOfTheClosesIsRefusedWhereItsInputsDoNotFit(t *testing.T) {
	t.Parallel()
	day := winStart.Truncate(mixDay)
	key := mixKey{"PATCH", closesRoute}
	derive := func(in mixClosesInput, inHour float64) error {
		d := &mixDerivation{agents: &mixAgents{Hour: winStart, Days: []mixWeekDay{{Day: day, Counted: true}}},
			week:   map[mixKey]mixWeekRoute{key: {Method: "PATCH", Route: closesRoute, PeakRequests: inHour, MeanDay: mixWeekMean{Requests: 2000}}},
			inHour: func(r mixWeekRoute) float64 { return r.PeakRequests }}
		_, err := d.closes(in, []mixRoute{closesRouteAt(inHour)})
		return err
	}
	fits := closesFile(day, map[time.Duration]int64{12 * time.Hour: 10})
	late := fits
	late.From = day.Add(time.Hour)
	many := closesFile(day, map[time.Duration]int64{12 * time.Hour: 101})
	for _, c := range []struct {
		name   string
		in     mixClosesInput
		inHour float64
		want   string
	}{
		{"closes that fit", mixClosesInput{file: &fits}, 100, ""},
		{"a given share", mixClosesInput{given: new(0.08)}, 100, ""},
		{"no share", mixClosesInput{}, 100, "no share of closes"},
		{"a span that starts inside a counted day", mixClosesInput{file: &late}, 100, "run its statement again"},
		{"101 closes of 100 requests", mixClosesInput{file: &many}, 100, "do not belong together"},
		{"a share in an hour without the route", mixClosesInput{given: new(0.08)}, 0, "has none of them"},
		{"0 in an hour without the route", mixClosesInput{given: new(0.0)}, 0, ""},
	} {
		if err := derive(c.in, c.inHour); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want a refusal with %q", c.name, err, c.want)
		}
	}
}

// TestTheFlagsOfTheClosesGiveOneShare: the share is given or counted, never both and never left
// out, and the file is the statement's own answer.
func TestTheFlagsOfTheClosesGiveOneShare(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const span = `{"from": "2026-12-01T00:00:00+00:00", "to": "2026-12-02T00:00:00+00:00", "hours": `
	good := file("good.json", span+`[{"hour": "2026-12-01T12:00:00+00:00", "closes": 7}]}`)
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"a file", []string{"-closes", good}, ""},
		{"a share", []string{"-close-share", "0.08", "-closes-github-share", "0.12"}, ""},
		{"a share of 0", []string{"-close-share", "0"}, ""},
		{"neither", nil, "is required"},
		{"both", []string{"-closes", good, "-close-share", "0.08"}, "give one of them"},
		{"a share over 1", []string{"-close-share", "1.01"}, "-close-share must be from 0 to 1"},
		{"a share that is no number", []string{"-close-share", "NaN"}, "-close-share must be from 0 to 1"},
		{"a share of reads under 0", []string{"-close-share", "0.08", "-closes-github-share", "-0.1"}, "-closes-github-share must be from 0 to 1"},
		{"no such file", []string{"-closes", filepath.Join(dir, "absent.json")}, "absent.json"},
		{"another file", []string{"-closes", file("other.json", `{"routes": []}`)}, "is not what the statement"},
		{"no hours", []string{"-closes", file("null.json", span+`null}`)}, "names no span of whole hours"},
		{"a part of an hour", []string{"-closes", file("part.json", span+`[{"hour": "2026-12-01T12:30:00+00:00", "closes": 7}]}`)}, "not one count of a whole hour"},
		{"an hour after the span", []string{"-closes", file("after.json", span+`[{"hour": "2026-12-02T00:00:00+00:00", "closes": 7}]}`)}, "not one count of a whole hour"},
		{"an hour twice", []string{"-closes", file("twice.json", span+`[{"hour": "2026-12-01T12:00:00+00:00", "closes": 7}, {"hour": "2026-12-01T13:00:00+01:00", "closes": 7}]}`)}, "not one count of a whole hour"},
	} {
		fs := newCommandFlagSet("mix-agents", "", "")
		fs.SetOutput(io.Discard)
		flags := registerMixClosesFlags(fs)
		if err := parseCommandFlags(fs, c.args); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		in, err := flags.read()
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want a refusal with %q", c.name, err, c.want)
		}
		if err == nil && (in.given == nil) == (in.file == nil) {
			t.Errorf("%s: the flags give %+v, want a share or a file", c.name, in)
		}
	}
}

// TestTheClosesComeFromCallersWithAName: a close names who closes the issue, so callers without a
// name keep their requests and the others' closes make up the whole share, up to all they send.
func TestTheClosesComeFromCallersWithAName(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ share, closes float64 }{{0.3, 30}, {0.9, 60}} {
		doc := agentsMix(1)
		r := closesRouteAt(100)
		r.CallerKinds = map[string]float64{accesslog.KindSession: 45, accesslog.KindUser: 15, mixAnonymousKind: 40}
		doc.Routes, doc.Agents.Closes = []mixRoute{r}, &mixCloses{Share: c.share, Source: mixClosesGiven}
		s := &mixSetup{opt: mixReplayOptions{rate: 1, sessions: 1, hour: winStart.Format("15")}, doc: doc, hour: winStart.Hour()}
		if err := s.planLoad(nil); err != nil {
			t.Fatal(err)
		}
		closes, rest := s.entry(closesEntry), s.entry(mixBoardMoveRoute)
		if closes == nil || rest == nil {
			t.Fatalf("at a share of %g the plan holds %+v and %+v", c.share, closes, rest)
		}
		part := c.closes / 60
		for kind, perHour := range r.CallerKinds {
			want := perHour * part
			if kind == mixAnonymousKind {
				want = 0
			}
			if got := closes.rates[kind] * 3600; !within(got, want, 1e-9) {
				t.Errorf("at a share of %g %s sends %g closes an hour, want %g", c.share, kind, got, want)
			}
			if got := (closes.rates[kind] + rest.rates[kind]) * 3600; !within(got, perHour, 1e-9) {
				t.Errorf("at a share of %g %s sends %g requests an hour in all, want %g", c.share, kind, got, perHour)
			}
		}
		if !within(closes.perDay+rest.perDay, r.RequestsPerDay, 1e-9) || !within(closes.perHour[winStart.Hour()]+rest.perHour[winStart.Hour()], 100, 1e-9) {
			t.Errorf("at a share of %g the two entries hold %g and %g requests a day, want %g in all", c.share, closes.perDay, rest.perDay, r.RequestsPerDay)
		}
	}
}

// TestACloseTakesTheOpenIssueWithTheNearestNumberOfDocuments: of the issues with the same yes or no
// for an open question, the nearest number wins, and of two as near the one with more documents.
// Each issue is given once.
func TestACloseTakesTheOpenIssueWithTheNearestNumberOfDocuments(t *testing.T) {
	t.Parallel()
	issue := func(key string, documents int, openQuestion bool) mixCloseIssue {
		return mixCloseIssue{mixCloseShape: mixCloseShape{documents, openQuestion}, key: key}
	}
	choice := mixCloseChoice{open: map[bool][]mixCloseIssue{
		false: {issue("NONE", 0, false), issue("FOUR", 4, false), issue("EIGHT", 8, false), issue("MANY", 900, false)},
		true:  {issue("ASKED", 5, true)},
	}}
	for _, c := range []struct {
		like mixCloseShape
		want string
	}{
		{mixCloseShape{5, true}, "ASKED"},
		{mixCloseShape{5, true}, ""},
		{mixCloseShape{6, false}, "EIGHT"},
		{mixCloseShape{6, false}, "FOUR"},
		{mixCloseShape{6, false}, "NONE"},
		{mixCloseShape{6, false}, "MANY"},
		{mixCloseShape{6, false}, ""},
	} {
		if got, found := choice.nearest(c.like); got.key != c.want || found != (c.want != "") {
			t.Errorf("a close like %+v takes %q (%t), want %q", c.like, got.key, found, c.want)
		}
	}
}

// TestTheRunHoldsMoreIssuesThanItsClosesNeed: the number is the closes that the warm-up and the
// window are expected to draw, and five deviations more, so that a draw above the mean finds one.
func TestTheRunHoldsMoreIssuesThanItsClosesNeed(t *testing.T) {
	t.Parallel()
	at := func(s int) time.Time { return time.Unix(int64(s), 0) }
	if got := expectedArrivals([]rateSegment{{at(0), 1}, {at(60), 2}, {at(200), 9}}, at(120)); got != 180 {
		t.Errorf("60 s at 1 a second and 60 s at 2 expect %g arrivals, want 180", got)
	}
	s := &mixSetup{entries: []*mixEntry{{closes: true, total: 0.5}, {total: 100}}}
	if got := s.closesToHold(10*time.Minute, 40*time.Minute); got != 1500+194 {
		t.Errorf("the run holds %d issues, want 0.5 x 3,000 s and 5 x 38.7 more", got)
	}
}
