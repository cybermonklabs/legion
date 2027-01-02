package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const plantedCaller = "PLANTED-CALLER"

func sessionLine(at time.Time, session int) string {
	return fmt.Sprintf(`time=%s level=INFO msg="dispatch: request" method=GET route=/api/v1/issues/{key} path=/api/v1/issues/FIXT-1 caller_kind=session caller=%s-%d host=h:8766 address=192.0.2.1 peer=192.0.2.1 user_agent="x" status=200 elapsed_ms=9 bytes=10 db_ms=1 db_calls=1 db_wait_ms=0 roster_wait_ms=0`,
		at.Format(time.RFC3339Nano), plantedCaller, session)
}

func linesOfSessions(sessions int) []string {
	lines := []string{sessionLine(winStart.Add(-time.Minute), sessions)}
	for session := range sessions {
		for minute := range 30 - 3*session {
			lines = append(lines, sessionLine(winStart.Add(time.Duration(minute)*time.Minute), session))
		}
	}
	return lines
}

func TestTheReportHoldsTheLoadsSessionsToProductions(t *testing.T) {
	t.Parallel()
	spread := filepath.Join(t.TempDir(), "session-spread.json")
	if err := os.WriteFile(spread, []byte(`{"hour":"2026-12-29T00:00:00Z","sessions_that_sent":4,"requests_of_sessions":40,"requests":50,
		"by_caller_kind":{"session":40,"user":10},"requests_by_session":[20,10,5,5],"routes":{"GET /api/v1":[[0,1]]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sessionsAndBusiest := []string{measureLoadSendingSessions, measureLoadBusiestSessionShare}
	crowded := slices.Concat(linesOfSessions(8), slices.Repeat([]string{sessionLine(winStart, 0)}, 250))
	for _, c := range []struct {
		name            string
		lines, flags    []string
		sessions        float64
		busiest, all    float64
		minutes, beside string
		failed          []string
	}{
		{"a healthy spread", linesOfSessions(8), []string{"-session-spread", spread}, 8, 30, 161, "5 in the middle one of its 30 whole clock minutes, 1 in the lowest and 8 in the highest", "in production's hour from 2026-12-29T00:00:00Z", nil},
		{"one session with most requests", crowded, []string{"-session-spread", spread}, 8, 280, 411, "5 in the middle one", "in production's hour", []string{measureLoadBusiestSessionShare}},
		{"too few sessions", linesOfSessions(6), []string{"-session-spread", spread}, 6, 30, 140, "5 in the middle one", "in production's hour", []string{measureLoadSendingSessions}},
		{"no file of production's sessions", slices.Concat(linesOfSessions(3), crowded[len(crowded)-250:]), nil, 3, 280, 336, "3 in the middle one", "was given no -session-spread", nil},
	} {
		dir := stepWithPodLines(t, map[string][]string{"final-metrics-pod.log": c.lines})
		writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{MixSHA256: "mixsha", CopySHA256: "copysha", CorpusMultiple: 10, RateMultiple: 1, SessionMultiple: 2,
			Entries: []mixEntryRecord{issueReadPlanned}}})
		readAssembledInput(t, dir)
		rep, _, _ := judgeStep(t, dir, c.flags...)
		for id, want := range map[string]float64{measureLoadSendingSessions: c.sessions, measureLoadBusiestSessionShare: c.busiest / c.all, measureLoadWithoutSessionShare: 5 / c.all} {
			m, state := measureByID(t, rep.Measures, id), measurePass
			if slices.Contains(c.failed, id) {
				state = measureFail
			}
			held := c.flags != nil && slices.Contains(sessionsAndBusiest, id)
			if m.Value == nil || max(*m.Value-want, want-*m.Value) > 1e-9 || m.State != state || m.Gated != held || (m.Limit != nil) != held {
				t.Errorf("%s: %s is %+v, want %g, held to a limit %t, %s", c.name, id, m, want, held, state)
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

func TestOnlyWholeClockMinutesOfTheWindowAreCompared(t *testing.T) {
	t.Parallel()
	var tally sessionTally
	for at, sessions := range map[time.Duration]int{45 * time.Second: 9, 70 * time.Second: 2, 130 * time.Second: 4, 185 * time.Second: 1} {
		for session := range sessions {
			line, ok := parseRequestLine(time.Time{}, sessionLine(winStart.Add(at), session))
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
	plan := &mixPlanFile{Doc: mixDocument{Agents: &mixAgents{Hour: winStart}}}
	for text, want := range map[string]string{
		`{"hour":"2026-12-01T12:00:00Z",` + numbers + `}`: "",
		`{"hour":"2026-12-01T13:00:00Z",` + numbers + `}`: "is of the hour from 2026-12-01T13:00:00Z, and the load is of the hour from 2026-12-01T12:00:00Z",
		`{"hour":"2026-12-01T12:00:00Z","requests":2}`:    "does not hold an hour with its requests",
	} {
		path := filepath.Join(t.TempDir(), "session-spread.json")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := readSessionSpread(path, plan)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s gave %v, want %q", text, err, want)
		}
	}
}
