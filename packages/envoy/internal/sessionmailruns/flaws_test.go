package sessionmailruns_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	runs "github.com/sjawhar/envoy/internal/sessionmailruns"
)

const (
	takesAllBelowForHandled         = "takes all below its number for handled"
	givesEachLiveCopy               = "gives each live copy as it comes"
	forgetsOpenCalls                = "forgets its open calls at a new mailbox"
	knowsByNumber                   = "knows what is handled by its number"
	givesTheOldPage                 = "gives the rest of the old page on a new connection"
	neverStatesNewRights            = "never states its new rights"
	looksAtBeforeAlone              = "looks at the number before alone"
	readsForEachLiveCopy            = "reads for each live copy"
	refusesTheWholePage             = "takes a page with one bad copy for unreadable"
	opensUnknownKinds               = "opens a kind that it does not know"
	givesForeignOrders              = "gives an order for another session to its host"
	givesAgainAtOnce                = "gives again one second after not now"
	givesAgainFromMemory            = "gives again from memory on a new connection"
	neverGivesAgain                 = "never gives again after not now"
	waitsForTheHeartbeat            = "reads only after the next heartbeat"
	readsAtEachHeartbeat            = "reads at each heartbeat"
	readsWithoutReach               = "reads without reach"
	forgetsDroppedNumbers           = "forgets the number of what a reset dropped"
	asksFromItsOldNumber            = "asks from its old number after not now"
	takesBothAnswers                = "takes both answers to one request"
	namesTheHighestHandled          = "names the highest place that is handled"
	waitsForTheNextCopy             = "keeps the receipt until the next copy"
	namesTheRefused                 = "names a refused copy as handled"
	namesThePlaceAsHandled          = "names the place as handled"
	receiptAtOnce                   = "sends a receipt before the first page"
	refusesBeforeTheSave            = "refuses before the host has saved it"
	passesUnreadable                = "passes an unreadable copy without a refusal"
	passesOpenRefusals              = "passes a refusal that has no answer"
	waitsForRefused                 = "takes not_here for no answer"
	confirmsOnDelivery              = "confirms a gap on delivery"
	readsForNumbersAlone            = "reads for a higher number alone"
	omitsThePlace                   = "omits the place beside a gap"
	readsBeforeTheSignIn            = "reads before the sign-in"
	changesWithTheSignIn            = "sends its changes with the sign-in"
	stopsAtChanged                  = "takes changed for the end of the sign-in"
	neverSaysAnswered               = "never says that a wish has its answer"
	endsNewerWishes                 = "ends a newer wish with an older answer"
	sendsTheWholeListAtStart        = "sends the whole list at each start"
	sendsBeforeTheMark              = "sends the whole list before the mark is saved"
	savesNoNumber                   = "saves the list with another number than its own"
	neverSavesAgain                 = "never repeats a failed save"
	tellsAtEachHeartbeat            = "tells a topic that was taken off at each heartbeat"
	silentAboutTakenOff             = "is silent about a topic that was taken off"
	neverAddsBack                   = "never adds a topic back"
	signsInBeforeTheNotice          = "signs in before the notice is saved"
	neverEndsTheMark                = "never ends the mark"
	endsTheMarkWithAPage            = "ends the mark with the page"
	repeatsAtOnce                   = "cuts a named wait short"
	waitsFiveMinutes                = "waits five minutes after no answer"
	waitsAMonth                     = "waits as long as the service says"
	namesBufferedCopies             = "names a buffered copy in the heartbeat"
	takesALateHeartbeat             = "takes a heartbeat from before the last list"
	givesAfterStop                  = "starts a copy after the word to stop"
	waitsPastTheBound               = "waits for a call past the bound"
	dropsABadMailPart               = "takes a heartbeat with a bad mail part for no answer"
	changesUnderOtherRights         = "states its rights again at once each time"
	silentAboutMissing              = "is silent about a project whose mail may be missing"
	repeatsRequestIDs               = "sends each request under the same id"
	sendsReceiptsSideBySide         = "sends a receipt while another one is open"
	givesTheNewestFirst             = "gives the newest of a page first"
	keepsAListToItself              = "takes in the list of another program, and never saves it"
	repeatsMalformedCalls           = "repeats a malformed call at once"
	changesOverOtherRights          = "changes a list with other rights"
	goesOnBeforeTheNames            = "goes on before the host has named its topics"
	asksTooSoon                     = "asks too soon for a topic that has to wait"
	sendsAWholeListUnnamed          = "sends a whole list that the host has not named"
	emptiesTooSoon                  = "sends the empty list before the save"
	asksTheHostTwice                = "asks the host twice for its topics"
	asksBeforeTheMark               = "asks the host before the mark is saved"
	savesAgainAtOnce                = "saves again one second after a failure"
	neverAsksTheHost                = "never asks the host for its topics"
	keepsASavedWord                 = "never says which words the host has saved"
	neverRestates                   = "never states its rights over other rights"
	waitsWhereNoListIs              = "waits out its ten minutes where no list is in force"
	hurriesWhereNoListIs            = "ends the pause after a change where no list is in force"
	neverReconciles                 = "never asks for the list of another program"
	readsAfterStop                  = "reads on after the word to stop"
	readsAhead                      = "reads while a page waits for the host"
	readsWithAFullRow               = "reads for each live copy behind a full row"
	readsBeforeTheWait              = "reads before the wait of a page is over"
	refusesAtOnce                   = "refuses before the first page"
	givesTooMany                    = "gives more than sixteen"
	beatsAfterTheEnd                = "sends a heartbeat after the end"
	waitsInTheRepair                = "holds a new place back for an old one"
	keepsAFollowThatEnded           = "keeps a follow of a topic that was taken off"
	takesARemovalAskedFor           = "takes a removal while it asks for the topic"
	endsBesideTheSignIn             = "ends the list beside its open sign-in"
	comparesNumbersAlone            = "compares the number of a list under another log"
	waitsForTheOtherLog             = "waits for a heartbeat after changed names another log"
	takesTheFirstListEarly          = "takes its first list from changed"
	putOffEndsTheWait               = "takes a copy that is put off for the first page"
	takesTheNumberBack              = "takes the end of an older page for its number"
	readsForADouble                 = "reads for a double on the connection before"
	takesOldAnswers                 = "takes an answer of a connection that is gone"
	keepsItsPauses                  = "begins a second outage with the last pause of the first"
	ignoresWhatNoListLacks          = "ignores which projects no_list names"
	takesHeartbeatsForProgress      = "takes a heartbeat for progress of the mail"
	losesTheStart                   = "loses its start at a list with other rights"
	readsBeforeThePresence          = "reads before the presence of a new connection"
	namesTheOlderLog                = "names a copy of the older log as handled last"
	silentAboutABadHeartbeat        = "is silent about a malformed heartbeat"
	neverNamesHandled               = "never names what is handled above the place"
	endsTheListOnce                 = "ends its list once and never again"
	ignoresOthers                   = "ignores that more is missing than named projects"
	asksForTheListAtOnce            = "asks for the list at once when mail has none"
	neverEndsItsList                = "never ends its list"
	passesExpiredCalls              = "passes open calls whose copies are gone"
	endsAtOnce                      = "ends its presence before the open calls"
	keepsTheOpenStart               = "keeps to itself that a gap has an open start"
	takesAnOlderAnswer              = "tells a removal again after an older answer"
	takesUnknownForNothingOff       = "tells a removal again after a heartbeat without a word on the mail"
	neverForgetsARemoval            = "is silent about the second removal of a topic"
	comparesWithTheOldList          = "compares with the list from before the word on a removal"
	followsBeforeTheNotice          = "follows a removed topic before the host has saved the notice"
	strikesEachChange               = "strikes each change of a topic that was taken off"
	addsBackARemoval                = "adds back a topic that the answer names as taken off"
	holdsTheEndForTheHost           = "holds the end of its list for a question to the host"
	endsAtTryAgain                  = "ends its list at try again, although an older try is out"
	roundsTheFormat                 = "rounds a format that no refusal can carry"
	hurriesOnANewConnection         = "cuts a named wait short on a new connection"
	goesOnAfterTheEnd               = "goes on after the end of the session"
	goesOnAfterTheGoodbye           = "goes on after the end of its presence"
	waitsForTheWholeBound           = "waits for the whole bound with nothing left to wait for"
	waitsForASignInForGood          = "waits for a sign-in past the bound"
	namesAnInventedList             = "names a list that no answer has named"
	pausesBetweenTheEnds            = "sends the end of its list again only after the pause of a call"
	waitsForTheNamedTimeAtTheEnd    = "keeps to the time that the service named for the end of its list"
	endsThePresenceOnce             = "ends its presence once and never again"
	repeatsTheGoodbyeAtOnce         = "repeats the end of its presence at once"
	forgetsTheNumberOfANewLog       = "asks for no list whose number a heartbeat names under a new log"
	givesItAgainUnderTwoNumbers     = "gives an open message again that stands under two numbers"
	namesNothingBeforeAHiddenCopy   = "names no place while a copy is open that its own place had passed"
	takesAnyStoredForTheSignIn      = "takes the answer to a change for the answer to its sign-in"
	asksForTheNumberAfterTheSignIn  = "asks once more for the number after the sign-in has brought it"
	tellsARefusalOnce               = "tells only the first refusal of a topic"
	silentBelowTheAnsweredPlace     = "sends no receipt below the place that the service has answered"
	forgetsWhatIsOpenInAMailbox     = "forgets the number of an open message when its mailbox comes back"
	bringsBackWhatIsOff             = "makes a follow of a topic whose removal still waits to be told"
	keepsALossItsRightsDoNotName    = "keeps a loss open whose project its own rights do not name"
	countsAReceiptForAllMail        = "counts an answered receipt as progress of the reads"
	tellsOfAPlaceThatStaysLower     = "tells a standstill because the answered place stays lower"
	endsThePresenceAfterTheList     = "ends its presence only after the answer to the end of its list"
	letsADyingFollowExplain         = "lets a follow explain a difference although a waiting notice ends it"
	letsAnAnsweredChangeExplain     = "lets an answered change explain a difference until its answer is saved"
	makesNoFollowBesideADyingOne    = "makes no follow of its own beside one that a waiting notice ends"
	answersAHigherPlace             = "sends a receipt because of a higher place"
	inventsAPlace                   = "invents a place before its first copy is handled"
	asksTheHostAlthoughItRemembers  = "asks the host although it remembers the list"
	keepsItsPlaceOverAConnection    = "keeps its own place over a new connection"
	countsWhatIsGone                = "counts a put-off copy that is gone as a standstill"
	forgetsTheTimeOfTheList         = "forgets the time that the service named for its list when a read finds none"
	signsInBeforeItSaves            = "signs in for the other log before it saves the list"
	holdsThePresenceWithoutAList    = "holds the end of the presence although no list can be named"
	endsThePresenceAtTheLastMoment  = "ends its presence when the bound is over"
	countsTheNewestEndAlone         = "counts only the answer to the newest try of an end"
	repeatsTheEndAtOnce             = "repeats the end of its list at once"
	keepsHandledToItself            = "sends no receipt for what is handled above the place"
	refusesTheOldNumber             = "refuses under the number of the mailbox before"
	repeatsTheGoodbye               = "ends its presence again after the answer"
	savesARemovedTopic              = "saves an older list with a topic that it told as taken off"
	leavesItsOwnTopicOut            = "leaves out of its list a topic that this very list added"
	remembersWhatIsGone             = "compares with the list from before its follows were gone"
	readsBesideAnOpenList           = "takes no note of another log while a list is open"
	strikesAnEndWithTheWholeList    = "takes the stored of a whole list for the answer to an end"
	followsAgainWhatTheWholeListHad = "follows a topic again that its whole list had"
	forgetsTheOtherLog              = "lets the open list end and never signs in for the other log"
	losesWhatAnOpenListCarried      = "gives an open list up with the changes in it"
	givesUpTheOpenList              = "gives an open list up for the sign-in"
	forgetsTheListItAskedOn         = "asks the host although the list was asked on a known base"
	comparesWithASavedListAlone     = "compares only where the host has a saved list"
	dropsPagesForASignIn            = "drops a page for a sign-in that no_list did not ask for"
	neverTellsOfAStandstill         = "never tells of a standstill"
	countsOnEachConnection          = "counts a standstill anew on each connection"
	listsAfterTheEnd                = "sends a list after the end of the session"
)

