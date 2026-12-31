package typescript_test

import (
	"flag"
	"os"
	"path/filepath"
	"runtime"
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
	share      = 97
)

// ownWay is what the library does where the list of cases allows more than one way.
var ownWay = runs.Form{Tries: runs.FirstPageEndsTheRead, HearsLate: true}

var (
	every = flag.Bool("every", false, "play each fault at each call, and not a share of them")
	build = flag.String("build", right, "play this build of the library in place of the right one")
)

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
			if i%share != 0 && !*every {
				continue
			}
			t.Run(run.String(), func(t *testing.T) {
				t.Parallel()
				holds(t, play(t, all, pool, run))
			})
		}
	})
}
