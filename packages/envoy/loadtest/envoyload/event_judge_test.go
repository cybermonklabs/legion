package envoyload

import (
	"context"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func madeEventRuns() map[string]struct {
	clause string
	build  func() *madeCase
} {
	return map[string]struct {
		clause string
		build  func() *madeCase
	}{
		"runs/h-v-events.yaml":               {"events.timings", madeEvents},
		"runs/h-v-events-count-at-send.yaml": {"events.count-at-send", func() *madeCase { return madeCountAtSend(2) }},
		"runs/h-v-events-drop.yaml":          {"events.drop", func() *madeCase { return madeDrop(1545, 16) }},
		"runs/h-v-events-faults.yaml":        {"events.drive-faults", madeStoreFaults},
	}
}

func eventVerdict(t *testing.T, m jobj, clause string) ClauseVerdict {
	t.Helper()
	record, opts, err := judgeInputs(m, JudgeOptions{})
	if err != nil {
		return ClauseVerdict{ID: clause, Status: ClauseFail, Detail: err.Error()}
	}
	report, err := sideAJudges().judge(context.Background(), "h-v-event-faults", record, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, verdict := range report.Clauses {
		if verdict.ID == clause {
			return verdict
		}
	}
	if report.Error != "" {
		return ClauseVerdict{ID: clause, Status: ClauseFail, Detail: report.Error}
	}
	t.Fatalf("the judge gave no verdict of %s:\n%s", clause, verdictText(report))
	return ClauseVerdict{}
}

func laterGeneration(file jobj, machine, instance string) {
	for _, program := range file["programs"].([]any) {
		if program := program.(jobj); program["machine_id"] == machine {
			program["generations"] = append(program["generations"].([]any), jobj{"instance_id": instance, "address": "127.0.0.1:18099", "inbox_prefix": "_INBOX." + instance, "nats_user": "listener-" + instance})
		}
	}
}

func runFileChanges() map[string]func(file, event jobj) {
	more := func(param string) func(jobj, jobj) {
		return func(_, event jobj) { event[param] = madeJSON[int](event[param]) + 1 }
	}
	larger := func(param string) func(jobj, jobj) {
		return func(_, event jobj) { event[param] = madeJSON[float64](event[param]) + 0.5 }
	}
	longer := func(param string, by time.Duration) func(jobj, jobj) {
		return func(_, event jobj) {
			event[param] = (made(time.ParseDuration(event[param].(string))) + by).String()
		}
	}
	return map[string]func(file, event jobj){
		"at":                  longer("at", time.Minute),
		"down_for":            longer("down_for", 30*time.Second),
		"share":               larger("share"),
		"absent_share":        larger("absent_share"),
		"sessions":            more("sessions"),
		"messages_after_move": more("messages_after_move"),
		"every": func(file, event jobj) {
			more("every")(file, event)
			first(file["builds"])["flags"] = jobj{"harnessDropEveryBuild": strconv.Itoa(madeJSON[int](event["every"]))}
		},
		"server": func(_, event jobj) { event["server"] = "nats-1" },
		"new_instance_id": func(file, event jobj) {
			event["new_instance_id"] = "machine-0-c"
			laterGeneration(file, event["machine_id"].(string), "machine-0-c")
		},
		"machine_id": func(file, event jobj) {
			event["machine_id"] = map[any]string{"machine-0": "machine-1", "machine-1": "machine-0"}[event["machine_id"]]
			if _, replaced := event["new_instance_id"]; replaced {
				event["new_instance_id"] = "machine-1-b"
				laterGeneration(file, "machine-1", "machine-1-b")
			}
		},
	}
}

func eventsOf(phase jobj) []jobj {
	var events []jobj
	if list, held := phase["events"].([]any); held {
		for _, event := range list {
			events = append(events, event.(jobj))
		}
	}
	if fault, held := phase["fault"].(jobj); held {
		events = append(events, fault)
	}
	return events
}

func TestTheJudgeHoldsEachEventToEachSettingOfItsRunFile(t *testing.T) {
	t.Parallel()
	changes, runs := runFileChanges(), madeEventRuns()
	files := made(fs.Glob(committedRunFiles, "runs/*.yaml"))
	files = append(files, made(fs.Glob(committedRunFiles, "runs/controls/*.yaml"))...)
	for _, name := range files {
		var file jobj
		if err := yaml.Unmarshal(made(committedRunFiles.ReadFile(name)), &file); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(file["checks"].([]any), any("h-v-event-faults")) {
			continue
		}
		run, known := runs[name]
		if !known {
			t.Errorf("%s makes events, and no made record of it is here to change", name)
			continue
		}
		whole := once(run.build)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			holds := ClausePass
			if slices.Contains(file["expect_fail"].([]any), any(run.clause)) {
				holds = ClauseFail
			}
			unchanged := whole()
			editRunFile(unchanged, func(jobj) {})
			if verdict := eventVerdict(t, unchanged, run.clause); verdict.Status != holds {
				t.Fatalf("the unchanged run file reads %s: %s", verdict.Status, verdict.Detail)
			}
			change := func(what string, edit func(file jobj)) {
				t.Run(what, func(t *testing.T) {
					m := whole()
					editRunFile(m, edit)
					if verdict := eventVerdict(t, m, run.clause); verdict.Status == holds {
						t.Errorf("a run file with another %s still agrees with the record: %s", what, verdict.Detail)
					}
				})
			}
			sized := false
			for i, phase := range file["phases"].([]any) {
				for j, event := range eventsOf(phase.(jobj)) {
					named, _ := event["event"].(string)
					if named == "" {
						named = event["fault"].(string)
					}
					for _, setting := range slices.Sorted(maps.Keys(event)) {
						if setting == "event" || setting == "fault" {
							continue
						}
						edit, known := changes[setting]
						if !known {
							t.Errorf("%s of %s has no other value here to try", setting, named)
							continue
						}
						sized = sized || setting == "share" || setting == "absent_share"
						change(named+" "+setting, func(file jobj) { edit(file, eventsOf(file["phases"].([]any)[i].(jobj))[j]) })
					}
				}
			}
			if sized {
				change("number of live sessions", func(file jobj) {
					axes, _ := first(file["phases"])["axes"].(jobj)
					if axes == nil {
						axes = jobj{"live_sessions": 1.0}
					}
					axes["live_sessions"] = 3 * madeJSON[float64](axes["live_sessions"])
					first(file["phases"])["axes"] = axes
				})
			}
		})
	}
}

