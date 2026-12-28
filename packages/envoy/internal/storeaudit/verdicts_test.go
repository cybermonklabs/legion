package storeaudit_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

var judged = process{
	name: "judged", stores: 2, readsUnheld: "KV_unmade", leavesUnnamed: "KV_state", neverAsks: []string{"KV_off"},
	durables: []string{"ENVOY_NOTIFICATIONS/reader", "ENVOY_CI_COPIES/reader"},
	passes:   []pass{{done: "opened"}, {done: "swept", failed: "sweep failed", paced: true}},
}

func servedStart() startReport {
	return startReport{
		Served: true, ServedFor: span(75 * time.Second), KeptServing: true,
		Logged:   map[string]int{"opened": 1, "swept": 1},
		Durables: []string{"ENVOY_NOTIFICATIONS/reader"}, Bound: []string{"ENVOY_NOTIFICATIONS/reader"},
	}
}

func servedReport() report {
	return report{
		Window: span(75 * time.Second), Held: []string{"ENVOY_NOTIFICATIONS", "KV_a", "KV_b"},
		Counted: []string{"KV_a", "KV_b"}, Unheld: []string{"KV_unmade"},
		Events: []eventReport{{Name: "reconnect", Judged: true}},
		Starts: []startReport{servedStart(), servedStart()},
	}
}

func missingReport(store string, lines, afterServing int) report {
	start := servedStart()
	start.NamedFor = span(80 * time.Second)
	if lines > 0 {
		start.Named = []naming{{Store: store, Lines: lines, AfterServing: afterServing}}
	}
	r := servedReport()
	r.Lacks, r.Unheld, r.Starts = store, []string{store}, []startReport{start}
	return r
}

func waitingReport(store string) report {
	r := missingReport(store, 1, 0)
	start := &r.Starts[0]
	start.Served, start.ServedFor, start.KeptServing = false, 0, false
	return r
}

func controlReport() report {
	r := servedReport()
	for _, source := range []string{sourceTrace, sourceAuditEvents, sourceSubscriber} {
		r.Writes = append(r.Writes, write{Source: source, Operation: operation{"CREATE", "KV_a"}})
	}
	return r
}

