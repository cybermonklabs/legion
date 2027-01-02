package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const v1JudgeMix = `5 v1-page token GET /api/v1/issues?limit=50 identity whole
0.025 v1-done token GET /api/v1/issues?status=done identity whole
0.01 v1-all token GET /api/v1/issues identity whole
1 v1-one-priority-1 token GET /api/v1/issues?advances={il_largest_priority} identity whole
0 v1-slow-readers token GET /api/v1/issues?project={il_big_project} identity whole readers=4`

type v1JudgeRun struct {
	mix      routeMix
	from, to time.Time
	lines    map[string][]accessLine
	sent     map[string]*wholeSummary
	counts   map[string]int64
}

func newV1JudgeRun(t *testing.T) *v1JudgeRun {
	t.Helper()
	from := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	run := &v1JudgeRun{mix: mustMix(t, v1JudgeMix), from: from, to: from.Add(30 * time.Minute), lines: map[string][]accessLine{}, sent: map[string]*wholeSummary{},
		counts: map[string]int64{"v1-page": 164710, "v1-done": 116829, "v1-all": 164710, "v1-one-priority-1": 36152, "v1-slow-readers": 75580}}
	add := func(form string, started time.Time, elapsed, firstByte int64) {
		l := accessLine{At: started.Add(time.Duration(elapsed) * time.Millisecond), Method: http.MethodGet, Route: "/api/v1/issues", UserAgent: taggedAgent("loadgen/1 v1 1", formAgent(form)),
			Status: http.StatusOK, ElapsedMs: elapsed, Bytes: 60_000, DBMs: elapsed / 2, DBWaitMs: 1}
		if firstByte > 0 {
			l.Streamed, l.StreamFetches, l.FirstByte, l.FirstByteMs = true, 9, true, firstByte
			l.Held, l.StreamHoldStartMs, l.StreamHoldMs = true, 1, elapsed-1
		}
		run.lines[form] = append(run.lines[form], l)
	}
	for _, rt := range run.mix.Routes {
		if rt.Readers > 0 {
			for read := range 12 {
				add(rt.Caller, run.to.Add(-lastSpan+time.Duration(read/4*120)*time.Second), 95_000, 200)
			}
		} else {
			every := time.Duration(float64(time.Second) / rt.Weight)
			for at := from; at.Before(run.to); at = at.Add(every) {
				if rt.Caller == "v1-page" {
					add(rt.Caller, at, 40, 0)
				} else {
					add(rt.Caller, at, 4000, 60)
				}
			}
		}
		run.sent[rt.Caller] = &wholeSummary{Counts: map[int64]int{run.counts[rt.Caller]: len(run.lines[rt.Caller])}}
	}
	return run
}

func (run *v1JudgeRun) spoil(form string, reads int, into func(s *wholeSummary, reads int)) {
	run.sent[form].Counts[run.counts[form]] -= reads
	if into != nil {
		into(run.sent[form], reads)
	}
}

func (run *v1JudgeRun) keep(form string, reads int) {
	lines := run.lines[form]
	kept := make([]accessLine, reads)
	for i := range kept {
		kept[i] = lines[i*len(lines)/reads]
	}
	run.lines[form] = kept
	run.spoil(form, len(lines)-reads, nil)
}

func (run *v1JudgeRun) offers() map[string]summaryReads {
	sent := map[string]summaryReads{}
	for _, rt := range run.mix.Routes {
		reads := slices.DeleteFunc(slices.Clone(run.lines[rt.Caller]), func(l accessLine) bool { return l.started().Before(run.from) })
		sent[rt.Name] = summaryReads{Count: len(reads), Whole: run.sent[rt.Caller]}
	}
	return sent
}