func leafPaths(value any, path []string) [][]string {
	var paths [][]string
	switch value := value.(type) {
	case nil:
	case jobj:
		for _, key := range slices.Sorted(maps.Keys(value)) {
			paths = append(paths, leafPaths(value[key], append(slices.Clone(path), key))...)
		}
	case []any:
		for i := range value {
			paths = append(paths, leafPaths(value[i], append(slices.Clone(path), strconv.Itoa(i)))...)
		}
	default:
		paths = append(paths, path)
	}
	return paths
}

func otherValue(value any) any {
	switch value := value.(type) {
	case jobj, []any, nil:
		panic("no leaf")
	case bool:
		return !value
	case float64:
		return value + 1
	case string:
		if at, err := time.Parse(time.RFC3339Nano, value); err == nil {
			return at.Add(time.Hour).Format(time.RFC3339Nano)
		}
		return value + "-other"
	}
	panic("no other value")
}

func changeLeaf(value any, path []string) {
	for _, key := range path[:len(path)-1] {
		if list, ok := value.([]any); ok {
			value = list[made(strconv.Atoi(key))]
		} else {
			value = value.(jobj)[key]
		}
	}
	last := path[len(path)-1]
	if list, ok := value.([]any); ok {
		i := made(strconv.Atoi(last))
		list[i] = otherValue(list[i])
		return
	}
	value.(jobj)[last] = otherValue(value.(jobj)[last])
}

var shownNowhereElse = []string{"led_meta_group", "sessions_left_out"}

func TestTheJudgeReadsEachValueOfAnEventsRecord(t *testing.T) {
	t.Parallel()
	whole := once(madeEvents)
	judged := func(t *testing.T, m jobj) JudgeReport {
		t.Helper()
		return judgeOK(t, sideAJudges(), "h-v-event-faults", m, JudgeOptions{})
	}
	if report := judged(t, whole()); !report.Passed {
		t.Fatalf("the unchanged record reads %s: %s", report.Status, report.Error)
	}
	plain := func() jobj { return madeJSON[jobj](whole()["events"]) }
	for name, records := range plain() {
		if name == "run_end_stop" { // endStopIssues judges it, in another clause
			continue
		}
		event := first(records)
		delete(event, "evidence")
		changed := func(what string, edit func(event jobj)) {
			t.Run(name+" "+what, func(t *testing.T) {
				t.Parallel()
				m := whole()
				edit(first(m["events"].(jobj)[name]))
				if judged(t, m).Passed {
					t.Errorf("%s with another %s passes", name, what)
				}
			})
		}
		for _, path := range leafPaths(event, nil) {
			if slices.Contains(shownNowhereElse, path[len(path)-1]) {
				continue
			}
			changed(strings.Join(path, "."), func(event jobj) { changeLeaf(event, path) })
		}
		kinds := map[string]bool{}
		for _, evidence := range first(plain()[name])["evidence"].([]any) {
			kinds[evidence.(jobj)["kind"].(string)] = true
		}
		for kind := range kinds {
			t.Run(name+" evidence "+kind, func(t *testing.T) {
				t.Parallel()
				m := whole()
				event := first(m["events"].(jobj)[name])
				event["evidence"] = slices.DeleteFunc(event["evidence"].([]any), func(e any) bool { return e.(jobj)["kind"] == kind })
				if judged(t, m).Passed {
					t.Errorf("%s without its evidence %s passes", name, kind)
				}
			})
		}
	}
}