func TestEachJudgementFindsItsFault(t *testing.T) {
	filled := func(r report) []string { return judgeFilled(judged, r, true) }
	unpaced := func(r report) []string { return judgeFilled(judged, r, false) }
	started := func(r report) []string { return judgeStart(judged, r) }
	missing := func(r report) []string { return judgeMissing(judged, r) }
	created := func(r *report) {
		r.Writes = []write{{Source: sourceSubscriber, Operation: operation{"CREATE", "KV_a"}}}
	}
	for _, row := range []struct {
		name  string
		judge func(report) []string
		good  report
		fault func(*report)
		want  string
	}{
		{"a write on a filled hub", filled, servedReport(), created, "CREATE KV_a"},
		{"a write on the start hub", started, servedReport(), created, "CREATE KV_a"},
		{"a write without one store", missing, missingReport("KV_a", 2, 1), created, "CREATE KV_a"},
		{"a restore", filled, servedReport(), func(r *report) {
			r.Writes = []write{{Source: sourceTrace, Operation: operation{"RESTORE", "KV_a"}}}
		}, "RESTORE KV_a"},
		{"a store named missing on a filled hub", filled, servedReport(), func(r *report) {
			r.Starts[1].Named = []naming{{Store: "KV_a", Lines: 1}}
		}, "start 2 named KV_a as missing"},
		{"a store not found on a filled hub, with no repair", filled, servedReport(), func(r *report) {
			r.Starts[1].NotFound = []string{"KV_a: nats: bucket not found"}
		}, "start 2 logged 1 lines of a store it did not find on a filled hub, the first: KV_a: nats: bucket not found"},
		{"a store asked for that no maker made", filled, servedReport(), func(r *report) {
			r.Unheld = append(r.Unheld, "KV_c")
		}, "asked for KV_c"},
		{"a store asked for that a setting turns off", filled, servedReport(), func(r *report) {
			r.Counted = append(r.Counted, "KV_off")
		}, "asked for KV_off, which its settings turn off"},
		{"a floor not reached", filled, servedReport(), func(r *report) {
			r.Counted = []string{"KV_a"}
		}, "1 stores that the hub holds, fewer than 2: [KV_a]"},
		{"a durable not on the hub", filled, servedReport(), func(r *report) {
			r.Starts[1].Durables, r.Starts[1].Bound = nil, nil
		}, "start 2 bound no subscriber to ENVOY_NOTIFICATIONS/reader"},
		{"a durable on the hub that no start subscribes", started, servedReport(), func(r *report) {
			r.Starts[0].Bound = nil
		}, "start 1 bound no subscriber to ENVOY_NOTIFICATIONS/reader"},
		{"a durable of a stream that this hub holds", filled, servedReport(), func(r *report) {
			r.Held = append(r.Held, "ENVOY_CI_COPIES")
		}, "start 1 bound no subscriber to ENVOY_CI_COPIES/reader"},
		{"an event not driven", filled, servedReport(), func(r *report) {
			r.Events[0].Failed = "no connection dropped"
		}, "the event reconnect was not driven: no connection dropped"},
		{"no serving point", filled, servedReport(), func(r *report) {
			r.Starts[1] = startReport{}
		}, "start 2 reached no serving point"},
		{"an early exit", started, servedReport(), func(r *report) {
			r.Starts[0].Exited, r.Starts[0].ExitCode = true, 7
		}, "start 1 served and exited by itself with code 7"},
		{"an early exit without one store", missing, missingReport("KV_a", 2, 1), func(r *report) {
			r.Starts[0].Exited = true
		}, "start 1 served and exited by itself with code 0"},
		{"a readiness read that fails without one store", missing, missingReport("KV_a", 2, 1), func(r *report) {
			r.Starts[0].Unready = []string{`/readyz: 503 {"error":"ci cache refilling"}`}
		}, `start 1 failed a readiness read: /readyz: 503 {"error":"ci cache refilling"}`},
		{"a start shorter than the window", started, servedReport(), func(r *report) {
			r.Starts[1].ServedFor = span(74 * time.Second)
		}, "start 2 served for 1m14s, less than 1m15s"},
		{"a process that stops serving", filled, servedReport(), func(r *report) {
			r.Starts[0].KeptServing = false
		}, "start 1 served nothing at the end of its window"},
		{"a readiness read that fails", filled, servedReport(), func(r *report) {
			r.Starts[0].Unready = []string{"/healthz: 503"}
		}, "start 1 failed a readiness read: /healthz: 503"},
		{"a loop with no pass", filled, servedReport(), func(r *report) {
			r.Starts[1].Logged = map[string]int{"swept": 1}
		}, `start 2 logged no "opened"`},
		{"a sweep in one start only, at the test's pace", filled, servedReport(), func(r *report) {
			r.Starts[1].Logged = map[string]int{"opened": 1}
		}, `start 2 logged no "swept"`},
		{"no sweep at production's pace", unpaced, servedReport(), func(r *report) {
			r.Starts[0].Logged, r.Starts[1].Logged = map[string]int{"opened": 1}, map[string]int{"opened": 1}
		}, `no start logged "swept"`},
		{"a sweep that fails", filled, servedReport(), func(r *report) {
			r.Starts[0].Logged = map[string]int{"opened": 1, "swept": 1, "sweep failed": 1}
		}, `start 1 logged "sweep failed"`},
		{"an empty hub that a process serves on", judgeEmpty, waitingReport("KV_a"), func(r *report) {
			r.Starts[0].Served = true
		}, "start 1 served on a hub that holds no store"},
		{"an empty hub that a process names nothing on", judgeEmpty, waitingReport("KV_a"), func(r *report) {
			r.Starts[0].Named = nil
		}, "start 1 named no missing store"},
		{"an empty hub left too soon", judgeEmpty, waitingReport("KV_a"), func(r *report) {
			r.Starts[0].NamedFor = span(time.Second)
		}, "start 1 ran on for 1s after"},
		{"no second line", missing, missingReport("KV_a", 2, 1), func(r *report) {
			r.Starts[0].Named[0].Lines = 1
		}, "start 1 named KV_a in 1 lines, 1 of them after its serving point"},
		{"no line after the serving point", missing, missingReport("KV_a", 2, 1), func(r *report) {
			r.Starts[0].Named[0].AfterServing = 0
		}, "start 1 named KV_a in 2 lines, 0 of them after its serving point"},
		{"an unnamed copied bucket", missing, missingReport("KV_"+bus.KnownSessionBucket, 1, 0), func(r *report) {
			r.Starts[0].Named = nil
		}, "start 1 named KV_" + bus.KnownSessionBucket + " in no line"},
		{"a store the process never asks for", missing, missingReport("KV_a", 2, 1), func(r *report) {
			r.Unheld = nil
		}, "never asked for KV_a"},
		{"a start held up by a store beyond the seven", missing, waitingReport("KV_envoy_sessions"), func(r *report) {
			r.Lacks, r.Unheld, r.Starts[0].Named[0].Store = "KV_a", []string{"KV_a"}, "KV_a"
		}, "start 1 reached no serving point without KV_a"},
		{"a waiting start that names nothing", missing, waitingReport("KV_envoy_sessions"), func(r *report) {
			r.Starts[0].Named = nil
		}, "start 1 named KV_envoy_sessions in no line"},
		{"a control that sees no write", judgeControl, controlReport(), func(r *report) {
			r.Writes = nil
		}, "no source saw"},
		{"a control whose subscriber is blind", judgeControl, controlReport(), func(r *report) {
			r.Writes = slices.DeleteFunc(r.Writes, func(w write) bool { return w.Source == sourceSubscriber })
		}, "the request subscriber did not see CREATE KV_a"},
		{"a control whose trace is blind", judgeControl, controlReport(), func(r *report) {
			r.Writes = slices.DeleteFunc(r.Writes, func(w write) bool { return w.Source == sourceTrace })
		}, "the request trace did not see CREATE KV_a"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if problems := row.judge(row.good); len(problems) != 0 {
				t.Fatalf("a run without the fault fails: %q", problems)
			}
			row.fault(&row.good)
			if problems := row.judge(row.good); !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, row.want) }) {
				t.Fatalf("the judgement is %q, want one that contains %q", problems, row.want)
			}
		})
	}
}

