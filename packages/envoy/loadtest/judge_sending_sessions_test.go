package main

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const plantedCaller = "PLANTED-CALLER"

func sessionLine(at time.Time, session int, agent string) string {
	return fmt.Sprintf(`time=%s level=INFO msg="dispatch: request" method=GET route=/api/v1/issues/{key} path=/api/v1/issues/FIXT-1 caller_kind=session caller=%s-%d host=h:8766 address=192.0.2.1 peer=192.0.2.1 user_agent="%s" status=200 elapsed_ms=9 bytes=10 db_ms=1 db_calls=1 db_wait_ms=0 roster_wait_ms=0`,
		at.Format(time.RFC3339Nano), plantedCaller, session, agent)
}

func linesOfSessions(sessions int) []string {
	lines := []string{sessionLine(winStart.Add(-time.Minute), sessions, "x")}
	for session := range sessions {
		for minute := range 30 - 3*session {
			lines = append(lines, sessionLine(winStart.Add(time.Duration(minute)*time.Minute), session, "x"))
		}
	}
	return lines
}

// The load starts at a request in the second log read. In its ten minutes session 0 sends 6 of 12
// requests; its 50 later ones fall in the ten minutes from the first log's own first request alone.
func TestTheReportHoldsTheLoadsSessionsToTheLimitsGiven(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeJudgeStepJSON(t, dir, "session-spread.json", testSessionSpread(time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)))
	spread := []string{"-session-spread", filepath.Join(dir, "session-spread.json")}
	begins := winStart.Add(-25 * time.Minute)
	replay := mixWindowAgent(testMarkerNonce)
	first := slices.Concat(slices.Repeat([]string{sessionLine(begins.Add(2*time.Minute), 0, replay)}, 6), slices.Repeat([]string{sessionLine(begins.Add(11*time.Minute), 0, replay)}, 50),
		slices.Repeat([]string{sessionLine(begins.Add(3*time.Minute), 9, "x")}, 70))
	var second []string
	for session := 1; session <= 3; session++ {
		second = append(second, sessionLine(begins, session, replay), sessionLine(begins.Add(9*time.Minute), session, replay))
	}
	crowded := slices.Concat(linesOfSessions(8), slices.Repeat([]string{sessionLine(winStart, 0, "x")}, 250))
	const production = "in production's hour from 2026-12-29T00:00:00Z"
	for _, c := range []struct {
		name            string
		lines, flags    []string
		sessions        float64
		busiest, all    float64
		minutes, beside string
		failed          []string
	}{
		{"a healthy spread", linesOfSessions(8), append([]string{"-sessions-floor", "8", "-busiest-session-limit", "0.5"}, spread...), 8, 30, 161,
			"5 in the middle one of its 30 whole clock minutes, 1 in the lowest and 8 in the highest", production, nil},
		{"one session with most of the window's requests", crowded, append([]string{"-sessions-floor", "8", "-busiest-session-limit", "0.5"}, spread...), 8, 280, 411,
			"5 in the middle one", production, []string{measureLoadBusiestSessionShare}},
		{"one session with too many of the first requests", linesOfSessions(8), append([]string{"-sessions-floor", "8", "-busiest-session-limit", "0.49"}, spread...), 8, 30, 161,
			"5 in the middle one", production, []string{measureLoadBusiestAtStart}},
		{"too few sessions", linesOfSessions(6), append([]string{"-sessions-floor", "7", "-busiest-session-limit", "0.5"}, spread...), 6, 30, 140,
			"5 in the middle one", production, []string{measureLoadSendingSessions}},
		{"no limit", crowded, spread, 8, 280, 411, "5 in the middle one", production, nil},
		{"no file of production's sessions", linesOfSessions(8), []string{"-sessions-floor", "8", "-busiest-session-limit", "0.5"}, 8, 30, 161, "5 in the middle one", "was given no -session-spread", nil},
	} {
		dir := stepWithPodLines(t, map[string][]string{"final-metrics-a.log": first, "final-metrics-b.log": second, "final-metrics-pod.log": c.lines})
		readAssembledInput(t, dir)
		rep, _, _ := judgeStep(t, dir, c.flags...)
		limited := slices.Contains(c.flags, "-sessions-floor")
		for id, want := range map[string]float64{measureLoadSendingSessions: c.sessions, measureLoadBusiestAtStart: 0.5, measureLoadBusiestSessionShare: c.busiest / c.all, measureLoadWithoutSessionShare: 5 / c.all} {
			m, state := measureByID(t, rep.Measures, id), measurePass
			if slices.Contains(c.failed, id) {
				state = measureFail
			}
			held := limited && id != measureLoadWithoutSessionShare
			if m.Value == nil || math.Abs(*m.Value-want) > 1e-9 || m.State != state || m.Gated != held || (m.Limit != nil) != held {
				t.Errorf("%s: %s is %+v (value %v), want %g, held to a limit %t, %s", c.name, id, m, shown(m.Value), want, held, state)
			}
			if !strings.Contains(m.Reason, c.beside) {
				t.Errorf("%s: the reason of %s is %q, want %q in it", c.name, id, m.Reason, c.beside)
			}
		}
		if m := measureByID(t, rep.Measures, measureLoadSendingSessions); !strings.Contains(m.Reason, c.minutes) {
			t.Errorf("%s: the reason is %q, want %q in it", c.name, m.Reason, c.minutes)
		}
		for _, name := range []string{judgeInputFile, reportFile, reportMarkdownFile} {
			if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || strings.Contains(string(b), plantedCaller) {
				t.Errorf("%s: %s names a caller, or cannot be read: %v", c.name, name, err)
			}
		}
	}
}

