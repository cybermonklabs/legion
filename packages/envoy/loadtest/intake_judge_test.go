package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	intakeTestStart  = time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC)
	intakeTestRounds = intakeNumbers{rate: 1, length: 1000 * time.Second, records: 5}
	intakeTestStop   = intakeNumbers{rate: 1, length: 900 * time.Second}
)

func testAt(seconds int) time.Time { return intakeTestStart.Add(time.Duration(seconds) * time.Second) }

type intakeFiles map[string]any

func fileLines[T any](lines ...T) []any {
	out := make([]any, len(lines))
	for i, line := range lines {
		out[i] = line
	}
	return out
}

func (f intakeFiles) write(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range f {
		var b bytes.Buffer
		lines, many := content.([]any)
		if !many {
			lines = []any{content}
		}
		for _, line := range lines {
			if err := json.NewEncoder(&b).Encode(line); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, name), b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func (f intakeFiles) run(t *testing.T) *intakeRun {
	t.Helper()
	r, err := readIntakeRun(f.write(t))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func testBacklog(samples map[int]int) any {
	points := []any{}
	for at, n := range samples {
		points = append(points, map[string]any{"interval": map[string]any{"endTime": testAt(at).Format(time.RFC3339)}, "value": map[string]any{"int64Value": fmt.Sprint(n)}})
	}
	return map[string]any{"timeSeries": []any{map[string]any{"points": points}}}
}

func testLoad(seconds int, load intakeLoad) intakeFiles {
	accepted, handled := make([]any, seconds), make([]any, seconds)
	for i := range seconds {
		event := "check_run"
		if i%10 == 0 {
			event = "push"
		}
		id := fmt.Sprintf("d%d", i)
		accepted[i], handled[i] = acceptedDelivery{ID: id, Event: event, At: testAt(i)}, handledDelivery{ID: id, At: testAt(i + 1)}
	}
	times := webhooksRouteAnswers{Ms: stat{N: seconds, P99: 900}, LongestWaitMs: 2400}
	return intakeFiles{"load.json": load, "accepted.jsonl": accepted, "handled.jsonl": handled, "failed.jsonl": []any{}, "unaccepted.jsonl": []any{}, "instants.jsonl": []any{},
		"webhooks.json": map[string]any{"started": testAt(0), "planned_until": testAt(seconds), "minutes": []webhooksMinute{{Planned: seconds}},
			"twice": webhooksTwice{Planned: seconds / 100}, "answers": webhooksAnswers{Routes: map[string]webhooksRouteAnswers{"github": times, "slack": times}}}}
}

func testRounds() intakeFiles {
	files := testLoad(1000, intakeLoad{Check: "rounds", Target: "receiver", StatusApp: webhookTargetApp, CIRecords: 5})
	files["handled.jsonl"].([]any)[999] = handledDelivery{ID: "d999", At: testAt(1100)}
	files["backlog-ci.json"] = testBacklog(map[int]int{600: 40, 1000: 90, 1110: 0, 1300: 0})
	files["backlog-other.json"] = testBacklog(map[int]int{600: 1, 1110: 0, 1320: 0})
	var instants []any
	for i, what := range []string{"hub-0", "hub-1", "hub-2", "listener", "receiver-a", "receiver-b"} {
		instants = append(instants, intakeInstant{testAt(100 * i), what, "deleted"}, intakeInstant{testAt(100*i + 40), what, "ready"})
		if strings.HasPrefix(what, "hub") {
			instants = append(instants, intakeInstant{testAt(100*i + 90), what, "current"})
		}
	}
	files["instants.jsonl"] = instants
	ended := testAt(1400)
	agents := intakeAgentsRecord{Ended: &ended, Events: 100}
	for i := 1; i < 1400; i += 5 {
		answered, arrived := testAt(i).Add(100*time.Millisecond), testAt(i).Add(time.Second)
		agents.Sends = append(agents.Sends, agentSend{Sent: testAt(i), Answered: &answered, Arrived: &arrived})
	}
	files["agents.json"] = agents
	return files
}

func resultsOf(v *intakeVerdict, result string) []string {
	var lines []string
	for _, l := range v.Lines {
		if l.Result == result {
			lines = append(lines, l.Line)
		}
	}
	return lines
}

func TestARoundPassesOnlyWhereEachSentenceHolds(t *testing.T) {
	t.Parallel()
	slow := func(late func(*agentSend), from, to int) func(intakeFiles) {
		return func(f intakeFiles) {
			agents := f["agents.json"].(intakeAgentsRecord)
			for i := range agents.Sends {
				if s := &agents.Sends[i]; !s.Sent.Before(testAt(from)) && s.Sent.Before(testAt(to)) {
					late(s)
				}
			}
			f["agents.json"] = agents
		}
	}
	keepsPace := func(f intakeFiles) {
		f["handled.jsonl"].([]any)[999] = handledDelivery{ID: "d999", At: testAt(1000).Add(200 * time.Millisecond)}
	}
	waited := func(github, slack webhooksRouteAnswers) func(intakeFiles) {
		return func(f intakeFiles) {
			f["webhooks.json"].(map[string]any)["answers"] = webhooksAnswers{Routes: map[string]webhooksRouteAnswers{"github": github, "slack": slack}}
		}
	}
	good := webhooksRouteAnswers{Ms: stat{N: 1, P99: 1000}, LongestWaitMs: 2500}
	for name, tc := range map[string]struct {
		change          func(intakeFiles)
		fails, unknown  string
		failed, unknows int
	}{
		"all holds": {change: func(intakeFiles) {}},
		"an accepted event is nowhere": {change: func(f intakeFiles) { f["handled.jsonl"] = f["handled.jsonl"].([]any)[1:] },
			fails: "every event with a 2xx", failed: 1},
		"an accepted event lies in the failed place": {change: func(f intakeFiles) {
			f["handled.jsonl"] = f["handled.jsonl"].([]any)[1:]
			f["failed.jsonl"] = fileLines(failedDelivery{ID: "d0", Failure: "http_400"})
		}},
		"a status of another App has no key": {change: func(f intakeFiles) {
			f["load.json"] = intakeLoad{Check: "rounds", Target: "receiver", StatusApp: "1", CIRecords: 5}
			f["accepted.jsonl"].([]any)[1] = acceptedDelivery{ID: "s", Event: "status", At: testAt(1)}
		}, unknown: "every event with a 2xx", unknows: 1},
		"a queue holds events still": {change: func(f intakeFiles) { f["backlog-ci.json"] = testBacklog(map[int]int{1110: 0, 1300: 2}) },
			fails: "both work subscriptions were empty", failed: 1, unknown: "while the rest is worked off", unknows: 2},
		"one event in a thousand got no 2xx": {change: func(f intakeFiles) {
			f["accepted.jsonl"] = f["accepted.jsonl"].([]any)[1:]
			f["unaccepted.jsonl"] = fileLines(unacceptedDelivery{ID: "d0", Answer: "503"})
		}, fails: "events that got no 2xx", failed: 1},
		"an event is in neither file": {change: func(f intakeFiles) { f["accepted.jsonl"] = f["accepted.jsonl"].([]any)[1:] },
			unknown: "events that got no 2xx", unknows: 1},
		"each route has its own longest wait": {change: waited(webhooksRouteAnswers{Ms: good.Ms, LongestWaitMs: 8000}, webhooksRouteAnswers{Ms: good.Ms, LongestWaitMs: 2501}),
			fails: "longest wait for an answer to Slack", failed: 1},
		"GitHub's answers are slow": {change: waited(webhooksRouteAnswers{Ms: stat{N: 1, P99: 1001}, LongestWaitMs: 1}, good),
			fails: "99th percentile of the answer to GitHub", failed: 1},
		"no Slack event was sent": {change: waited(good, webhooksRouteAnswers{}), unknown: "to Slack", unknows: 2},
		"a session got an event twice": {change: func(f intakeFiles) {
			agents := f["agents.json"].(intakeAgentsRecord)
			agents.Repeats = []agentRepeat{{Event: "github.d1", At: []time.Time{testAt(1), testAt(2)}}}
			f["agents.json"] = agents
		}, fails: "no session got a second message", failed: 1},
		"sends get no answer in the load": {change: slow(func(s *agentSend) { s.Answered = nil }, 0, 100),
			fails: "answered, during the load", failed: 1},
		"sends arrive late while the rest is worked off": {change: slow(func(s *agentSend) { at := s.Sent.Add(3 * time.Second); s.Arrived = &at }, 1001, 1100),
			fails: "arrived, while the rest is worked off", failed: 1},
		"the listener keeps pace, so nothing is left to work off": {change: keepsPace},
		"the listener keeps pace, and sends are slow until the queues are seen empty": {change: func(f intakeFiles) {
			keepsPace(f)
			slow(func(s *agentSend) { at := s.Sent.Add(3 * time.Second); s.Arrived = &at }, 1001, 1320)(f)
		}, fails: "arrived, while the rest is worked off", failed: 1},
		"the second server goes before the first is current": {change: func(f intakeFiles) { f["instants.jsonl"].([]any)[3] = intakeInstant{testAt(60), "hub-1", "deleted"} },
			fails: "restarted, one after the other", failed: 1},
		"the load was smaller": {change: func(f intakeFiles) {
			f["load.json"] = intakeLoad{Check: "rounds", Target: "receiver", StatusApp: webhookTargetApp, CIRecords: 4}
		}, fails: "the load was the check's", failed: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := testRounds()
			tc.change(files)
			v := judgeRounds(files.run(t), intakeTestRounds)
			failed, unknown := resultsOf(v, intakeFail), resultsOf(v, intakeUnknown)
			if len(failed) != tc.failed || !strings.Contains(strings.Join(failed, "\n"), tc.fails) {
				t.Errorf("these lines fail: %q, want %d with %q", failed, tc.failed, tc.fails)
			}
			if len(unknown) != tc.unknows || !strings.Contains(strings.Join(unknown, "\n"), tc.unknown) {
				t.Errorf("these lines are not measured: %q, want %d with %q", unknown, tc.unknows, tc.unknown)
			}
			if want := tc.failed+tc.unknows == 0; v.Passed != want {
				t.Errorf("the verdict passed: %t, want %t", v.Passed, want)
			}
		})
	}
}

func TestAnotherRunsFailedEventsDoNotChangeWhatARoundMeasures(t *testing.T) {
	t.Parallel()
	files := testRounds()
	alone := judgeRounds(files.run(t), intakeTestRounds)
	files["failed.jsonl"] = fileLines(failedDelivery{ID: "of-another-run", Failure: "http_400"})
	if v := judgeRounds(files.run(t), intakeTestRounds); v.Lines[0].Measured != alone.Lines[0].Measured {
		t.Errorf("beside another run's failed event the round measures %q, want %q", v.Lines[0].Measured, alone.Lines[0].Measured)
	}
}

func TestTheControlCountsOnlyWhereItFailsUnderTheChecksLoad(t *testing.T) {
	t.Parallel()
	lose := func(f intakeFiles) {
		f["accepted.jsonl"] = f["accepted.jsonl"].([]any)[1:]
		f["unaccepted.jsonl"] = fileLines(unacceptedDelivery{ID: "d0", Answer: "error"})
	}
	for name, tc := range map[string]struct {
		change func(intakeFiles)
		counts bool
	}{
		"events failed":                    {lose, true},
		"no event failed":                  {func(intakeFiles) {}, false},
		"events failed under another load": {func(f intakeFiles) { lose(f); f["load.json"] = intakeLoad{Check: "rounds", Target: intakeAtListener} }, false},
	} {
		files := testRounds()
		files["load.json"] = intakeLoad{Check: "rounds", Target: intakeAtListener, CIRecords: 5}
		delete(files, "handled.jsonl")
		tc.change(files)
		if v := judgeRounds(files.run(t), intakeTestRounds); v.Passed != tc.counts {
			t.Errorf("%s: the control counts: %t (%s), want %t", name, v.Passed, v.Verdict, tc.counts)
		}
	}
}

func testNotice(policy, state string, began, published int) alarmNotice {
	n := alarmNotice{Published: testAt(published), Subscription: "pubsub://example-project/pages"}
	n.Incident.PolicyName, n.Incident.State, n.Incident.StartedAt = policy, state, json.Number(fmt.Sprint(testAt(began).Unix()))
	return n
}

func quietly(n alarmNotice) alarmNotice {
	n.Subscription = "pubsub://example-project/quiet"
	return n
}

func testDelay() (stops map[string]intakeFiles, alarms intakeAlarms, resend intakeResend) {
	stops = map[string]intakeFiles{}
	for _, lane := range []string{"ci", "other", "write"} {
		files := testLoad(1200, intakeLoad{Check: "stop", Lane: lane, StatusApp: webhookTargetApp})
		files["instants.jsonl"] = fileLines(intakeInstant{testAt(-200), lane, "stopping"}, intakeInstant{testAt(100), lane, "stopped"}, intakeInstant{testAt(880), lane, "starting"}, intakeInstant{testAt(1000), lane, "started"})
		accepted, handled := files["accepted.jsonl"].([]any), files["handled.jsonl"].([]any)
		if lane == "write" {
			files["accepted.jsonl"], files["handled.jsonl"] = append(accepted[:100:100], accepted[1000:]...), append(handled[:100:100], handled[1000:]...)
			files["unaccepted.jsonl"] = fileLines(unacceptedDelivery{ID: "d500", At: testAt(500), Answer: "503"})
		} else {
			for i := 100; i < 1000; i++ {
				if webhookCILane[accepted[i].(acceptedDelivery).Event] == (lane == "ci") {
					handled[i] = handledDelivery{ID: fmt.Sprintf("d%d", i), At: testAt(1300)}
				}
			}
		}
		stops[lane] = files
	}
	const sent = 30_010
	bad := testLoad(100, intakeLoad{Check: "bad-events", StatusApp: webhookTargetApp})
	bad["webhooks.json"].(map[string]any)["planned_until"] = testAt(sent + 6000)
	bad["bad.json"] = intakeBadRecord{Refused: intakeBadEvent{ID: "refused", At: testAt(sent)}, Failing: intakeBadEvent{ID: "failing", At: testAt(sent)}, Marker: "marker-1"}
	hours := func(n int) time.Time { return testAt(sent + 5900).Add(-time.Duration(n) * time.Hour) }
	bad["old.json"] = intakeOldRecord{At: testAt(sent + 5900), Older: intakeOldCopy{"refused", hours(73)}, Younger: intakeOldCopy{"failing", hours(71)}}
	bad["failed.jsonl"] = fileLines(failedDelivery{"refused", "http_400", hours(73), testAt(sent + 5900)}, failedDelivery{"failing", "retry_time_exceeded", hours(71), testAt(sent + 5900)},
		failedDelivery{"refused", "http_400", testAt(sent), testAt(sent + 1)}, failedDelivery{"failing", "retry_time_exceeded", testAt(sent), testAt(sent + 5500)},
		failedDelivery{"refused", "http_400", testAt(sent), testAt(sent + 6101)})
	bad["handled.jsonl"] = append(bad["handled.jsonl"].([]any), handledDelivery{ID: "failing", At: testAt(sent + 6102)})
	stops["bad"] = bad
	stops["ends"] = intakeFiles{"load.json": intakeLoad{Check: "end-listener"},
		"instants.jsonl": fileLines(intakeInstant{testAt(20_000), "listener", "ended"}, intakeInstant{testAt(20_100), "listener", "ended"}, intakeInstant{testAt(20_200), "listener", "ended"})}
	alarms.policies = map[string]string{"ci": "CI waits", "other": "other waits", "write": "no write", "warning": "fails for an hour", "failed": "failed place", "crash": "crashes"}
	alarms.sources = map[string]string{"page": "pubsub://example-project/pages", "quiet": "pubsub://example-project/quiet"}
	alarms.notices = []alarmNotice{testNotice("CI waits", "open", 640, 700), testNotice("other waits", "open", 700, 820), testNotice("no write", "open", 400, 400),
		quietly(testNotice("fails for an hour", "open", sent+3800, sent+3900)), quietly(testNotice("failed place", "open", sent+50, sent+60)), testNotice("crashes", "open", 20_240, 20_250)}
	return stops, alarms, intakeResend{at: testAt(sent + 6100)}
}

func TestADelayPassesOnlyWhereEachStopAndEachBadEventEndedAsTheCheckSays(t *testing.T) {
	t.Parallel()
	output := func(text string) func(*testing.T, map[string]intakeFiles, *intakeAlarms, *intakeResend) {
		return func(t *testing.T, _ map[string]intakeFiles, _ *intakeAlarms, resend *intakeResend) {
			resend.output = filepath.Join(t.TempDir(), "resend.txt")
			if err := os.WriteFile(resend.output, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	const (
		warned     = "warning: delivery \"refused\" is older than 72 hours and an agent may receive it again\n"
		warnedBoth = warned + "warning: delivery \"failing\" is older than 72 hours and an agent may receive it again\n"
		resent     = "Resending delivery \"refused\" (failure http_400).\nResending delivery \"failing\" (failure retry_time_exceeded).\n"
		summary    = "Resent 2 of 2 failed deliveries.\n"
		said       = resent + summary + resent + warned + summary
	)
	for name, tc := range map[string]struct {
		change  func(*testing.T, map[string]intakeFiles, *intakeAlarms, *intakeResend)
		fails   []string
		unknown int
	}{
		"all holds": {change: output(said)},
		"a waiting event was handled in the stop": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			stops["ci"]["handled.jsonl"].([]any)[501] = handledDelivery{ID: "d501", At: testAt(502)}
		}, fails: []string{"stop ci: the events that waited"}},
		"a waiting event was handled too late": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			stops["other"]["handled.jsonl"].([]any)[500] = handledDelivery{ID: "d500", At: testAt(1000 + 1801)}
		}, fails: []string{"stop other: the events that waited"}},
		"the receivers wrote in the stop": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			stops["write"]["accepted.jsonl"] = append(stops["write"]["accepted.jsonl"].([]any), acceptedDelivery{ID: "d1", Event: "push", At: testAt(600)})
		}, fails: []string{"stop write: without the right"}},
		"a page came 11 minutes after the denied read, 16 after the stop was asked for": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			a.notices[0] = testNotice("CI waits", "open", 640, 100+11*60)
		}},
		"the same page of the stop that takes the right to write": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			a.notices[2] = testNotice("no write", "open", 640, 100+11*60)
		}, fails: []string{"stop write: the first page"}},
		"a page of the stop that takes the right to write came after 13 minutes": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			a.notices[2] = testNotice("no write", "open", 640, 100+13*60)
		}, fails: []string{"stop write: the first page"}},
		"an incident began in time and its notice came after 13 minutes": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			a.notices[0] = testNotice("CI waits", "open", 640, 100+13*60)
		}, fails: []string{"stop ci: the first page"}},
		"one page was an older incident's late notice, and one was a closed one": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			a.notices[0], a.notices[2] = testNotice("CI waits", "open", -300, 400), testNotice("no write", "closed", 400, 400)
		}, fails: []string{"stop ci: the first page", "stop write: the first page"}},
		"the failing event paged": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			a.notices = append(a.notices, testNotice("crashes", "open", 35_500, 35_600))
		}, fails: []string{"paged nobody"}},
		"a stop's notice and the ended processes' came on the quiet source": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			a.notices[0], a.notices[5] = quietly(a.notices[0]), quietly(a.notices[5])
		}, fails: []string{"stop ci: the first page", "within an hour paged"}},
		"the failing event's warning paged somebody too": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			a.notices = append(a.notices, testNotice("fails for an hour", "open", 33_810, 33_910))
		}, fails: []string{"paged nobody"}},
		"the failing event's warning came as a page only": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			a.notices[3] = testNotice("fails for an hour", "open", 33_810, 33_910)
		}, fails: []string{"warned after about an hour", "paged nobody"}},
		"the failed place's alarm came as a page": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			a.notices[4].Subscription = a.sources["page"]
		}},
		"nobody read the quiet source": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			delete(a.sources, "quiet")
		}, unknown: 2},
		"nobody told the alarms": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			a.err = os.ErrNotExist
		}, unknown: 7},
		"one bad event stayed away after the command": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			stops["bad"]["failed.jsonl"] = stops["bad"]["failed.jsonl"].([]any)[:4]
		}, fails: []string{"came to the handler again"}},
		"the command quoted a body":               {change: output(said + "marker-1"), fails: []string{"nothing of the bodies"}},
		"the command warned of both":              {change: output(resent + summary + resent + warnedBoth + summary), fails: []string{"first warned"}},
		"the command warned of none":              {change: output(resent + summary + resent + summary), fails: []string{"first warned"}},
		"the warning came after the summary":      {change: output(resent + summary + resent + summary + warned), fails: []string{"first warned"}},
		"the command did not take the copies yet": {change: output(resent + summary), unknown: 1},
		"nobody made old copies": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			delete(stops["bad"], "old.json")
		}, unknown: 1},
		"the command ran before the old copies were made": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			r.at = testAt(35_900)
		}, unknown: 3},
		"the younger copy was 72 hours old when the command ran": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			old := stops["bad"]["old.json"].(intakeOldRecord)
			old.Younger.Received = r.at.Add(-72 * time.Hour)
			stops["bad"]["old.json"] = old
		}, unknown: 1},
		"nobody ran the command yet": {change: func(_ *testing.T, _ map[string]intakeFiles, _ *intakeAlarms, r *intakeResend) { *r = intakeResend{} }, unknown: 3},
		"a stop and the ends are not in": {change: func(t *testing.T, stops map[string]intakeFiles, a *intakeAlarms, r *intakeResend) {
			output(said)(t, stops, a, r)
			delete(stops, "ci")
			delete(stops, "ends")
		}, unknown: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stops, alarms, resend := testDelay()
			tc.change(t, stops, &alarms, &resend)
			var runs []*intakeRun
			for _, files := range stops {
				runs = append(runs, files.run(t))
			}
			v := judgeDelay(runs, alarms, resend, intakeTestStop)
			failed, unknown := resultsOf(v, intakeFail), resultsOf(v, intakeUnknown)
			for _, want := range tc.fails {
				if !strings.Contains(strings.Join(failed, "\n"), want) {
					t.Errorf("no failed line has %q: %q", want, failed)
				}
			}
			if len(failed) != len(tc.fails) || len(unknown) != tc.unknown || v.Passed != (len(tc.fails)+tc.unknown == 0) {
				t.Errorf("failed %q, not measured %q, passed %t; want %d and %d", failed, unknown, v.Passed, len(tc.fails), tc.unknown)
			}
		})
	}
}