func TestAStoreTakenAsAStateMayGoUnnamed(t *testing.T) {
	if problems := judgeMissing(judged, missingReport(judged.leavesUnnamed, 0, 0)); len(problems) != 0 {
		t.Fatalf("the one store the process may leave unnamed fails: %q", problems)
	}
	if problems := judgeMissing(judged, missingReport("KV_a", 0, 0)); len(problems) == 0 {
		t.Fatal("another store that no line names passes")
	}
}

func TestARefusedWriteOfTheControlIsSeenByItsViolation(t *testing.T) {
	r := servedReport()
	for _, source := range []string{sourceTrace, sourceViolations} {
		r.Writes = append(r.Writes, write{Source: source, Operation: operation{"CREATE", "KV_a"}})
	}
	if problems := judgeControl(r); len(problems) != 0 {
		t.Fatalf("a create that the server refused fails the control: %q", problems)
	}
}

func TestEachStoreHasOneTarget(t *testing.T) {
	stores := []string{"KV_a", "KV_b"}
	for _, row := range []struct {
		name           string
		place, targets int
		store, failure string
	}{
		{"the store at its place", 2, 2, "KV_b", ""},
		{"a target with no store", 3, 3, "", "place 3 holds no store"},
		{"a store with no target", 1, 1, "", "KV_b has no target"},
	} {
		t.Run(row.name, func(t *testing.T) {
			store, err := storeAt(stores, row.place, row.targets)
			if err == nil {
				err = errors.New("")
			}
			if store != row.store || !strings.Contains(err.Error(), row.failure) || (row.failure == "") != (err.Error() == "") {
				t.Fatalf("storeAt gives %q, %v; want %q and a failure of %q", store, err, row.store, row.failure)
			}
		})
	}
}

func TestAStoreThatATestSettingHidesFails(t *testing.T) {
	asked := func(stores ...string) report { return report{Counted: stores} }
	if problems := hiddenStores(asked("KV_a", "KV_b"), asked("KV_a")); len(problems) != 0 {
		t.Fatalf("a store that only a test setting reaches fails: %q", problems)
	}
	for _, row := range []struct {
		with, without report
		want          string
	}{
		{asked("KV_a"), asked("KV_a", "KV_b"), "KV_b"},
		{asked(), asked("KV_a"), "with its test settings asked for no store"},
		{asked("KV_a"), asked(), "without its test settings asked for no store"},
	} {
		if problems := hiddenStores(row.with, row.without); !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, row.want) }) {
			t.Errorf("the judgement is %q, want one that contains %q", problems, row.want)
		}
	}
}

func TestALineNamesAMissingStoreOnlyWithItsMakersRepair(t *testing.T) {
	const row, made, copied = "KV_envoy_merge_state", "KV_legion_agents", "KV_envoy_known_sessions"
	line := func(message string) string {
		return `{"time":"2026-12-25T02:31:51.1Z","level":"WARN","msg":"a pass failed","error":"` + message + `"}`
	}
	for _, given := range []struct {
		name, line string
		want       []string
	}{
		{"a store of the table", line(bus.MissingStore(row, true, false, errors.New("nats: bucket not found")).Error()), []string{row}},
		{"a store of the session listener that the process makes too", line(bus.MissingStore(made, true, true, nil).Error()), []string{made}},
		{"a copied bucket", line(bus.MissingStore(copied, true, false, nil).Error()), []string{copied}},
		{"copied buckets that the listener lists", "level=WARN msg=\"listener KV bucket is missing\" buckets=\"[envoy_known_sessions envoy_roles]\" repair=\"make it with `envoy-infra buckets create`\"", []string{copied, "KV_envoy_roles"}},
		{"another maker's repair", line(strings.ReplaceAll(bus.MissingStore(made, true, false, nil).Error(), made, row)), nil},
		{"a leader waited for", line("envoy nats stream has no leader yet, waiting: " + row), nil},
		{"a store in passing", line("opened " + copied), nil},
	} {
		t.Run(given.name, func(t *testing.T) {
			if got := missingStores(given.line); !slices.Equal(got, given.want) {
				t.Fatalf("the line names %q as missing, want %q: %s", got, given.want, given.line)
			}
		})
	}
}