func TestEachBrokenClientIsFound(t *testing.T) {
	all := shared(t)
	for _, f := range slices.Concat(flaws, bentFlaws) {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			run := runs.Run{Script: script(t, all, f.script)}
			if f.call != "" {
				run.Faults = []runs.At{{Call: f.call, Fault: runs.Fault{Name: f.fault}}}
				if right := play(t, all, run); len(right.Broken) > 0 || right.Missed {
					t.Errorf("the right client breaks %q in %s, or never reaches its fault: %v", right.Broken, run, right.Missed)
				}
			}
			out := runs.Play(t, all, run, 20*time.Second, newSample(f.name, f.bend))
			if !slices.ContainsFunc(out.Broken, func(broken string) bool {
				return strings.HasPrefix(broken, f.statement+": ") && strings.Contains(broken, f.says)
			}) {
				t.Errorf("%s does not find it by %q, %q, only by %q", run, f.statement, f.says, out.Broken)
			}
		})
	}
}

func script(t *testing.T, all *runs.Runs, name string) runs.Script {
	t.Helper()
	i := slices.IndexFunc(all.Scripts, func(s runs.Script) bool { return s.Name == name })
	if i < 0 {
		t.Fatalf("no script is called %q", name)
	}
	return all.Scripts[i]
}

