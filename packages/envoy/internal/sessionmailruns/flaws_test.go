package sessionmailruns_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	runs "github.com/sjawhar/envoy/internal/sessionmailruns"
)

const (
	takesAllBelowForHandled                = "takes all below its number for handled"
	givesEachLiveCopy                      = "gives each live copy as it comes"
	forgetsOpenCalls                       = "forgets its open calls at a new mailbox"
	knowsByNumber                          = "knows what is handled by its number"
	givesTheOldPage                        = "gives the rest of the old page on a new connection"
	neverStatesNewRights                   = "never states its new rights"
	looksAtBeforeAlone                     = "looks at the number before alone"
	readsForEachLiveCopy                   = "reads for each live copy"
	refusesTheWholePage                    = "takes a page with one bad copy for unreadable"
	opensUnknownKinds                      = "opens a kind that it does not know"
	givesForeignOrders                     = "gives an order for another session to its host"
	givesAgainAtOnce                       = "gives again one second after not now"
	givesAgainFromMemory                   = "gives again from memory on a new connection"
	neverGivesAgain                        = "never gives again after not now"
	waitsForTheHeartbeat                   = "reads only after the next heartbeat"
	readsAtEachHeartbeat                   = "reads at each heartbeat"
	readsWithoutReach                      = "reads without reach"
	forgetsDroppedNumbers                  = "forgets the number of what a reset dropped"
	asksFromItsOldNumber                   = "asks from its old number after not now"
	takesBothAnswers                       = "takes both answers to one request"
	namesTheHighestHandled                 = "names the highest place that is handled"
	waitsForTheNextCopy                    = "keeps the receipt until the next copy"
	namesTheRefused                        = "names a refused copy as handled"
	namesThePlaceAsHandled                 = "names the place as handled"
	receiptAtOnce                          = "sends a receipt before the first page"
	refusesBeforeTheSave                   = "refuses before the host has saved it"
	passesUnreadable                       = "passes an unreadable copy without a refusal"
	passesOpenRefusals                     = "passes a refusal that has no answer"
	waitsForRefused                        = "takes not_here for no answer"
	confirmsOnDelivery                     = "confirms a gap on delivery"
	readsForNumbersAlone                   = "reads for a higher number alone"
	omitsThePlace                          = "omits the place beside a gap"
	readsBeforeTheSignIn                   = "reads before the sign-in"
	changesWithTheSignIn                   = "sends its changes with the sign-in"
	stopsAtChanged                         = "takes changed for the end of the sign-in"
	neverSaysAnswered                      = "never says that a wish has its answer"
	endsNewerWishes                        = "ends a newer wish with an older answer"
	sendsTheWholeListAtStart               = "sends the whole list at each start"
	sendsBeforeTheMark                     = "sends the whole list before the mark is saved"
	savesNoNumber                          = "saves the list with another number than its own"
	neverSavesAgain                        = "never repeats a failed save"
	tellsAtEachHeartbeat                   = "tells a topic that was taken off at each heartbeat"
	silentAboutTakenOff                    = "is silent about a topic that was taken off"
	neverAddsBack                          = "never adds a topic back"
	signsInBeforeTheNotice                 = "signs in before the notice is saved"
	neverEndsTheMark                       = "never ends the mark"
	endsTheMarkWithAPage                   = "ends the mark with the page"
	endsTheMarkOverADroppedGap             = "ends the mark over a gap that it has dropped"
	tellsAMoveOfAFollowedTopic             = "tells of a moved topic that the host follows already"
	countsTheFirstNumberOfAMailbox         = "names the number of the first live copy of another mailbox as reach"
	omitsThePlaceOfAnEmptyPage             = "names no place in a receipt for a gap where the first page was empty"
	namesAMoveAsSavedForEver               = "names a topic of a move in saved, also after the service has taken it off"
	refusesUnderADroppedNumber             = "refuses a message under the number that a dropped live copy has shown"
	goesByTheNumberOfARemoval              = "holds an answer for older than a removal by its number, although it asked after it"
	beginsAnewWithEachPage                 = "begins the pauses after other_mailbox anew with each page"
	waitsWithAFirstRead                    = "waits with the first read of a connection for the pause after other_mailbox"
	namesTheMailboxInAFirstRead            = "names the mailbox in the first read of a connection, though the pause after other_mailbox runs"
	readsForAGapThatComesTwice             = "takes the entry of a gap that comes twice for a message that nobody has read"
	givesUpTheReadBeforeARecovery          = "gives up the read that is out when the sign-in of a recovery is stored"
	takesAPageBelowReachForTheLast         = "takes a page that ends below reach for a whole one"
	dropsAPageBelowReach                   = "drops a page that ends below reach"
	takesAPageOfAnotherMailbox             = "takes a page with another mailbox than its read named"
	goesByAnOtherMailboxThatIsNone         = "goes by an answer other_mailbox that contradicts its call"
	waitsOverAConnectionAfterNoList        = "waits on a new connection for the pause that no_list began on the one before"
	dropsAnAbsenceItHadNoted               = "drops the word on a topic's absence that it had noted once before"
	savesAnOldCompletion                   = "saves again that an older list ask is over"
	silentOnARestoration                   = "never tells the host which topics it added back"
	letsAnOldEndExplain                    = "lets an end explain a loss after a newer list has come"
	silentWhileItsListIsSaved              = "says nothing of a topic whose list is still being saved"
	statesItsRightsInALoop                 = "states its rights at once after each changed while a change waits"
	neverMovesInANewMailbox                = "never says that the mail of a new mailbox moves"
	holdsAFollowForASilentWord             = "holds a follow back for a word that it never tells"
	waitsWithItsRights                     = "waits half a minute with its rights over other rights"
	hurriesAfterTheSignIn                  = "sends a change at once after the sign-in of a repeated no_list"
	inventsAWordAtTheEnd                   = "says that a call was malformed as it stops"
	tellsAStandstillEarly                  = "tells a standstill six seconds early"
	neverTellsOfUnreadMail                 = "never tells of mail that it knows and that no read brings"
	keepsItsRowOverAConnection             = "goes on with a long pause on a new connection"
	refusesUnderAnyNumber                  = "refuses a message under the highest number that it ever had"
	passesACopyUnderAGap                   = "passes a copy that it was shown, since a gap lies over it"
	holdsReceiptsForARecovery              = "holds its receipts until the page after a recovery"
	waitsForASlotAtAnotherMailbox          = "waits for a slot with the read that another mailbox asks for"
	forgetsTheSecondWord                   = "forgets a word for another mailbox that comes while a read is out"
	keepsLiveCopiesOverNewRights           = "keeps live copies from before a list, and gives them under other rights"
	holdsWhatWaitsAtASignIn                = "holds what waits at a sign-in for another log, and reads nothing"
	dropsWhatWaitsAtASignIn                = "drops what waits at a sign-in for another log, and reads nothing again"
	strikesTheNewestAlone                  = "strikes the newest wish of a topic alone"
	dropsAPassedRefusal                    = "drops a refusal once a page has gone over its number"
	takesEndedForAnAnswer                  = "takes ended for an answer to a list that ends nothing"
	hurriesForEachGap                      = "confirms a gap at once in a pause, also one that it has confirmed before"
	confirmsWithoutAPause                  = "confirms a removal at once each time it is named again"
	saysNothingIsMissingBesideADroppedCopy = "says that nothing is missing while a dropped copy waits for its page"
	letsANamelessCopyHoldNothing           = "lets a late copy without a readable id hold nothing"
	refusesAModeFromAPage                  = "refuses a message in a mode that the host does not take, though a page brought it"
	takesAnyMailboxForProgress             = "reads on at once after a page that says more and moves only another session's mailbox"
	hurriesAfterEachNoList                 = "sends a change again as soon as the whole list is stored, whenever it has heard no_list"
	passesOverANumberBelowThePlace         = "passes over a word on a number at or below the answered place"
	neverAsksAgainAfterOther               = "never names a mailbox again after other_mailbox"
	repeatsAReceiptAfterOther              = "sends a receipt again as soon as a page names its mailbox once more after other_mailbox"
	repeatsARefusalAfterOther              = "sends a refusal again as soon as a page names its mailbox once more after other_mailbox"
	repeatsAReadAfterOther                 = "sends a read again as soon as a page names its mailbox once more after other_mailbox"
	keepsAWaitOfAnotherMailbox             = "keeps the wait of a page although a heartbeat has named another mailbox"
	followsBesideTheEnd                    = "follows a topic in the moment in which the host ends the session"
	tellsNoBlockedMail                     = "says nothing while no page can come"
	hearsAnAbandonedList                   = "goes by the answer to a list whose place a sign-in has taken"
	takesTheAnsweredPlaceAlong             = "takes the answered place of one mailbox into the next"
	forgetsAnAnsweredRefusal               = "forgets an answered refusal once the message has another number"
	repeatsAtOnce                          = "cuts a named wait short"
	waitsFiveMinutes                       = "waits five minutes after no answer"
	waitsAMonth                            = "waits as long as the service says"
	namesBufferedCopies                    = "names a buffered copy in the heartbeat"
	takesALateHeartbeat                    = "takes a heartbeat from before the last list"
	givesAfterStop                         = "starts a copy after the word to stop"
	waitsPastTheBound                      = "waits for a call past the bound"
	dropsABadMailPart                      = "takes a heartbeat with a bad mail part for no answer"
	changesUnderOtherRights                = "states its rights again at once each time"
	silentAboutMissing                     = "is silent about a project whose mail may be missing"
	repeatsRequestIDs                      = "sends each request under the same id"
	sendsReceiptsSideBySide                = "sends a receipt while another one is open"
	givesTheNewestFirst                    = "gives the newest of a page first"
	keepsAListToItself                     = "takes in the list of another program, and never saves it"
	repeatsMalformedCalls                  = "repeats a malformed call at once"
	changesOverOtherRights                 = "changes a list with other rights"
	goesOnBeforeTheNames                   = "goes on before the host has named its topics"
	asksTooSoon                            = "asks too soon for a topic that has to wait"
	sendsAWholeListUnnamed                 = "sends a whole list that the host has not named"
	emptiesTooSoon                         = "sends the empty list before the save"
	asksTheHostTwice                       = "asks the host twice for its topics"
	asksBeforeTheMark                      = "asks the host before the mark is saved"
	savesAgainAtOnce                       = "saves again one second after a failure"
	neverAsksTheHost                       = "never asks the host for its topics"
	keepsASavedWord                        = "never says which words the host has saved"
	neverRestates                          = "never states its rights over other rights"
	waitsWhereNoListIs                     = "waits out its ten minutes where no list is in force"
	hurriesWhereNoListIs                   = "ends the pause after a change where no list is in force"
	neverReconciles                        = "never asks for the list of another program"
	readsAfterStop                         = "reads on after the word to stop"
	readsAhead                             = "reads while a page waits for the host"
	readsWithAFullRow                      = "reads for each live copy behind a full row"
	readsBeforeTheWait                     = "reads before the wait of a page is over"
	refusesAtOnce                          = "refuses before the first page"
	givesTooMany                           = "gives more than sixteen"
	beatsAfterTheEnd                       = "sends a heartbeat after the end"
	waitsInTheRepair                       = "holds a new place back for an old one"
	repairsInANamedWait                    = "repairs a place while a wait that the service named runs"
	settlesARefusalOnce                    = "takes one answered refusal for each number of the message"
	keepsItsListWhenRightsComeBack         = "keeps its list when its rights come back before a connection stands"
	learnsALogByMailAlone                  = "learns the name of a new log from mail alone, and not from the list"
	countsATryAsFailedTwice                = "counts an unreadable answer to a try that it had given up"
	tellsAGapAgain                         = "gives the host a gap again once its receipt is answered"
	passesOverAGapThatComesBack            = "passes over a gap that comes back after its receipt"
	endsBesideTheReceipts                  = "ends the session beside a receipt and a refusal that have no answer"
	holdsReceiptsWithoutAList              = "holds a receipt while no list stands"
	holdsRefusalsWithoutAList              = "holds a refusal while no list stands"
	holdsTheEndForAReceipt                 = "holds the end for a receipt that can go no more"
	keepsAnAnsweredPlace                   = "keeps an answered place although a page from the start shows a lower one"
	endsAWaitAtTheFirstMailbox             = "ends a wait once it hears of its mailbox"
	waitsForANotNowAfterARecovery          = "waits for a not now before it reads after a recovery"
	waitsForAFullRowAfterARecovery         = "waits for a free slot before it reads after a recovery"
	leavesOutWhatWaits                     = "leaves a topic out of a whole list while the service cannot judge it"
	comparesWithTheSavedListAlone          = "compares a new list with the saved one, and forgets what waits to be saved"
	waitsTenMinutesForAnotherLog           = "keeps the ten minutes of other rights when another log is named"
	dropsRemovalsUnderANewLog              = "takes no removal from a heartbeat that names another log than the first one"
	waitsForARefusalOfAnOldMailbox         = "counts a refusal that went away with its mailbox as one that waits"
	takesTheFirstPageOfARead               = "takes the first page of any try of a read"
	takesEachPageOfARead                   = "takes each page of a read by what it brings"
	hearsLateAnswers                       = "takes the answer to a call after its five seconds"
	confirmsWhatIsNotSaved                 = "counts a late heartbeat for a list that the host has not saved"
	holdsTheEndForLater                    = "holds the end of a topic that has to wait"
	sendsANewerFollowAtOnce                = "sends a newer follow of a topic that has to wait"
	takesAFollowForAnExcuse                = "passes over a loss because a follow of the topic waits"
	waitsAfterARecovery                    = "lets the pause of the mail hold the read after a recovery"
	addsBackWhatNobodyKnows                = "adds a topic back although the host does not know its topics"
	givesAgainFromTheMailboxBefore         = "does not read again after a not now to a copy of the mailbox before"
	comesAgainBesideALaterOne              = "gives what was put off again while the host has a later one"
	waitsForThePage                        = "waits for a page that names another mailbox"
	hearsNoTryThatItGaveUp                 = "lets the sign-in wait for the newest try of a list"
	readsNoFurtherAtTheEnd                 = "reads no further page for a refusal while the session ends"
	endsBeforeAPageForARefusal             = "ends beside a refusal while no page of the connection has come"
	waitsWithItsPresenceForTheMail         = "holds its regular heartbeat back while only the mail has to wait"
	hearsOlderTriesOnTheMailbox            = "takes from the answer to an older try which mailbox there is"
	waitsForTheRegularBeat                 = "waits for the regular heartbeat after a malformed call, also on a new connection"
	pausesAnewAfterMalformed               = "begins its pauses anew after a malformed call"
	returnsByAPage                         = "goes back to a mailbox that it has left only by a page"
	goesBackAtALiveCopy                    = "goes back to a mailbox that it left at the word of a live copy"
	dropsAPageWhole                        = "takes no number from a page that it drops"
	looksForWhatIsGoneInOnePage            = "takes what is put off for gone only where one page passes it"
	keepsAFollowThatEnded                  = "keeps a follow of a topic that was taken off"
	takesARemovalAskedFor                  = "takes a removal while it asks for the topic"
	endsBesideTheSignIn                    = "ends the list beside its open sign-in"
	comparesNumbersAlone                   = "compares the number of a list under another log"
	waitsForTheOtherLog                    = "waits for a heartbeat after changed names another log"
	takesTheFirstListEarly                 = "takes its first list from changed"
	putOffEndsTheWait                      = "takes a copy that is put off for the first page"
	takesTheNumberBack                     = "takes the end of an older page for its number"
	readsForADouble                        = "reads for a double on the connection before"
	takesOldAnswers                        = "takes an answer of a connection that is gone"
	keepsItsPauses                         = "begins a second outage with the last pause of the first"
	ignoresWhatNoListLacks                 = "ignores which projects no_list names"
	takesHeartbeatsForProgress             = "takes a heartbeat for progress of the mail"
	losesTheStart                          = "loses its start at a list with other rights"
	readsBeforeThePresence                 = "reads before the presence of a new connection"
	namesTheOlderLog                       = "names a copy of the older log as handled last"
	silentAboutABadHeartbeat               = "is silent about a malformed heartbeat"
	neverNamesHandled                      = "never names what is handled above the place"
	endsTheListOnce                        = "ends its list once and never again"
	ignoresOthers                          = "ignores that more is missing than named projects"
	asksForTheListAtOnce                   = "asks for the list at once when mail has none"
	neverEndsItsList                       = "never ends its list"
	passesExpiredCalls                     = "passes open calls whose copies are gone"
	endsAtOnce                             = "ends its presence before the open calls"
	keepsTheOpenStart                      = "keeps to itself that a gap has an open start"
	takesAnOlderAnswer                     = "tells a removal again after an older answer"
	takesUnknownForNothingOff              = "tells a removal again after a heartbeat without a word on the mail"
	neverForgetsARemoval                   = "is silent about the second removal of a topic"
	comparesWithTheOldList                 = "compares with the list from before the word on a removal"
	followsBeforeTheNotice                 = "follows a removed topic before the host has saved the notice"
	strikesEachChange                      = "strikes each change of a topic that was taken off"
	addsBackARemoval                       = "adds back a topic that the answer names as taken off"
	holdsTheEndForTheHost                  = "holds the end of its list for a question to the host"
	endsAtTryAgain                         = "ends its list at try again, although an older try is out"
	roundsTheFormat                        = "rounds a format that no refusal can carry"
	hurriesOnANewConnection                = "cuts a named wait short on a new connection"
	goesOnAfterTheEnd                      = "goes on after the end of the session"
	goesOnAfterTheGoodbye                  = "goes on after the end of its presence"
	waitsForTheWholeBound                  = "waits for the whole bound with nothing left to wait for"
	waitsForASignInForGood                 = "waits for a sign-in past the bound"
	namesAnInventedList                    = "names a list that no answer has named"
	pausesBetweenTheEnds                   = "sends the end of its list again only after the pause of a call"
	waitsForTheNamedTimeAtTheEnd           = "keeps to the time that the service named for the end of its list"
	endsThePresenceOnce                    = "ends its presence once and never again"
	repeatsTheGoodbyeAtOnce                = "repeats the end of its presence at once"
	forgetsTheNumberOfANewLog              = "asks for no list whose number a heartbeat names under a new log"
	givesItAgainUnderTwoNumbers            = "gives an open message again that stands under two numbers"
	namesNothingBeforeAHiddenCopy          = "names no place while a copy is open that its own place had passed"
	takesAnyStoredForTheSignIn             = "takes the answer to a change for the answer to its sign-in"
	asksForTheNumberAfterTheSignIn         = "asks once more for the number after the sign-in has brought it"
	tellsARefusalOnce                      = "tells only the first refusal of a topic"
	silentBelowTheAnsweredPlace            = "sends no receipt below the place that the service has answered"
	bringsBackWhatIsOff                    = "makes a follow of a topic whose removal still waits to be told"
	keepsALossItsRightsDoNotName           = "keeps a loss open whose project its own rights do not name"
	countsAReceiptForAllMail               = "counts an answered receipt as progress of the reads"
	tellsOfAPlaceThatStaysLower            = "tells a standstill because the answered place stays lower"
	endsThePresenceAfterTheList            = "ends its presence only after the answer to the end of its list"
	letsADyingFollowExplain                = "lets a follow explain a difference although a waiting notice ends it"
	letsAnAnsweredChangeExplain            = "lets an answered change explain a difference until its answer is saved"
	makesNoFollowBesideADyingOne           = "makes no follow of its own beside one that a waiting notice ends"
	answersAHigherPlace                    = "sends a receipt because of a higher place"
	inventsAPlace                          = "invents a place before its first copy is handled"
	asksTheHostAlthoughItRemembers         = "asks the host although it remembers the list"
	keepsItsPlaceOverAConnection           = "keeps its own place over a new connection"
	countsWhatIsGone                       = "counts a put-off copy that is gone as a standstill"
	forgetsTheTimeOfTheList                = "forgets the time that the service named for its list when a read finds none"
	signsInBeforeItSaves                   = "signs in for the other log before it saves the list"
	holdsThePresenceWithoutAList           = "holds the end of the presence although no list can be named"
	endsThePresenceAtTheLastMoment         = "ends its presence when the bound is over"
	countsTheNewestEndAlone                = "counts only the answer to the newest try of an end"
	repeatsTheEndAtOnce                    = "repeats the end of its list at once"
	keepsHandledToItself                   = "sends no receipt for what is handled above the place"
	refusesTheOldNumber                    = "refuses under the number of the mailbox before"
	repeatsTheGoodbye                      = "ends its presence again after the answer"
	savesARemovedTopic                     = "saves an older list with a topic that it told as taken off"
	remembersWhatIsGone                    = "compares with the list from before its follows were gone"
	strikesAnEndWithTheWholeList           = "takes the stored of a whole list for the answer to an end"
	repeatsAFollowOfTheRememberedList      = "sends a follow once more that the stored of the remembered whole list has settled"
	tellsAMoveTwice                        = "tells of a moved topic with each answer"
	forgetsTheOtherLog                     = "lets the open list end and never signs in for the other log"
	losesWhatAnOpenListCarried             = "gives an open list up with the changes in it"
	givesUpTheOpenList                     = "gives an open list up for the sign-in"
	forgetsTheListItAskedOn                = "asks the host although the list was asked on a known base"
	comparesWithASavedListAlone            = "compares only where the host has a saved list"
	dropsPagesForASignIn                   = "drops a page for a sign-in that no_list did not ask for"
	neverTellsOfAStandstill                = "never tells of a standstill"
	countsOnEachConnection                 = "counts a standstill anew on each connection"
	listsAfterTheEnd                       = "sends a list after the end of the session"
	strikesWhatAWholeListLeavesOut         = "takes the stored of a whole list for the answer to every follow"
	takesAShortWaitAsNamed                 = "asks again for a topic after ten milliseconds"
	forgetsTheWaitOfANewerFollow           = "sends a newer follow of a topic that has to wait at once"
	tellsWhatTheServiceLeavesOut           = "tells of a followed topic that the service has left out"
	forgetsAtTheFirstNumber                = "forgets a handled message once the place has passed its first number"
	usesUpTheWordWithADroppedPage          = "takes the word on the last handled message from a page that it drops"
	readsOnWhereNothingMoves               = "reads on at once after a page that says more and has nothing"
	waitsForASlotAfterAFailedRead          = "sends no second read for another mailbox while the row is full"
	countsNothingOfTheMailboxBefore        = "leaves a message of the mailbox before out of at_host"
	countsOpenCopiesAlone                  = "leaves a handled message of the mailbox before out of at_host"
	asksAgainAboutARefusedCopy             = "gives a refused message to the host again under its second number"
	takesAnEndForAnExcuse                  = "passes over a topic of another program because an end of it waits"
	silentWhereTheHostKnowsNothing         = "keeps to itself what is gone if the host does not know its topics"
	goesByTheNewestWish                    = "goes by the newest wish of a topic alone where a list differs"
	forgetsWhatItHasHeardOf                = "forgets a message that only a dropped page or a dropped live copy has shown"
	settlesAWordByAnEarlierPage            = "takes a page for the answer to a word that came after its read had gone out"
	readsForGoodForAnotherMailbox          = "reads again and again for a number of a mailbox that was not the present one"
	passesACallOfTheMailboxBefore          = "names a place above a message that the host has from an earlier stay in this mailbox"
	takesTheAnswerThatCameLast             = "takes a receipt's answer for the place although a page has shown a lower one since it went out"
	goesByAnOldWish                        = "lets an older wish explain a difference although the call that carried it has done nothing"
	givesARefusedMessageAgain              = "forgets a message that the host has refused for good once its number is passed"
	forgetsBeforeTheNextPage               = "forgets a handled message once its receipt is answered, although the reading begins anew"
	countsWhatItHasRefusedItself           = "counts in at_host a message that the host never got"
	forgetsAReadThatWaits                  = "takes a gap for a new one that the page of an owed read has brought"
	forgetsARemovalAtALateEnd              = "forgets a removal once the answer to an older end of the topic comes"
	owesASignInAfterTheEnd                 = "lets a heartbeat after the host's end stop the wait for a receipt"
	hurriesAfterEachChanged                = "sends its list again at once after each changed"
	startsAnewAfterTheWholeList            = "begins the pauses after changed anew once a whole list without its change is stored"
	forgetsAPutOffGap                      = "forgets a gap that was put off once the host puts off a message of an older connection"
	repeatsAReceiptAfterTheEnd             = "repeats a receipt after the end of the list has gone out"
	endsThePresenceBeforeItsReceipts       = "ends the presence of a session that the host ends beside a receipt that has no answer"
	forgetsASignInForAnotherAnswer         = "forgets that a sign-in is out once another try has its answer"
	forgetsTheWaitOfAnotherTry             = "forgets the wait that the service named for another try of an answered call"
	waitsForTheLongerOfTwo                 = "waits for the longer of two waits that the service named for a topic"
	takesNeverForASavedGap                 = "takes never for the word that a gap is saved"
	refusesAfterNever                      = "refuses an unreadable copy after never"
	givesItsEndsUp                         = "gives both ends up after five seconds"
	tellsOfALongCall                       = "tells the host that the mail stands still while its own call is open"
	givesAGapFirst                         = "gives a gap before what is put off"
	knowsWhatThePageNamed                  = "names no message as handled that a page has named"
	countsRegularOverConnections           = "waits after bad_request for the regular heartbeat over a new connection"
	namesNoReachedNumberAgain              = "names no number as reach again that it had reached before it reads anew"
	goesByAnEndFromBeforeItsStart          = "lets an older end explain a loss only where it was saved before the start"
	beatsOnOverConnections                 = "goes on with the count of its regular heartbeats over a new connection"
	endsAgainAfterAnUnheardBeat            = "ends its presence once more where a heartbeat before the end had no answer that it could read"
	givesAGapAtOnce                        = "gives a gap before the messages of older pages"
	keepsTheWaitOfAnOlderTry               = "keeps the wait that a late answer to an older try of a read names"
	waitsForTheNewerTry                    = "waits for the newer try of a read that has its page before it reads on"
	pausesAfterAnUnreadablePage            = "keeps the pause after a page that it cannot read, also after a recovery"
	readsAnewAtATakenNumber                = "reads anew at a number that another message had, and names the answered place alone until the page has come"
	growsWithEachLowerPlace                = "lets the pause of a place grow with each answer that shows it lower"
	namesANewerOneInTheRepair              = "names a newer handled message at once in the pause of a place"
	waitsForAPageWithItsPlace              = "sends no receipt on a connection before a page has named its place"
	takesOlderOnesForNamed                 = "names no message as handled that is older than one that a page has named"
	hurriesWithItsLastReceipt              = "sends its last receipt before the pause is over as its presence ends"
	countsChangedAlone                     = "counts the answers changed alone for the pauses of a list that only states its rights"
	tellsOfALossItHasAskedFor              = "tells the host of a loss that the host's own end explains"
	givesAPageBeforeItsGap                 = "gives the messages of a page before its gap"
	readsNoMoreAfterALateWait              = "reads no more once a late answer to an older try of a read has named a wait"
	waitsForGoodForTheNewerTry             = "waits for good for the newer try of a read that has its page"
	knowsNoPlaceAfterReadingAnew           = "names the answered place alone also after the page of a reading that has begun anew"
	leavesAPlaceThatStaysLower             = "repeats no place that two answers have shown lower"
	repeatsWhatItHasNamed                  = "repeats a place at once with a handled message that it has named before"
	sendsNoneAfterANamelessPage            = "sends no receipt on a connection whose first page has named no place"
	bringsNoPresenceWhileTheMailWaits      = "brings no presence on a new connection while only the mail has to wait"
	holdsItsConnectionWhileTheMailWaits    = "leaves a new connection silent while only the mail has to wait"
	holdsLaterReadsForALateWait            = "holds later reads for a late wait although a read has gone out since"
	pausesAfterALateOtherMailbox           = "counts a late other_mailbox for the pause of the next receipt"
	countsNoNumberFromBeforeTheWord        = "goes back only by a page, and counts no number from before the word on that mailbox"
	takesTheOrdinaryWay                    = "is the right client"
	waitsForTheHeartbeatAfterNext          = "repeats a malformed call only with the second regular heartbeat"
	repeatsASignInWithinItsWait            = "repeats its sign-in before the wait is over that an older try of it has heard"
	repeatsAListWithinItsWait              = "repeats an open list before its named wait is over because a sign-in is owed"
	cutsAHeardWaitShort                    = "cuts a wait short that it had heard before a sign-in was owed"
	givesAListFiveSeconds                  = "sends a list again after five seconds, while the service may still be at work on it"
	leavesOutTheNewestWait                 = "signs in at once when an older try of the list hears of a wait, and leaves out the one that the newest try has heard"
	savesWaitingListsTogether              = "saves all lists together that wait for a save"
	tellsALossThatIsOver                   = "tells a topic as taken off that the last list of a save has again"
	passesOverALossBehindAnOwnEnd          = "passes over the loss in a later list of a save where an own end explains the first one"
	forgetsWhatItHeardMeanwhile            = "forgets the number that it has heard of while the read for another mailbox was out"
	readsAfterTheListOfItsChange           = "reads on a new connection only after the list that carries its change"
	hurriesAgainAndAgain                   = "sends each last receipt before the pause is over as its presence ends"
	givesTheLastGapFirst                   = "gives the gaps of a page in the opposite order"
	takesEachForNamed                      = "names no message as handled once a page has named one"
	hurriesFromTheWordToStop               = "sends a receipt again at once from the word to stop on"
	hurriesOverOtherRights                 = "states its rights again at once after changed"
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
			as := *all
			as.Form = (&sample{flaw: f.name}).form()
			out := runs.Play(t, &as, run, 20*time.Second, newSample(f.name, f.bend))
			if len(out.Log) < 500 {
				again := runs.Play(t, &as, run, 20*time.Second, newSample(f.name, f.bend))
				if one, two := verdict(out), verdict(again); !slices.Equal(one, two) {
					t.Errorf("%s has two verdicts: %q and %q", run, one, two)
				}
			}
			if !slices.ContainsFunc(out.Broken, func(broken string) bool {
				return strings.HasPrefix(broken, f.statement+": ") && strings.Contains(broken, f.says)
			}) {
				t.Errorf("%s does not find it by %q, %q, only by %q", run, f.statement, f.says, out.Broken)
			}
		})
	}
}

