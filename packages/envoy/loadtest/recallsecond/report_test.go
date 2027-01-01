package recallsecond

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type object = map[string]any

type line struct {
	kind  string
	value object
}

type rig struct{ lines []*line }

const secret = "a private text"

func rows(query, first, count int) []any {
	list := []any{}
	for i := first; i < first+count; i++ {
		list = append(list, object{"project": "SECRET", "id": fmt.Sprintf("row-%d-%d", query, i), "distance": float64(i) / 1000})
	}
	return list
}

func (r *rig) add(kind string, value object) object {
	r.lines = append(r.lines, &line{kind, value})
	return value
}

func (r *rig) find(t *testing.T, kind string, match object) *line {
	t.Helper()
	for _, l := range r.lines {
		if l.kind != kind {
			continue
		}
		same := true
		for name, want := range match {
			same = same && fmt.Sprint(l.value[name]) == fmt.Sprint(want)
		}
		if same {
			return l
		}
	}
	t.Fatalf("no %s row with %v", kind, match)
	return nil
}

func (r *rig) drop(l *line) {
	r.lines = slices.DeleteFunc(r.lines, func(other *line) bool { return other == l })
}

func (r *rig) run(t *testing.T, kind, name, form string, query int) object {
	t.Helper()
	return r.find(t, "counted", object{"kind": kind, "case": name, "form": form, "query": query}).value["run"].(object)
}

