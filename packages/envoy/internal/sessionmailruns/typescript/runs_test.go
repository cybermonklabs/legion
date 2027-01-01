package typescript_test

import (
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	runs "github.com/sjawhar/envoy/internal/sessionmailruns"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	// endsWithin is the bound of the library's own end where its host names none.
	endsWithin = 10 * time.Second
	right      = "right"
)

// ownWay is what the library does where the list of cases allows more than one way.
var ownWay = runs.Form{Tries: runs.FirstPageEndsTheRead, HearsLate: true, ReturnsByAPage: true}

var (
	share = flag.Int("share", 97, "play one of so many faults at the calls of the scripts, and with 1 each of them")
	build = flag.String("build", right, "play this build of the library in place of the right one")
)

// broken are builds of the library with one defect each, and a run in which the right one holds.
var broken = []struct{ build, defect, statement, says, script, call, fault string }{
	{
		build: "156", defect: "a receipt passes a message that only a dropped copy has shown",
		statement: "place", says: "of which the library has heard as 41, and the host has not got it",
		script: "a copy is gone on the page that was out when it came",
	},
	{
		build: "04", defect: "a read that is answered late lowers the number",
		statement: "read", says: "mail after 41 reach 42 goes out without a reason",
		script: "a live copy is handled while a read is out", call: "mail 2", fault: "answer_slow",
	},
	{
		build: "67", defect: "a copy that is not taken raises no number of a handled message",
		statement: "once", says: "the host gets m2 again, which it has finished",
		script: "a handled message comes under a higher number", call: "mail 2", fault: "answer_malformed",
	},
	{
		build: "243", defect: "a receipt confirms past the present reading",
		statement: "place", says: "passes m2, which is neither handled nor refused",
		script: "a hidden copy cannot be judged when it comes to light",
	},
	{
		build: "round", defect: "calls go round without a pause",
		statement: "waits", says: "before its time",
		script: "the first read has to wait",
	},
}

func shared(t testing.TB) *runs.Runs {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), "packages/contracts/fixtures/envoy-native/session-mail-runs.json"))
	if err != nil {
		t.Fatal(err)
	}
	all, err := runs.Read(raw)
	if err != nil {
		t.Fatal(err)
	}
	all.Form = ownWay
	return &all
}

func play(t *testing.T, all *runs.Runs, pool chan *program, run runs.Run) runs.Outcome {
	t.Helper()
	p := <-pool
	defer func() { pool <- p }()
	return runs.Play(t, all, run, endsWithin, startIn(t, p))
}

func holds(t *testing.T, out runs.Outcome) {
	t.Helper()
	if len(out.Broken) > 0 {
		t.Errorf("%q\n%s", out.Broken, strings.Join(out.Log, "\n"))
	}
	if out.Missed {
		t.Error("the run does not reach its fault")
	}
}

func TestTheLibraryHoldsInTheSharedRuns(t *testing.T) {
	all, pool := shared(t), starts(t, built(t), *build, runtime.GOMAXPROCS(0))
	var mu sync.Mutex
	plain := map[string]runs.Outcome{}
	t.Run("plain", func(t *testing.T) {
		for _, script := range all.Scripts {
			t.Run(script.Name, func(t *testing.T) {
				t.Parallel()
				out := play(t, all, pool, runs.Run{Script: script})
				mu.Lock()
				plain[script.Name] = out
				mu.Unlock()
				holds(t, out)
			})
		}
	})
	t.Run("faults", func(t *testing.T) {
		for i, run := range all.Single(func(s runs.Script) runs.Outcome { return plain[s.Name] }) {
			if i%*share != 0 {
				continue
			}
			t.Run(run.String(), func(t *testing.T) {
				t.Parallel()
				holds(t, play(t, all, pool, run))
			})
		}
	})
}

func TestTheJudgeNamesEachBrokenBuild(t *testing.T) {
	all, dir := shared(t), built(t)
	sound := starts(t, dir, right, 1)
	for _, b := range broken {
		t.Run(b.defect, func(t *testing.T) {
			i := slices.IndexFunc(all.Scripts, func(s runs.Script) bool { return s.Name == b.script })
			if i < 0 {
				t.Fatalf("no script is called %q", b.script)
			}
			run := runs.Run{Script: all.Scripts[i]}
			if b.call != "" {
				run.Faults = []runs.At{{Call: b.call, Fault: runs.Fault{Name: b.fault}}}
			}
			holds(t, play(t, all, sound, run))
			out := play(t, all, starts(t, dir, b.build, 1), run)
			if !slices.ContainsFunc(out.Broken, func(broken string) bool {
				return strings.HasPrefix(broken, b.statement+": ") && strings.Contains(broken, b.says)
			}) {
				t.Errorf("%s does not find it by %q, %q, only by %q", run, b.statement, b.says, slices.Compact(slices.Sorted(slices.Values(out.Broken))))
			}
		})
	}
}