type flaw struct {
	name, statement, says, script, call, fault string
	bend                                       bend
}

var flaws = []flaw{
	{name: takesAllBelowForHandled, statement: "given", says: "is neither handled nor refused in the end", script: "put off"},
	{name: givesEachLiveCopy, statement: "live", says: ", which neither a page nor a live copy has brought that counts", script: "a live copy is lost"},
	{name: forgetsOpenCalls, statement: "once", says: "again while it has it open", script: "the mailbox comes back while a page is on its way"},
	{name: knowsByNumber, statement: "once", says: "again, which it has finished", script: "a full row"},
	{name: givesTheOldPage, statement: "rights", says: ", and the session has", script: "the rights shrink"},
	{name: neverStatesNewRights, statement: "sign-in", says: "goes out, and the sign-in is not stored", script: "a hidden copy comes to light"},
	{name: looksAtBeforeAlone, statement: "live", says: ", which neither a page nor a live copy has brought that counts", script: "the rights shrink"},
	{name: readsForEachLiveCopy, statement: "read", says: "while the host has not got", script: "one after the other"},
	{name: refusesTheWholePage, statement: "given", says: "is neither handled nor refused in the end", script: "what cannot be read"},
	{name: opensUnknownKinds, statement: "as it is", says: "the host gets", script: "what cannot be read"},
	{name: givesForeignOrders, statement: "as it is", says: ", a message of the kind", script: "orders and modes"},
	{name: givesAgainAtOnce, statement: "put off", says: "after it said not now", script: "put off"},
	{name: givesAgainFromMemory, statement: "put off", says: "the host does not get", script: "one server is behind"},
	{name: neverGivesAgain, statement: "put off", says: "the host does not get", script: "the host is not ready"},
	{name: waitsForTheHeartbeat, statement: "read", says: "no read goes out, though", script: "a live copy is lost"},
	{name: readsAtEachHeartbeat, statement: "read", says: "goes out without a reason", script: "one after the other"},
	{name: readsWithoutReach, statement: "reach", says: ", the highest number that the library has heard of", script: "a live copy is lost"},
	{name: forgetsDroppedNumbers, statement: "reach", says: ", the highest number that the library has heard of", script: "a full row"},
	{name: asksFromItsOldNumber, statement: "after", says: "names a number, and the reading begins anew", script: "put off"},
	{name: takesBothAnswers, statement: "waits", says: "before its time", script: "one after the other", call: "mail 1", fault: "answer_late"},
	{name: namesTheHighestHandled, statement: "place", says: ", which is neither handled nor refused", script: "one after the other"},
	{name: waitsForTheNextCopy, statement: "place", says: "no receipt names the place", script: "one after the other"},
	{name: namesTheRefused, statement: "handled", says: ", which the host has not handled", script: "what cannot be read"},
	{name: namesThePlaceAsHandled, statement: "handled", says: ", and the newest one is", script: "mail waits at the start"},
	{name: receiptAtOnce, statement: "first page", says: "goes out before the first page", script: "refused for good"},
	{name: refusesBeforeTheSave, statement: "refusal", says: "refuses a copy that nobody has to refuse", script: "what cannot be read"},
	{name: passesUnreadable, statement: "refusal", says: "no refusal goes out for", script: "what cannot be read"},
	{name: passesOpenRefusals, statement: "place", says: ", whose refusal has no answer", script: "a refusal finds the copy gone"},
	{name: waitsForRefused, statement: "refusal", says: "goes out again for", script: "a refusal finds the copy gone"},
	{name: confirmsOnDelivery, statement: "gap", says: ", which the host has not saved", script: "a copy that no server can read"},
	{name: readsForNumbersAlone, statement: "read", says: "no read goes out, though", script: "a gap behind a full row"},
	{name: omitsThePlace, statement: "place", says: "names no place, and the library knows it", script: "a copy that no server can read"},
	{name: readsBeforeTheSignIn, statement: "sign-in", says: "goes out, and the sign-in is not stored", script: "one after the other"},
	{name: changesWithTheSignIn, statement: "sign-in", says: "carries a change before the sign-in is stored", script: "a mark without a list"},
	{name: stopsAtChanged, statement: "sign-in", says: "no sign-in goes out", script: "the log comes back older"},
	{name: neverSaysAnswered, statement: "save", says: "the host saves an answer and does not strike", script: "topics"},
	{name: endsNewerWishes, statement: "wish", says: "no call carries", script: "topics"},
	{name: sendsTheWholeListAtStart, statement: "whole list", says: "is a whole list, and the service has not said that it has none", script: "one after the other"},
	{name: sendsBeforeTheMark, statement: "whole list", says: "goes out before the host has saved that the list was asked for", script: "no list is left"},
	{name: savesNoNumber, statement: "save", says: ", which the library has not taken in or has saved already", script: "one after the other"},
	{name: neverSavesAgain, statement: "save", says: "the host does not save the list", script: "one after the other", call: "save 1", fault: "save_fails"},
	{name: tellsAtEachHeartbeat, statement: "told", says: "the host hears of", script: "the service takes a topic off"},
	{name: silentAboutTakenOff, statement: "told", says: "the host does not hear that", script: "the service takes a topic off"},
	{name: neverAddsBack, statement: "add back", says: "goes out before the host has named its topics", script: "a mark without a list"},
	{name: signsInBeforeTheNotice, statement: "add back", says: "goes out before the host has saved which topics are added back", script: "a mark without a list"},
	{name: neverEndsTheMark, statement: "the mark", says: "does not save that the list ask is over", script: "no list is left"},
	{name: endsTheMarkWithAPage, statement: "the mark", says: "the host saves that the list ask is over: mark", script: "no list is left"},
	{name: repeatsAtOnce, statement: "waits", says: "before its time", script: "a wait of a month"},
	{name: waitsFiveMinutes, statement: "read", says: "no read goes out, though", script: "the service is away"},
	{name: waitsAMonth, statement: "read", says: "no read goes out, though", script: "a wait of a month"},
	{name: namesBufferedCopies, statement: "heartbeat", says: ", and the highest copy that the host was given is", script: "the rights shrink"},
	{name: takesALateHeartbeat, statement: "sign-in", says: "carries nothing, and nothing asks for it", script: "another list at the start", call: "heartbeat 2", fault: "answer_slow"},
	{name: givesAfterStop, statement: "stop", says: "after its word to stop", script: "the program stops with a full row"},
	{name: waitsPastTheBound, statement: "stop", says: "the presence does not end within the bound", script: "the program stops with a full row"},
	{name: dropsABadMailPart, statement: "waits", says: "before its time", script: "one after the other", call: "heartbeat 2", fault: "mail_part_unreadable"},
	{name: changesUnderOtherRights, statement: "waits", says: "before its ten minutes are over", script: "a list with other rights"},
	{name: silentAboutMissing, statement: "told", says: "as times in which mail may be missing, want", script: "a list with other rights"},
	{name: repeatsRequestIDs, statement: "first answer", says: "has the request id of", script: "one after the other"},
	{name: sendsReceiptsSideBySide, statement: "one at a time", says: "goes out while", script: "a full row"},
	{name: givesTheNewestFirst, statement: "order", says: "before m", script: "mail waits at the start"},
	{name: keepsAListToItself, statement: "list in the end", says: "the host has saved another list than the service has", script: "two programs that change nothing"},
	{name: waitsWhereNoListIs, statement: "sign-in", says: "the own rights are not stated over", script: "no list is in force under other rights"},
	{name: hurriesWhereNoListIs, statement: "waits", says: "before its time", script: "no list is in force after a change"},
	{name: forgetsTheNumberOfANewLog, statement: "sign-in", says: "no call asks for the list whose number the heartbeat named", script: "the list is asked for, and the log is another one"},
	{name: givesItAgainUnderTwoNumbers, statement: "once", says: "the host gets m1 again while it has it open", script: "an open message comes back under two numbers"},
	{name: namesNothingBeforeAHiddenCopy, statement: "place", says: "names no place, and the library knows it", script: "the hidden copy at the own place comes to light", call: "receipt 3", fault: "request_lost"},
	{name: takesAnyStoredForTheSignIn, statement: "sign-in", says: "no sign-in goes out", script: "a follow is out when the records are older"},
	{name: asksForTheNumberAfterTheSignIn, statement: "sign-in", says: "carries nothing, and nothing asks for it", script: "another number, and the records are older"},
	{name: tellsARefusalOnce, statement: "told", says: "the host saves the refusals []", script: "the whole list is refused a topic twice"},
	{name: keepsALossItsRightsDoNotName, statement: "told", says: "the host saves [] as times in which mail may be missing", script: "a person's rights name no project"},
	{name: countsAReceiptForAllMail, statement: "standstill", says: "the host does not hear that the mail stands still: mail has no answer", script: "the place stays lower while the mail has to wait"},
	{name: tellsOfAPlaceThatStaysLower, statement: "standstill", says: "the host hears that the mail stands still, and it has moved", script: "the place stays lower"},
	{name: bringsBackWhatIsOff, statement: "save", says: "the host saves changes of the library for [later], want []", script: "a topic has to wait while the word that it is off waits"},
	{name: forgetsWhatIsOpenInAMailbox, statement: "reach", says: "the number of an open message from this mailbox", script: "a late copy leads back to the old mailbox", call: "live 1", fault: "live_late"},
	{name: silentBelowTheAnsweredPlace, statement: "handled", says: "no receipt names m", script: "another program confirms what is still open"},
	{name: waitsInTheRepair, statement: "place", says: "no receipt names the place", script: "two programs with other rights"},
	{name: keepsAFollowThatEnded, statement: "told", says: "which follows it again, is not struck", script: "a topic is taken off while its follow waits"},
	{name: takesARemovalAskedFor, statement: "told", says: "the host hears of", script: "a topic is taken off while its follow is on its way", call: "list 3", fault: "request_late"},
	{name: endsBesideTheSignIn, statement: "end for good", says: "goes out while the sign-in has no answer", script: "the session ends while a new sign-in is out"},
	{name: comparesNumbersAlone, statement: "sign-in", says: "no sign-in goes out", script: "the log comes back older"},
	{name: waitsForTheOtherLog, statement: "sign-in", says: "has start false, and a sign-in is owed", script: "a call hears first of another log"},
	{name: takesTheFirstListEarly, statement: "live", says: "which neither a page nor a live copy has brought that counts", script: "a call hears first of another log"},
	{name: putOffEndsTheWait, statement: "first page", says: "goes out before the first page of the connection", script: "put off before a first page"},
	{name: takesTheNumberBack, statement: "read", says: "while the host has not got m3", script: "a live copy is handled while a read is out", call: "mail 2", fault: "answer_slow"},
	{name: readsForADouble, statement: "read", says: "goes out without a reason", script: "a new connection every nine minutes", call: "live 5", fault: "live_late"},
	{name: takesOldAnswers, statement: "sign-in", says: "goes out, and the sign-in is not stored", script: "the rights change during the sign-in"},
	{name: keepsItsPauses, statement: "place", says: "no receipt names the place", script: "the service is away"},
	{name: ignoresWhatNoListLacks, statement: "told", says: "as times in which mail may be missing, want [OPS", script: "a session that ended under fewer rights"},
	{name: takesHeartbeatsForProgress, statement: "standstill", says: "the host does not hear that the mail stands still", script: "the mail has to wait again and again"},
	{name: losesTheStart, statement: "sign-in", says: "has start false, and a sign-in is owed: true", script: "another list with other rights at the start"},
	{name: neverEndsItsList, statement: "end for good", says: "the end of the list does not go out", script: "the session ends for good"},
	{name: passesExpiredCalls, statement: "place", says: "passes m1, which the host still has", script: "open calls outlive their copies"},
	{name: endsAtOnce, statement: "stop", says: "before the bound is over, and the host still has", script: "the program stops"},
	{name: keepsTheOpenStart, statement: "gap", says: "with an open start", script: "the records come back older"},
	{name: readsBeforeThePresence, statement: "heartbeat", says: "goes out before the presence of its connection", script: "put off"},
	{name: namesTheOlderLog, statement: "handled", says: "with 90104, and the newest one is m6", script: "the log comes back older"},
	{name: silentAboutABadHeartbeat, statement: "standstill", says: "the host does not hear that the service called heartbeat malformed", script: "one after the other", call: "heartbeat 1", fault: "answer_malformed"},
	{name: neverNamesHandled, statement: "handled", says: "names nothing as handled", script: "answers out of order"},
	{name: endsTheListOnce, statement: "end for good", says: "does not go out again", script: "the session ends for good", call: "list 4", fault: "request_lost"},
	{name: ignoresOthers, statement: "told", says: "as times in which mail may be missing, want [ ", script: "more is missing than one project"},
	{name: asksForTheListAtOnce, statement: "waits", says: "before its time", script: "the mail says that there is no list"},
	{name: takesAnOlderAnswer, statement: "told", says: "as taken off, want map[]", script: "an older list comes after the word on a removal", call: "list 3", fault: "answer_slow"},
	{name: takesUnknownForNothingOff, statement: "told", says: "as taken off, want map[]", script: "the word on a removal stands over an unknown heartbeat"},
	{name: neverForgetsARemoval, statement: "told", says: "the host does not hear that T1 is taken off", script: "a topic is taken off twice"},
	{name: comparesWithTheOldList, statement: "told", says: "as taken on, want map[notifications.dispatch.issue.ACME.ACME-1.>:changed_elsewhere]", script: "another program follows a removed topic again"},
	{name: followsBeforeTheNotice, statement: "told", says: "before the host has saved that it was taken off", script: "a follow comes before the word on its removal is saved", call: "save 3", fault: "save_waits"},
	{name: strikesEachChange, statement: "save", says: "the host strikes change-3, which has no answer", script: "an end waits while its topic is taken off"},
	{name: addsBackARemoval, statement: "told", says: "as taken on, want map[", script: "a lower list names a removal", call: "save 3", fault: "save_waits"},
	{name: holdsTheEndForTheHost, statement: "end for good", says: "the end of the list does not go out", script: "the session ends while the host is asked", call: "whole 1", fault: "save_waits"},
	{name: endsAtTryAgain, statement: "end for good", says: "the presence ends while the sign-in has no answer", script: "the session ends with two tries out", call: "list 2", fault: "answer_unavailable"},
	{name: roundsTheFormat, statement: "refusal", says: "Format:9007199254740991}, want", script: "formats that no refusal can carry"},
	{name: hurriesOnANewConnection, statement: "waits", says: "before its time", script: "a wait of a month"},
	{name: goesOnAfterTheEnd, statement: "end for good", says: "goes out after the end of the session", script: "the session ends while a heartbeat is out"},
	{name: goesOnAfterTheGoodbye, statement: "stop", says: "goes out after the end of the presence", script: "the program stops"},
	{name: waitsForTheWholeBound, statement: "stop", says: "nothing is left to wait for", script: "the program stops"},
	{name: waitsForASignInForGood, statement: "end for good", says: "does not go out within the bound", script: "the session ends while a new sign-in is out", call: "list 2", fault: "answer_lost"},
	{name: namesAnInventedList, statement: "end for good", says: "no answer of this program has named one", script: "the session ends before any list is named"},
	{name: pausesBetweenTheEnds, statement: "end for good", says: "the end of the list has no answer, and does not go out again", script: "the session has five seconds to end", call: "list 4", fault: "answer_lost"},
	{name: waitsForTheNamedTimeAtTheEnd, statement: "end for good", says: "the end of the list has no answer, and does not go out again", script: "the session has five seconds to end", call: "list 4", fault: "answer_unavailable"},
	{name: endsThePresenceOnce, statement: "end for good", says: "the end of the presence has no answer, and does not go out again", script: "the session has five seconds to end", call: "heartbeat 2", fault: "request_lost"},
	{name: repeatsTheGoodbyeAtOnce, statement: "end for good", says: "the end of the presence goes out again", script: "the session has five seconds to end", call: "heartbeat 2", fault: "request_lost"},
	{name: endsThePresenceAfterTheList, statement: "end for good", says: "the presence does not end, and nothing holds it any more", script: "the session has five seconds to end", call: "list 4", fault: "answer_slow"},
	{name: letsADyingFollowExplain, statement: "told", says: "as taken on, want map[notifications.dispatch.issue.ACME.ACME-1.>:changed_elsewhere]", script: "a marked follow waits for the word on its removal"},
	{name: letsAnAnsweredChangeExplain, statement: "told", says: "as taken on, want map[notifications.dispatch.issue.ACME.ACME-3.>:changed_elsewhere]", script: "an answered change waits for its save"},
	{name: makesNoFollowBesideADyingOne, statement: "save", says: "changes of the library for [], want [later]", script: "a topic has to wait while the word on it waits too"},
	{name: answersAHigherPlace, statement: "place", says: "says nothing new, and the service has answered the place", script: "another program confirms", call: "receipt 3", fault: "request_lost"},
	{name: inventsAPlace, statement: "place", says: "names a place, and the library knows none", script: "the first copy of all stays open"},
	{name: asksTheHostAlthoughItRemembers, statement: "whole list", says: "the list of the base is remembered", script: "no list is left"},
	{name: keepsItsPlaceOverAConnection, statement: "place", says: "passes m2, which is neither handled nor refused", script: "a hidden copy cannot be judged when it comes to light"},
	{name: countsWhatIsGone, statement: "standstill", says: "the mail stands still, and it has moved", script: "a refusal finds the copy gone", call: "give 2", fault: "host_not_now"},
	{name: forgetsTheTimeOfTheList, statement: "waits", says: "before its time", script: "the list has a time and the read finds none"},
	{name: holdsThePresenceWithoutAList, statement: "end for good", says: "the presence does not end, and nothing holds it any more", script: "the session ends before any list is named"},
	{name: endsThePresenceAtTheLastMoment, statement: "stop", says: "the presence does not end within the bound", script: "the program has one second to stop"},
	{name: beatsAfterTheEnd, statement: "end for good", says: "goes out after the end of the session", script: "the session ends before any list is named"},
	{name: givesAfterStop, statement: "stop", says: "after its word to stop", script: "the program stops with a full row", call: "give 1", fault: "host_ends"},
	{name: countsTheNewestEndAlone, statement: "stop", says: "the presence ends again, and the service has answered that it ended", script: "the service is slow when a program stops"},
	{name: repeatsTheEndAtOnce, statement: "end for good", says: "goes out again 150ms before its time", script: "the session ends for good", call: "list 4", fault: "request_lost"},
	{name: keepsHandledToItself, statement: "handled", says: "which is handled", script: "answers out of order"},
	{name: refusesTheOldNumber, statement: "refusal", says: "refuses a copy that nobody has to refuse", script: "the mailbox comes back while a refusal has no answer", call: "give 2", fault: "host_waits"},
	{name: repeatsTheGoodbye, statement: "stop", says: "has answered that it ended", script: "the program stops"},
	{name: savesARemovedTopic, statement: "save", says: "with [T1 T3], and it has [T3]", script: "an older list comes after the word on a removal", call: "list 3", fault: "answer_slow"},
	{name: leavesItsOwnTopicOut, statement: "save", says: "with [], and it has [T1]", script: "a whole list adds a removed topic under another log", call: "save 1", fault: "save_waits"},
	{name: remembersWhatIsGone, statement: "told", says: "as taken on, want map[notifications.dispatch.issue.ACME.ACME-1.>:changed_elsewhere]", script: "the follows are gone, and another program has a list after all"},
	{name: readsBesideAnOpenList, statement: "sign-in", says: "goes out, and the sign-in is not stored", script: "a list is open when another log is named"},
	{name: strikesAnEndWithTheWholeList, statement: "save", says: "strikes change-3, which has no answer", script: "words wait while the whole list goes"},
	{name: followsAgainWhatTheWholeListHad, statement: "wish", says: "changes T2, and no word of the host waits for that", script: "words wait while the whole list goes"},
	{name: forgetsTheOtherLog, statement: "sign-in", says: "goes out, and the sign-in is not stored", script: "the log is lost behind an open list", call: "list 3", fault: "answer_slow"},
	{name: losesWhatAnOpenListCarried, statement: "wish", says: "no call carries change-2 of T2", script: "the log is lost behind an open list", call: "list 3", fault: "request_lost"},
	{name: forgetsTheListItAskedOn, statement: "sign-in", says: "has a base false, and the host has saved one true", script: "a list is open when another log is named"},
	{name: comparesWithASavedListAlone, statement: "told", says: "as taken on, want map[notifications.dispatch.issue.ACME.ACME-1.>:changed_elsewhere]", script: "the follows are gone, and nothing was saved before"},
	{name: dropsPagesForASignIn, statement: "read", says: "while the host has not got gap", script: "a call hears first of another log", call: "list 2", fault: "connection_breaks"},
	{name: neverTellsOfAStandstill, statement: "standstill", says: "the host does not hear that the mail stands still:", script: "the service is away"},
	{name: countsOnEachConnection, statement: "standstill", says: "the host does not hear that the mail stands still:", script: "the service is away"},
	{name: listsAfterTheEnd, statement: "end for good", says: "goes out after the host ended the session", script: "the session ends for good"},
}