func (r *rig) write(t *testing.T) string {
	t.Helper()
	var text strings.Builder
	for _, l := range r.lines {
		data, err := json.Marshal(struct {
			Kind  string `json:"kind"`
			Value any    `json:"value"`
		}{l.kind, l.value})
		if err != nil {
			t.Fatal(err)
		}
		text.Write(append(data, '\n'))
	}
	path := filepath.Join(t.TempDir(), "evidence.jsonl")
	if err := os.WriteFile(path, []byte(text.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func passing() *rig {
	r := &rig{}
	r.add("identity", object{"head": "h", "main": "m", "version": "v6"})
	r.add("snapshot", object{"session_settings": secret})
	cases := map[string][]string{}
	for _, kind := range kindNames {
		queries := []any{}
		for pick := 1; pick <= 20; pick++ {
			queries = append(queries, object{"ID": secret, "Project": "SECRET", "Model": secret, "Vector": secret, "Values": []any{0.5}, "Pick": pick})
		}
		r.add("queries", object{"kind": kind, "queries": queries, "cut_pick": 0, "cut_sample": 0, "cut_after": 0})
		cases[kind] = caseNames[:4]
		if kind == "document_block" || kind == "comment_block" {
			cases[kind] = caseNames
		}
	}
	each := func(do func(kind, name, form string, size int)) {
		for _, kind := range kindNames {
			for _, name := range cases[kind] {
				for _, form := range formNames {
					size := 100
					if name == "author" {
						size = 12
					}
					do(kind, name, form, size)
				}
			}
		}
	}
	each(func(kind, name, form string, size int) {
		r.add("plan", object{"kind": kind, "case": name, "form": form, "project": "SECRET", "ok": true, "plan": secret})
		for pick := 1; pick <= 20; pick++ {
			run := object{"rows": rows(pick, 0, size), "seconds": 0.25, "plans_ok": true, "found": false}
			if strings.HasSuffix(name, "_t") {
				run["slices"] = []any{
					object{"project": "SECRET", "copies": 400, "path": "read_exactly_bound", "completed": true},
					object{
						"project": "SECRET", "copies": 20000, "path": "read_codes", "completed": true, "ready": true, "admitted": true, "pass": "ok",
						"count": 100, "t": 50000, "allowance_ns": 900, "elapsed_ns": 800, "pass_allowance_ns": 700, "preparation_ns": 600,
					},
				}
			}
			r.add("counted", object{"kind": kind, "case": name, "form": form, "query": pick, "run": run})
		}
	})
	each(func(kind, name, form string, size int) {
		exact := []any{}
		for pick := 1; pick <= 20; pick++ {
			exact = append(exact, object{"rows": rows(pick, 0, size), "seconds": 0.5, "plans_ok": false, "found": true, "within": size})
		}
		r.add("exact", object{"kind": kind, "case": name, "form": form, "exact": exact})
	})
	each(func(kind, name, form string, _ int) {
		for step, depth := range [][2]int{{75, 200}, {37, 100}} {
			for pick := 1; pick <= 20; pick++ {
				found := 12
				if step == 1 {
					found = 1
				}
				run := object{"rows": rows(pick, 0, found), "seconds": 0.1, "plans_ok": true}
				if name != "author" && step == 0 {
					run["rows"] = rows(pick, 0, 100)
				}
				r.add("control", object{"kind": kind, "case": name, "form": form, "name": fmt.Sprintf("halving_%d", step+1), "query": pick, "l": depth[0], "d": depth[1], "run": run})
			}
		}
	})
	each(func(_, name, form string, size int) {
		low := 1 / float64(size)
		filter := strings.TrimSuffix(name, "_t")
		if name == "none" {
			filter = ""
		}
		r.add("form", object{
			"Arm": object{}, "Case": object{"Name": name, "Filter": filter, "Value": secret, "Project": "SECRET"}, "Form": form,
			"Mean": 1, "Low": 1, "Judged": 20, "Verdict": "pass", "Reason": "", "Control": "halving_2", "ControlL": 37, "ControlD": 100,
			"ControlMean": low, "ControlLow": low, "DiagnosticQuery": 0,
		})
	})
	return r
}

func (r *rig) mark(t *testing.T, kind, name, form string, query int) object {
	t.Helper()
	run := r.run(t, kind, name, form, query)
	run["causes"] = []any{"filter_budget"}
	for _, step := range []string{"halving_1", "halving_2"} {
		r.drop(r.find(t, "control", object{"kind": kind, "case": name, "form": form, "name": step, "query": query}))
	}
	return run
}

func (r *rig) diagnose(kind, name, form string, query int, complete bool) {
	r.add("diagnostic", object{
		"kind": kind, "case": object{"Name": name, "Value": secret}, "form": form, "query": object{"ID": secret, "Pick": query},
		"result": object{"complete": complete, "missing": 0, "slices": []any{object{"project": "SECRET", "omitted_rows": 0, "mark_stayed": false}}},
	})
}

func (r *rig) checkSays(t *testing.T, kind, name, form, verdict string) {
	t.Helper()
	at := slices.IndexFunc(r.lines, func(l *line) bool { return l.kind == "form" })
	for _, l := range r.lines {
		if l.kind != "exact" {
			continue
		}
		if l.value["kind"] == kind && l.value["case"] == name && l.value["form"] == form {
			r.lines[at].value["Verdict"] = verdict
			return
		}
		at++
	}
	t.Fatalf("no form %s %s %s", kind, name, form)
}

func (r *rig) stop(t *testing.T) {
	t.Helper()
	r.lines = slices.DeleteFunc(r.lines, func(l *line) bool {
		return l.kind == "form" || l.kind == "control" || l.kind == "exact" && l.value["kind"] == "comment_block"
	})
	r.add("cancellation", object{"reason": secret, "connections_closed": true})
	r.add("unit", object{"id": "connections", "state": "completed"})
	r.add("unit", object{"id": "comment_status_t_one_20", "state": "completed"})
	r.add("manifest", object{"units": []any{}})
}

func TestJudge(t *testing.T) {
	t.Parallel()
	lose := func(run object, lost int) { run["rows"] = run["rows"].([]any)[lost:] }
	both := func(r *rig, t *testing.T, name string, do func(run object)) {
		for _, form := range formNames {
			for pick := 1; pick <= 20; pick++ {
				do(r.run(t, "document_block", name, form, pick))
			}
		}
	}
	for _, c := range []struct {
		name            string
		first           string
		exit            int
		change          func(*testing.T, *rig)
		verdict, reason string
		same            bool
		unusable        bool
	}{
		{name: "every form passes", first: "pass", verdict: "pass", same: true},
		{name: "one planted miss in a small group is a miss", first: "pass", change: func(t *testing.T, r *rig) {
			lose(r.run(t, "message_block", "author", "one", 7), 1)
		}, verdict: "miss", reason: "below_floor"},
		{name: "a miss that the check saw too is the same", first: "miss", change: func(t *testing.T, r *rig) {
			lose(r.run(t, "message_block", "author", "one", 7), 1)
			r.checkSays(t, "message_block", "author", "one", "miss")
		}, verdict: "miss", reason: "below_floor", same: true},
		{name: "the same verdict with another form below the floor differs", first: "miss", change: func(t *testing.T, r *rig) {
			lose(r.run(t, "message_block", "author", "one", 7), 1)
			r.checkSays(t, "issue", "author", "one", "miss")
		}, verdict: "miss", reason: "below_floor"},
		{name: "a query at 0.94 meets the floor", first: "pass", change: func(t *testing.T, r *rig) {
			lose(r.run(t, "issue", "none", "one", 1), 6)
		}, verdict: "pass", same: true},
		{name: "a query at 0.93 does not", first: "pass", change: func(t *testing.T, r *rig) {
			lose(r.run(t, "issue", "none", "one", 1), 7)
		}, verdict: "miss", reason: "below_floor"},
		{name: "a mean under 0.99 does not", first: "pass", change: func(t *testing.T, r *rig) {
			for pick := 1; pick <= 5; pick++ {
				lose(r.run(t, "issue", "none", "one", pick), 5)
			}
		}, verdict: "miss", reason: "below_floor"},
		{name: "a marked answer is not judged", first: "pass", change: func(t *testing.T, r *rig) {
			lose(r.mark(t, "document_block", "author", "one", 3), 11)
			r.diagnose("document_block", "author", "one", 3, true)
		}, verdict: "pass", same: true},
		{name: "the same answer without its mark is a miss", first: "pass", change: func(t *testing.T, r *rig) {
			lose(r.mark(t, "document_block", "author", "one", 3), 11)
			delete(r.run(t, "document_block", "author", "one", 3), "causes")
		}, verdict: "miss", reason: "below_floor"},
		{name: "a marked answer without a complete diagnostic proves nothing", first: "pass", change: func(t *testing.T, r *rig) {
			r.mark(t, "document_block", "author", "one", 3)
			r.diagnose("document_block", "author", "one", 3, false)
		}, verdict: "no_proof", reason: "diagnostic_inconclusive"},
		{name: "a diagnostic of a later marked answer proves nothing", first: "pass", change: func(t *testing.T, r *rig) {
			r.mark(t, "document_block", "author", "one", 3)
			r.mark(t, "document_block", "author", "one", 4)
			r.diagnose("document_block", "author", "one", 4, true)
		}, verdict: "no_proof", reason: "diagnostic_inconclusive"},
		{name: "a form with every answer marked does not count", first: "pass", change: func(t *testing.T, r *rig) {
			for pick := 1; pick <= 20; pick++ {
				r.mark(t, "document_block", "author", "one", pick)
			}
			r.diagnose("document_block", "author", "one", 1, true)
			r.checkSays(t, "document_block", "author", "one", "posted")
		}, verdict: "pass", same: true},
		{name: "a control that never falls below the floor is no pass", first: "pass", change: func(t *testing.T, r *rig) {
			for _, l := range r.lines {
				if l.kind == "control" && l.value["kind"] == "issue" && l.value["case"] == "none" && l.value["form"] == "every" {
					l.value["run"].(object)["rows"] = rows(l.value["query"].(int), 0, 100)
					if l.value["name"] == "halving_2" {
						l.value["l"], l.value["d"] = 10, 10
					}
				}
			}
		}, verdict: "no_proof", reason: "control_never_missed"},
		{name: "a control without one of its searches is incomplete", first: "pass", change: func(t *testing.T, r *rig) {
			r.drop(r.find(t, "control", object{"kind": "issue", "name": "halving_2", "query": 20}))
		}, verdict: "invalid", reason: "control_incomplete"},
		{name: "a control that goes on after a miss differs", first: "pass", change: func(t *testing.T, r *rig) {
			lose(r.find(t, "control", object{"kind": "issue", "name": "halving_1", "query": 20}).value["run"].(object), 50)
		}, verdict: "pass"},
		{name: "a walk off its plan", first: "pass", change: func(t *testing.T, r *rig) {
			r.run(t, "issue", "none", "every", 2)["plans_ok"] = false
		}, verdict: "invalid", reason: "graph_or_plan"},
		{name: "a plan that is no walk", first: "pass", change: func(t *testing.T, r *rig) {
			r.find(t, "plan", object{"kind": "issue", "case": "none"}).value["ok"] = false
		}, verdict: "invalid", reason: "graph_or_plan"},
		{name: "an answer in part for another cause", first: "pass", change: func(t *testing.T, r *rig) {
			r.run(t, "issue", "none", "every", 2)["causes"] = []any{"graph_replaced"}
		}, verdict: "invalid", reason: "graph_or_plan"},
		{name: "a failed search is never a miss", first: "pass", change: func(t *testing.T, r *rig) {
			run := r.run(t, "issue", "none", "every", 2)
			run["rows"], run["error"] = nil, secret
		}, verdict: "invalid", reason: "search_failed"},
		{name: "a walk's row that the exact read lacks", first: "pass", change: func(t *testing.T, r *rig) {
			r.find(t, "exact", object{"kind": "issue", "case": "none"}).value["exact"].([]any)[4].(object)["found"] = false
		}, verdict: "invalid", reason: "run_not_found_again"},
		{name: "a reference cut short", first: "pass", change: func(t *testing.T, r *rig) {
			exact := r.find(t, "exact", object{"kind": "issue", "case": "none"}).value["exact"].([]any)[4].(object)
			exact["rows"] = exact["rows"].([]any)[:99]
		}, verdict: "invalid", reason: "reference_cut_short"},
		{name: "no answer without a mark has a row to find", first: "pass", change: func(t *testing.T, r *rig) {
			for i, exact := range r.find(t, "exact", object{"kind": "issue", "case": "author", "form": "one"}).value["exact"].([]any) {
				exact.(object)["rows"], r.run(t, "issue", "author", "one", i+1)["rows"] = nil, nil
			}
		}, verdict: "invalid", reason: "empty_judged_set"},
		{name: "a query embedded after the freeze", first: "pass", change: func(t *testing.T, r *rig) {
			r.find(t, "queries", object{"kind": "ask_part"}).value["cut_after"] = 1
		}, verdict: "invalid", reason: "late_query_picked"},
		{name: "a kind without its twenty queries", first: "pass", change: func(t *testing.T, r *rig) {
			queries := r.find(t, "queries", object{"kind": "ask_part"}).value
			queries["queries"] = queries["queries"].([]any)[:19]
			r.lines = slices.DeleteFunc(r.lines, func(l *line) bool { return l.value["kind"] == "ask_part" && l.value["query"] == 20 })
			for _, l := range r.lines {
				if l.kind == "exact" && l.value["kind"] == "ask_part" {
					l.value["exact"] = l.value["exact"].([]any)[:19]
				}
			}
		}, verdict: "invalid", reason: "query_count"},
		{name: "a kind without one of its three filters", first: "pass", change: func(t *testing.T, r *rig) {
			r.lines = slices.DeleteFunc(r.lines, func(l *line) bool { return l.value["kind"] == "issue" && l.value["case"] == "status" })
			at := slices.IndexFunc(r.lines, func(l *line) bool { return l.kind == "form" }) + 2
			r.lines = slices.Delete(r.lines, at, at+2)
		}, verdict: "invalid", reason: "missing_selective_status"},
		{name: "a required case that no search finished", first: "pass", change: func(t *testing.T, r *rig) {
			both(r, t, "status_t", func(run object) { run["slices"].([]any)[1].(object)["elapsed_ns"] = 901 })
		}, verdict: "invalid", reason: "required_exact_not_completed"},
		{name: "a required case whose times were not measured", first: "pass", change: func(t *testing.T, r *rig) {
			both(r, t, "status_t", func(run object) { delete(run["slices"].([]any)[1].(object), "elapsed_ns") })
		}, verdict: "invalid", reason: "required_exact_not_completed"},
		{name: "one finished search shows the required case", first: "pass", change: func(t *testing.T, r *rig) {
			both(r, t, "status_t", func(run object) { run["slices"].([]any)[1].(object)["admitted"] = false })
			r.run(t, "document_block", "status_t", "every", 9)["slices"].([]any)[1].(object)["admitted"] = true
		}, verdict: "pass", same: true},
		{name: "a miss comes before an invalid form", first: "invalid", change: func(t *testing.T, r *rig) {
			r.run(t, "issue", "none", "every", 2)["plans_ok"] = false
			lose(r.run(t, "message_block", "author", "one", 7), 1)
		}, verdict: "miss", reason: "below_floor"},
		{name: "a counted search is missing", first: "pass", change: func(t *testing.T, r *rig) {
			r.drop(r.find(t, "counted", object{"kind": "issue", "query": 20}))
		}, verdict: "none", reason: "row_missing", unusable: true},
		{name: "a reference is missing", first: "pass", change: func(t *testing.T, r *rig) {
			r.drop(r.find(t, "exact", object{"kind": "comment_block", "case": "written_t", "form": "one"}))
		}, verdict: "none", reason: "row_unusable", unusable: true},
		{name: "a form of the check is missing", first: "pass", change: func(t *testing.T, r *rig) {
			r.lines = r.lines[:len(r.lines)-1]
		}, verdict: "none", reason: "row_missing", unusable: true},
		{name: "a skipped query is counted", first: "pass", change: func(t *testing.T, r *rig) {
			r.find(t, "counted", object{"kind": "issue", "query": 20}).value["query"] = 21
		}, verdict: "none", reason: "row_unusable", unusable: true},
		{name: "a search is counted twice", first: "pass", change: func(t *testing.T, r *rig) {
			r.find(t, "counted", object{"kind": "issue", "query": 20}).value["query"] = 19
		}, verdict: "none", reason: "row_unusable", unusable: true},
		{name: "a kind of row that the guide does not know", first: "pass", change: func(t *testing.T, r *rig) {
			r.add("surprise", object{})
		}, verdict: "none", reason: "row_unusable", unusable: true},
		{name: "a stopped check without a miss has no verdict", first: "none", exit: 5, change: func(t *testing.T, r *rig) {
			r.stop(t)
		}, verdict: "none", reason: "check_stopped", same: true},
		{name: "a finished form of a stopped check is a miss", first: "miss", exit: 5, change: func(t *testing.T, r *rig) {
			lose(r.run(t, "message_block", "author", "one", 7), 1)
			r.stop(t)
		}, verdict: "miss", reason: "below_floor", same: true},
		{name: "an unfinished form of a stopped check decides nothing", first: "none", exit: 5, change: func(t *testing.T, r *rig) {
			lose(r.run(t, "comment_block", "author", "one", 7), 1)
			r.stop(t)
		}, verdict: "none", reason: "check_stopped", same: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := passing()
			if c.change != nil {
				c.change(t, r)
			}
			report, err := Judge(r.write(t), First{Verdict: c.first}, c.exit, Limits{0.99, 0.94, 20})
			var unusable *Unusable
			if errors.As(err, &unusable) != c.unusable || !c.unusable && err != nil {
				t.Fatalf("error %v", err)
			}
			if report.Verdict != c.verdict || report.Reason != c.reason || report.Same != c.same {
				t.Errorf("verdict %s, reason %q, same %t; want %s, %q, %t", report.Verdict, report.Reason, report.Same, c.verdict, c.reason, c.same)
			}
			data, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			for _, private := range []string{secret, "SECRET", "row-"} {
				if strings.Contains(string(data), private) {
					t.Errorf("the report holds %q of the evidence", private)
				}
			}
		})
	}
}

func TestJudgeRefusesACutLine(t *testing.T) {
	t.Parallel()
	path := passing().write(t)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, info.Size()-1); err != nil {
		t.Fatal(err)
	}
	report, err := Judge(path, First{Verdict: "pass"}, 0, Limits{0.99, 0.94, 20})
	var unusable *Unusable
	if !errors.As(err, &unusable) || report.Reason != "line_cut" || report.Line == 0 || report.Same {
		t.Errorf("a file without its last newline gave %v, reason %q, same %t", err, report.Reason, report.Same)
	}
}

func TestReportTables(t *testing.T) {
	t.Parallel()
	r := passing()
	run := r.run(t, "message_block", "author", "one", 7)
	run["rows"] = run["rows"].([]any)[1:]
	first := First{Verdict: "pass", depths: map[formKey][2]int{{"message_block", "author", "one"}: {1000, 1000}}}
	report, err := Judge(r.write(t), first, 0, Limits{0.99, 0.94, 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Groups) != 52 || len(report.Joined) != 10 || len(report.Queries) != 42*20 {
		t.Fatalf("%d groups, %d joined rows, %d query rows", len(report.Groups), len(report.Joined), len(report.Queries))
	}
	at := slices.IndexFunc(report.Groups, func(g Group) bool { return g.Verdict == "miss" })
	g := report.Groups[at]
	if g.Kind != "message_block" || g.Filter != "author" || g.Form != "one" || g.Planned != 20 || g.Read != 20 || g.Judged != 20 ||
		*g.L != 1000 || *g.D != 1000 || math.Abs(*g.Lowest-11.0/12) > 1e-9 || g.ControlL != nil || !slices.Equal(g.Differs, []string{"verdict", "mean", "lowest"}) {
		t.Errorf("the line of the group is %+v", g)
	}
	at = slices.IndexFunc(report.Joined, func(j Joined) bool { return j.BelowLowest > 0 })
	j := report.Joined[at]
	if j.Kind != "message_block" || j.Form != "one" || j.Queries != 20 || j.BelowLowest != 1 || j.Completed != 20 || *j.Lowest != *g.Lowest {
		t.Errorf("the joined row is %+v", j)
	}
	written := slices.IndexFunc(report.Groups, func(g Group) bool { return g.Case == "written" })
	if g := report.Groups[written]; g.Filter != "updated_since" || *g.ControlL != 37 || *g.ControlD != 100 || math.Abs(*g.ControlMean-0.01) > 1e-9 {
		t.Errorf("the line of a passing group is %+v", g)
	}
	if q := report.Queries[0]; q.Query != 1 || *q.Expected != 100 || *q.Found != 100 || *q.Recall != 1 || !q.Completed || q.FilterBudget || q.Seconds != 0.25 {
		t.Errorf("the first row is %+v", q)
	}
}

func TestReadFirst(t *testing.T) {
	t.Parallel()
	const depth = "K|issue|none|every|150|400|400|rest\n"
	for _, c := range []struct {
		name, output string
		exit         int
		want         string
		refused      bool
	}{
		{name: "the V line", output: depth + "V|no_proof\nE|wall_seconds|1|exit|0|version|v\n", want: "no_proof"},
		{name: "no V line", output: depth, want: "none"},
		{name: "two V lines", output: "V|pass\nV|pass\n", refused: true},
		{name: "a word that is no verdict", output: "V|fine\n", refused: true},
		{name: "a V line of a failed check", output: "V|pass\n", exit: 1, want: "none"},
		{name: "a stopped check with a miss", output: "P|issue|none|every|20|0.9000|0.50|1\nP|issue|none|one|20|1.0000|1.00|0\n", exit: 5, want: "miss"},
		{name: "a stopped check without one", output: "P|issue|none|every|20|1.0000|1.00|0\nP|issue|none|one|0|||\n", exit: 5, want: "none"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "stdout")
			if err := os.WriteFile(path, []byte(c.output), 0o600); err != nil {
				t.Fatal(err)
			}
			first, err := ReadFirst(path, c.exit)
			if (err != nil) != c.refused || !c.refused && first.Verdict != c.want {
				t.Errorf("verdict %q, error %v", first.Verdict, err)
			}
			if strings.HasPrefix(c.output, depth) && first.depths[formKey{"issue", "none", "every"}] != [2]int{150, 400} {
				t.Errorf("the depths are %v", first.depths)
			}
		})
	}
}