func (run *v1JudgeRun) report(t *testing.T) v1FormsReport {
	t.Helper()
	var lines []accessLine
	for _, rt := range run.mix.Routes {
		lines = append(lines, run.lines[rt.Caller]...)
	}
	rep, err := v1FormsReportOf(lines, &run.mix, run.offers(), run.counts, run.from, run.to)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func slower(lines []accessLine, every int, ms int64) {
	for i := range lines {
		if i%every == 0 {
			if lines[i].FirstByte {
				lines[i].FirstByteMs = ms
			} else {
				lines[i].ElapsedMs = ms
			}
		}
	}
}

// TestTheV1FormsJudgeHoldsEachRuleApart changes one thing of a run that holds every rule, and holds
// the judge to the rules that then fail, each named with its cause, and to no other. Each rule fails
// in one case at least, and beside it a run at the rule's edge passes.
func TestTheV1FormsJudgeHoldsEachRuleApart(t *testing.T) {
	t.Parallel()
	const (
		route, last, large, few, many, body, readers, load = "the route over the window:", "the route over the window's last 5 minutes", "each read of a whole list",
			"each form of fewer than 100", "each form of 100 reads or more", "each body that closed", "the readers", "the load:"
	)
	for _, c := range []struct {
		name  string
		spoil func(run *v1JudgeRun)
		fails map[string]string
		note  string
	}{
		{"a run that holds", func(*v1JudgeRun) {}, nil, ""},
		{"a cut list of more than 5,000 issues", func(run *v1JudgeRun) {
			run.lines["v1-done"][3].Aborted = true
			run.spoil("v1-done", 1, nil)
		}, map[string]string{large: "v1-done: 1 of 45 reads", few: "v1-done: 44 of 45 reads whole"}, ""},
		{"a list of more than 5,000 issues its client left", func(run *v1JudgeRun) {
			run.lines["v1-one-priority-1"][3].Status = 499
			run.spoil("v1-one-priority-1", 1, nil)
		}, map[string]string{large: "v1-one-priority-1: 1 of 1800 reads"}, ""},
		{"fewer than 100 reads with a median of 300 ms", func(run *v1JudgeRun) { slower(run.lines["v1-done"], 1, 300) }, nil, ""},
		{"fewer than 100 reads with a median over 300 ms", func(run *v1JudgeRun) { slower(run.lines["v1-done"], 1, 301) },
			map[string]string{few: "v1-done: median 301 ms"}, "v1-done: p95 301 ms over 45 reads"},
		{"fewer than 100 reads with a first byte at 1 s", func(run *v1JudgeRun) { run.lines["v1-all"][2].FirstByteMs = 1000 }, nil, "v1-all: p95 1000 ms over 18 reads"},
		{"fewer than 100 reads with a first byte over 1 s", func(run *v1JudgeRun) { run.lines["v1-all"][2].FirstByteMs = 1001 },
			map[string]string{few: "v1-all: a first byte after 1001 ms"}, "v1-all: p95 1001 ms over 18 reads"},
		{"a list that fits one block, slow to its last byte", func(run *v1JudgeRun) {
			for i := range run.lines["v1-all"] {
				run.lines["v1-all"][i].FirstByte = false
			}
		}, map[string]string{few: "v1-all: a first byte after 4000 ms; v1-all: median 4000 ms"}, "v1-all: p95 4000 ms"},
		{"a duplicated key", func(run *v1JudgeRun) {
			run.spoil("v1-one-priority-1", 1, func(s *wholeSummary, reads int) { s.Wrong = map[string]int{"it holds P01-5 twice": reads} })
		}, map[string]string{body: "v1-one-priority-1: 1 reads: it holds P01-5 twice"}, ""},
		{"a missing issue", func(run *v1JudgeRun) {
			run.spoil("v1-page", 2, func(s *wholeSummary, reads int) { s.Counts[164709] = reads })
		}, map[string]string{body: "v1-page: 2 reads hold 164709 issues where SQL counts 164710"}, ""},
		{"at most 1 answer in 1,000 a 5xx", func(run *v1JudgeRun) {
			for i := range 9 {
				run.lines["v1-page"][i].Status = 500
			}
			run.spoil("v1-page", 9, nil)
		}, nil, ""},
		{"more than 1 answer in 1,000 a 5xx", func(run *v1JudgeRun) {
			for i := range 11 {
				run.lines["v1-page"][i].Status = 500
			}
			run.spoil("v1-page", 11, nil)
		}, map[string]string{route: "11 5xx in 10863 is over 1 in 1000", many: "v1-page: 11 5xx in 9000 is over 1 in 1000"}, ""},
		{"100 reads or more with a cut read that the server's line calls whole", func(run *v1JudgeRun) { run.spoil("v1-one-priority-1", 1, nil) },
			map[string]string{many: "v1-one-priority-1: 1 of 1800 reads did not end whole, and no line of the server says so"}, ""},
		{"the last 5 minutes alone over 300 ms", func(run *v1JudgeRun) {
			pages := run.lines["v1-page"]
			slower(pages[len(pages)-1500:], 14, 400)
		}, map[string]string{last: "p95 400 ms is over 300 ms"}, ""},
		{"100 reads or more over 300 ms where the route is not", func(run *v1JudgeRun) { slower(run.lines["v1-one-priority-1"], 16, 400) },
			map[string]string{many: "v1-one-priority-1: p95 400 ms is over 300 ms"}, "v1-one-priority-1: p95 400 ms and p99 400 ms, where the route meets both"},
		{"a reader's slow first byte", func(run *v1JudgeRun) { run.lines["v1-slow-readers"][5].FirstByteMs = 1001 },
			map[string]string{readers: "v1-slow-readers: a first byte after 1001 ms"}, ""},
		{"a reader's cut read", func(run *v1JudgeRun) {
			run.lines["v1-slow-readers"][5].Aborted = true
			run.spoil("v1-slow-readers", 1, nil)
		}, map[string]string{readers: "v1-slow-readers: 11 of 12 reads whole"}, ""},
		{"fewer reads than readers", func(run *v1JudgeRun) {
			run.lines["v1-slow-readers"] = run.lines["v1-slow-readers"][:3]
			run.spoil("v1-slow-readers", 9, nil)
		}, map[string]string{readers: "v1-slow-readers: 3 reads of 4 readers"}, ""},
		{"a large list read once in more than a minute", func(run *v1JudgeRun) {
			run.lines["v1-done"] = slices.Delete(run.lines["v1-done"], 10, 11)
			run.spoil("v1-done", 1, nil)
		}, map[string]string{load: "v1-done: 80.0 s between two reads, over 60 s"}, ""},
		{"the route at 4.98 reads a second", func(run *v1JudgeRun) { run.keep("v1-page", 9000-(10863-8964)) }, nil, ""},
		{"the route under 4.98 reads a second", func(run *v1JudgeRun) { run.keep("v1-page", 9000-(10863-8946)) },
			map[string]string{load: "GET /api/v1/issues: 4.97 a second"}, ""},
		{"the lists of one priority at 0.95 reads a second", func(run *v1JudgeRun) { run.keep("v1-one-priority-1", 1710) }, nil, ""},
		{"the lists of one priority under 0.95 reads a second", func(run *v1JudgeRun) { run.keep("v1-one-priority-1", 1692) },
			map[string]string{load: "the lists of one priority: 0.94 a second"}, ""},
		{"a form never read", func(run *v1JudgeRun) {
			run.lines["v1-all"], run.sent["v1-all"] = nil, nil
		}, map[string]string{few: "v1-all: " + unmeasured, load: "v1-all: 1800.0 s between two reads, over 120 s"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := newV1JudgeRun(t)
			c.spoil(run)
			rep := run.report(t)
			var out strings.Builder
			err := rep.write(&out)
			for _, rule := range rep.rules {
				want := ""
				for name, cause := range c.fails {
					if strings.HasPrefix(rule.name, name) {
						want = cause
					}
				}
				if got := strings.Join(rule.fails, "; "); (want == "") != (got == "") || !strings.Contains(got, want) {
					t.Errorf("%s fails on %q, want %q", rule.name, got, want)
				}
				if line := "\nPASS: " + rule.name + "\n"; strings.Contains(out.String(), line) != (want == "") {
					t.Errorf("the report's line of %q does not say pass %t:\n%s", rule.name, want == "", out.String())
				}
			}
			want := "PASS: every one of 8 rules of the /api/v1 issue list holds."
			if len(c.fails) > 0 {
				want = fmt.Sprintf("FAIL: %d of 8 rules of the /api/v1 issue list fail.", len(c.fails))
			}
			if (err != nil) != (len(c.fails) > 0) || !strings.HasSuffix(out.String(), want+"\n") {
				t.Errorf("the verdict is %v, want it to end %q:\n%s", err, want, out.String())
			}
			if notes := strings.Join(rep.notes, "\n"); (c.note == "") != (notes == "") || !strings.Contains(notes, c.note) {
				t.Errorf("the notes are %q, want %q", notes, c.note)
			}
		})
	}
}

// TestTheV1FormsReportKeepsTheReadersApart: the four readers' reads are in no figure of the route,
// their waits stand beside the route's in the last 5 minutes and before them, and the streams' cost
// is given for each and for both together. A read under way at the window's end counts, and one that
// started before the window does not.
func TestTheV1FormsReportKeepsTheReadersApart(t *testing.T) {
	t.Parallel()
	run := newV1JudgeRun(t)
	early := run.lines["v1-all"][0]
	early.At = run.from.Add(time.Second)
	run.lines["v1-all"] = append(run.lines["v1-all"], early)
	for form, lines := range run.lines {
		for i := range lines {
			switch {
			case form == "v1-slow-readers":
				lines[i].DBWaitMs = 30
			case !lines[i].started().Before(run.to.Add(-lastSpan)):
				lines[i].DBWaitMs = 7
			}
		}
	}
	rep := run.report(t)
	if rep.route.Completed != 9000+45+18+1800 {
		t.Errorf("the route counts %d reads, want the forms' 10,863 with no reader's and none from before the window", rep.route.Completed)
	}
	if last := run.lines["v1-slow-readers"][11]; !last.At.After(run.to) || rep.forms[4].Completed != 12 {
		t.Errorf("the readers count %d reads, want 12, the last four ending after the window", rep.forms[4].Completed)
	}
	var out strings.Builder
	if err := rep.write(&out); err != nil {
		t.Fatal(err)
	}
	for _, row := range []string{
		"| the route's other reads before the last 5 minutes | 9053 | 1 / 1 / 1 |",
		"| the route's other reads in the last 5 minutes | 1810 | 7 / 7 / 7 |",
		"| the readers' own | 12 | 30 / 30 / 30 |",
		"| the route's other reads | 6 | 6 | 3999 |",
		"| the readers' own | 4 | 4 | 94999 |",
		"| together | 9 | 9 | 94999 |",
		"| `v1-page` | 164710 | 9000 | 9000 | 40 / 40 / 40 | 0 / 9000 | 40 | 20 / 20 / 20 | - | 60000 | 0 | 9000 | 0.2 s |",
		"| `v1-all` | 164710 | 18 | 18 | 60 / 60 / 60 | 18 / 0 | 60 | 2000 / 2000 / 2000 | 4000 / 4000 / 4000 | 60000 | 0 | 18 | 100.0 s |",
	} {
		if !strings.Contains(out.String(), row+"\n") {
			t.Errorf("the report lacks %q:\n%s", row, out.String())
		}
	}
}

// TestTheV1FormsCommandReadsAStepsFiles runs loadgen accesslog -v1-forms over a step's log, its
// summary.json and the counts: it exits on the verdict, reads past the window's end, and refuses a
// form with no count, a mix that reads no body whole, and a call that lacks one of its files.
//
//nolint:paralleltest // it replaces os.Stdout of the whole process
func TestTheV1FormsCommandReadsAStepsFiles(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	from := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(path(name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	line := fixtureText(t, "issue-list-new-shapes.txt")[0]
	var log strings.Builder
	start := func(at time.Time, roles string, shared int) {
		fmt.Fprintf(&log, "time=%s level=INFO msg=\"dispatch: roles\" roles=%s shared=%d rooms=4 connections=139 process=a-process\n", lineTime(at), roles, shared)
	}
	fmt.Fprintf(&log, `{"time":%q,"severity":"INFO","message":"dispatch: roles","roles":"api,rooms","shared":59,"rooms":4,"connections":139,"process":"a-process"}`+"\n", lineTime(from.Add(-time.Minute)))
	start(from.Add(-2*time.Minute), "all", 48)
	start(from.Add(-30*time.Second), "worker", 12)
	start(from.Add(time.Hour), "api", 60)
	start(from.Add(2*time.Hour), "a-later-build's-role", 60)
	for i := range 40 {
		at := from.Add(time.Duration(i)*200*time.Millisecond + 5*time.Second)
		log.WriteString(withFields(line, map[string]string{"time": lineTime(at), "elapsed_ms": "5000", "first_byte_ms": "90", "user_agent": strconv.Quote(taggedAgent("loadgen/1 v1 7", formAgent("v1-one-priority-1")))}) + "\n")
	}
	const caller = "v1-one-priority-1"
	const priorityRoute = "/api/v1/issues?advances={il_largest_priority}"
	const row = caller + " token GET " + priorityRoute + " identity"
	write("dispatch.log", log.String())
	write("mix.txt", "1 "+row+" whole\n")
	write("summary.json", `{"requests":{"routes":{"v1-one-priority-1 GET /api/v1/issues?advances={il_largest_priority}":{"count":40,"whole":{"counts":{"36152":40}}}}}}`)
	write("counts.tsv", "check:x\t0\nv1-one-priority-1\t36152\n")
	write("missing.tsv", "check:x\t0\n")
	args := func(mix, counts string) []string {
		return []string{"-log", path("dispatch.log"), "-from", from.Format(time.RFC3339), "-to", from.Add(8 * time.Second).Format(time.RFC3339),
			"-mix", path(mix), "-summary", path("summary.json"), "-counts", path(counts), "-v1-forms"}
	}
	out, err := accessLogOutput(t, args("mix.txt", "counts.tsv"))
	if err != nil || !strings.Contains(out, "| `v1-one-priority-1` | 36152 | 40 | 40 | 90 / 90 / 90 | 40 / 0 |") {
		t.Errorf("a step within its limits answers %v:\n%s", err, out)
	}
	if !strings.Contains(out, "The shared pool has 51 connections.\n") {
		t.Errorf("the report does not name the 51 connections of the process that served the step:\n%s", out)
	}
	if connections, err := sharedPoolOf(path("dispatch.log"), from.Add(-90*time.Second)); err != nil || connections != 34 {
		t.Errorf("a process of every role whose setting is 48 reads as a shared pool of %d connections, %v; want 34, the setting less the live pages' 8 and the index builds' 6", connections, err)
	}
	if out, err := accessLogOutput(t, []string{"-log", path("dispatch.log"), "-to", from.Add(8 * time.Second).Format(time.RFC3339), "-issue-list"}); err != nil ||
		!strings.Contains(out, "the shared pool's 51 connections |") {
		t.Errorf("the issue list's report does not name the 51 connections of the process that served the step: %v\n%s", err, out)
	}
	write("summary.json", `{"requests":{"routes":{"v1-one-priority-1 GET /api/v1/issues?advances={il_largest_priority}":{"count":40,"whole":{"counts":{"36152":39}}}}}}`)
	if _, err := accessLogOutput(t, args("mix.txt", "counts.tsv")); err == nil || !strings.Contains(err.Error(), "1 of 8 rules of the /api/v1 issue list fail") {
		t.Errorf("a step with a read that did not end whole answers %v", err)
	}
	for _, c := range []struct {
		name, route, encoding string
	}{
		{"missing whole", priorityRoute, " identity"},
		{"missing encoding", priorityRoute, ""},
		{"wrong route", "/api/v2/issues?limit=50", " identity"},
	} {
		t.Run(c.name, func(t *testing.T) {
			write("other.txt", "1 "+caller+" token GET "+c.route+c.encoding+"\n")
			_, err := accessLogOutput(t, args("other.txt", "counts.tsv"))
			want := "route mix " + path("other.txt") + ": " + caller + " GET " + c.route +
				" names no whole. -v1-forms requires GET /api/v1/issues rows with identity or gzip before whole." +
				" The load test checks response keys and records the issue count"
			if err == nil || err.Error() != want {
				t.Fatalf("invalid mix diagnostic = %v, want %q", err, want)
			}
		})
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{args("mix.txt", "missing.tsv"), "no count of the form v1-one-priority-1"},
		{args("mix.txt", "counts.tsv")[2:], "-log is required"},
		{append(args("mix.txt", "counts.tsv"), "-counts", ""), "-v1-forms needs"},
		{[]string{"-log", path("dispatch.log"), "-counts", path("counts.tsv")}, "give -v1-forms"},
	} {
		if _, err := accessLogOutput(t, c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("accesslog %s answers %v, want %q", strings.Join(c.args, " "), err, c.want)
		}
	}
}

// TestTheIssueListJudgeHoldsTheListOfOnePriorityToItsLastByte: at c-limits' sizes the list of one
// priority, alone or with open, is judged to its last byte though its line carries first_byte_ms, by
// the form's template and by the line's own query keys alike, in its own row, its route's and its
// class's; one priority's issues of one project, and every other list, are judged to their first.
func TestTheIssueListJudgeHoldsTheListOfOnePriorityToItsLastByte(t *testing.T) {
	t.Parallel()
	streamed := withFields(fixtureText(t, "issue-list-new-shapes.txt")[0], map[string]string{"elapsed_ms": "813", "first_byte_ms": "34"})
	mix := issueListMix(t)
	for _, c := range []struct {
		name, agent, keys, advances string
		mix                         *routeMix
		judged                      int64
	}{
		{"the form of the largest priority", formAgent("v1-advances"), "", "", mix, 813},
		{"the form of its open issues", formAgent("v1-advances-open"), "", "", mix, 813},
		{"the form of another priority's open issues", formAgent("v1-open-priority"), "", "", mix, 813},
		{"the form of a project", formAgent("v1-big-project"), "", "", mix, 34},
		{"a line of one priority", "curl/8", "advances", "one", nil, 813},
		{"a line of one priority's open issues", "curl/8", "advances,open", "one", nil, 813},
		{"a line of one priority in one project", "curl/8", "advances,project", "one", nil, 34},
		{"a line of any priority", "curl/8", "advances", "keyword", nil, 34},
	} {
		t.Run(c.name, func(t *testing.T) {
			fields := map[string]string{"user_agent": strconv.Quote(c.agent)}
			if c.keys != "" {
				fields["query_keys"], fields["advances_form"] = c.keys, c.advances
			}
			rep := reportOf(t, linesOf(t, withFields(streamed, fields)), c.mix, nil)
			toFirst := 0
			if c.judged == 34 {
				toFirst = 1
			}
			for _, r := range slices.Concat(rep.Routes, rep.Classes, rep.Forms) {
				if r.Completed > 0 && (r.P50Ms != c.judged || r.ToFirstByte != toFirst || r.FirstByteMs.P50 != 34) {
					t.Errorf("%s judges it at %d ms, %d to its first byte, beside a first byte of %d ms; want %d ms and %d", r.Route, r.P50Ms, r.ToFirstByte, r.FirstByteMs.P50, c.judged, toFirst)
				}
			}
		})
	}
}
