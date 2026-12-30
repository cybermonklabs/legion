package sessionmailruns_test

import (
	"flag"
	"os"
	"slices"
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
	name := ""
	if *givesUp {
		name = givesUpTheOpenList
	}
	return runs.Play(t, all, run, 20*time.Second, newSample(name, bend{}))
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

var givesUp = flag.Bool("gives-up", false, "play the right client that gives an open list up for a sign-in, and not the one that lets it end")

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

func TestTheOtherRightWaysHoldWhereALogChanges(t *testing.T) {
	all := *shared(t)
	names := []string{"a list is open when another log is named", "the log is lost behind an open list", "the log comes back older", "a call hears first of another log"}
	all.Scripts = slices.DeleteFunc(all.Scripts, func(s runs.Script) bool { return !slices.Contains(names, s.Name) })
	if len(all.Scripts) != len(names) {
		t.Fatalf("%d scripts of %q", len(all.Scripts), names)
	}
	for _, way := range []string{givesUpTheOpenList, signsInBeforeItSaves} {
		plays := func(run runs.Run) runs.Outcome {
			return runs.Play(t, &all, run, 20*time.Second, newSample(way, bend{}))
		}
		for _, run := range all.Single(func(s runs.Script) runs.Outcome { return plays(runs.Run{Script: s}) }) {
			t.Run(way+"/"+run.String(), func(t *testing.T) {
				t.Parallel()
				if out := plays(run); len(out.Broken) > 0 {
					t.Errorf("%q\n%s", out.Broken, strings.Join(out.Log, "\n"))
				}
			})
		}
	}
}
