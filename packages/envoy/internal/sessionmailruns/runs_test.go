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
	share = 127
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
		givesUpTheOpenList:                  append([]string{"an older try of a list hears of a wait while the sign-in in its place is out", "an older try of a list hears of a wait, and then a sign-in is owed", "the newest try of a list hears of a wait, and an older one of a longer wait", "the first try of a list is answered after the sign-in is owed/list 2, two_answers", "the first try of a list is answered after the sign-in is owed/list 2, answer_unavailable", "two tries of a list hear of a wait, and a sign-in replaces them/list 4, answer_unavailable_short", "a list hears of a wait once a sign-in has taken its place"}, logs...),
		dropsLiveCopiesForAnotherLog:        {"an old log speaks once more while a list is open/live 1, live_late"},
		signsInBeforeItSaves:                logs,
		dropsPagesForASignIn:                append([]string{"the log is lost while a follow waits for its save/list 4, answer_unavailable", "a page goes for a sign-in, and no later page names its gap", "a page goes for a sign-in, and no later page names its gap/mail 1, answer_malformed", "a page goes for a sign-in, and no later page names its gap/mail 3, connection_breaks", "the session ends while the sign-in for another log is out", "the session ends while the sign-in for another log is out/list 2, answer_lost", "the session ends while the second sign-in for another log is out", "the session ends while the second sign-in for another log is out/list 3, answer_lost", "the session ends just after the first page under another log", "the session ends while the read under another log is out"}, logs...),
		waitsForTheListOfItsRights:          {"the session ends while the list under new rights is out", "the session ends while the list under new rights is out/list 2, answer_slow", "the session ends while the list under new rights is out/list 2, answer_lost", "the session ends while the list under new rights is out, and another program has changed it", "the session ends while the list under new rights is out, and another program has changed it/list 2, answer_slow"},
		waitsOnForTheListOfItsRights:        {"the session ends while the list under new rights is out", "the session ends while the list under new rights is out/list 2, answer_late", "the session ends while the list under new rights is out/list 2, answer_lost"},
		readsForTheEndAtOnce:                {"the session ends while the sign-in for another log is out", "the session ends while the sign-in for another log is out/list 2, answer_lost", "the session ends while the second sign-in for another log is out", "the session ends while the second sign-in for another log is out/list 3, answer_lost", "the session ends just after the first page under another log", "the session ends while the read under another log is out"},
		losesTheGapsOfADroppedPage:          append([]string{"the log is lost while a follow waits for its save/list 4, answer_unavailable", "a page goes for a sign-in, and no later page names its gap", "a page goes for a sign-in, and no later page names its gap/mail 1, answer_malformed"}, logs...),
		keepsTheGapsOfADroppedPage:          {"a page is dropped for another log, and no later page names its gap", "a page is dropped behind a message that is put off, and no later page names its gap", "a page is dropped behind a message that is put off, and the next one is empty", "a page is dropped behind a message that is put off, and the next one says more", "a page is dropped behind a message that is put off, and the next ones go over lost copies"},
		readsOnAfterASignIn:                 {"another log is named while a page waits behind a full row/mail 3, page_says_more", "a recovery meets a copy that is put off/mail 2, page_says_more"},
		takesTheFirstPageOfARead:            crossing,
		takesEachPageOfARead:                crossing,
		hearsLateAnswers:                    {"two pages of one read cross", "one after the other", "the service is slow for a minute", "a topic ends between two tries, and the older one has to wait/list 3, answer_unavailable_short"},
		waitsForThePage:                     {"the mailbox comes back older", "the mailbox comes back while a refusal has no answer", "the mailbox comes back while a page is on its way", "an open message comes back under two numbers", "a late copy leads back to the old mailbox", "a refused message has the number of another one/mail 2, answer_unavailable", "a refused message comes back under a number of its own/mail 2, answer_unavailable", "a refused message comes back under a number of its own/give 1, host_waits"},
		hearsOlderTriesOnTheMailbox:         {"the service is slow for a minute", "two servers differ, and a refusal names the mailbox", "a late copy leads back to the old mailbox", "two servers differ, and a refusal names the mailbox/receipt 12, answer_late", "the service is slow at the start", "the mailbox is another one while a heartbeat is out", "the mailbox comes back while a page is on its way/heartbeat 1, answer_late", "two servers differ, and a refusal names the mailbox/receipt 2, answer_slow"},
		countsEachCallAfterOther:            {"two servers differ, and a receipt names the mailbox/receipt 3, answer_lost", "two servers differ, and a receipt names the mailbox/receipt 3, connection_breaks", "two servers differ, and a refusal names the mailbox/refuse 6, request_lost", "two servers differ, and a read goes on in the mailbox/mail 6, answer_lost", "two servers differ, and a new connection comes/receipt 3, answer_lost", "two servers differ, and a new connection comes/mail 6, connection_breaks"},
		waitsForThePageAfterOther:           {"two servers differ, and a receipt names the mailbox/mail 4, answer_malformed", "two servers differ, and a read goes on in the mailbox/mail 7, answer_unavailable", "the mailbox comes back while a page is on its way/mail 2, answer_malformed", "the mailbox comes back while a page is on its way/mail 3, answer_slow", "a refused message has the number of another one/mail 5, answer_lost", "a refused message has the number of another one/mail 5, answer_malformed", "a refused message has the number of another one/receipt 2, answer_slow"},
		keepsARefusalsPause:                 {"two servers differ, and a refusal names the mailbox/refuse 1, answer_unreadable", "two servers differ, and a refusal names the mailbox/refuse 1, other_mailbox_of_its_own"},
		getsCopiesByTheReadOfASignIn:        {"no list is left/mail 2, answer_malformed", "a recovery meets a copy that is put off/mail 2, answer_unavailable", "the mail has to wait after a recovery/give 2, host_not_now", "another log is named while a page waits behind a full row/mail 3, answer_malformed"},
		givesUpTheReadBeforeARecovery:       {"the log is lost once more under the mark/mail 5, answer_lost", "the log is lost while the end of a recovery waits for its save/mail 3, answer_lost", "the log is lost while the end of a recovery waits for its save/mail 3, answer_unreadable"},
		pausesAfterALateOtherMailbox:        {"two servers differ, and a refusal names the mailbox/receipt 12, answer_late"},
		waitsForTheRegularBeat:              {"a hidden copy comes to light", "a hidden copy comes to light/mail 2, answer_malformed", "one after the other", "an extra heartbeat goes just before the regular one/mail 1, answer_malformed"},
		pausesAnewAfterMalformed:            {"the place stays lower while the mail has to wait", "the place stays lower", "the place stays lower while the mail has to wait/receipt 4, answer_malformed"},
		readsAnotherMailboxAtOnce:           {"a heartbeat hears of a newer message while the read for another mailbox is out/mail 3, other_mailbox_unasked"},
		readsAnewForAnotherLog:              {"the log is lost behind an open list/mail 2, answer_malformed", "the log is lost behind a follow/mail 2, answer_malformed", "the log is lost behind a follow/mail 2, answer_lost"},
		asksBehindACompletion:               {"the log is lost while the end of a recovery waits for its save", "the log is lost while the end of a recovery waits for its save/save 5, save_fails", "the log and the list are lost while the end of a recovery waits for its save", "another program ends a topic while the end of a recovery waits for its save"},
		takesTheListBehindACompletion:       {"the log is lost while the end of a recovery waits for its save", "the log is lost while the end of a recovery waits for its save/save 5, save_fails", "the log and the list are lost while the end of a recovery waits for its save", "another program ends a topic while the end of a recovery waits for its save"},
		holdsItsReadsForAWaitHeardBeside:    {"a long wait comes late, and an own try goes after it"},
		forgetsAPutOffGap:                   {"a gap is put off with an old message, and the next page is late"},
		countsAReturnAsAStep:                {"two servers differ, and a read goes on in the mailbox/mail 17, answer_lost", "two servers differ, and a read goes on in the mailbox/mail 17, page_without_own"},
		readsOnForItsReceipt:                {"the session ends while the sign-in for another log is out/mail 3, page_says_more", "the session ends while the sign-in for another log is out/mail 3, page_below_reach"},
		letsAWholeListWaitInTheRow:          {"each change finds no list"},
		readsNothingForAnOpenMessage:        {"a copy of an open message is dropped, and an old one comes under its number/mail 4, answer_lost", "a copy of an open message is dropped, and an old one comes under its number"},
		returnsByAPage:                      {"the mailbox of before comes back while the row is full/live 17, live_twice", "a third mailbox comes while the read for the one of before is out", "a heartbeat hears of a newer message while the read for another mailbox is out", "the mailbox of before comes back during a page's wait/heartbeat 1, request_lost", "the mailbox of before comes back during a page's wait/receipt 1, answer_malformed", "a late copy leads back to the old mailbox/live 1, live_late", "the mailbox comes back older", "the mailbox comes back while a refusal has no answer", "the mailbox comes back while a page is on its way", "an open message comes back under two numbers", "a late copy leads back to the old mailbox", "two servers differ, and a refusal names the mailbox/mail 13, page_says_more", "the mailbox of before comes back while the row is full/give 1, host_waits", "a copy of the mailbox before is dropped, and an old one comes under its number/mail 4, answer_slow"},
		keepsTheNumberOfAnothersCopy:        {"a copy has the subject of another session, and an own one comes under its number", "a copy has the subject of another session, and an own one comes under its number/live 1, live_late", "a copy of another session's mailbox/live 2, live_late"},
		leavesAnEarlierStay:                 {"a mailbox comes back with an open message/give 1, host_not_now", "a mailbox comes back whose page passes an open message/give 1, host_not_now", "a refused message has the number of another one/give 1, host_not_now", "a refused message comes back under a number of its own/give 1, host_not_now", "a refused message comes back under a number of its own/live 3, live_late"},
		keepsItsListWhenRightsComeBack:      {"the rights come back within a second", "the rights come back by way of a third set"},
		dropsAPassedRefusal:                 {"orders and modes come by a page/refuse 1, connection_breaks", "a refusal finds the copy gone/give 2, host_waits", "a refusal finds the copy gone", "the mailbox comes back while a refusal has no answer", "a refused message has the number of another one", "a refused message comes back under a number of its own"},
		forgetsBehindAPassedRefusal:         {"a refused message comes back after a restore/refuse 1, connection_breaks", "a refused message comes back after a restore/mail 2, page_says_more"},
		forgetsDroppedNumbers:               {"a full row over a new connection", "a full row is put off behind a first page"},
		asksForTheListAtOnce:                {"the mail says that there is no list"},
		tellsOfALongCall:                    {"a full row"},
		givesAGapFirst:                      {"a gap comes back while a read is owed", "a late copy leads back to the old mailbox"},
		knowsWhatThePageNamed:               {"the program starts again with mail at its host"},
		countsRegularOverConnections:        {"put off", "a list with other rights"},
		waitsForTheLongerOfTwo:              {"a remembered topic has to wait for a minute, and then for five seconds"},
		settlesARefusalOnce:                 {"a second copy comes while its refusal is out", "the mailbox comes back while a refusal has no answer"},
		namesNoReachedNumberAgain:           {"a heartbeat comes while a dropped copy waits for its page/live 2, live_late", "a late copy without a readable id holds the place/live 2, live_twice"},
		goesByAnEndFromBeforeItsStart:       {"an old wish does not explain a later change/list 5, crash_before_answer"},
		beatsOnOverConnections:              {"a copy that no server can read/heartbeat 2, answer_malformed"},
		endsAgainAfterAnUnheardBeat:         {"a heartbeat comes while the session waits for its last page/heartbeat 1, answer_unreadable"},
		givesAGapAtOnce:                     {"a recovery meets a full row/give 1, host_not_given", "a late copy leads back to the old mailbox/give 5, host_never"},
		readsBesideAPutOffGap:               {"a gap comes back while a read is owed/give 3, host_not_given", "a gap comes back while a read is owed/give 3, host_not_now", "a gap is put off with an old message, and the next page is late"},
		keepsTheWaitOfAnOlderTry:            {"the mail has to wait again and again/mail 3, answer_late"},
		waitsForTheNewerTry:                 {"the service is slow for a minute/receipt 6, answer_malformed", "the service is slow for a minute/list 1, request_lost"},
		pausesAfterAnUnreadablePage:         {"each change finds no list/mail 2, page_says_more"},
		readsAnewAtATakenNumber:             {"an entry of fan-out is dropped, and an old copy comes under its number", "a second word for another mailbox comes while a read is out/mail 6, answer_lost"},
		growsWithEachLowerPlace:             {"a refused message comes back after a restore/receipt 3, crash_before_answer"},
		confirmsAGapWithItsPlace:            {"a refused message comes back after a restore/receipt 4, answer_slow"},
		namesANewerOneInTheRepair:           {"the repair of a place has to wait/give 2, host_waits"},
		waitsForAPageWithItsPlace:           {"a page names no mailbox while the reading begins anew/mail 2, answer_lost"},
		takesOlderOnesForNamed:              {"the program starts again with mail at its host/give 7, host_not_now", "the program stops while a newer message is put off/give 4, host_not_now"},
		hurriesWithItsLastReceipt:           {"the program stops with a full row/receipt 1, answer_unreadable", "the session ends while a receipt has no answer/receipt 1, answer_unreadable"},
		keepsHalfOfAShortBound:              {"the program has one second to stop/receipt 2, connection_breaks"},
		countsNoNumberFromBeforeTheWord:     {"a page stays with the mailbox that a word has put in doubt", "a heartbeat hears of a newer message while the read for another mailbox is out"},
		takesTheOrdinaryWay:                 {"two tries of a list hear of a wait, and a sign-in replaces them/list 4, connection_breaks", "a page stays with the mailbox that a word has put in doubt/mail 4, answer_unavailable_short", "the mail has to wait again and again over a new connection/mail 2, answer_malformed", "the mail has to wait again and again over a new connection/save 1, save_fails_long", "the session ends while the receipt for an older message has no answer/give 6, host_not_now", "the session ends while a receipt waits that names nothing new/receipt 3, answer_unavailable", "three answers wait behind one save/list 2, answer_malformed", "an answered change waits for its save/list 2, answer_malformed", "the records go back, and a copy below the place comes to light/heartbeat 1, request_late", "a follow is out when the records are older/heartbeat 2, request_late", "the list is lost while a removal is being saved/list 6, answer_malformed", "a lower list names a removal/save 3, save_waits", "the service is slow when a session ends/list 3, answer_malformed", "the service is slow when a session ends/heartbeat 2, answer_malformed", "a gap comes back while a read is owed/mail 3, answer_slow", "a gap lies over a copy that is put off/give 1, host_waits", "a gap lies over a copy that is put off/give 1, host_never", "a page shows another message under the number of a dropped copy/give 1, host_waits", "a page shows another message under the number of a dropped copy/live 1, live_lost", "a copy is dropped while the reading begins anew, and an old one comes under its number/mail 4, answer_slow", "a copy is dropped behind the rest of a page, and an old one comes under its number/mail 3, answer_slow", "the host refuses a message late, and an old copy has come under its number/live 3, live_late", "a copy is dropped beside sixteen open ones, and an old one comes under its number/mail 2, answer_slow", "an entry of fan-out is dropped, and an old copy comes under its number/mail 2, answer_lost", "an entry of fan-out is dropped, and an old copy comes under its number/live 2, live_twice", "a refused message comes back under a number of its own/give 1, host_not_given", "an open message comes back under two numbers/live 2, live_twice", "a mailbox comes back whose page passes an open message/give 1, host_not_now", "orders and modes/list 1, answer_slow", "a copy is gone on the page that was out when it came/mail 3, answer_late", "two copies of the log before come late/mail 2, answer_slow", "a page brings a hidden message and a later one a gap, though more is known/give 5, host_waits"},
		savesWaitingListsTogether:           {"a topic is lost again behind a slow save/list 4, answer_lost", "a topic is followed, ended and followed again behind a slow save/list 4, answer_lost", "three answers wait behind one save", "a topic is gone for a time while it is followed once more/save 1, save_waits", "the whole list is refused a topic twice/save 5, save_fails"},
		countsARefusedTryOfItsRights:        {"two programs with other rights/list 5, answer_unavailable_short", "two programs with other rights/list 5, answer_malformed", "two programs with other rights/list 5, connection_breaks"},
		countsItsOwnFollowApart:             {"a topic has to wait while the word on it waits too/list 8, answer_unavailable"},
		stopsAtItsOwnBound:                  {"the end finds a sign-in owed and no page/give 1, host_ends"},
		givesAnOpenSignInUp:                 {"a list cannot be saved, and the next one is of another log/list 4, answer_malformed", "a list cannot be saved, and the next one is of another log/list 4, connection_breaks"},
		dropsTheAnswerToAGivenUpList:        {"a list is open when another log is named/list 3, answer_malformed"},
		holdsARemovalForItsList:             {"a marked follow finds its topic taken off/whole 1, save_waits"},
		asksBehindEachNotice:                {"the list is lost while a removal is being saved", "the list is lost while a removal is being saved/save 3, save_fails", "the list is lost while a removal is being saved/save 4, save_waits", "a lower list names a removal/save 3, save_waits", "a lower list names a removal/save 3, save_fails_long", "a list cannot be saved, and the next one is of another log/save 3, save_waits"},
		countsNamesFromItsLastStart:         {"a follow is out when the records are older/heartbeat 2, request_late", "the records go back, and a copy below the place comes to light/heartbeat 1, request_late"},
		readsAtTheEndForAReceiptAlone:       {"put off behind a first page/give 3, host_ends", "put off behind a first page/give 3, host_stops"},
		readsAfterTheListOfItsChange:        {"a follow waits when the rights come back within a second/list 3, answer_malformed", "the rights come back within a second"},
		countsChangedAlone:                  {"two programs with other rights/list 5, answer_lost"},
		sendsItsIdleCallsInBursts:           {"a topic has to wait for a second again and again, and a push is lost"},
		countsIdleListsFromTheFirst:         {"a topic has to wait for a second again and again, and a push is lost"},
		repeatsItsBeatsSoon:                 {"no connection stands for ten seconds/heartbeat 1, answer_malformed", "no connection stands for ten seconds/heartbeat 1, mail_part_unreadable"},
		endsAgainAfterALateBeat:             {"the program stops/heartbeat 1, answer_late"},
		endsAgainAfterACrossingBeat:         {"the session ends while a sign-in is slow/heartbeat 2, answer_malformed", "the session ends while a sign-in is slow/list 1, answer_malformed"},
		silentAboutAMalformedGoodbye:        {"the program stops/heartbeat 2, answer_malformed", "the service is slow when a session ends/heartbeat 2, answer_malformed"},
		tellsOfALossBehindARemoval:          {"a topic has to wait while the word on it waits too/list 10, answer_late"},
		tellsOfAReplacedList:                {"a call is too large beside a newer sign-in/list 2, answer_malformed"},
		signsInBesideAMalformedList:         {"a follow is out when the records are older/list 2, answer_malformed"},
		asksAtALateHeartbeat:                {"a follow while the own rights wait/heartbeat 2, request_late", "a lower list of other rights comes after no list/heartbeat 7, answer_late"},
		takesTheAnswerToAnyTry:              {"the service is slow for a minute/receipt 3, answer_lost"},
		countsALateHeartbeat:                {"the live way is dead/heartbeat 2, answer_late"},
		repeatsAReceiptAfterItsOwnPause:     {"two servers differ, and a new connection comes/receipt 5, answer_late", "two servers differ, and a new connection comes/receipt 5, answer_unavailable_short"},
		dropsTheAnswerOfALeftMailbox:        {"a refusal leads the reading away while a receipt is out"},
		namesTheEndOfAPage:                  {"a late copy leads back to the old mailbox/mail 3, connection_breaks"},
		holdsItsPlaceForADroppedNumber:      {"a refused message has a new number/give 1, host_waits", "a refused message has a new number/refuse 1, answer_unavailable", "a mailbox comes back whose page passes an open message/list 1, answer_malformed"},
		readsAnewBehindALiveCopy:            {"the mailbox of before comes back, and a receipt is lost/mail 3, answer_late"},
		readsOnceMoreAtTheStop:              {"the mailbox comes back while a page is on its way/give 1, host_stops", "a heartbeat hears of a newer message while the read for another mailbox is out/give 4, host_stops"},
		endsWhereNoPageCanCome:              {"the session ends where no receipt can go/mail 2, answer_unavailable"},
		keepsAPageWaitOverAConnection:       {"a page never comes as far as a live copy that was dropped/heartbeat 4, connection_breaks"},
		readsForANumberAboveThePage:         {"a refused message has a new number/mail 2, answer_slow"},
		givesTheLowerNumberFirst:            {"a late page shows a copy below the last one/give 3, host_not_now"},
		readsAnewForALateCopy:               {"put off/live 6, live_late"},
		dropsWhatWaitsForAWord:              {"a copy is gone on the page that was out when it came/mail 3, answer_lost", "a page brings a message, and its reading begins anew", "a gap is on a page whose reading begins anew, and no later page names it", "a gap is on a page whose reading begins anew, and no later page names it/mail 3, connection_breaks"},
		losesTheGapThatItDropsForAWord:      {"a copy is gone on the page that was out when it came/mail 3, answer_lost", "a gap is on a page whose reading begins anew, and no later page names it", "a gap is on a page whose reading begins anew, and no later page names it/mail 3, page_says_more"},
		pausesOnAfterAnUnreadableAnswer:     {"a refused message comes back after a restore/receipt 6, answer_unreadable"},
		namesItsOwnPlaceBelowTheAnsweredOne: {"another program confirms what is still open/live 1, live_late"},
		countsFromItsFirstRead:              {"the mail has to wait again and again/list 1, answer_malformed", "a page never comes as far as a live copy that was dropped/mail 2, crash_after_answer", "a page never comes as far as a live copy that was dropped/list 1, answer_malformed"},
		forgetsAReceiptWithItsMailbox:       {"the mailbox comes back while the row is full/receipt 1, answer_malformed", "no receipt is answered in a new mailbox"},
		namesEachFollowOfItsStart:           {"follows and an end wait at a start, and the list is lost", "a topic waits, and the list is lost again over a start", "a topic waits, and the list is lost again between two starts", "a topic that the host has named waits, and the list is lost again over a start"},
		beginsAnewBehindAReplacedWait:       {"a list hears of a wait once a sign-in has taken its place/list 7, answer_lost"},
		asksAfterTheFirstPauseOfNoList:      {"mail finds no list while a list waits for its pause after changed"},
		tellsOfATopicOnAgainBesideItsFollow: {"another program and the agent follow a topic whose removal waits to be saved"},
		signsInOnceForALateCopy:             {"two copies of the log before come late", "the service goes back to the log before"},
		takesTheGapsOfAPageThatStays:        {"a page that goes no further names a gap"},
		countsEachLateBeat: {"the service is slow at the start", "the service is slow at the start/heartbeat 1, answer_unavailable", "the service is slow at the start/heartbeat 1, answer_malformed",
			"a heartbeat is answered after its ten seconds", "a heartbeat is answered after its ten seconds/heartbeat 1, mail_part_unreadable", "a heartbeat is answered after the next one has gone out",
			"a late answer to a heartbeat names a removal, and the records went back", "a late answer to a heartbeat names a removal, and the records went back/list 2, answer_malformed",
			"a late answer to a heartbeat names another log", "a late answer to a heartbeat names the mailbox of before", "a late answer to a heartbeat confirms the list, and then a project is lost",
			"a late answer to a heartbeat does not know the mail", "a late answer to a heartbeat does not know the mail/heartbeat 3, answer_unavailable", "a late answer to a heartbeat knows the mail again before two minutes are over", "the mailbox is another one while a heartbeat is out", "the connection changes around late answers to a heartbeat",
			"the connection changes around late answers to a heartbeat/heartbeat 4, answer_unavailable", "the connection changes around late answers to a heartbeat/give 1, host_not_given"},
		countsALateBeatButNoWait:           {"the service is slow at the start/heartbeat 1, answer_unavailable", "the service is slow at the start/heartbeat 1, answer_malformed", "a heartbeat is answered after its ten seconds/heartbeat 2, answer_unavailable"},
		holdsReceiptsForThatPage:           {"a third mailbox comes while the read for the one of before is out/mail 3, answer_malformed", "two servers differ, and a new connection comes"},
		endsBesideARefusalThatComesTooLate: {"the session ends with a full row before a page with a refused message/refuse 2, answer_unavailable"},
		beatsOnBesideExtraOnes:             {"an extra heartbeat goes just before the regular one of the connection before", "an extra heartbeat goes just before the regular one of the connection before/mail 2, answer_malformed", "the mail has to wait again and again over a new connection/heartbeat 4, answer_late", "the mail has to wait again and again over a new connection/heartbeat 4, connection_breaks"},
		goesOverAtALateHeartbeat:           {"the mailbox is another one while a heartbeat is out/heartbeat 3, answer_malformed", "a late answer to a heartbeat names the mailbox of before"},
		waitsForItsRefusalsAtTheStop:       {"the mailbox comes back while a refusal has no answer/give 2, host_ends", "the session ends, and only the second page shows the refused message/give 2, host_stops", "the mailbox comes back while a refusal has no answer/give 2, host_stops"},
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
		single := all.Single(func(s runs.Script) runs.Outcome {
			out := plays(runs.Run{Script: s})
			if len(out.Broken) > 0 {
				t.Errorf("%s, without a fault: %q\n%s", way, out.Broken, strings.Join(out.Log, "\n"))
			}
			return out
		})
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