func swapPaths(times, one, other string) func(event jobj) {
	return func(event jobj) {
		by := first(event["sessions"])[times].(jobj)
		by[one], by[other] = by[other], by[one]
	}
}

func TestTheJudgeRefusesATimeWithoutTheFactThatMadeIt(t *testing.T) {
	t.Parallel()
	whole := once(madeEvents)
	for _, row := range []struct {
		name, event, says string
		change            func(event jobj)
	}{
		{"a server that followed the stream", "kill_nats_server", `killed nats-2 while the stream was led by "nats-1"`, func(event jobj) { event["stream_leader_at_kill"] = "nats-1" }},
		{"a reconnect with no message waiting", "reconnect_all", "does not show a message that waited", func(event jobj) { event["evidence"] = []any{} }},
		{"a reconnect whose messages were stored after it", "reconnect_all", "when it could be delivered at once", func(event jobj) {
			editEvidence(event, "messages_waiting", func(waited *[]MovedMessage) {
				(*waited)[0].Stored.StoredAt = (*waited)[0].Stored.StoredAt.Add(time.Second)
			})
		}},
		{"a replica kill with no message waiting", "kill_delivering_replica", "does not show a message that waited", func(event jobj) {
			event["evidence"] = slices.DeleteFunc(event["evidence"].([]any), func(e any) bool { return e.(jobj)["kind"] == "messages_waiting" })
		}},
		{"a replica kill whose messages were stored before it", "kill_delivering_replica", "when it could be delivered at once", func(event jobj) {
			editEvidence(event, "messages_waiting", func(waited *[]MovedMessage) {
				(*waited)[0].Stored.StoredAt = (*waited)[0].Stored.StoredAt.Add(-time.Second)
			})
		}},
		{"a revocation that sent nothing after it", "revoke_credential", "did not send session", func(event jobj) {
			revoked := map[string]time.Time{}
			for _, session := range madeJSON[[]R3RevokedSession](event["sessions"]) {
				revoked[session.SessionID] = session.RevokedAt
			}
			editEvidence(event, "sent_on_paths", func(sent *[]PathMessage) {
				*sent = slices.DeleteFunc(*sent, func(m PathMessage) bool { return m.Stored.StoredAt.After(revoked[m.SessionID]) })
			})
		}},
		{"a revocation that leaves a gap at its cut", "revoke_credential", "too long to say when it was cut off", func(event jobj) {
			cut := madeJSON[[]R3RevokedSession](event["sessions"])[0]
			editEvidence(event, "sent_on_paths", func(sent *[]PathMessage) {
				*sent = slices.DeleteFunc(*sent, func(m PathMessage) bool {
					return m.SessionID == cut.SessionID && m.Path == pathDirect && m.Stored.StoredAt.Sub(cut.RevokedAt).Abs() < 900*time.Millisecond
				})
			})
		}},
		{"a last message on the direct path that is the role path's", "revoke_credential", "another last message on its direct path", swapPaths("last_message_by_path", pathDirect, pathRole)},
		{"a last message on the role path that is the topic path's", "revoke_credential", "another last message on its role path", swapPaths("last_message_by_path", pathRole, pathTopic)},
		{"a last message on the topic path that is the direct path's", "revoke_credential", "another last message on its topic path", swapPaths("last_message_by_path", pathTopic, pathDirect)},
		{"a first missed message on the direct path that is the role path's", "revoke_credential", "another first missed message on its direct path", swapPaths("first_missed_by_path", pathDirect, pathRole)},
		{"a first missed message on the role path that is the topic path's", "revoke_credential", "another first missed message on its role path", swapPaths("first_missed_by_path", pathRole, pathTopic)},
		{"a first missed message on the topic path that is the direct path's", "revoke_credential", "another first missed message on its topic path", swapPaths("first_missed_by_path", pathTopic, pathDirect)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m := whole()
			row.change(first(m["events"].(jobj)[row.event]))
			verdict := eventVerdict(t, m, "events.timings")
			if verdict.Status == ClausePass || !strings.Contains(strings.Join(verdict.issues, "\n"), row.says) {
				t.Fatalf("the verdict is %s: %q, want a failure that says %q", verdict.Status, verdict.issues, row.says)
			}
		})
	}
}
