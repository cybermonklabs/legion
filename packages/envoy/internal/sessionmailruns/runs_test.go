package sessionmailruns_test

import (
	"flag"
	"os"
	"strings"
	"testing"
	"time"

	runs "github.com/sjawhar/envoy/internal/sessionmailruns"
)

func shared(t *testing.T) *runs.Runs {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/fixtures/envoy-native/session-mail-runs.json")
	if err != nil {
		t.Fatal(err)
	}
	all, err := runs.Read(raw)
	if err != nil {
		t.Fatal(err)
	}
	return &all
}

func play(t *testing.T, all *runs.Runs, run runs.Run) runs.Outcome {
	t.Helper()
	return runs.Play(t, all, run, 20*time.Second, newSample("", bend{}))
}

func TestTheRightClientHoldsInEachScript(t *testing.T) {
	all := shared(t)
	for _, script := range all.Scripts {
		t.Run(script.Name, func(t *testing.T) {
			out := play(t, all, runs.Run{Script: script})
			if len(out.Broken) > 0 {
				t.Errorf("%q\n%s", out.Broken, strings.Join(out.Log, "\n"))
			}
		})
	}
}

var every = flag.Bool("every", false, "play each fault at each call, and not a share of them")

const share = 97

func TestTheRightClientHoldsInItsShareOfTheRuns(t *testing.T) {
	all := shared(t)
	single := all.Single(func(s runs.Script) runs.Outcome { return play(t, all, runs.Run{Script: s}) })
	for i, run := range single {
		if i%share != 0 && !*every {
			continue
		}
		t.Run(run.String(), func(t *testing.T) {
			t.Parallel()
			out := play(t, all, run)
			if len(out.Broken) > 0 {
				t.Errorf("%q\n%s", out.Broken, strings.Join(out.Log, "\n"))
			}
			if out.Missed {
				t.Error("the run does not reach its fault")
			}
		})
	}
}
