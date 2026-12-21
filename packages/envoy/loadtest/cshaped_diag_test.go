package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCshapedCPUStat(t *testing.T) {
	t.Parallel()
	got, err := cshapedCPUStat("usage_usec 1500\nuser_usec 1000\nsystem_usec 500\nnr_periods 40\nnr_throttled 3\nthrottled_usec 2200\n")
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]int64{"usage_usec": 1500, "nr_throttled": 3, "throttled_usec": 2200, "nr_periods": 40} {
		if got[key] != want {
			t.Errorf("%s = %d, want %d", key, got[key], want)
		}
	}
	if _, err := cshapedCPUStat("nr_periods 1\n"); err == nil {
		t.Error("a cpu.stat with no usage_usec gave no refusal")
	}
}

// TestCshapedProcTicks holds one /proc scan: the named process's utime+stime, and each Postgres's
// postmaster (with its reaped children's time) plus its live children, another process's left out.
func TestCshapedProcTicks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stat := func(pid, ppid int, comm string, utime, stime, cutime, cstime int) {
		dir := filepath.Join(root, fmt.Sprint(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf("%d (%s) S %d 1 1 0 -1 4194560 100 0 0 0 %d %d %d %d 20 0 1 0 100 1000 10\n", pid, comm, ppid, utime, stime, cutime, cstime)
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stat(10, 1, "dispatch head", 30, 5, 0, 0)
	stat(20, 1, "postgres", 2, 1, 7, 3)
	stat(21, 20, "postgres", 40, 10, 0, 0)
	stat(22, 20, "postgres", 4, 1, 0, 0)
	stat(30, 1, "postgres", 2, 2, 0, 0)
	stat(31, 30, "postgres", 9, 1, 0, 0)
	stat(40, 1, "other", 500, 500, 0, 0)
	if err := os.MkdirAll(filepath.Join(root, "self"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := cshapedProcTicks(root, map[string]int{"server": 10, "gone": 99}, map[string]int{"pg_head": 20, "pg_base": 30, "pg_gone": 98})
	want := map[string]float64{"server": 35, "pg_head": 2 + 1 + 7 + 3 + 50 + 5, "pg_base": 4 + 10}
	if len(got) != len(want) {
		t.Fatalf("ticks %v, want %v", got, want)
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s = %v ticks, want %v", name, got[name], w)
		}
	}
}

// TestCshapedCommentLags holds each comment's lag to the first count of its issue committed at or
// after its write, an earlier commit of the issue left out, and -1 where none followed it; and a
// start's sweeps, a held sweep counted apart from one that began, and the fill passes it logged.
func TestCshapedCommentLags(t *testing.T) {
	t.Parallel()
	log := strings.Join([]string{
		`time=2026-12-21T01:00:01.000Z level=INFO msg="dispatch: backlink count stored" issue=A generation=2 committed_at=2026-12-21T01:00:01.000Z`,
		`time=2026-12-21T01:00:00.100Z level=INFO msg="dispatch: backlink count fill passes" passes=1 setting=DISPATCH_BACKLINK_COUNT_PASSES value=1 shared_pool=64`,
		`time=2026-12-21T01:00:00.500Z level=INFO msg="dispatch: backlink count sweep held: the fill has not ended" process=p definition=d`,
		`time=2026-12-21T01:00:02.500Z level=INFO msg="dispatch: backlink count sweep started" process=p definition=d`,
		`time=2026-12-21T01:00:03.400Z level=INFO msg="dispatch: backlink count unchanged" issue=A generation=2 committed_at=2026-12-21T01:00:03.400Z`,
		`time=2026-12-21T01:00:04.000Z level=INFO msg="dispatch: backlink count stored" issue=A generation=3 committed_at=2026-12-21T01:00:04.000Z`,
		`time=2026-12-21T01:00:05.000Z level=INFO msg="dispatch: backlink count stored" issue=B generation=3 committed_at=2026-12-21T01:00:05.000Z`,
	}, "\n") + "\n"
	d, err := cshapedDiagStart(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	commits := d.Commits
	if d.Sweeps != 1 || d.Held != 1 || d.Passes != "1" || len(commits["A"]) != 3 || len(commits["B"]) != 1 {
		t.Fatalf("%+v: want 1 sweep, 1 held, 1 fill pass, A thrice and B once", d)
	}
	if none, err := cshapedDiagStart(strings.NewReader("")); err != nil || none.Passes != "" {
		t.Errorf("an empty log: %+v (%v), want no passes", none, err)
	}
	healthz := int64(1797800000000)
	start := cshapedStartRecord{Name: "h-comment-0", Side: "head", Kind: cshapedComment, HealthzMs: healthz,
		CommentSentMs: map[string]int64{"A": commits["A"][0] + 1000 - healthz, "B": commits["B"][0] + 1 - healthz, "C": 0}}
	got := cshapedCommentLags(start, commits)
	want := []cshapedCommentLag{{"h-comment-0", "A", 1400}, {"h-comment-0", "B", -1}, {"h-comment-0", "C", -1}}
	if !slices.Equal(got, want) {
		t.Errorf("lags %+v, want %+v", got, want)
	}
}

func TestCshapedPlanDiagnostic(t *testing.T) {
	t.Parallel()
	plan, err := cshapedMakePlan(7290, "diagnostic", cshapedTestIssues, cshapedTestForms, []string{cshapedFirst, cshapedComment}, false, nil, cshapedCommentAll)
	if err != nil {
		t.Fatal(err)
	}
	if plan.M != 30 || len(plan.First) != 64 || len(plan.Comment) != 32 || len(plan.Warm) != 0 || len(plan.Minute) != 0 {
		t.Errorf("m %d, first %d, comment %d, warm %d, minute %d: want m 30 as the record's, 64 first and 32 comment pairs alone",
			plan.M, len(plan.First), len(plan.Comment), len(plan.Warm), len(plan.Minute))
	}
	for _, p := range plan.First {
		if len(p.Cuts) != 0 {
			t.Fatalf("the diagnostic's first pair %d draws cuts %v; the head's log gives them", p.Pair, p.Cuts)
		}
	}
}
