package sessionmailruns_test

import (
	"flag"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	runs "github.com/cybermonklabs/legion/packages/envoy/internal/sessionmailruns"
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

const share = 127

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

// TestAFaultThatItsCallCannotHaveIsMissed gives a read that names no mailbox the faults of one that does, as a client with random pauses can
// meet them.
func TestAFaultThatItsCallCannotHaveIsMissed(t *testing.T) {
	all := shared(t)
	i := slices.IndexFunc(all.Scripts, func(s runs.Script) bool {
		return s.Name == "a heartbeat hears of a newer message while the read for another mailbox is out"
	})
	if i < 0 {
		t.Fatal("the script is gone")
	}
	for _, fault := range []string{"other_mailbox_of_its_own", "page_of_other_mailbox"} {
		out := play(t, all, runs.Run{Script: all.Scripts[i], Faults: []runs.At{{Call: "mail 3", Fault: runs.Fault{Name: fault}}}})
		if !out.Missed || len(out.Broken) > 0 {
			t.Errorf("%s: missed %v, broken %q\n%s", fault, out.Missed, out.Broken, strings.Join(out.Log, "\n"))
		}
	}
}

// TestTheOtherRightWaysHold plays each other right client on its scripts and on a share of their runs. Where a run of a script is named,
// that one is always played.
func TestTheOtherRightWaysHold(t *testing.T) {
	logs := []string{"a list is open when another log is named", "the log is lost behind an open list", "the log comes back older", "a call hears first of another log"}
	crossing := []string{"two pages of one read cross", "a full row over a new connection"}
	for way, names := range map[string][]string{
		givesUpTheOpenList:              append([]string{"an older try of a list hears of a wait, and then a sign-in is owed", "the newest try of a list hears of a wait, and an older one of a longer wait", "the first try of a list is answered after the sign-in is owed/list 2, answer_unavailable", "two tries of a list hear of a wait, and a sign-in replaces them/list 4, answer_unavailable_short", "the mail hears no_list after the sign-in for another log has gone out"}, logs...),
		signsInBeforeItSaves:            logs,
		dropsPagesForASignIn:            logs,
		takesTheFirstPageOfARead:        crossing,
		takesEachPageOfARead:            crossing,
		hearsLateAnswers:                {"two pages of one read cross", "one after the other", "the service is slow for a minute"},
		waitsForThePage:                 {"the mailbox comes back older", "the mailbox comes back while a refusal has no answer", "the mailbox comes back while a page is on its way", "an open message comes back under two numbers", "a late copy leads back to the old mailbox"},
		hearsOlderTriesOnTheMailbox:     {"the service is slow for a minute", "two servers differ, and a refusal names the mailbox", "a late copy leads back to the old mailbox", "two servers differ, and a refusal names the mailbox/receipt 12, answer_late", "the service is slow at the start", "the mailbox is another one while a heartbeat is out"},
		pausesAfterALateOtherMailbox:    {"two servers differ, and a refusal names the mailbox/receipt 12, answer_late"},
		waitsForTheRegularBeat:          {"a hidden copy comes to light", "a hidden copy comes to light/mail 2, answer_malformed", "one after the other", "an extra heartbeat goes just before the regular one/mail 1, answer_malformed"},
		pausesAnewAfterMalformed:        {"the place stays lower while the mail has to wait", "the place stays lower", "the place stays lower while the mail has to wait/receipt 4, answer_malformed"},
		returnsByAPage:                  {"a third mailbox comes while the read for the one of before is out", "a heartbeat hears of a newer message while the read for another mailbox is out", "the mailbox of before comes back during a page's wait/heartbeat 1, request_lost", "the mailbox of before comes back during a page's wait/receipt 1, answer_malformed", "a late copy leads back to the old mailbox/live 1, live_late", "the mailbox comes back older", "the mailbox comes back while a refusal has no answer", "the mailbox comes back while a page is on its way", "an open message comes back under two numbers", "a late copy leads back to the old mailbox", "two servers differ, and a refusal names the mailbox/mail 13, page_says_more"},
		keepsItsListWhenRightsComeBack:  {"the rights come back within a second", "the rights come back by way of a third set"},
		dropsAPassedRefusal:             {"a refusal finds the copy gone", "the mailbox comes back while a refusal has no answer", "a refused message has the number of another one", "a refused message comes back under a number of its own"},
		forgetsDroppedNumbers:           {"a full row over a new connection", "a full row is put off behind a first page"},
		asksForTheListAtOnce:            {"the mail says that there is no list"},
		tellsOfALongCall:                {"a full row"},
		givesAGapFirst:                  {"a gap comes back while a read is owed", "a late copy leads back to the old mailbox"},
		knowsWhatThePageNamed:           {"the program starts again with mail at its host"},
		countsRegularOverConnections:    {"put off", "a list with other rights"},
		waitsForTheLongerOfTwo:          {"a remembered topic has to wait for a minute, and then for five seconds"},
		settlesARefusalOnce:             {"a second copy comes while its refusal is out", "the mailbox comes back while a refusal has no answer"},
		namesNoReachedNumberAgain:       {"a heartbeat comes while a dropped copy waits for its page/live 2, live_late"},
		goesByAnEndFromBeforeItsStart:   {"an old wish does not explain a later change/list 5, crash_before_answer"},
		beatsOnOverConnections:          {"a copy that no server can read/heartbeat 2, answer_malformed"},
		endsAgainAfterAnUnheardBeat:     {"a heartbeat comes while the session waits for its last page/heartbeat 1, answer_unreadable"},
		givesAGapAtOnce:                 {"a recovery meets a full row/give 1, host_not_given", "a late copy leads back to the old mailbox/give 5, host_never"},
		keepsTheWaitOfAnOlderTry:        {"the mail has to wait again and again/mail 3, answer_late"},
		waitsForTheNewerTry:             {"the service is slow for a minute/list 1, request_lost"},
		pausesAfterAnUnreadablePage:     {"each change finds no list/mail 2, page_says_more"},
		readsAnewAtATakenNumber:         {"a second word for another mailbox comes while a read is out/mail 6, answer_lost"},
		growsWithEachLowerPlace:         {"a refused message comes back after a restore/receipt 3, crash_before_answer"},
		namesANewerOneInTheRepair:       {"the repair of a place has to wait/give 2, host_waits"},
		waitsForAPageWithItsPlace:       {"a page names no mailbox while the reading begins anew/mail 2, answer_lost"},
		takesOlderOnesForNamed:          {"the program starts again with mail at its host/give 7, host_not_now", "the program stops while a newer message is put off/give 4, host_not_now"},
		hurriesWithItsLastReceipt:       {"the program stops with a full row/receipt 1, answer_unreadable", "the session ends while a receipt has no answer/receipt 1, answer_unreadable"},
		countsNoNumberFromBeforeTheWord: {"a page stays with the mailbox that a word has put in doubt", "a heartbeat hears of a newer message while the read for another mailbox is out"},
		takesTheOrdinaryWay:             {"two tries of a list hear of a wait, and a sign-in replaces them/list 4, connection_breaks", "a page stays with the mailbox that a word has put in doubt/mail 4, answer_unavailable_short", "the mail has to wait again and again over a new connection/mail 2, answer_malformed", "the mail has to wait again and again over a new connection/save 1, save_fails_long", "the session ends while the receipt for an older message has no answer/give 6, host_not_now", "the session ends while a receipt waits that names nothing new/receipt 3, answer_unavailable"},
		savesWaitingListsTogether:       {"a topic is lost again behind a slow save/list 4, answer_lost", "a topic is followed, ended and followed again behind a slow save/list 4, answer_lost", "three answers wait behind one save"},
		readsAfterTheListOfItsChange:    {"a follow waits when the rights come back within a second/list 3, answer_malformed", "the rights come back within a second"},
		countsChangedAlone:              {"two programs with other rights/list 5, answer_lost"},
	} {
		all := *shared(t)
		all.Scripts = slices.DeleteFunc(all.Scripts, func(s runs.Script) bool {
			return !slices.ContainsFunc(names, func(name string) bool { return name == s.Name || strings.HasPrefix(name, s.Name+"/") })
		})
		for _, name := range names {
			if !slices.ContainsFunc(all.Scripts, func(s runs.Script) bool { return name == s.Name || strings.HasPrefix(name, s.Name+"/") }) {
				t.Errorf("%s: no script for %q", way, name)
			}
		}
		plays := func(run runs.Run) runs.Outcome {
			return playAs(t, &all, run, way)
		}
		for _, s := range all.Scripts {
			if out := plays(runs.Run{Script: s}); len(out.Broken) > 0 {
				t.Errorf("%s, without a fault: %q\n%s", way, out.Broken, strings.Join(out.Log, "\n"))
			}
		}
		single := all.Single(func(s runs.Script) runs.Outcome { return plays(runs.Run{Script: s}) })
		for _, name := range names {
			if strings.Contains(name, "/") && !slices.ContainsFunc(single, func(run runs.Run) bool { return run.String() == name }) {
				t.Errorf("%s: no run is called %q", way, name)
			}
		}
		for i, run := range single {
			if i%share != 0 && !*every && !slices.Contains(names, run.String()) {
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