func TestALimitOnSessionsThatWereNotReadIsNotPassed(t *testing.T) {
	t.Parallel()
	dir := stepWithPodLines(t, map[string][]string{"final-metrics-pod.log": linesOfSessions(8)})
	readAssembledInput(t, dir)
	rep, _, code := judgeStep(t, dir, "-busiest-session-limit", "0.5")
	if m := measureByID(t, rep.Measures, measureLoadBusiestAtStart); code == 0 || m.State != measureUnmeasured || !m.Gated || m.Value != nil || !strings.Contains(m.Reason, mixReplayAgent) {
		t.Errorf("with no request of the replay in the logs %s is %+v (exit %d), want it gated and unmeasured", m.ID, m, code)
	}
	var stdout, stderr bytes.Buffer
	if code, _ := runLoadgen([]string{"judge", "-step", dir, "-busiest-session-limit", "2.2"}, &stdout, &stderr); code != exitJudgeUsage || !strings.Contains(stderr.String(), "no share from 0 to 1") {
		t.Errorf("-busiest-session-limit 2.2 exits %d, want the refusal %d: %s", code, exitJudgeUsage, &stderr)
	}
}

func TestOnlyWholeClockMinutesOfTheWindowAreCompared(t *testing.T) {
	t.Parallel()
	var tally sessionTally
	for at, sessions := range map[time.Duration]int{45 * time.Second: 9, 70 * time.Second: 2, 130 * time.Second: 4, 185 * time.Second: 1} {
		for session := range sessions {
			line, ok := parseRequestLine(time.Time{}, sessionLine(winStart.Add(at), session, "x"))
			if !ok {
				t.Fatal("the planted line is no request line")
			}
			tally.add(line)
		}
	}
	r := tally.reading(reportWindow{From: winStart.Add(30 * time.Second), To: winStart.Add(210 * time.Second)})
	if r.Sessions != 9 || r.Minutes != 2 || r.LowestMinute != 2 || r.HighestMinute != 4 {
		t.Errorf("the reading is %+v, want 9 sessions, and 2 and 4 in the two whole clock minutes", r)
	}
}

func TestASpreadOfAnotherHourOrWithoutItsNumbersIsRefused(t *testing.T) {
	t.Parallel()
	const numbers = `"sessions_that_sent":1,"requests":2,"requests_by_session":[2]`
	for text, want := range map[string]string{
		`{"hour":"2026-12-01T12:00:00Z",` + numbers + `}`: "",
		`{"hour":"2026-12-01T13:00:00Z",` + numbers + `}`: "is of the hour from 2026-12-01T13:00:00Z, and the load is of the hour from 2026-12-01T12:00:00Z",
		`{"hour":"2026-12-01T12:00:00Z","requests":2}`:    "does not hold an hour with its requests",
	} {
		path := filepath.Join(t.TempDir(), "session-spread.json")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := readSessionSpread(path, winStart)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s gave %v, want %q", text, err, want)
		}
	}
}