func TestAStopSaysHowLongTheAccessTookToChange(t *testing.T) {
	t.Parallel()
	stops, alarms, resend := testDelay()
	v := judgeDelay([]*intakeRun{stops["ci"].run(t)}, alarms, resend, intakeTestStop)
	for _, l := range v.Lines {
		if l.Result == intakeReading && l.Measured == "the stop 5m0s, the start 2m0s" {
			return
		}
	}
	t.Errorf("no reading gives the 5 minutes to the stop and the 2 to the start: %+v", v.Lines)
}

func TestTheJudgesExitIsItsVerdictAndTheFileHoldsEachLine(t *testing.T) {
	t.Parallel()
	dir, out := testRounds().write(t), filepath.Join(t.TempDir(), "verdict.json")
	var printed bytes.Buffer
	if err := runIntakeJudge([]string{"-check", "rounds", "-dir", dir, "-out", out}, &printed); err == nil {
		t.Error("a load of 1 event a second passed the check of 1,080")
	}
	v := readTestJSON[intakeVerdict](t, out)
	for _, l := range v.Lines {
		if !strings.Contains(printed.String(), l.Line) {
			t.Errorf("the printed verdict lacks %q", l.Line)
		}
	}
	if len(v.Lines) == 0 || len(v.Waiting) == 0 {
		t.Errorf("the file holds %d lines and %d minutes of what waited", len(v.Lines), len(v.Waiting))
	}
	if err := runIntakeJudge([]string{"-check", "delay", "-dir", dir, "-out", out}, &printed); err == nil {
		t.Error("the check delay took the directory of a round")
	}
}
