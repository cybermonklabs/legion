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
	name := *way
	if *givesUp {
		name = givesUpTheOpenList
	}
	return playAs(t, all, run, name)
}

func playAs(t *testing.T, all *runs.Runs, run runs.Run, name string) runs.Outcome {
	t.Helper()
	as := *all
	as.Form = (&sample{flaw: name}).form()
	return runs.Play(t, &as, run, 20*time.Second, newSample(name, bend{}))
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

var way = flag.String("way", "", "play this other right client, by its name in the flaws")

var every = flag.Bool("every", false, "play each fault at each call, and not a share of them")

const (
	share    = 127
	wayShare = 17
)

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
			if out.Idle {
				t.Skip("the fault changes nothing here")
			}
		})
	}
}

func TestTheOtherRightWaysHold(t *testing.T) {
	logs := []string{"a list is open when another log is named", "the log is lost behind an open list", "the log comes back older", "a call hears first of another log"}
	crossing := []string{"two pages of one read cross", "a full row over a new connection"}
	for way, names := range map[string][]string{
		givesUpTheOpenList:             logs,
		signsInBeforeItSaves:           logs,
		dropsPagesForASignIn:           logs,
		takesTheFirstPageOfARead:       crossing,
		takesEachPageOfARead:           crossing,
		hearsLateAnswers:               {"two pages of one read cross", "one after the other", "the service is slow for a minute"},
		waitsForThePage:                {"the mailbox comes back older", "the mailbox comes back while a refusal has no answer", "the mailbox comes back while a page is on its way", "an open message comes back under two numbers", "a late copy leads back to the old mailbox"},
		returnsByAPage:                 {"the mailbox comes back older", "the mailbox comes back while a refusal has no answer", "the mailbox comes back while a page is on its way", "an open message comes back under two numbers", "a late copy leads back to the old mailbox"},
		keepsItsListWhenRightsComeBack: {"the rights come back within a second", "the rights come back by way of a third set"},
		dropsAPassedRefusal:            {"a refusal finds the copy gone", "the mailbox comes back while a refusal has no answer", "a refused message has the number of another one", "a refused message comes back under a number of its own"},
		forgetsDroppedNumbers:          {"a full row over a new connection", "a full row is put off behind a first page"},
		asksForTheListAtOnce:           {"the mail says that there is no list"},
		tellsOfALongCall:               {"a full row"},
		givesAGapFirst:                 {"a gap comes back while a read is owed", "a late copy leads back to the old mailbox"},
		knowsWhatThePageNamed:          {"the program starts again with mail at its host"},
		countsRegularOverConnections:   {"put off", "a list with other rights"},
		waitsForTheLongerOfTwo:         {"a remembered topic has to wait for a minute, and then for five seconds"},
		settlesARefusalOnce:            {"a second copy comes while its refusal is out", "the mailbox comes back while a refusal has no answer"},
	} {
		all := *shared(t)
		all.Scripts = slices.DeleteFunc(all.Scripts, func(s runs.Script) bool { return !slices.Contains(names, s.Name) })
		if len(all.Scripts) != len(names) {
			t.Fatalf("%d scripts of %q", len(all.Scripts), names)
		}
		plays := func(run runs.Run) runs.Outcome {
			return playAs(t, &all, run, way)
		}
		for _, s := range all.Scripts {
			if out := plays(runs.Run{Script: s}); len(out.Broken) > 0 {
				t.Errorf("%s, without a fault: %q\n%s", way, out.Broken, strings.Join(out.Log, "\n"))
			}
		}
		for i, run := range all.Single(func(s runs.Script) runs.Outcome { return plays(runs.Run{Script: s}) }) {
			if i%wayShare != 0 && !*every {
				continue
			}
			t.Run(way+"/"+run.String(), func(t *testing.T) {
				t.Parallel()
				out := plays(run)
				if len(out.Broken) > 0 {
					t.Errorf("%q\n%s", out.Broken, strings.Join(out.Log, "\n"))
				}
				if out.Missed {
					t.Error("the run does not reach its fault")
				}
				if out.Idle {
					t.Skip("the fault changes nothing here")
				}
			})
		}
	}
}