func verdict(out runs.Outcome) []string {
	return slices.Compact(slices.Sorted(slices.Values(out.Broken)))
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
	{name: comesAgainBesideALaterOne, statement: "put off", says: "while it still has", script: "a hidden copy comes to light", call: "give 4", fault: "host_not_given"},
	{name: startsAnewAfterTheWholeList, statement: "waits", says: "before its time", script: "the list is lost a second time", call: "list 5", fault: "answer_lost"},
	{name: forgetsAPutOffGap, statement: "read", says: "while the host has not got gap", script: "a gap comes back while a read is owed", call: "give 3", fault: "host_not_given"},
	{name: neverGivesAgain, statement: "put off", says: "the host does not get", script: "the host is not ready"},
	{name: waitsForTheHeartbeat, statement: "read", says: "no read goes out, though", script: "a live copy is lost"},
	{name: readsAtEachHeartbeat, statement: "read", says: "goes out without a reason", script: "one after the other"},
	{name: readsWithoutReach, statement: "reach", says: ", the highest number that the library has heard of", script: "a live copy is lost"},
	{name: asksFromItsOldNumber, statement: "after", says: "names a number, and the reading begins anew", script: "put off"},
	{name: takesBothAnswers, statement: "first page", says: "goes out before the first page of the connection", script: "one after the other", call: "mail 1", fault: "answer_late"},
	{name: namesTheHighestHandled, statement: "place", says: ", which is neither handled nor refused", script: "one after the other"},
	{name: waitsForTheNextCopy, statement: "place", says: "no receipt names the place", script: "one after the other"},
	{name: namesTheRefused, statement: "handled", says: ", which the host has not handled", script: "what cannot be read"},
	{name: namesThePlaceAsHandled, statement: "handled", says: ", and the newest one is", script: "mail waits at the start"},
	{name: receiptAtOnce, statement: "first page", says: "goes out before the first page", script: "refused for good"},
	{name: refusesBeforeTheSave, statement: "refusal", says: "refuses a copy that nobody has to refuse", script: "what cannot be read"},
	{name: passesUnreadable, statement: "refusal", says: "no refusal goes out for", script: "what cannot be read"},
	{name: passesOpenRefusals, statement: "place", says: ", whose refusal has no answer", script: "what cannot be read"},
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
	{name: tellsAMoveOfAFollowedTopic, statement: "told", says: "ACME-3.>:move] as taken on, want map[]", script: "a topic comes from an earlier session behind a slow save", call: "list 1", fault: "answer_lost"},
	{name: countsTheFirstNumberOfAMailbox, statement: "reach", says: "is above 0", script: "a server is behind in the new mailbox"},
	{name: omitsThePlaceOfAnEmptyPage, statement: "place", says: "names no place, and the library knows it", script: "a gap comes behind an empty first page"},
	{name: namesAMoveAsSavedForEver, statement: "told", says: "says that the host has saved the word on T3", script: "a topic of a move is taken off behind a slow save"},
	{name: refusesTheOldNumber, statement: "refusal", says: "refuses a copy that nobody has to refuse, or not yet", script: "a message of the mailbox before is refused at last"},
	{name: goesByTheNumberOfARemoval, statement: "save", says: "with [], and it has [T3]", script: "a topic comes back in another log after its removal"},
	{name: beginsAnewWithEachPage, statement: "waits", says: "once more", script: "two servers differ, and a receipt names the mailbox"},
	{name: neverAsksAgainAfterOther, statement: "place", says: "no receipt names the place 41", script: "two servers differ, and a receipt names the mailbox"},
	{name: repeatsAReceiptAfterOther, statement: "waits", says: "once more", script: "two servers differ, and a receipt names the mailbox"},
	{name: repeatsARefusalAfterOther, statement: "waits", says: "once more", script: "two servers differ, and a refusal names the mailbox"},
	{name: waitsWithAFirstRead, statement: "read", says: "though a new connection stands", script: "two servers differ, and a new connection comes"},
	{name: namesTheMailboxInAFirstRead, statement: "waits", says: "once more", script: "two servers differ, and a new connection comes"},
	{name: readsForAGapThatComesTwice, statement: "read", says: "goes out without a reason", script: "an entry of fan-out", call: "live 2", fault: "live_twice"},
	{name: waitsOverAConnectionAfterNoList, statement: "sign-in", says: "no list goes out, and mail has said", script: "the mail says that there is no list, and the connection breaks in the pause"},
	{name: dropsAnAbsenceItHadNoted, statement: "told", says: "changed_elsewhere", script: "another program ends a topic twice while a save waits"},
	{name: savesAnOldCompletion, statement: "the mark", says: "the host saves that the list ask is over", script: "each change finds no list", call: "save 5", fault: "save_fails_long"},
	{name: silentOnARestoration, statement: "told", says: "as taken on, want map[", script: "a lower list names a removal"},
	{name: letsAnOldEndExplain, statement: "told", says: "as taken off, want map[", script: "an old end has no answer when another program ends the topic"},
	{name: statesItsRightsInALoop, statement: "waits", says: "before its time", script: "other rights come before each try of a change"},
	{name: neverMovesInANewMailbox, statement: "standstill", says: "the host does not hear that the mail moves again", script: "the mailbox changes under a message that is put off"},
	{name: waitsWithItsRights, statement: "sign-in", says: "the own rights are not stated over a list with other rights", script: "other rights come before each try of a change"},
	{name: hurriesAfterTheSignIn, statement: "waits", says: "before the pause after no_list is over", script: "a second list comes before the whole list of a repeated no_list"},
	{name: countsOnEachConnection, statement: "standstill", says: "the host does not hear that the mail stands still", script: "no connection stands for ten seconds"},
	{name: tellsAStandstillEarly, statement: "standstill", says: "and that is no two minutes ago", script: "the service is away"},
	{name: neverTellsOfUnreadMail, statement: "standstill", says: "is known, and no read brings it", script: "a page never comes as far as a live copy that was dropped"},
	{name: keepsItsRowOverAConnection, statement: "read", says: "no read goes out, though a new connection stands", script: "no connection stands for ten seconds"},
	{name: refusesTheOldNumber, statement: "refusal", says: "under a number that belongs to m3 now", script: "a refused message has the number of another one"},
	{name: refusesUnderAnyNumber, statement: "refusal", says: "under a number that the reading has not reached", script: "a refused message has the number of another one"},
	{name: refusesUnderADroppedNumber, statement: "refusal", says: "under a number that the reading has not reached", script: "a dropped copy shows a refused message under a new number"},
	{name: passesACopyUnderAGap, statement: "place", says: "which is neither handled nor refused", script: "a gap lies over a copy that is put off"},
	{name: holdsWhatWaitsAtASignIn, statement: "given", says: "the sign-in for another log is stored, and neither does the host get", script: "another log is named while a page waits behind a full row"},
	{name: dropsWhatWaitsAtASignIn, statement: "given", says: "which the library has", script: "another log is named while a page waits behind a full row"},
	{name: holdsReceiptsForARecovery, statement: "place", says: "no receipt names the place", script: "the mail has to wait after a recovery"},
	{name: waitsForASlotAtAnotherMailbox, statement: "read", says: "a live copy names another mailbox", script: "the mailbox of before comes back while the row is full"},
	{name: forgetsTheSecondWord, statement: "read", says: "a live copy names another mailbox", script: "a second word for another mailbox comes while a read is out"},
	{name: keepsLiveCopiesOverNewRights, statement: "rights", says: "and the session has", script: "the rights shrink while no list stands"},
	{name: strikesTheNewestAlone, statement: "save", says: "an older word on the same topic", script: "an old end has no answer when another program ends the topic"},
	{name: takesEndedForAnAnswer, statement: "waits", says: "before its time", script: "the service says ended to a list that ends nothing"},
	{name: confirmsWithoutAPause, statement: "waits", says: "goes only for what the host has saved", script: "a removal is named again after it was confirmed"},
	{name: saysNothingIsMissingBesideADroppedCopy, statement: "told", says: "says that nothing was missing at", script: "a heartbeat comes while a dropped copy waits for its page", call: "live 2", fault: "live_late"},
	{name: letsANamelessCopyHoldNothing, statement: "place", says: "of which the library has heard as 42", script: "a late copy without a readable id holds the place", call: "live 2", fault: "live_late"},
	{name: refusesAModeFromAPage, statement: "refusal", says: "refuses a copy that nobody has to refuse", script: "orders and modes come by a page"},
	{name: takesAnyMailboxForProgress, statement: "waits", says: "before its time", script: "a live copy is lost", call: "mail 2", fault: "page_says_more_of_another"},
	{name: hurriesAfterEachNoList, statement: "waits", says: "before the pause after no_list is over", script: "each change finds no list"},
	{name: passesOverANumberBelowThePlace, statement: "live", says: "the host gets m4", script: "the records go back, and a copy below the place comes to light", call: "live 2", fault: "live_late"},
	{name: takesAPageBelowReachForTheLast, statement: "waits", says: "before its time", script: "a live copy is lost", call: "mail 3", fault: "page_below_reach"},
	{name: dropsAPageBelowReach, statement: "given", says: "the host does not get m1", script: "mail waits at the start", call: "mail 1", fault: "page_below_reach"},
	{name: takesAPageOfAnotherMailbox, statement: "live", says: "neither a page nor a live copy has brought", script: "a live copy is lost", call: "mail 2", fault: "page_of_other_mailbox"},
	{name: goesByAnOtherMailboxThatIsNone, statement: "waits", says: "before its time", script: "a live copy is lost", call: "mail 1", fault: "other_mailbox_of_its_own"},
	{name: repeatsAReadAfterOther, statement: "waits", says: "once more", script: "two servers differ, and a read goes on in the mailbox"},
	{name: keepsAWaitOfAnotherMailbox, statement: "read", says: "no read goes out", script: "the mailbox of before comes back during a page's wait"},
	{name: followsBesideTheEnd, statement: "end for good", says: "goes out after the host ended the session", script: "the host ends the session and follows a topic at once"},
	{name: tellsNoBlockedMail, statement: "standstill", says: "the host does not hear that the mail stands still", script: "the list of new rights waits for minutes"},
	{name: hearsAnAbandonedList, statement: "told", says: "list_too_large }], want []", script: "a call is too large beside a newer sign-in"},
	{name: takesTheAnsweredPlaceAlong, statement: "reach", says: "is above", script: "the mailbox of before comes back, and a receipt is lost"},
	{name: forgetsAnAnsweredRefusal, statement: "place", says: "names an older place", script: "a refused message has a second number behind an open one", call: "refuse 2", fault: "request_lost"},
	{name: endsTheMarkOverADroppedGap, statement: "the mark", says: "a page past the gaps false", script: "a list is open when another log is named", call: "give 1", fault: "host_stops"},
	{name: endsTheMarkWithAPage, statement: "the mark", says: "the host saves that the list ask is over: mark", script: "no list is left"},
	{name: repeatsAtOnce, statement: "waits", says: "before its time", script: "a wait of a month"},
	{name: waitsFiveMinutes, statement: "read", says: "no read goes out, though", script: "the service is away"},
	{name: waitsAMonth, statement: "read", says: "no read goes out, though", script: "a wait of a month"},
	{name: namesBufferedCopies, statement: "heartbeat", says: ", and the highest copy that the host was given is", script: "the rights shrink"},
	{name: confirmsWhatIsNotSaved, statement: "told", says: "that its list was confirmed at", script: "the newer of two pages shows a lower place", call: "save 1", fault: "save_waits"},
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
	{name: namesNothingBeforeAHiddenCopy, statement: "place", says: "no receipt names the place 41", script: "the place has stayed lower, and a hidden copy comes to light"},
	{name: takesAnyStoredForTheSignIn, statement: "sign-in", says: "no sign-in goes out", script: "a follow is out when the records are older"},
	{name: asksForTheNumberAfterTheSignIn, statement: "sign-in", says: "carries nothing, and nothing asks for it", script: "another number, and the records are older"},
	{name: tellsARefusalOnce, statement: "told", says: "the host saves the refusals []", script: "the whole list is refused a topic twice"},
	{name: keepsALossItsRightsDoNotName, statement: "told", says: "the host saves [] as times in which mail may be missing", script: "a person's rights name no project"},
	{name: countsAReceiptForAllMail, statement: "standstill", says: "the host does not hear that the mail stands still: mail has no answer", script: "the place stays lower while the mail has to wait"},
	{name: tellsOfAPlaceThatStaysLower, statement: "standstill", says: "the host hears that the mail stands still, and it has moved", script: "the place stays lower"},
	{name: bringsBackWhatIsOff, statement: "save", says: "the host saves changes of the library for [later], want []", script: "a topic has to wait while the word that it is off waits"},
	{name: silentBelowTheAnsweredPlace, statement: "handled", says: "no receipt names m", script: "another program confirms what is still open"},
	{name: repairsInANamedWait, statement: "waits", says: "before its time", script: "the repair of a place has to wait", call: "receipt 3", fault: "answer_unavailable"},
	{name: countsATryAsFailedTwice, statement: "wish", says: "no call carries change", script: "the first try of a list is answered after the sign-in is owed", call: "list 2", fault: "answer_unreadable"},
	{name: looksForWhatIsGoneInOnePage, statement: "standstill", says: "the host hears that the mail stands still, and it has moved", script: "what is put off is hidden, and two pages pass it"},
	{name: waitsForARefusalOfAnOldMailbox, statement: "standstill", says: "the host hears that the mail stands still, and it has moved", script: "a refusal goes away with its mailbox"},
	{name: waitsForANotNowAfterARecovery, statement: "read", says: "no read goes out, though the sign-in of a recovery is stored", script: "a recovery meets a copy that is put off"},
	{name: waitsForAFullRowAfterARecovery, statement: "read", says: "no read goes out, though the sign-in of a recovery is stored", script: "a recovery meets a full row"},
	{name: comparesWithTheSavedListAlone, statement: "told", says: "as taken on, want map[", script: "three answers wait behind one save"},
	{name: waitsTenMinutesForAnotherLog, statement: "sign-in", says: "no sign-in goes out", script: "another log is named under other rights"},
	{name: dropsRemovalsUnderANewLog, statement: "told", says: "the host does not hear that", script: "a topic is taken off after the log and the list were lost", call: "list 5", fault: "answer_lost"},
	{name: keepsAnAnsweredPlace, statement: "place", says: "no receipt names the place", script: "the records are restored while a read and a receipt are out", call: "give 3", fault: "host_waits"},
	{name: endsAWaitAtTheFirstMailbox, statement: "waits", says: "before its time", script: "the first read has to wait", call: "heartbeat 1", fault: "answer_late"},
	{name: holdsTheEndForAReceipt, statement: "end for good", says: "the end of the list does not go out", script: "the session ends where no receipt can go"},
	{name: holdsReceiptsWithoutAList, statement: "handled", says: "no receipt names", script: "the host answers while no list stands", call: "list 4", fault: "answer_lost"},
	{name: holdsRefusalsWithoutAList, statement: "refusal", says: "no refusal goes out", script: "the host answers while no list stands", call: "list 4", fault: "answer_lost"},
	{name: endsBesideTheReceipts, statement: "end for good", says: "goes out, and", script: "the session ends while no list stands"},
	{name: dropsAPageWhole, statement: "place", says: "no receipt names the place 41", script: "the newer of two pages shows a lower place"},
	{name: holdsTheEndForLater, statement: "wish", says: "no call carries change-2 of later", script: "a topic ends while it has to wait"},
	{name: sendsANewerFollowAtOnce, statement: "waits", says: "before the service can judge it", script: "a topic is followed once more while it has to wait"},
	{name: waitsAfterARecovery, statement: "read", says: "no read goes out", script: "a page finds no list, and the recovery reads at once"},
	{name: addsBackWhatNobodyKnows, statement: "told", says: "changed_elsewhere", script: "the list has changed, the host does not know its topics, and a follow waits"},
	{name: givesAgainFromTheMailboxBefore, statement: "read", says: "the reading begins anew", script: "an open message comes back under two numbers", call: "give 1", fault: "host_not_now"},
	{name: takesAFollowForAnExcuse, statement: "told", says: "changed_elsewhere", script: "a follow waits while another program takes the topic off"},
	{name: goesBackAtALiveCopy, statement: "read", says: "no read goes out, though the library is at", script: "a late copy leads back to the old mailbox", call: "live 1", fault: "live_late"},
	{name: tellsAGapAgain, statement: "gap", says: "which no page has brought or which it has saved", script: "a gap comes back while a read is owed"},
	{name: hurriesForEachGap, statement: "waits", says: "before its time", script: "a confirmed gap comes back while the place stays lower"},
	{name: passesOverAGapThatComesBack, statement: "gap", says: "no receipt confirms gap", script: "a gap comes back while a read is owed"},
	{name: learnsALogByMailAlone, statement: "handled", says: "names nothing as handled", script: "the log is lost behind a follow"},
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
	{name: keepsItsPauses, statement: "place", says: "no receipt names the place", script: "the service is away twice"},
	{name: ignoresWhatNoListLacks, statement: "told", says: "as times in which mail may be missing, want [OPS", script: "a session that ended under fewer rights"},
	{name: takesHeartbeatsForProgress, statement: "standstill", says: "the host does not hear that the mail stands still", script: "the mail has to wait again and again"},
	{name: losesTheStart, statement: "sign-in", says: "has start false, and a sign-in is owed: true", script: "another list with other rights at the start"},
	{name: neverEndsItsList, statement: "end for good", says: "the end of the list does not go out", script: "the session ends for good"},
	{name: passesExpiredCalls, statement: "place", says: "passes m1, which the host still has", script: "open calls outlive their copies"},
	{name: endsAtOnce, statement: "stop", says: "before the bound is over, and the host still has", script: "the program stops"},
	{name: keepsTheOpenStart, statement: "gap", says: "OpenStart:false}, and the page said", script: "the records come back older"},
	{name: readsBeforeThePresence, statement: "heartbeat", says: "goes out before the presence of its connection", script: "put off"},
	{name: namesTheOlderLog, statement: "handled", says: "with 90104, and the newest one is m6", script: "the log comes back older"},
	{name: hearsNoTryThatItGaveUp, statement: "sign-in", says: "has start false, and a sign-in is owed", script: "the first try of a list is answered after the sign-in is owed"},
	{name: readsNoFurtherAtTheEnd, statement: "read", says: "though the last page was not the end", script: "the session ends, and only the second page shows the refused message"},
	{name: endsBeforeAPageForARefusal, statement: "end for good", says: "goes out, and the refusal of m1 has no answer", script: "the session ends without a connection, and no page has shown the refused message yet"},
	{name: waitsWithItsPresenceForTheMail, statement: "heartbeat", says: "no heartbeat goes out in its time", script: "the mail has to wait for ten minutes, and the presence goes on"},
	{name: silentAboutABadHeartbeat, statement: "standstill", says: "the host does not hear that the service called heartbeat malformed", script: "one after the other", call: "heartbeat 1", fault: "answer_malformed"},
	{name: neverNamesHandled, statement: "handled", says: "names nothing as handled", script: "answers out of order"},
	{name: endsTheListOnce, statement: "end for good", says: "does not go out again", script: "the session ends for good", call: "list 4", fault: "request_lost"},
	{name: ignoresOthers, statement: "told", says: "as times in which mail may be missing, want [ ", script: "more is missing than one project"},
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
	{name: goesOnAfterTheEnd, statement: "end for good", says: "goes out after the end of the session", script: "the session ends during its sign-in"},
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
	{name: remembersWhatIsGone, statement: "told", says: "as taken on, want map[notifications.dispatch.issue.ACME.ACME-1.>:changed_elsewhere]", script: "the follows are gone, and another program has a list after all"},
	{name: strikesAnEndWithTheWholeList, statement: "save", says: "strikes change-3, which has no answer", script: "words wait while the whole list goes"},
	{name: repeatsAFollowOfTheRememberedList, statement: "wish", says: "and no word of the host waits for that", script: "words wait while the whole list goes"},
	{name: tellsAMoveTwice, statement: "told", says: "ACME-3.>:move] as taken on, want map[]", script: "a topic comes from an earlier session behind a slow save"},
	{name: forgetsTheOtherLog, statement: "sign-in", says: "goes out, and the sign-in is not stored", script: "the log is lost behind an open list", call: "list 3", fault: "answer_slow"},
	{name: losesWhatAnOpenListCarried, statement: "wish", says: "no call carries change-2 of T2", script: "the log is lost behind an open list", call: "list 3", fault: "request_lost"},
	{name: forgetsTheListItAskedOn, statement: "sign-in", says: "has a base false, and the host has saved one true", script: "a list is open when another log is named"},
	{name: comparesWithASavedListAlone, statement: "told", says: "as taken on, want map[notifications.dispatch.issue.ACME.ACME-1.>:changed_elsewhere]", script: "the follows are gone, and nothing was saved before"},
	{name: neverTellsOfAStandstill, statement: "standstill", says: "the host does not hear that the mail stands still:", script: "the service is away"},
	{name: countsOnEachConnection, statement: "standstill", says: "the host does not hear that the mail stands still:", script: "the service is away"},
	{name: listsAfterTheEnd, statement: "end for good", says: "goes out after the host ended the session", script: "the session ends for good"},
	{name: asksAgainAboutARefusedCopy, statement: "live", says: "which neither a page nor a live copy has brought that counts", script: "a second copy comes while its refusal is out"},
	{name: takesBothAnswers, statement: "live", says: "which neither a page nor a live copy has brought that counts", script: "two pages of one read cross"},
	{name: neverStatesNewRights, statement: "sign-in", says: "goes out, and the sign-in is not stored", script: "the rights come back after a connection"},
	{name: leavesOutWhatWaits, statement: "whole list", says: "which this session has followed before", script: "the list is lost again while a remembered topic waits"},
	{name: comparesWithTheSavedListAlone, statement: "told", says: "as taken off, want map[", script: "a list of another stay lacks a topic whose return waits"},
	{name: comparesWithTheSavedListAlone, statement: "told", says: "as taken on, want map[]", script: "a topic has to wait behind a slow save"},
	{name: asksBeforeTheMark, statement: "whole list", says: "before it has saved that the list was asked for", script: "the host takes three minutes for its topics"},
	{name: comparesWithTheSavedListAlone, statement: "told", says: "as taken on, want map[notifications.dispatch.issue.ACME.ACME-3.>:changed_elsewhere]", script: "a topic is there only while a save is slow"},
	{name: goesOnBeforeTheNames, statement: "add back", says: "goes out before the host has named its topics", script: "a list is out while the host is asked for its topics", call: "whole 1", fault: "save_waits"},
	{name: strikesWhatAWholeListLeavesOut, statement: "save", says: "strikes change-1, which has no answer", script: "the list is lost a second time"},
	{name: changesOverOtherRights, statement: "sign-in", says: "carries a change over a list with other rights", script: "the list has other rights once more after an hour"},
	{name: neverAddsBack, statement: "add back", says: "goes out before the host has named its topics", script: "a list cannot be saved, and the next one is of another log", call: "save 3", fault: "save_fails"},
	{name: remembersWhatIsGone, statement: "told", says: "as taken on, want map[notifications.dispatch.issue.ACME.ACME-1.>:changed_elsewhere]", script: "a removal is named after the follows are gone"},
	{name: takesAShortWaitAsNamed, statement: "waits", says: "before the service can judge it", script: "a topic has to wait for ten milliseconds"},
	{name: forgetsTheWaitOfANewerFollow, statement: "waits", says: "names later 30s before the service can judge it", script: "a topic is followed once more on its way to the service"},
	{name: changesUnderOtherRights, statement: "waits", says: "before its ten minutes are over", script: "a lower list of other rights comes after no list"},
	{name: tellsWhatTheServiceLeavesOut, statement: "told", says: "as taken off, want map[]", script: "the agent follows a name of its own session"},
	{name: refusesTheOldNumber, statement: "refusal", says: "refuses a copy that nobody has to refuse", script: "a refused message has a new number", call: "give 1", fault: "host_waits"},
	{name: forgetsAtTheFirstNumber, statement: "once", says: "which it has finished", script: "a second copy comes live before the first one is known"},
	{name: usesUpTheWordWithADroppedPage, statement: "handled", says: "before it hears which message was handled last", script: "the mailbox comes back while the program starts again", call: "mail 2", fault: "answer_slow"},
	{name: readsOnWhereNothingMoves, statement: "waits", says: "before its time", script: "each page says more and has nothing"},
	{name: comparesWithTheSavedListAlone, statement: "told", says: "as taken on, want map[]", script: "a topic is gone and comes back behind a slow save"},
	{name: goesByTheNewestWish, statement: "told", says: "as taken on, want map[]", script: "a follow without an answer is ended", call: "list 2", fault: "answer_lost"},
	{name: takesAnEndForAnExcuse, statement: "told", says: "as taken on, want map[notifications.dispatch.issue.ACME.ACME-1.>:changed_elsewhere]", script: "another program has brought a topic that the agent ends"},
	{name: silentWhereTheHostKnowsNothing, statement: "told", says: "as taken off, want map[notifications.dispatch.issue.ACME.ACME-3.>:changed_elsewhere]", script: "the list has changed, and the host does not know its topics"},
	{name: countsNothingOfTheMailboxBefore, statement: "heartbeat", says: "the highest copy that the host was given is 42", script: "the mailbox comes back while the host has two messages"},
	{name: countsOpenCopiesAlone, statement: "heartbeat", says: "the highest copy that the host was given is 42", script: "the mailbox comes back while the host has two messages, the handled one behind"},
	{name: waitsForASlotAfterAFailedRead, statement: "read", says: "though the reading begins anew", script: "the mailbox comes back while the row is full", call: "mail 2", fault: "answer_lost"},
	{name: asksBeforeTheMark, statement: "whole list", says: "before it has saved that the list was asked for", script: "the host is asked for its topics while an answer waits to be saved"},
	{name: forgetsWhatItHasHeardOf, statement: "place", says: "of which the library has heard as 41", script: "a late page shows what a later one did not have"},
	{name: passesACallOfTheMailboxBefore, statement: "place", says: "which the host has under the number 41", script: "a mailbox comes back whose page passes an open message"},
	{name: goesByAnOldWish, statement: "told", says: "as taken off, want map[notifications.dispatch.issue.ACME.ACME-3.>:changed_elsewhere]", script: "an old wish does not explain a later change"},
	{name: givesARefusedMessageAgain, statement: "once", says: "which it has finished", script: "a refused message comes back after a restore"},
	{name: forgetsASignInForAnotherAnswer, statement: "end for good", says: "goes out while the sign-in has no answer", script: "a call is too large beside a newer sign-in"},
	{name: endsThePresenceBeforeItsReceipts, statement: "end for good", says: "the presence ends, and", script: "the session ends while no list stands"},
	{name: holdsTheEndForAReceipt, statement: "end for good", says: "the end of the list does not go out", script: "the end finds a sign-in owed and no page"},
	{name: forgetsAtTheFirstNumber, statement: "once", says: "which it has finished", script: "a message stands under two numbers and one is behind"},
	{name: forgetsWhatItHasHeardOf, statement: "live", says: "which neither a page nor a live copy has brought that counts", script: "a late page shows a copy below the last one"},
	{name: countsWhatItHasRefusedItself, statement: "heartbeat", says: "and the highest copy that the host was given is 0", script: "a refused order has another number in the next mailbox"},
	{name: forgetsBeforeTheNextPage, statement: "once", says: "which it has finished", script: "a page names no mailbox while the reading begins anew"},
	{name: forgetsAReadThatWaits, statement: "gap", says: "which no page has brought or which it has saved", script: "a gap comes with a wait and once more after a restore"},
	{name: owesASignInAfterTheEnd, statement: "end for good", says: "and no receipt has named m1", script: "a heartbeat comes while the session waits for its last page"},
	{name: repeatsAReceiptAfterTheEnd, statement: "end for good", says: "goes out after the end of the session", script: "the session ends while a receipt has no answer"},
	{name: takesAFollowForAnExcuse, statement: "told", says: "as taken off, want map[notifications.dispatch.issue.ACME.ACME-3.>:changed_elsewhere]", script: "a topic is gone for a time while it is followed once more"},
	{name: neverAddsBack, statement: "add back", says: "the host is not asked for its topics", script: "the log is lost once more under the mark"},
	{name: forgetsARemovalAtALateEnd, statement: "told", says: "as taken off, want map[]", script: "a late answer to an end comes after a newer removal", call: "list 3", fault: "answer_slow"},
	{name: readsForGoodForAnotherMailbox, statement: "read", says: "goes out without a reason", script: "a server is behind in the new mailbox"},
	{name: takesTheAnswerThatCameLast, statement: "place", says: "no receipt names the place 41", script: "a page shows a lower place before the receipt is answered", call: "give 3", fault: "host_waits"},
	{name: forgetsTheWaitOfAnotherTry, statement: "waits", says: "before its time", script: "a topic ends between two tries, and the newer one has to wait"},
	{name: forgetsTheWaitOfAnotherTry, statement: "waits", says: "before its time", script: "a topic ends between two tries, and the older one has to wait"},
	{name: takesNeverForASavedGap, statement: "gap", says: "which the host has not saved", script: "a live copy is handled while a read is out", call: "give 2", fault: "host_never"},
	{name: refusesAfterNever, statement: "refusal", says: "that nobody has to refuse, or not yet", script: "what cannot be read", call: "give 1", fault: "host_never"},
	{name: givesItsEndsUp, statement: "end for good", says: "has no answer, and does not go out again", script: "the service is away while a session ends"},
	{name: settlesAWordByAnEarlierPage, statement: "place", says: "of which the library has heard as 41", script: "a copy is gone on the page that was out when it came"},
	{name: readsWithoutReach, statement: "reach", says: "mail from the place reach 0 is below 43", script: "a heartbeat comes while a dropped copy waits for its page", call: "live 2", fault: "live_late"},
	{name: tellsOfALossItHasAskedFor, statement: "told", says: "as taken off, want map[", script: "a list of another stay lacks a topic whose return waits"},
	{name: repeatsTheGoodbye, statement: "stop", says: "has answered that it ended", script: "a heartbeat comes while the session waits for its last page", call: "heartbeat 1", fault: "answer_unreadable"},
	{name: givesAPageBeforeItsGap, statement: "gap", says: "before gap", script: "a copy that no server can read"},
	{name: readsNoMoreAfterALateWait, statement: "read", says: "no read goes out, though", script: "the mail has to wait again and again", call: "mail 3", fault: "answer_late"},
	{name: waitsForGoodForTheNewerTry, statement: "read", says: "the library is at 40 and has heard of 43", script: "two pages of one read cross", call: "mail 1", fault: "answer_late"},
	{name: knowsNoPlaceAfterReadingAnew, statement: "place", says: "no receipt names the place 41", script: "a second word for another mailbox comes while a read is out"},
	{name: leavesAPlaceThatStaysLower, statement: "place", says: "no receipt names the place 42", script: "a refused message comes back after a restore", call: "receipt 3", fault: "crash_before_answer"},
	{name: sendsNoneAfterANamelessPage, statement: "handled", says: "no receipt names m1", script: "a page names no mailbox while the reading begins anew", call: "mail 2", fault: "answer_lost"},
	{name: takesEachForNamed, statement: "handled", says: "no receipt has named m5", script: "the program starts again with mail at its host"},
	{name: repeatsWhatItHasNamed, statement: "waits", says: "before its time", script: "the repair of a place has to wait"},
	{name: hurriesFromTheWordToStop, statement: "waits", says: "before its time", script: "the program stops", call: "receipt 3", fault: "answer_unreadable"},
	{name: bringsNoPresenceWhileTheMailWaits, statement: "heartbeat", says: "goes out before the presence of its connection", script: "the connection breaks while the mail has to wait for ten minutes"},
	{name: holdsItsConnectionWhileTheMailWaits, statement: "heartbeat", says: "no heartbeat goes out in its time", script: "the connection breaks while the mail has to wait for ten minutes"},
	{name: waitsForTheHeartbeatAfterNext, statement: "read", says: "no read goes out, though a new connection stands", script: "the mail has to wait again and again over a new connection", call: "mail 2", fault: "answer_malformed"},
	{name: repeatsASignInWithinItsWait, statement: "waits", says: "before its time", script: "an older try of the sign-in hears of a wait"},
	{name: repeatsAListWithinItsWait, statement: "waits", says: "before its time", script: "the first try of a list is answered after the sign-in is owed", call: "list 2", fault: "answer_unavailable"},
	{name: leavesOutTheNewestWait, statement: "waits", says: "before its time", script: "the newest try of a list hears of a wait, and an older one of a longer wait"},
	{name: cutsAHeardWaitShort, statement: "waits", says: "before its time", script: "an older try of a list hears of a wait, and then a sign-in is owed"},
	{name: givesAListFiveSeconds, statement: "one at a time", says: "has no answer", script: "the service is away"},
	{name: holdsLaterReadsForALateWait, statement: "read", says: "has heard of 42", script: "a long wait comes late, and an own try goes after it"},
	{name: passesOverALossBehindAnOwnEnd, statement: "told", says: "as taken off, want map[", script: "a topic is lost again behind a slow save", call: "list 4", fault: "answer_lost"},
	{name: tellsALossThatIsOver, statement: "told", says: "as taken off, want map[]", script: "a topic is followed, ended and followed again behind a slow save", call: "list 4", fault: "answer_lost"},
	{name: forgetsWhatItHeardMeanwhile, statement: "read", says: "no read goes out, though", script: "a heartbeat hears of a newer message while the read for another mailbox is out"},
	{name: hurriesAgainAndAgain, statement: "waits", says: "before its time", script: "the program stops while the place stays lower"},
	{name: givesTheLastGapFirst, statement: "gap", says: "before gap", script: "a page names two gaps"},
	{name: hurriesOverOtherRights, statement: "waits", says: "before its time", script: "two programs with other rights"},
}
