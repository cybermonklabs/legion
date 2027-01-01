package sessionmailruns_test

import (
	"cmp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"

	runs "github.com/sjawhar/envoy/internal/sessionmailruns"
)

const (
	mostOpen       = 16
	offFor         = 5 * time.Second
	heartbeatEvery = 90 * time.Second
	answerWithin   = 5 * time.Second
	day            = 24 * time.Hour
)

var pauses = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}

type numbered struct {
	seq, logSeq uint64
	logID, id   string
	done        bool
}

type item struct {
	givenAt time.Time
	give    runs.Item
	id      string
	at      numbered
	conn    int
	open    bool
	offTill time.Time
	refuses *native.SessionRefuseReason
	box     string
	numbers map[string]uint64
	stay    int
}

func (i *item) number() uint64 {
	if i.give.Gap != nil {
		return i.give.Gap.LastLost
	}
	return i.at.seq
}

type refusing struct {
	asking
	reason native.SessionRefuseReason
	seq    uint64
	over   bool
	// answered are the numbers of the present mailbox whose refusal has an answer.
	answered []uint64
	// restsIn is until when this client leaves the refusal alone in each mailbox that it was sent to and that was left since.
	restsIn map[string]time.Time
}

type asking struct {
	open           bool
	number         int
	notYet         time.Time
	tries          int
	was            int
	keeps, hurries bool
	outlives       bool
	unfit          bool
	named          bool
	repair         bool
	// bad says that the last answer to the call could not be read, and heldOn that a regular heartbeat has let a malformed one wait on.
	bad    bool
	heldOn bool
	beside bool
	told   bool
	long   bool
	since  time.Time
	// held is until when the service told a try of the call to wait.
	held time.Time
	// goesTo is the mailbox that the last try names, and sentAt when it went out.
	goesTo boxCall
	sentAt time.Time
	// beginsAnew says that the next try begins the row of pauses anew.
	beginsAnew bool
}

// bend changes one act of the right client. A function that answers false keeps the act from going out.
type bend struct {
	call      func(c *sample, verb string, conn *int, rights *string) bool
	list      func(c *sample, r *native.SessionListRequest)
	mail      func(c *sample, r *native.SessionMailRequest)
	receipt   func(c *sample, r *native.SessionReceiptRequest)
	refuse    func(c *sample, r *native.SessionRefuseRequest)
	heartbeat func(c *sample, r *native.HeartbeatRequest)
	give      func(c *sample, item *runs.Item)
	save      func(c *sample, news *runs.News) bool
	tell      func(c *sample, word *runs.Told) bool
	status    func(s *runs.Status)
	later     func(c *sample)
}

const bentAt = 5 * time.Second

type sample struct {
	owesNames  bool
	askNext    func()
	missed     map[inNumber]missed
	readTries  map[int]bool
	left       map[string]bool
	droppedOne bool
	// mailTill is how long only the mail has to wait, and lateWait is a wait that a late answer to an older read has named.
	mailTill, lateWait time.Time
	// keptList says that the rights came back before a connection stood, and that the library stated them in no list.
	keptList bool
	// reachAtWord is the highest number that was heard of when a word named a mailbox of before.
	reachAtWord uint64
	pageAt      time.Time
	// bentOnce says that a bend has seen the first refusal.
	bentOnce bool
	// bentAt are the topics whose removal a bend has seen saved once.
	bentAt                                                    []string
	firstEnd                                                  time.Time
	pageNamed                                                 *native.SessionHandled
	givenBox                                                  map[string]string
	movedOn                                                   map[string]bool
	readFresh, readTaken, unreadable, afterRecovery, hadAPage bool
	savedTopics                                               []string
	waitOf                                                    map[string]time.Time
	backsTo                                                   []uint64
	carrying                                                  map[int][]string
	listAnswered                                              bool
	sendsStart                                                bool
	// statedAs are the rights under which this program has stored the list in force, and mayKeep says that no connection has
	// stood since they changed.
	statedAs     string
	mayKeep      bool
	firstKept    *native.SessionListBase
	changedRow   int
	listAfter    time.Time
	idleLists    idleCalls
	idleReads    idleCalls
	noneRow      int
	changesAfter time.Time
	shownAs      map[string]uint64
	// showsAt is the message that a page or a live copy in line has shown last under each number of the present mailbox.
	showsAt map[uint64]string
	// lostUpTo is the highest number under which a gap of the present mailbox says that mail may be missing.
	lostUpTo uint64
	// showing is the number of the copy that the sample takes at this moment.
	showing uint64
	// savedRow counts the answers in a row that named a removal again, and savedAfter is when a list may go only for that.
	savedRow   int
	savedAfter time.Time
	// boxAsks says that the owed read is for a word of another mailbox: it goes with a full row too.
	boxAsks                bool
	heldAtSignIn           bool
	highestOf              map[string]uint64
	kept                   []native.SessionMailCopy
	saidGoodbye            bool
	answeredPlace          native.SessionPlace
	unsaved                map[string]int
	askedAnyway            bool
	otherLog               string
	endAgain               time.Duration
	reads                  map[string]uint64
	log                    string
	startSeq               int
	beatUnfit, endAnswered bool
	startTries             map[int]bool
	others                 map[boxCall]*otherRow
	rand                   *rand.Rand
	mu                     sync.Mutex
	o                      *runs.Outside
	env                    runs.Env
	flaw                   string
	bend                   bend
	dead                   bool
	ids                    uint64

	conn      int
	up        bool
	rights    string
	stopping  bool
	asked     atomic.Bool
	toldToEnd atomic.Bool
	forGood   bool
	listEnded bool
	endBy     time.Time
	gone      bool

	beat, list, mail, receipt asking
	nextBeat, regular         time.Time

	base       *native.SessionListBase
	listID     string
	topics     []string
	remembered bool
	changes    []runs.Change
	laterTill  map[string]time.Time
	alone      bool
	owesStart  bool
	owesRights bool
	newSession bool
	reconciles bool
	marked     bool
	noList     bool
	recovers   bool
	whole      []string
	wholeReady bool
	wholeAsked bool
	adding     bool
	gates      int
	first      *native.SessionListBase
	words      map[string]bool
	heardOff   map[string]*removal
	askedIn    map[string]int
	starts     bool
	signedAt   time.Time
	listAt     time.Time
	listCall   int
	saves      []*saving
	saveOpen   bool
	pastGaps   bool

	mailbox                        string
	liveBox                        string
	liveSeq                        uint64
	boxAt                          time.Time
	number                         uint64
	reach                          uint64
	fresh                          bool
	offWait                        time.Time
	freshAt                        time.Time
	firstPage                      bool
	more                           bool
	pageWait                       time.Time
	unknown                        time.Time
	offSince                       map[string]time.Time
	offAt                          map[string]offPlace
	brought                        []string
	silent                         bool
	wishAt                         map[string]time.Time
	wishTold                       map[string]bool
	gapsAsked                      bool
	row                            []*item
	putOffs                        int
	reading                        []numbered
	through                        numbered
	floor                          numbered
	done                           map[string]bool
	offTill                        map[string]time.Time
	refusals                       map[string]*refusing
	gaps                           map[string]gapState
	gapsOver                       map[string]time.Time
	gapsOut, gapsAgain, readOwedAt map[string]bool
	readsAt                        []time.Time
	confirmed                      uint64
	known                          bool
	handled                        *native.SessionHandled
	told                           *native.SessionHandled
	receiptAt                      time.Time
	status                         runs.Status
	given                          uint64
	highest                        uint64
	oldest                         *native.SessionPlace
	sent                           uint64
	asksAt, mailAt, askedAt        time.Time
	// wantsSince is when this client first wanted a page since the last one that helped, and helpedAt when that one came.
	wantsSince, helpedAt time.Time
	// furthest is the highest number that the reading of the present mailbox has reached, and furthestIn the same of each mailbox.
	furthest   uint64
	furthestIn map[string]uint64
	// readSinceThen says that a read has gone out since wantsSince.
	readSinceThen bool
	asksBehind    bool

	heardFirst  bool
	listRights  string
	restated    map[string]time.Time
	startLog    string
	refusedOnce map[string]bool
	// triedAt is how many lists had been taken in when a try went out: its base is over once another one has been.
	triedAt     map[int]int
	adopted     int
	goneOnce    map[string]bool
	askedBoth   bool
	lowerSince  time.Time
	openReach   uint64
	restateAt   time.Time
	lost        map[string]time.Time
	confirmedAt time.Time

	// reached is the number from before the reading began anew, and heardAgain the highest one up to it that a heartbeat has named since.
	reached, heardAgain uint64
	// endsBefore are the ends that the host had saved before the start.
	endsBefore map[string]bool
	// beatsOut are the heartbeats without an answer that can be read.
	beatsOut map[int]time.Time
	// placeNamed says that a page of the present connection has named the place, and nameless that its first page has not.
	placeNamed, nameless bool
	// anew says that the reading has begun anew at a number that another message had.
	anew bool
	// hurried says that the one receipt has gone out that goes in its pause.
	hurried bool
	// changedInRow counts the answers changed to a list that only states the rights.
	changedInRow int
	// lowers counts the answers that showed the place below one that was sent.
	lowers int
	// receiptAs is what the last receipt says.
	receiptAs string
	// pagedBox is the mailbox of the last page, unless another one has been the present one since.
	pagedBox string
	// pagesOwed is for how many pages this client waits with its receipts and refusals after an other_mailbox.
	pagesOwed int
	// readsAgain says that this client reads once more for an old word on another mailbox after the page of its first read.
	readsAgain bool
	// dropsLive says that this client drops each live copy, and forgot are the messages that it gives no more.
	dropsLive bool
	forgot    []string
	// behindAt is when a live copy came behind the read that was out, of a message in passed: the answered place has passed its number.
	behindAt time.Time
	passed   map[string]bool
	// liveSince is the highest number that a live copy of liveBox has shown since that mailbox is the present one.
	liveSince uint64
	// anewForLate says that the reading has begun anew for a late copy: that read waits for nothing that was put off.
	anewForLate bool
	// waitedFrom is when a page named the wait that pageWait ends.
	waitedFrom time.Time
	// atStart are the topics whose follow waited when the program started: it may have been put off, and no whole list of this program has
	// had its answer yet.
	atStart map[string]bool
	// tookLate says that a follow of a topic that the session has followed before was taken in a call of its own.
	tookLate bool
	// replaced are the lists whose place a sign-in has taken.
	replaced map[int]bool
	// waitsAlone says that the last page has named a wait at most, and not that more is to come.
	waitsAlone bool
	// anewForWord says that the reading began anew for a number, and freshOther is when it last did so for another reason.
	anewForWord bool
	freshOther  time.Time
	// endsShort says that the last page has ended below the number that its read named, without a reason: it holds back no live copy.
	endsShort bool
	// ownLog is the log of the last list, leftLogs are those that this client had before it, and signedFor are those of them for whose late
	// copy it has signed in. asksLeft says that the owed read is for such a copy.
	ownLog              string
	leftLogs, signedFor map[string]bool
	asksLeft            bool
	// early are the gaps that were taken from a page whose number had not risen.
	early map[string]bool
	// staysAt is the number of such a page, for a client that takes it for its place.
	staysAt numbered
	// startedAt is when the last sign-in with an answer went out.
	startedAt time.Time
	// refusedTries counts the tries of a list that were refused or cut off since its last answer.
	refusedTries int
	// ownSince is when this client made a follow of its own.
	ownSince map[string]time.Time
	// ownBound says that the host has named no bound for the end, and endWithin is the bound.
	ownBound  bool
	endWithin time.Duration
	// passedOpen are the open messages whose number a page has gone over without showing them.
	passedOpen map[string]bool
	// dropped is the highest number under which each mailbox has shown a message in a live copy that was dropped.
	dropped map[inBox]uint64
	// stays counts the changes of the mailbox.
	stays int
	// readsOne says that one page goes for what the sign-in has dropped.
	readsOne bool
	// again counts how often a gap was confirmed once more.
	again map[string]int
	// droppedGaps are the gaps that this client has dropped and that the host never had: the next page on this connection that is past the
	// gaps brings them, or this client gives them.
	droppedGaps []native.SessionMailPageGap
	// beatAnswered is when the last heartbeat had its answer, and crossed says that the end of the presence went out in that moment.
	beatAnswered time.Time
	crossed      bool
	// logOfChanged says that a changed has named another log, and that no sign-in has been stored since.
	logOfChanged bool
	// awaitsPage says that receipts wait for the page of the read that goes for an other_mailbox, awaitsSince since when, and awaitsBeat that they
	// wait for the next heartbeat after that page too.
	awaitsPage, awaitsBeat bool
	awaitsSince            time.Time
	// leftOffAt is the number that the reading had reached when it was last to begin anew.
	leftOffAt uint64
	// readForTheEnd says that the last read went out for the end while a sign-in for another log was owed.
	readForTheEnd bool
	// standsOver says that this client takes a heartbeat of the connection before for the presence of the next one.
	standsOver bool
}

type gapState int

const (
	gapGiven gapState = iota
	gapSaved
)

type saving struct {
	news   runs.News
	then   func()
	notYet time.Time
}

func newSample(flaw string, bent bend) runs.Start {
	return func(o *runs.Outside, env runs.Env) runs.Client {
		s := env.Saved
		c := &sample{
			o: o, env: env, rand: rand.New(rand.NewPCG(1, uint64(crc32.ChecksumIEEE([]byte(env.Process))))), flaw: flaw, bend: bent, rights: env.Rights, changes: s.Changes, owesStart: true, owesRights: true, newSession: s.IsNew, marked: s.ListWasAsked,
			laterTill: map[string]time.Time{}, heardOff: map[string]*removal{}, unsaved: map[string]int{}, askedIn: map[string]int{}, words: map[string]bool{}, done: map[string]bool{}, offTill: map[string]time.Time{}, offSince: map[string]time.Time{}, offAt: map[string]offPlace{}, wishAt: map[string]time.Time{}, wishTold: map[string]bool{},
			reads: map[string]uint64{}, givenBox: map[string]string{}, shownAs: map[string]uint64{}, showsAt: map[uint64]string{}, highestOf: map[string]uint64{}, carrying: map[int][]string{}, movedOn: map[string]bool{}, startTries: map[int]bool{}, others: map[boxCall]*otherRow{}, restated: map[string]time.Time{}, refusedOnce: map[string]bool{}, triedAt: map[int]int{}, goneOnce: map[string]bool{}, lost: map[string]time.Time{}, confirmedAt: s.ListConfirmedAt, listRights: env.Rights,
			refusals: map[string]*refusing{}, waitOf: map[string]time.Time{}, furthestIn: map[string]uint64{}, gaps: map[string]gapState{}, gapsOver: map[string]time.Time{}, gapsOut: map[string]bool{}, gapsAgain: map[string]bool{}, readOwedAt: map[string]bool{},
		}
		for _, a := range []*asking{&c.beat, &c.list, &c.mail, &c.receipt} {
			a.long = c.is(waitsFiveMinutes)
		}
		c.receipt.beside = c.is(sendsReceiptsSideBySide)
		if s.ProjectRecord != "" {
			var open map[string]time.Time
			if err := json.Unmarshal([]byte(s.ProjectRecord), &open); err == nil {
				c.lost = open
			}
		}
		if s.List != nil {
			at := s.List.At
			c.base, c.topics, c.remembered, c.ownLog = &at, s.List.Topics, true, at.LogID
		}
		if bent.later != nil {
			c.later(bentAt, func() { bent.later(c) })
		}
		c.beatsOut, c.endsBefore, c.passed, c.atStart, c.replaced = map[int]time.Time{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[int]bool{}
		c.leftLogs, c.signedFor, c.early = map[string]bool{}, map[string]bool{}, map[string]bool{}
		c.ownSince = map[string]time.Time{}
		c.passedOpen, c.dropped, c.again = map[string]bool{}, map[inBox]uint64{}, map[string]int{}
		for _, x := range s.Changes {
			c.endsBefore[x.ID] = x.Ends
			c.atStart[x.Topic] = c.atStart[x.Topic] || !x.Ends
		}
		return c
	}
}

func (c *sample) tell(word runs.Told) {
	if c.bend.tell == nil || c.bend.tell(c, &word) {
		c.o.Tell(word)
	}
}

func (c *sample) is(flaw string) bool { return c.flaw == flaw }

func (c *sample) returns() bool { return c.form().ReturnsByAPage }

func (c *sample) nextID() string {
	if c.is(repeatsRequestIDs) {
		return "00000000000000000000000000000000"
	}
	c.ids++
	return hex.EncodeToString(fmt.Appendf(nil, "%016d", c.ids+uint64(c.rand.Uint32())<<20)[:16])
}

func (c *sample) later(d time.Duration, f func()) {
	time.AfterFunc(d, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !c.dead {
			f()
			c.act()
		}
	})
}

func (c *sample) wakeAt(t time.Time) { c.later(time.Until(t), func() {}) }

func (c *sample) Crash() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dead = true
}

func (c *sample) Status() runs.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	status := c.status
	status.Mail.Number, status.Mail.Answered, status.Mail.HandledAbove = c.number, c.confirmed, 0
	status.Mail.OldestOpenSince, status.Mail.Reach = time.Time{}, max(c.reach, c.number)
	place, _ := c.place()
	for _, n := range c.reading {
		if n.done && n.seq > place.seq {
			status.Mail.HandledAbove++
		}
	}
	for _, i := range c.row {
		if i.open && (status.Mail.OldestOpenSince.IsZero() || i.givenAt.Before(status.Mail.OldestOpenSince)) {
			status.Mail.OldestOpenSince = i.givenAt
		}
	}
	status.Mail.Reads = maps.Clone(c.reads)
	if c.bend.status != nil {
		c.bend.status(&status)
	}
	return status
}

func (c *sample) Up(conn int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.conn, c.up, c.nextBeat = conn, true, time.Now()
	if c.standsOver {
		c.standsOver, c.nextBeat = false, c.regular
	}
	if (c.is(bringsNoPresenceWhileTheMailWaits) || c.is(holdsItsConnectionWhileTheMailWaits)) && c.mailTill.After(c.nextBeat) {
		c.nextBeat = c.mailTill
		c.wakeAt(c.nextBeat)
	}
	if !c.is(countsRegularOverConnections) && !c.beatsOn() {
		c.regular = time.Time{}
	}
	c.boxAsks = false
	c.mayKeep = c.mayKeep && !c.owesRights
	c.newConnection()
	for _, m := range c.kept {
		c.takeCopy(m, true)
	}
	c.kept = nil
	if c.is(repeatsAReceiptAfterItsOwnPause) {
		for named, row := range c.others {
			if named.verb == native.SessionCallVerbReceipt {
				row.notYet = time.Time{}
			}
		}
	}
	if !c.is(carriesTheWaitOfABeatOver) {
		c.beat.held = time.Time{}
		c.beat.named = false
	}
	for _, a := range []*asking{&c.beat, &c.list, &c.mail, &c.receipt} {
		c.renews(a)
		if !c.is(keepsItsRowOverAConnection) && (a != &c.list || c.changedRow == 0 && c.listRights == c.rights) {
			a.tries = 0
		}
	}
	for _, r := range c.refusals {
		c.renews(&r.asking)
		if !c.is(keepsItsRowOverAConnection) {
			r.tries = 0
		}
	}
	c.act()
}

func (a *asking) renew() {
	a.open, a.number = false, a.number+1
	if !a.named || a.hurries {
		a.notYet = time.Time{}
	}
	if a.held.After(time.Now()) && !a.hurries {
		a.notYet, a.named = a.held, true
	}
}

// renews lets a call go at once on a new connection, or once the wait is over that the service has named for it.
func (c *sample) renews(a *asking) {
	if a.renew(); a.notYet.After(time.Now()) {
		c.wakeAt(a.notYet)
	}
}

// mayDropItsBase says that no sign-in is owed, or only one for the names of replaced sessions: the word on another log counts beside it.
func (c *sample) mayDropItsBase() bool {
	return !c.owesStart || c.owesNames && !c.is(signsInForNamesOnItsOldList)
}

func (c *sample) hearsLog(id string) {
	open := c.list.open || c.list.tries > 0 && !c.listAnswered
	switch {
	case open && !c.givesUpAnOpenList():
		c.otherLog = id
		return
	case open:
		if c.is(losesWhatAnOpenListCarried) {
			c.changes = slices.DeleteFunc(slices.Clone(c.changes), func(x runs.Change) bool { return c.askedIn[x.Topic] == c.listCall+1 })
		}
		if c.is(cutsAHeardWaitShort) && c.list.named {
			c.list.notYet, c.list.held = time.Time{}, time.Time{}
		}
		c.replacesTheList()
		c.list.tries = 0
	}
	c.base, c.owesStart = nil, true
}

func (c *sample) givesUpAnOpenList() bool {
	return slices.Contains([]string{givesUpTheOpenList, losesWhatAnOpenListCarried, cutsAHeardWaitShort, cutsALateWaitShort, dropsTheAnswerToAGivenUpList, givesAnOpenSignInUp, beginsAnewBehindAReplacedWait}, c.flaw)
}

// replacesTheList gives a list up whose place a sign-in takes. Of its answers only a wait that the service names still counts.
func (c *sample) replacesTheList() {
	c.replaced[c.listCall] = true
	c.listCall++
}

func (c *sample) openListEnds() {
	log := c.otherLog
	c.otherLog = ""
	if log != "" && !c.noList && c.mayDropItsBase() && c.base != nil && c.base.LogID != log && !c.is(forgetsTheOtherLog) {
		c.base, c.owesStart = nil, true
	}
}

func (c *sample) newConnection() {
	c.openListEnds()
	if !c.is(keepsItsPlaceOverAConnection) {
		if !c.is(forgetsDroppedNumbers) {
			c.reach = max(c.reach, c.through.seq)
		}
		c.reading = slices.DeleteFunc(slices.Clone(c.reading), func(n numbered) bool { return n.done })
		if c.floor.seq > c.confirmed {
			c.floor = numbered{seq: c.answeredPlace.Seq, logID: c.answeredPlace.LogID, logSeq: c.answeredPlace.LogSeq}
		}
		c.through = c.floor
	}
	clear(c.startTries)
	c.listAfter, c.idleLists, c.idleReads = time.Time{}, idleCalls{}, idleCalls{}
	c.firstPage, c.more, c.offWait = c.is(receiptAtOnce), false, time.Time{}
	if c.is(beginsAPageWaitAnew) && time.Now().Before(c.pageWait) {
		c.pageWait = time.Now().Add(c.pageWait.Sub(c.waitedFrom))
	} else if !c.is(keepsAPageWaitOverAConnection) {
		c.pageWait = time.Time{}
	}
	if !c.is(givesTheOldPage) {
		c.dropWaiting()
	}
	if !c.is(givesADroppedGapOnTheNextConnection) {
		c.droppedGaps = nil
	}
	if c.is(countsOnEachConnection) {
		clear(c.offSince)
		c.mail.since, c.receipt.since, c.wantsSince = time.Time{}, time.Time{}, time.Time{}
	}
	c.reset()
	c.placeNamed, c.nameless, c.reached, c.heardAgain = false, false, 0, 0
}

func (c *sample) Down(int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.up, c.keptList = false, false
	if c.list.open {
		c.refusedTries++
	}
	c.countsForOther(&c.mail)
	c.countsForOther(&c.receipt)
	for _, id := range slices.Sorted(maps.Keys(c.refusals)) {
		c.countsForOther(&c.refusals[id].asking)
	}
	c.newConnection()
}

func (c *sample) Rights(rights string) {
	if c.is(neverStatesNewRights) {
		defer func() { c.owesRights = false }()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.owesRights {
		c.mayKeep, c.firstKept = true, c.first
	}
	c.up, c.conn, c.rights, c.owesRights, c.first, c.list.tries = false, -1, rights, true, nil, 0
	c.keptList = false
	if (c.is(keepsItsListWhenRightsComeBack) || c.is(readsAfterTheListOfItsChange)) && c.mayKeep && c.statedAs == rights {
		c.owesRights, c.first, c.keptList = false, c.firstKept, c.is(readsAfterTheListOfItsChange)
	}
	c.newConnection()
}

func (c *sample) Change(changes ...runs.Change) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.changes) == 0 && !c.owesStart && !c.owesRights {
		c.changedRow = 0
	}
	c.changes, c.listAfter, c.changesAfter, c.idleLists.till = append(c.changes, changes...), time.Time{}, time.Time{}, time.Time{}
	for _, change := range changes {
		if c.is(sendsANewerFollowAtOnce) {
			delete(c.laterTill, change.Topic)
		}
	}
	c.act()
}

func (c *sample) wait(d time.Duration) time.Duration {
	switch {
	case c.is(waitsAMonth):
		return d
	case c.is(repeatsAtOnce):
		return time.Millisecond
	}
	return wait(c.rand, d)
}

func wait(r *rand.Rand, d time.Duration) time.Duration {
	d = min(max(d, time.Second), day)
	return min(d+time.Duration(r.Int64N(int64(d)/4+1)), day)
}

func (a *asking) failed(r *rand.Rand) {
	p := pauses[min(a.tries, len(pauses)-1)]
	if a.long {
		p = 5 * time.Minute
	}
	a.open, a.named, a.repair, a.bad = false, false, false, false
	a.tries++
	if a.keeps {
		a.tries = max(a.tries, a.was)
	}
	if a.notYet = time.Now().Add(p + time.Duration(r.Int64N(int64(p)/4))); a.held.After(a.notYet) {
		a.notYet, a.named = a.held, true
	}
}

func (c *sample) send(a *asking, verb string, body []byte, err error, take func(raw []byte) (ok bool, retry time.Duration, unfit bool)) {
	if err != nil {
		panic(fmt.Sprintf("%s: %v", verb, err))
	}
	a.open, a.keeps, a.hurries = true, c.is(keepsItsPauses), c.is(hurriesOnANewConnection)
	a.sentAt = time.Now()
	a.number++
	if a.beginsAnew {
		a.tries, a.beginsAnew = 0, false
	}
	if a.since.IsZero() {
		a.since = time.Now()
		c.later(silentAfter+time.Second, func() {})
	}
	tryFresh, sentAt, receiptAs := c.fresh, time.Now(), c.receiptAs
	number, conn, call, ended, first, isEnd := a.number, c.conn, c.listCall, c.listEnded, true, a.outlives && !c.is(countsTheNewestEndAlone)
	if a == &c.mail {
		c.mailAt = sentAt
		if c.readTries == nil || a.tries == 0 || c.fresh != c.readFresh || c.readTaken && c.waitsForNewer() {
			c.readTries, c.readFresh, c.readTaken = map[int]bool{}, c.fresh, false
		}
		c.readTries[number] = true
	}
	starts, namesPlaces := a == &c.list && c.sendsStart, false
	mine := func() bool {
		if starts && c.forGood && !c.listEnded && c.conn == conn && c.up {
			return true
		}
		if a == &c.mail && c.triesOfARead() != runs.NewestTryAlone && c.readTries[number] && !(c.triesOfARead() == runs.FirstPageEndsTheRead && c.readTaken) {
			return c.conn == conn && c.up
		}
		if c.is(takesBothAnswers) {
			return c.conn == conn && c.up
		}
		if a == &c.receipt && namesPlaces && a.open && (c.is(takesTheAnswerToAnyTry) && receiptAs == c.receiptAs || c.is(takesAnyReceiptForTheNewest)) {
			return c.conn == conn && c.up
		}
		if c.hearsLate() && a.number == number && !isEnd && a != &c.beat {
			return c.conn == conn && c.up
		}
		return c.conn == conn && c.up && (a.open && a.number == number || isEnd || a == &c.list && call == c.listCall && ended == c.listEnded && !(a.outlives && !isEnd)) || c.is(takesOldAnswers) && !(c.conn == conn && c.up)
	}
	named, rights, box := conn, c.rights, c.mailbox
	if c.bend.call != nil && !c.bend.call(c, verb, &named, &rights) {
		a.open = false
		return
	}
	c.o.Call(named, verb, c.o.ContextID(rights), body, func(raw []byte) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if _, err := native.DecodeHeartbeatAnswer(raw); a == &c.beat && err == nil && c.conn == conn && c.up {
			if _, isOut := c.beatsOut[number]; isOut && c.saidGoodbye && (c.is(endsAgainAfterALateBeat) || c.is(endsTwiceAfterALateBeat)) {
				c.endsOnceMore()
				if c.is(endsTwiceAfterALateBeat) {
					time.AfterFunc(time.Second, func() {
						c.mu.Lock()
						defer c.mu.Unlock()
						c.endsOnceMore()
					})
				}
			}
			if _, isOut := c.beatsOut[number]; isOut {
				c.beatAnswered = time.Now()
			}
			delete(c.beatsOut, number)
		}
		if c.dead || c.gone && !a.outlives && !c.goesOn() || !first && !c.is(takesBothAnswers) || a == &c.list && !a.open && c.is(hearsNoTryThatItGaveUp) {
			return
		}
		if r, err := native.DecodeSessionReceiptAnswer(raw); a == &c.receipt {
			namesPlaces = err == nil && r.Result != nil
		}
		if a == &c.mail && a.number == number && c.readTaken && c.waitsForNewer() && c.conn == conn && c.up {
			first = false
			c.endsTheNewerTry(raw, tryFresh, sentAt)
			return
		}
		if a == &c.mail && c.conn == conn && c.up && !(a.open && a.number == number) {
			page, err := native.DecodeSessionMailAnswer(raw)
			if (err != nil || page.Result == nil) && !(c.hearsLate() && a.number == number) {
				first = false
				if err == nil && (c.is(keepsTheWaitOfAnOlderTry) || c.is(readsNoMoreAfterALateWait) || (c.is(holdsLaterReadsForALateWait) || c.is(holdsItsReadsForAWaitHeardBeside))) {
					c.keepsTheWait(page.Refusal)
				}
				return
			}
			if !mine() && page.Result != nil && c.triesOfARead() == runs.FirstPageEndsTheRead {
				c.dropsPage(page.Result, tryFresh, sentAt)
				c.act()
			}
		}
		if !mine() && !(a == &c.beat && !isEnd && first && c.takesALateBeat(number, conn, raw)) {
			if h, err := native.DecodeHeartbeatAnswer(raw); a == &c.beat && c.is(confirmsWhatIsNotSaved) && err == nil && h.Mail != nil && h.Mail.ListRead {
				c.status.ListConfirmedAt = sentAt
			}
			if a == &c.list && c.is(forgetsASignInForAnotherAnswer) {
				clear(c.startTries)
			}
			if a == &c.list && first && (c.is(tellsOfAReplacedList) || c.is(tellsOfAReplacedListTwice)) {
				if r, err := native.DecodeSessionListAnswer(raw); err == nil && r.Refusal != nil && r.Refusal.Code == native.SessionCallRefusalBadRequest {
					c.tell(runs.Told{Kind: runs.ToldCallUnfit, Call: verb})
					if c.is(tellsOfAReplacedListTwice) {
						c.tell(runs.Told{Kind: runs.ToldCallUnfit, Call: verb})
					}
				}
			}
			if a == &c.list && c.replaced[call] && first && c.conn == conn && c.up {
				c.waitsForAReplacedList(raw)
				first = false
			}
			if a == &c.beat && first && c.conn == conn && c.up {
				c.hearsALateBeat(raw, sentAt)
			}
			if (c.is(hearsOlderTriesOnTheMailbox) || c.is(pausesAfterALateOtherMailbox) || c.is(goesOverAtALateHeartbeat) || c.is(goesBackAtALateHeartbeat)) && first && c.conn == conn && c.up {
				c.hearsOfTheMailbox(verb, raw, sentAt)
				if a, err := native.DecodeSessionReceiptAnswer(raw); verb == native.SessionCallVerbReceipt && err == nil && a.Refusal != nil && c.is(pausesAfterALateOtherMailbox) {
					c.hearsHowItWent(boxCall{verb, box}, a.Refusal, nil, sentAt)
				}
				first = false
				c.act()
			}
			first = first && a != &c.receipt
			return
		}
		first = false
		latest := a.number == number
		late := latest && !a.open && c.hearsLate()
		if late {
			a.tries = max(0, a.tries-1)
		}
		c.unreadable, c.askedAt = false, sentAt
		ok, retry, unfit := take(raw)
		if a == &c.list && (c.otherLog != "" && c.is(repeatsAListWithinItsWait) || starts && c.is(repeatsASignInWithinItsWait) || c.replaced[call] && c.is(cutsAHeardWaitShort)) {
			retry = 0
		}
		if a == &c.list && latest && (retry > 0 || unfit) {
			c.refusedTries++
		}
		switch {
		case ok && !latest && a == &c.mail && a.open && c.waitsForNewer():
			a.told, a.since = false, time.Time{}
		case ok:
			waits := a.held
			a.open, a.named, a.notYet, a.told, a.since, a.held = false, false, time.Time{}, false, time.Time{}, time.Time{}
			if time.Now().Before(waits) && !c.is(forgetsTheWaitOfAnotherTry) {
				a.named, a.notYet = true, waits
			}
			a.tries, a.was = 0, max(a.was, a.tries)
			a.number++
		case !latest && retry > 0:
			a.hold(time.Now().Add(c.wait(retry)))
		case !latest:
		case unfit && a == &c.list && !starts && c.owesStart && (c.is(signsInBesideAMalformedList) || c.is(repeatsAMalformedFollow) || c.is(silentAboutAReplacedList)):
			if a.failed(c.rand); c.is(repeatsAMalformedFollow) {
				c.owesStart, c.owesNames = false, false
			}
			if !a.told && !c.is(silentAboutAReplacedList) {
				a.told = true
				c.tell(runs.Told{Kind: runs.ToldCallUnfit, Call: verb})
			}
		case unfit:
			a.open, a.unfit = false, !c.is(repeatsMalformedCalls)
			if c.is(pausesAnewAfterMalformed) {
				a.tries, a.was = 0, 0
			}
			if !a.told && !(a == &c.list && c.otherLog != "" && c.is(silentAboutAListThatGoesOn)) {
				a.told = true
				c.tell(runs.Told{Kind: runs.ToldCallUnfit, Call: verb})
			}
		case retry > 0:
			until := time.Now().Add(c.wait(retry))
			if last := time.Now().Add(longestBeatPause); a == &c.beat && until.After(last) && !c.is(waitsOutALongWaitWithItsBeats) {
				until = last
			}
			if a == &c.beat && c.is(beatsWithinANamedWait) {
				until = time.Now().Add(time.Second)
			}
			if !a.open && !c.hearsLate() && a.notYet.After(until) {
				until = a.notYet
			}
			if !c.is(shortensAnOlderWait) && !c.is(addsItsWaitsUp) && a.held.After(until) {
				until = a.held
			} else if c.is(addsItsWaitsUp) && a.held.After(time.Now()) {
				until = a.held.Add(time.Until(until) + 20*time.Second)
			}
			a.open, a.named, a.notYet, a.held = false, true, until, until
		case a.open || !c.unreadable || c.is(countsATryAsFailedTwice):
			if c.pausesOn() && a == &c.receipt && c.unreadable && c.lowers > 0 {
				if a.tries = min(c.lowers-1, 1); a.tries > 0 && c.is(skipsAPauseOfALowerPlace) {
					a.tries = 2
				}
			}
			a.failed(c.rand)
			if a == &c.mail && c.unreadable && (c.is(readsAnotherMailboxAtOnce) && c.boxAt.After(sentAt) || c.is(readsEachMailboxAtOnce) && !c.boxAt.IsZero()) {
				a.notYet, a.tries = time.Time{}, 0
			}
			a.bad = c.unreadable
		case late:
			a.tries++
		}
		c.wakeAt(a.notYet)
		c.act()
	})
	within := answerWithin
	if verb == "heartbeat" {
		if within = 2 * answerWithin; c.beatsAgainSoon() {
			within = 1500 * time.Millisecond
		}
	}
	c.later(within, func() {
		if a.open && a.number == number && c.conn == conn && c.up && !(a == &c.mail && c.readTaken && c.is(waitsForGoodForTheNewerTry)) {
			if a == &c.receipt && c.pausesOn() && c.lowers > 0 {
				a.tries = 0
			}
			c.countsForOther(a)
			if a.failed(c.rand); !a.named && a != &c.beat && c.countsFromTheSending() {
				if a.notYet = a.notYet.Add(-answerWithin); a.held.After(a.notYet) {
					a.notYet, a.named = a.held, true
				}
			}
			if a == &c.beat && c.beatsAgainSoon() {
				a.notYet = time.Now().Add(time.Duration(min(a.tries, 4)) * 250 * time.Millisecond)
			}
			// The page of the older try was an answer: the pauses begin anew behind the newer one.
			if a == &c.mail && c.readTaken && c.waitsForNewer() {
				a.tries = 0
			}
			c.wakeAt(a.notYet)
		}
	})
}

// waitsForAReplacedList keeps the next list for the wait that the service names to one whose place a sign-in has taken.
func (c *sample) waitsForAReplacedList(raw []byte) {
	r, err := native.DecodeSessionListAnswer(raw)
	if err != nil || r.Refusal == nil || r.Refusal.Code != native.SessionCallRefusalUnavailable || c.is(cutsAHeardWaitShort) || c.is(cutsALateWaitShort) && c.list.open {
		return
	}
	c.list.beginsAnew = c.is(beginsAnewBehindAReplacedWait)
	c.list.hold(time.Now().Add(c.wait(time.Duration(r.Refusal.RetryAfterMs) * time.Millisecond)))
	c.wakeAt(c.list.notYet)
}

// keepsTheWait holds the next read for a wait that the answer to an older try names.
func (c *sample) keepsTheWait(r *native.SessionCallRefusal) {
	if r == nil || r.Code != native.SessionCallRefusalUnavailable {
		return
	}
	a, until := &c.mail, time.Now().Add(c.wait(time.Duration(r.RetryAfterMs)*time.Millisecond))
	if c.is(holdsLaterReadsForALateWait) || c.is(holdsItsReadsForAWaitHeardBeside) {
		c.lateWait = until
		c.wakeAt(until)
		return
	}
	if c.is(readsNoMoreAfterALateWait) {
		until = time.Now().Add(day)
	}
	a.hold(until)
	c.wakeAt(a.notYet)
}

// hold keeps the next try of a call for a wait that the service has named for another one. The longer one of two such waits counts.
func (a *asking) hold(until time.Time) {
	if until.After(a.held) {
		a.held = until
	}
	if !a.open && a.held.After(a.notYet) {
		a.notYet, a.named = a.held, true
	}
}

// countsFromTheSending says that the pause after a call without an answer counts from when it went out, and not from when it was given up.
func (c *sample) countsFromTheSending() bool {
	return c.is(holdsItsReadsForAWaitHeardBeside) || c.waitsForNewer() || c.waitsForItsPlace() || slices.Contains([]string{tellsOfALossBehindARemoval, repeatsAReceiptAfterItsOwnPause, takesTheAnswerToAnyTry, takesAnyReceiptForTheNewest}, c.flaw)
}

// beatsAgainSoon says that a heartbeat goes again before the time of the older one is over, so that its answer can come late.
func (c *sample) beatsAgainSoon() bool {
	return slices.Contains([]string{repeatsItsBeatsSoon, endsAgainAfterALateBeat, endsTwiceAfterALateBeat, asksAtALateHeartbeat, asksAtEachLateHeartbeat, countsALateHeartbeat, countsEachLateHeartbeat, goesOverAtALateHeartbeat, goesBackAtALateHeartbeat}, c.flaw)
}

// takesALateBeat says that this client takes an answer for the one to its last heartbeat, although it had given that one up.
func (c *sample) takesALateBeat(number, conn int, raw []byte) bool {
	a, err := native.DecodeHeartbeatAnswer(raw)
	isHere := c.conn == conn && c.up
	switch {
	case err != nil:
		return false
	case c.is(countsALateBeatOverAConnection):
		c.standsOver = !c.up
		return !isHere
	case c.is(countsALateBeatForANewerOne):
		return isHere && number < c.beat.number
	case c.is(countsALateBeatButNoWait) && a.Refusal != nil && a.Refusal.Code == native.HeartbeatRefusalUnavailable:
		return false
	}
	return isHere && !c.beat.open && number == c.beat.number &&
		slices.Contains([]string{countsEachLateBeat, countsALateBeatButNoWait, takesTheListOfALateBeat, passesOverTheMailOfALateBeat, silentAboutALateMalformedBeat}, c.flaw)
}

// isLateBeat says that a heartbeat which went out then had been given up by now.
func isLateBeat(sent time.Time) bool { return time.Since(sent) > 2*answerWithin }

// hearsALateBeat takes from an answer to an older heartbeat what it says of the list, or that nothing was missing.
func (c *sample) hearsALateBeat(raw []byte, sent time.Time) {
	a, err := native.DecodeHeartbeatAnswer(raw)
	if err != nil || a.Mail == nil || a.Mail.State != native.HeartbeatMailStateKnown || c.base == nil || c.noList || c.owesStart || a.Mail.LogID != c.base.LogID || sent.Before(c.listAt) {
		return
	}
	m, isNone := a.Mail, a.Mail.ListSeq == nil
	switch {
	case c.is(asksAtEachLateHeartbeat), c.is(asksAtALateHeartbeat) && (isNone || *m.ListSeq > c.base.ListSeq):
		if c.reconciles = true; isNone {
			c.restateAt = time.Now()
		}
		c.act()
	case isNone || *m.ListSeq != c.base.ListSeq || m.ListWrite != c.base.Write:
	case c.is(countsALateHeartbeat) && m.MailboxID == c.mailbox && m.Newest[c.env.Session] <= c.given, c.is(countsEachLateHeartbeat):
		c.status.NothingMissingAt = sent
	}
}

// waitsForItsPlace is a client whose first read of a connection waits for a not now, so that a page without a place can come first.
func (c *sample) waitsForItsPlace() bool {
	return c.is(waitsForAPageWithItsPlace) || c.is(sendsNoneAfterANamelessPage)
}

// readsAtTheEndForAReceipt is a client that reads the first page of a connection at the end only where a receipt waits for it.
func (c *sample) readsAtTheEndForAReceipt() bool {
	return c.is(readsAtTheEndForAReceiptAlone) || c.is(waitsAtTheEndForAPageItNeverAsksFor)
}

// hearsLate says that an answer counts also after its try was given up.
func (c *sample) hearsLate() bool { return c.form().HearsLate }

func (c *sample) waitsForNewer() bool {
	return c.is(waitsForTheNewerTry) || c.is(waitsForGoodForTheNewerTry)
}

// endsTheNewerTry takes the answer to a try whose read has had the page of an older one: nothing waits for that try any more.
func (c *sample) endsTheNewerTry(raw []byte, fromStart bool, sent time.Time) {
	c.mail.open, c.mail.tries, c.mail.notYet, c.mail.named = false, 0, c.mail.held, c.mail.held.After(time.Now())
	if page, err := native.DecodeSessionMailAnswer(raw); err == nil {
		c.keepsTheWait(page.Refusal)
		if page.Result != nil {
			c.dropsPage(page.Result, fromStart, sent)
		}
	}
	c.act()
}

func (a *asking) may() bool {
	return (!a.open || a.beside) && !a.unfit && !time.Now().Before(a.notYet)
}

func (c *sample) act() {
	if c.dead {
		return
	}
	if c.is(signsInBeforeItSaves) && c.up && !c.stopping && c.owesStart {
		c.sendList()
	}
	c.saveNext()
	c.giveNext()
	c.tellStandstill()
	if !c.up {
		return
	}
	if c.stopping {
		c.endListOnce()
		if !c.gone {
			c.finishEnd()
		}
		if c.gone && c.is(repeatsAReceiptAfterTheEnd) {
			c.receipt.open, c.receipt.notYet = false, time.Time{}
			c.sendReceipt()
		}
		if c.gone && !c.goesOn() {
			return
		}
	}
	if !c.is(readsBeforeThePresence) {
		c.sendBeat()
	}
	c.sendList()
	c.sendRead()
	c.sendRefusals()
	c.sendReceipt()
	c.sendBeat()
}

func (c *sample) queue(news runs.News, then func()) {
	c.saves = append(c.saves, &saving{news: news, then: then})
}

func (c *sample) saveNext() {
	if c.saveOpen || len(c.saves) == 0 || time.Now().Before(c.saves[0].notYet) {
		return
	}
	if c.is(savesWaitingListsTogether) || c.is(silentAboutATimeOff) || c.is(passesOverALossBehindAnOwnEnd) || c.is(tellsALossThatIsOver) {
		c.joinsLists()
	}
	s := c.saves[0]
	c.saveOpen = true
	news := s.news
	if c.bend.save != nil && !c.bend.save(c, &news) {
		return
	}
	c.o.Save(news, func(err error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.dead {
			return
		}
		c.saveOpen = false
		if err != nil {
			if c.noList && s.news.ListAskIsOver && s.news.List == nil && !c.is(savesAnOldCompletion) {
				// The mark still stands, so nothing has to set it again.
				c.marked, c.saves = true, slices.DeleteFunc(c.saves[1:], func(s *saving) bool { return s.news.ListWasAsked })
				c.act()
				return
			}
			s.notYet = time.Now().Add(offFor)
			if c.is(savesAgainAtOnce) {
				s.notYet = time.Now().Add(time.Second)
			}
			if c.is(neverSavesAgain) {
				c.saves = c.saves[1:]
				return
			}
			c.wakeAt(s.notYet)
			c.asksBehindTheSaves()
			return
		}
		c.saves = c.saves[1:]
		if s.news.List != nil {
			c.savedTopics = s.news.List.Topics
		}
		if s.then != nil {
			s.then()
		}
		c.asksBehindTheSaves()
		c.act()
	})
}

// joinsLists makes one save of the lists that wait behind each other: the last word on a topic counts.
func (c *sample) joinsLists() {
	lacked := map[string]bool{}
	for len(c.saves) > 1 {
		a, b := c.saves[0].news, c.saves[1].news
		if a.List == nil || b.List == nil || a.FollowsGone || a.ListWasAsked || a.ListAskIsOver || a.PathChangeSaved != "" {
			return
		}
		for _, topic := range c.savedTopics {
			lacked[topic] = lacked[topic] || !slices.Contains(a.List.Topics, topic)
		}
		if c.is(passesOverALossBehindAnOwnEnd) {
			b.TakenOff = slices.DeleteFunc(slices.Clone(b.TakenOff), func(w runs.TopicWord) bool { return lacked[w.Topic] })
		}
		for _, topic := range b.List.Topics {
			if c.is(tellsALossThatIsOver) && !slices.Contains(a.List.Topics, topic) {
				b.TakenOff = append(b.TakenOff, runs.TopicWord{Topic: topic, Reason: "changed_elsewhere"})
			}
		}
		without := func(words []runs.TopicWord) []runs.TopicWord {
			return slices.DeleteFunc(slices.Clone(words), func(w runs.TopicWord) bool {
				return slices.ContainsFunc(slices.Concat(b.TakenOff, b.TakenOn), func(x runs.TopicWord) bool { return x.Topic == w.Topic })
			})
		}
		off := without(a.TakenOff)
		if !c.is(tellsALossThatIsOver) {
			isBack := func(w runs.TopicWord) bool {
				return w.Reason == "changed_elsewhere" && slices.Contains(b.List.Topics, w.Topic)
			}
			for _, w := range off {
				if isBack(w) && !c.is(silentAboutATimeOff) {
					b.TakenOn = append(b.TakenOn, w)
				}
			}
			off = slices.DeleteFunc(off, isBack)
		}
		b.TakenOff, b.TakenOn = slices.Concat(off, b.TakenOff), slices.Concat(without(a.TakenOn), b.TakenOn)
		b.Answered, b.Changes, b.Missing = slices.Concat(a.Answered, b.Answered), slices.Concat(a.Changes, b.Changes), slices.Concat(a.Missing, b.Missing)
		b.Refused = slices.Concat(slices.DeleteFunc(slices.Clone(a.Refused), func(w runs.TopicWord) bool {
			return slices.ContainsFunc(b.Refused, func(x runs.TopicWord) bool { return x.Topic == w.Topic })
		}), b.Refused)
		b.ProjectRecord = cmp.Or(b.ProjectRecord, a.ProjectRecord)
		first, second := c.saves[0].then, c.saves[1].then
		c.saves[1].news, c.saves[1].notYet, c.saves[1].then = b, c.saves[0].notYet, func() {
			for _, then := range []func(){first, second} {
				if then != nil {
					then()
				}
			}
		}
		c.saves = c.saves[1:]
	}
}

// asksBehindTheSaves asks the host once no earlier save strikes a change any more: it would name one that is answered.
func (c *sample) asksBehindTheSaves() {
	strikes := slices.ContainsFunc(c.saves, func(s *saving) bool { return len(s.news.Answered) > 0 })
	if c.askNext == nil || strikes || c.holdsItsQuestion() {
		return
	}
	ask := c.askNext
	c.askNext = nil
	ask()
}

func (c *sample) numbersOf(id string) (n int) {
	for _, x := range c.reading {
		if x.id == id {
			n++
		}
	}
	return n
}

func (c *sample) isOpen(id string) bool {
	return slices.ContainsFunc(c.row, func(i *item) bool { return i.open && i.id == id })
}

func (c *sample) openCount() int {
	n := 0
	for _, i := range c.row {
		if i.open {
			n++
		}
	}
	return n
}

func (c *sample) waits() bool {
	return slices.ContainsFunc(c.row, func(i *item) bool { return !i.open })
}

func (c *sample) dropWaiting() {
	c.row = slices.DeleteFunc(c.row, func(i *item) bool {
		if !i.open && i.give.Gap != nil {
			delete(c.gaps, i.give.Gap.GapID)
			c.pastGaps = c.pastGaps && c.is(endsTheMarkOverADroppedGap)
		}
		return !i.open
	})
}

func (c *sample) reset() {
	if !c.fresh {
		c.leftOffAt = c.number
	}
	c.fresh, c.freshAt, c.freshOther, c.anewForWord, c.more = true, time.Now(), time.Now(), false, false
	if !c.is(forgetsDroppedNumbers) {
		c.reach = max(c.reach, c.number, c.through.seq)
	}
	c.number = 0
}

func (c *sample) allPutOff(row []*item) bool {
	return !slices.ContainsFunc(row, func(i *item) bool { return !i.open && c.offTill[i.id].IsZero() })
}

func (c *sample) giveNext() {
	for c.up && !c.heldAtSignIn && (!c.stopping && !c.asked.Load() || c.is(givesAfterStop)) {
		at := slices.IndexFunc(c.row, func(i *item) bool { return !i.open })
		if last := len(c.row) - 1; at >= 0 && c.is(givesTheNewestFirst) && !c.row[last].open {
			at = last
		}
		if gap := slices.IndexFunc(c.row, func(i *item) bool { return !i.open && i.give.Gap != nil }); gap > at && (c.is(givesAGapFirst) && c.allPutOff(c.row[at:gap]) || c.is(givesAGapAtOnce) && !time.Now().Before(c.offTill[c.row[gap].id])) {
			at = gap
		}
		if copied := slices.IndexFunc(c.row, func(i *item) bool { return !i.open && i.give.Gap == nil }); copied > at && c.is(givesAPageBeforeItsGap) {
			at = copied
		}
		if at < 0 || c.openCount() >= mostOpen && !c.is(givesTooMany) {
			return
		}
		next := c.row[at]
		if _, off := c.offTill[next.id]; off && next.give.Gap == nil && !c.is(comesAgainBesideALaterOne) && slices.ContainsFunc(c.row, func(i *item) bool {
			return i.open && c.standsBehind(i, next) && c.givenBox[i.id] == c.mailbox
		}) {
			return
		}
		if c.is(givesTheLowerNumberFirst) {
			for _, i := range c.row {
				if _, off := c.offTill[i.id]; off && !i.open && i.give.Gap == nil && next.give.Gap == nil && i.at.seq < next.at.seq {
					next = i
				}
			}
		}
		if left := time.Until(c.offTill[next.id]); left > 0 && !c.is(givesAgainAtOnce) {
			return
		} else if left > 0 {
			delete(c.offTill, next.id)
			c.later(time.Second, func() {})
			return
		}
		next.open, next.givenAt, next.stay = true, time.Now(), c.stays
		if c.is(tellsOfALongCall) {
			c.later(silentAfter+time.Second, func() {})
		}
		before := c.given
		c.givenBox[next.id] = c.mailbox
		c.given = max(c.given, next.at.seq, c.shownAs[next.id])
		if last := c.row[len(c.row)-1]; c.is(namesBufferedCopies) {
			c.given = max(c.given, last.at.seq)
		}
		if next.give.Gap != nil && c.is(confirmsOnDelivery) {
			c.gaps[next.give.Gap.GapID] = gapSaved
		}
		if why := next.give.Unreadable; why != nil && c.is(refusesBeforeTheSave) {
			c.refuses(next.id, reason(native.RefuseKindUnreadable, 0), next.at.seq)
		}
		give := next.give
		if c.bend.give != nil {
			c.bend.give(c, &give)
		}
		if !c.o.Give(give, c.putOffs, func(a runs.Answer) int { return c.answered(next, a) }) {
			c.given = before
			c.putOff(next)
			return
		}
	}
}

// standsBehind says that an open message or gap comes after this message. A gap stands in the row before the copies of its page, whatever its
// number says (rule 9).
func (c *sample) standsBehind(i, next *item) bool {
	if i.give.Gap != nil && !c.is(countsAGapByItsLastNumber) {
		return slices.Index(c.row, i) > slices.Index(c.row, next)
	}
	return i.number() > next.number()
}

func (c *sample) answered(i *item, a runs.Answer) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead || !i.open {
		return c.putOffs
	}
	if a == runs.NotNow || a == runs.Never && i.give.Mail == nil && !(i.give.Gap != nil && c.is(takesNeverForASavedGap)) && !(i.give.Unreadable != nil && c.is(refusesAfterNever)) {
		c.firstPage = c.firstPage || c.is(putOffEndsTheWait)
		c.putOff(i)
		c.act()
		return c.putOffs
	}
	c.row = slices.DeleteFunc(c.row, func(x *item) bool { return x == i })
	delete(c.offSince, i.id)
	switch {
	case i.give.Gap != nil:
		c.gaps[i.give.Gap.GapID] = gapSaved
		c.endMark()
	case i.give.Unreadable != nil && c.is(passesUnreadable):
		c.finish(i.id)
	case i.give.Unreadable != nil && i.give.Unreadable.Newer:
		c.refuses(i.id, reason(native.RefuseKindNewerFormat, c.sendable(i.give.Unreadable.Format)), c.numberHere(i))
	case i.give.Unreadable != nil:
		c.refuses(i.id, reason(native.RefuseKindUnreadable, 0), c.numberHere(i))
	case a == runs.Never:
		c.refuses(i.id, reason(native.RefuseKindHostRefused, 0), c.numberHere(i))
	default:
		c.finish(i.id)
		if at := (&native.SessionHandled{LogID: i.at.logID, LogSeq: i.at.logSeq, MessageID: i.id}); c.handled == nil || at.LogID == c.handled.LogID && at.LogSeq > c.handled.LogSeq || at.LogID != c.handled.LogID && (at.LogID == c.log || c.is(namesTheOlderLog)) {
			if c.handled = at; c.pageNamed != nil && (c.is(knowsWhatThePageNamed) && *c.pageNamed == *at || c.is(takesOlderOnesForNamed) && c.pageNamed.LogID == at.LogID && c.pageNamed.LogSeq >= at.LogSeq || c.is(takesEachForNamed)) {
				c.told = at
			}
		}
	}
	c.act()
	return c.putOffs
}

func (c *sample) sendable(format float64) uint64 {
	if c.is(roundsTheFormat) {
		return uint64(min(format, native.JSONSequenceMax))
	}
	if format != math.Trunc(format) || format > native.JSONSequenceMax {
		return 0
	}
	return uint64(format)
}

func reason(kind string, format uint64) native.SessionRefuseReason {
	return native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: kind}, Format: format}
}

// passes marks one number of a message as done, whose others still wait.
func (c *sample) passes(seq uint64) {
	for i := range c.reading {
		if c.reading[i].seq == seq {
			c.reading[i].done = true
		}
	}
}

func (c *sample) finish(id string) {
	c.done[id] = true
	if c.is(knowsByNumber) {
		delete(c.done, id)
	}
	for i := range c.reading {
		if c.reading[i].id == id {
			c.reading[i].done = true
		}
	}
}

type offPlace struct {
	box string
	seq uint64
}

func (c *sample) putOff(i *item) {
	c.putOffs++
	i.open = false
	till := time.Now().Add(offFor)
	if i.give.Gap != nil && c.is(readsBesideAPutOffGap) {
		till = till.Add(time.Second)
	}
	c.offTill[i.id] = till
	if _, ok := c.offSince[i.id]; !ok {
		c.offSince[i.id] = time.Now()
		c.offAt[i.id] = offPlace{i.box, i.at.seq}
		c.later(silentAfter+time.Second, func() {})
	}
	c.wakeAt(till)
	if c.is(neverGivesAgain) {
		c.row = slices.DeleteFunc(c.row, func(x *item) bool { return x == i })
		return
	}
	if c.is(readsAnewAfterEachNotNow) {
		c.dropWaiting()
		c.reset()
		c.offWait = till
		return
	}
	if i.give.Gap == nil && i.box == c.mailbox && i.stay != c.stays && (c.is(leavesAnEarlierStay) || c.is(forgetsAnEarlierStay)) {
		c.row = slices.DeleteFunc(c.row, func(x *item) bool { return x == i })
		if delete(c.offSince, i.id); c.is(leavesAnEarlierStay) {
			c.dropWaiting()
			c.misses(i.id, c.mailbox, i.at.seq, false)
			c.offWait = till
		}
		return
	}
	moved := i.box != "" && i.box != c.mailbox
	if moved && i.numbers[c.mailbox] == 0 && !c.is(givesAgainFromMemory) {
		c.row = slices.DeleteFunc(c.row, func(x *item) bool { return x == i })
		delete(c.offSince, i.id)
		return
	}
	if i.conn == c.conn && !c.fresh && (!moved || c.is(givesAgainFromTheMailboxBefore)) || c.is(givesAgainFromMemory) {
		return
	}
	var gaps []*item
	for _, x := range c.row {
		if _, off := c.offSince[x.id]; off && x.give.Gap != nil && !x.open && !moved && !c.is(forgetsAPutOffGap) {
			gaps = append(gaps, x)
		}
	}
	c.dropWaiting()
	for _, x := range gaps {
		c.gaps[x.give.Gap.GapID] = gapGiven
	}
	if c.is(losesAPutOffGap) {
		gaps = nil
	}
	c.row = append(gaps, c.row...)
	if c.is(asksFromItsOldNumber) {
		c.more = true
		return
	}
	c.reset()
	if c.firstPage || c.waitsForItsPlace() || c.readsAtTheEndForAReceipt() {
		c.offWait = till
	}
}

// numberHere is the number of a message in the present mailbox, or 0 where that one has not shown it.
func (c *sample) numberHere(i *item) uint64 {
	if i.box == c.mailbox || c.is(refusesTheOldNumber) {
		return i.at.seq
	}
	return i.numbers[c.mailbox]
}

func (c *sample) refuses(id string, why native.SessionRefuseReason, seq uint64) {
	if !c.is(refusesTheOldNumber) {
		for _, n := range c.reading {
			if n.id == id {
				seq = n.seq
			}
		}
	}
	if c.passedOpen[id] {
		c.reading = slices.DeleteFunc(c.reading, func(n numbered) bool { return n.id == id })
	}
	if !c.belongs(id, seq) || c.passedOpen[id] {
		seq = 0
	}
	if c.is(refusesUnderAnyNumber) || c.is(refusesUnderADroppedNumber) {
		seq = c.highestOf[id]
	}
	c.refusals[id] = &refusing{reason: why, seq: seq}
	c.refusesUnderADropped(id)
}

// refusesUnderADropped gives a refusal without a number the one that only a dropped copy has shown, for a client that holds its place there.
func (c *sample) refusesUnderADropped(id string) {
	seq := c.dropped[inBox{c.mailbox, id}]
	if r := c.refusals[id]; r.seq == 0 && c.is(holdsItsPlaceForADroppedNumber) && c.holdsForADropped(id, seq) {
		r.seq = seq
	}
}

func (c *sample) sendRefusals() {
	if c.is(holdsRefusalsWithoutAList) && c.noList {
		return
	}
	if !c.firstPage && !c.is(refusesAtOnce) || c.mailbox == "" || c.pagesOwed > 0 && !c.stopping {
		return
	}
	for _, id := range slices.Sorted(maps.Keys(c.refusals)) {
		r := c.refusals[id]
		if c.fresh && r.seq > c.leftOffAt && !c.is(refusesAheadOfItsReading) {
			continue
		}
		if r.over || r.seq == 0 || !r.may() || c.isAtRest(r) || c.waitsForOther(native.SessionCallVerbRefuse, c.mailbox) || !c.belongs(id, r.seq) {
			continue
		}
		request := native.SessionRefuseRequest{RequestID: c.nextID(), MailboxID: c.mailbox, Session: c.env.Session, Seq: r.seq, Reason: r.reason}
		if c.bend.refuse != nil {
			c.bend.refuse(c, &request)
		}
		body, err := native.EncodeSessionRefuseRequest(request)
		sent := time.Now()
		r.goesTo = boxCall{native.SessionCallVerbRefuse, request.MailboxID}
		c.send(&r.asking, native.SessionCallVerbRefuse, body, err, func(raw []byte) (bool, time.Duration, bool) {
			a, err := native.DecodeSessionRefuseAnswer(raw)
			err = cmp.Or(err, c.contradicts(a.Refusal, request.MailboxID))
			c.hearsHowItWent(boxCall{native.SessionCallVerbRefuse, request.MailboxID}, a.Refusal, err, sent)
			if done, retry, unfit := c.refused(a.Refusal, err); !done {
				return false, retry, unfit
			}
			if a.Refusal == nil && a.Result.Status == native.SessionRefuseStatusNotHere && c.is(waitsForRefused) {
				return false, 0, false
			}
			if a.Refusal == nil && r.seq != request.Seq && !c.is(settlesARefusalOnce) {
				c.passes(request.Seq)
				return true, 0, false
			}
			if a.Refusal == nil {
				r.over, r.answered = true, append(r.answered, request.Seq)
				if c.is(namesTheRefused) {
					c.handled = &native.SessionHandled{LogID: c.first.LogID, LogSeq: r.seq + 1_000_000, MessageID: id}
				}
				c.finish(id)
			}
			return true, 0, false
		})
	}
}

var errContradicts = errors.New("the answer contradicts its call")

// contradicts says that an answer other_mailbox makes no sense for a call that named this mailbox, or none (rule 11).
func (c *sample) contradicts(r *native.SessionCallRefusal, named string) error {
	if r == nil || r.Code != native.SessionCallRefusalOtherMailbox || r.MailboxID != named && named != "" || c.is(goesByAnOtherMailboxThatIsNone) {
		return nil
	}
	return errContradicts
}

func (c *sample) refused(r *native.SessionCallRefusal, err error) (done bool, retry time.Duration, unfit bool) {
	c.unreadable = err != nil
	switch {
	case err != nil:
		return false, 0, false
	case r == nil:
		return true, 0, false
	case r.Code == native.SessionCallRefusalUnavailable:
		return false, time.Duration(r.RetryAfterMs) * time.Millisecond, false
	case r.Code == native.SessionCallRefusalOtherMailbox:
		if c.mailbox == "" || !c.askedAt.Before(c.boxAt) {
			switch {
			case r.MailboxID == c.mailbox:
			case c.is(waitsForThePageAfterOther), c.is(countsEachCallAfterOther), c.is(countsEachLostCallTwice):
				c.pagesOwed = 1
			case c.is(waitsForASecondPageAfterOther):
				c.pagesOwed = 2
			}
			c.namesMailbox(r.MailboxID)
		} else if r.MailboxID != c.mailbox {
			c.hearsAnOldWord()
		}
		return true, 0, false
	case r.Code == native.SessionCallRefusalNoList, r.Code == native.SessionCallRefusalListTooLarge:
		return true, 0, false
	}
	return false, 0, true
}

type boxCall struct{ verb, box string }

// otherRow counts the answers other_mailbox to one kind of call for one mailbox (rule 2).
type otherRow struct {
	n             int
	heard, notYet time.Time
}

func (c *sample) hearsHowItWent(named boxCall, r *native.SessionCallRefusal, err error, sent time.Time) {
	switch {
	case err != nil || named.box == "":
	case r == nil:
		delete(c.others, named)
	case r.Code == native.SessionCallRefusalOtherMailbox:
		row := c.others[named]
		if row == nil {
			row = &otherRow{}
			c.others[named] = row
		}
		if row.n == 0 || !sent.Before(row.heard) {
			row.n++
		}
		p := pauses[min(row.n, len(pauses))-1]
		row.heard, row.notYet = time.Now(), time.Now().Add(p+time.Duration(c.rand.Int64N(int64(p)/4)))
		if named.verb != native.SessionCallVerbMail {
			c.awaitsPage, c.awaitsSince = c.is(holdsReceiptsForThatPage) || c.is(waitsForABeatAfterOther), row.heard
		}
		c.wakeAt(row.notYet)
	}
}

// countsForOther takes a call that is given up or cut off into the pauses after other_mailbox: nobody has said how it went (rule 2).
func (c *sample) countsForOther(a *asking) {
	row := c.others[a.goesTo]
	if row == nil || !a.open || !c.is(countsEachCallAfterOther) && !c.is(countsEachLostCallTwice) {
		return
	}
	if row.n++; c.is(countsEachLostCallTwice) {
		row.n++
	}
	p := pauses[min(row.n, len(pauses))-1]
	row.notYet = a.sentAt.Add(p + time.Duration(c.rand.Int64N(int64(p)/4)))
	c.wakeAt(row.notYet)
}

func (c *sample) waitsForOther(verb, box string) bool {
	row := c.others[boxCall{verb, box}]
	switch {
	case row == nil || c.stopping:
		return false
	case c.is(neverAsksAgainAfterOther):
		return true
	case c.is(repeatsAReceiptAfterOther) && verb == native.SessionCallVerbReceipt, c.is(repeatsARefusalAfterOther) && verb == native.SessionCallVerbRefuse, c.is(repeatsAReadAfterOther) && verb == native.SessionCallVerbMail,
		c.is(takesAReceiptForARepeat) && verb == native.SessionCallVerbReceipt && (c.receipt.tries > 0 || c.receipt.named):
		return false
	}
	return time.Now().Before(row.notYet)
}

func (c *sample) namesMailbox(id string) {
	if c.returns() && c.mailbox != "" && id != c.mailbox && c.left[id] {
		c.asksForARead()
		if c.boxAsks = c.gapsAsked; c.boxAsks {
			if c.reachAtWord = c.reach; !c.askedAt.Before(c.pageAt) {
				c.pageWait = time.Time{}
			}
		}
		return
	}
	c.otherMailbox(id)
}

func (c *sample) otherMailbox(id string) {
	if id == c.mailbox {
		return
	}
	first := c.mailbox == "" && c.given == 0 && len(c.reading) == 0
	if !first {
		c.boxAt = time.Now()
	}
	if c.left == nil {
		c.left = map[string]bool{}
	}
	c.left[c.mailbox] = true
	c.stays++
	if c.is(forgetsAReceiptWithItsMailbox) {
		c.receipt.since = time.Time{}
	}
	c.openReach = 0
	for _, i := range c.row {
		if i.open && i.box == id {
			c.openReach = max(c.openReach, i.at.seq)
		}
		if i.open {
			c.openReach = max(c.openReach, i.numbers[id])
		}
	}
	if c.mailbox == "" && c.is(endsAWaitAtTheFirstMailbox) {
		c.mail.notYet, c.mail.named, c.pageWait = time.Time{}, false, time.Time{}
	}
	for at, x := range c.missed {
		if at.box == id {
			x.foreign, x.owed, x.isTaken = true, !x.isEntry && !x.isKnown, false
			c.missed[at] = x
		}
	}
	if first {
		c.mailbox = id
		return
	}
	if c.offWait = (time.Time{}); !c.is(keepsAWaitOfAnotherMailbox) {
		c.pageWait = time.Time{}
	}
	if c.sent = 0; !c.is(takesTheAnsweredPlaceAlong) {
		c.answeredPlace = native.SessionPlace{}
	}
	leaves := c.mailbox
	c.mailbox, c.floor, c.reach, c.through, c.confirmed, c.known, c.reading, c.given = id, numbered{}, 0, numbered{}, 0, false, nil, 0
	c.pagedBox = ""
	c.furthest = 0
	c.number, c.lostUpTo = 0, 0
	c.leftOffAt = 0
	clear(c.shownAs)
	clear(c.showsAt)
	c.droppedGaps = nil
	c.dropWaiting()
	c.reset()
	c.waitsForPage()
	c.reach = 0
	if c.is(forgetsOpenCalls) {
		c.row = nil
	}
	for _, r := range c.refusals {
		if r.answered = nil; !r.over {
			c.rests(r, leaves)
			r.seq, r.tries = 0, 0
			r.renew()
			if !c.is(waitsForARefusalOfAnOldMailbox) {
				r.since = time.Time{}
			}
		}
	}
}

// rests notes the pause of a refusal without an answer whose mailbox is left: a page can name that one again.
func (c *sample) rests(r *refusing, leaves string) {
	if !c.is(keepsARefusalsPause) && !c.is(keepsARefusalsPauseInEachMailbox) || r.seq == 0 {
		return
	}
	until := r.notYet
	if r.open {
		until = r.sentAt.Add(answerWithin + time.Duration(c.rand.Int64N(int64(answerWithin)/4)))
	}
	if r.restsIn == nil {
		r.restsIn = map[string]time.Time{}
	}
	r.restsIn[leaves] = until
	c.wakeAt(until)
}

func (c *sample) isAtRest(r *refusing) bool {
	if c.is(keepsARefusalsPauseInEachMailbox) {
		return slices.ContainsFunc(slices.Collect(maps.Values(r.restsIn)), func(until time.Time) bool { return time.Now().Before(until) })
	}
	return time.Now().Before(r.restsIn[c.mailbox])
}

func (c *sample) readsFor() string {
	switch {
	case !c.firstPage:
		return "first page"
	case c.fresh:
		return "put off"
	case c.more:
		return "more"
	case c.gapsAsked:
		return "gap"
	case c.reach > c.number:
		return "higher number"
	}
	return "again"
}

// readsOnForARefusal says that a page which is to come may show a refused message, and that its refusal can still go before the end.
func (c *sample) readsOnForARefusal() bool {
	if !c.forGood && !c.stopsForRefusals() || !c.more && !c.fresh || c.is(readsNoFurtherAtTheEnd) {
		return false
	}
	if c.is(readsOnAtTheStop) || c.is(readsOnForItsReceipt) && c.more {
		return true
	}
	for _, r := range c.refusals {
		if !r.over && r.seq > c.number && !r.notYet.After(c.endBy) && !(r.unfit && c.nextBeat.After(c.endBy)) {
			return true
		}
	}
	return false
}

// stopsForRefusals is a client that waits for its refusals also as the program stops.
func (c *sample) stopsForRefusals() bool {
	return c.is(waitsForItsRefusalsAtTheStop) || c.is(readsOnAtTheStop)
}

// endsUnderAnotherLog says that the session ends for good while another log alone asks for a sign-in.
func (c *sample) endsUnderAnotherLog() bool {
	return c.forGood && (c.owesStart || c.otherLog != "") && c.first != nil && !c.owesNames && !c.owesRights && !c.noList && !c.recovers
}

func (c *sample) readsWithoutAList() bool {
	return c.forGood && !c.firstPage && (c.is(readsForTheEndWithoutAList) && c.noList || c.is(readsForTheEndWithoutItsRights) && c.owesRights && !c.list.open)
}

// awaitsItsRights is a client that lets the end wait for the list under new rights that is out.
func (c *sample) awaitsItsRights() bool {
	isOver := c.listAnswered || c.list.named || c.list.unfit
	if c.firstPage || !c.owesRights || isOver && !c.is(waitsOnAfterTheAnswerToItsRights) {
		return false
	}
	switch c.flaw {
	case waitsOnAfterTheAnswerToItsRights:
		return c.owesAReceipt()
	case waitsForTheListOfItsRights, readsForTheEndWithoutItsRights:
		return c.list.open && c.owesAReceipt()
	case waitsOnForTheListOfItsRights:
		return (c.list.open || c.list.tries > 0) && c.owesAReceipt()
	case waitsForItsRightsWithoutAReceipt:
		return c.list.open
	}
	return false
}

func (c *sample) signInHoldsTheRead() bool {
	switch {
	case c.readsWithoutAList(), c.is(readsOnForItsReceipt) && c.endsUnderAnotherLog() && c.more:
		return false
	case c.endsUnderAnotherLog() && !c.firstPage:
		return c.list.open && !c.is(readsForTheEndAtOnce) && !c.is(readsTwiceForTheEnd) || c.startIsOut() && c.is(readsNothingBehindALostSignIn)
	}
	return c.owesStart || c.owesRights || c.noList || c.otherLog != ""
}

func (c *sample) sendRead() {
	if c.is(readsBeforeTheSignIn) && c.owesStart && c.mail.may() && c.mail.number <= 1 {
		body, err := native.EncodeSessionMailRequest(native.SessionMailRequest{RequestID: c.nextID()})
		c.send(&c.mail, native.SessionCallVerbMail, body, err, func([]byte) (bool, time.Duration, bool) { return true, 0, false })
		return
	}
	again := c.is(readsTwiceForTheEnd) && c.readForTheEnd && c.firstPage && !c.startIsOut() && c.mail.may()
	if again {
		c.readForTheEnd = false
		c.asksForARead()
	}
	if !again && ((c.stopping || c.asked.Load()) && c.firstPage && !c.is(readsAfterStop) && !c.readsOnForARefusal() && !(c.is(readsOnceMoreAtTheStop) && c.pagedBox != c.mailbox && c.handled != c.told) && !(c.stopsForRefusals() && c.pagedBox != c.mailbox && c.owesARefusal()) || c.signInHoldsTheRead() || c.adding && !c.readsWithoutAList() || c.heldAtSignIn || !c.mail.may()) {
		return
	}
	if c.is(readsNothingAfterTheStop) && c.stopping {
		return
	}
	if c.readsAtTheEndForAReceipt() && c.stopping && !c.firstPage && (!c.owesAReceipt() || c.is(waitsAtTheEndForAPageItNeverAsksFor) && !c.offWait.IsZero()) {
		return
	}
	switch now := time.Now(); {
	case (c.is(holdsLaterReadsForALateWait) && c.mail.tries == 0 || c.is(holdsItsReadsForAWaitHeardBeside)) && now.Before(c.lateWait), c.is(holdsItsConnectionWhileTheMailWaits) && !c.firstPage && now.Before(c.nextBeat) && now.Before(c.mailTill),
		c.keptList && !c.firstPage && (c.list.open || c.list.unfit || now.Before(c.list.notYet)):
		return
	}
	if c.is(readsAhead) && c.waits() || c.is(readsAfterStop) && c.stopping {
		c.asksForARead()
	}
	if c.is(letsItsListsTakeAllPlaces) && c.idleLists.isOver() || time.Now().Before(c.idleReads.till) {
		return
	}
	atOnce := c.afterRecovery && !c.is(waitsForANotNowAfterARecovery)
	inFull := c.afterRecovery && !c.is(waitsForAFullRowAfterARecovery)
	atOnce = atOnce || c.anewForLate && c.fresh
	if (c.is(waitsForASlotAfterAFailedRead) && c.mail.tries > 0 || c.is(waitsForASlotAtAnotherMailbox) && c.boxAsks) && c.openCount() >= mostOpen {
		return
	}
	if c.firstPage && (c.waits() && !c.stopping && !c.is(readsAhead) && !(c.is(readsBesideAPutOffGap) && c.fresh) && !atOnce || c.openCount() >= mostOpen && !c.fresh && !c.boxAsks && !c.is(readsWithAFullRow) && !c.is(readsAhead) && !inFull) {
		return
	}
	if time.Now().Before(c.pageWait) && !c.is(readsBeforeTheWait) || time.Now().Before(c.offWait) && !atOnce {
		return
	}
	c.readsAtAWord()
	if !c.fresh && !c.more && c.reach <= c.number && !c.gapsAsked && !c.owesAWord() {
		return
	}
	if c.is(waitsForTheHeartbeat) && c.firstPage && !c.more && !c.fresh && c.nextBeat.Sub(time.Now()) < heartbeatEvery-time.Second {
		return
	}
	request := native.SessionMailRequest{RequestID: c.nextID()}
	if !c.fresh {
		request.After = map[string]uint64{c.env.Session: c.number}
	}
	if reach := max(c.reach, c.openReach); c.mailbox != "" && reach > 0 && !c.is(readsWithoutReach) {
		request.Reach = reach
	}
	if len(request.After) > 0 || request.Reach > 0 {
		request.MailboxID = c.mailbox
	}
	if c.returns() && c.boxAsks {
		request.MailboxID, request.After, request.Reach = "", nil, 0
	}
	if !(c.returns() && c.boxAsks) && c.waitsForOther(native.SessionCallVerbMail, request.MailboxID) && (c.firstPage || !c.is(namesTheMailboxInAFirstRead)) {
		if c.firstPage && !(c.fresh && c.is(countsEachCallAfterOther)) || c.is(waitsWithAFirstRead) {
			return
		}
		request.MailboxID, request.After, request.Reach = "", nil, 0
	}
	if c.bend.mail != nil {
		c.bend.mail(c, &request)
	}
	c.reads[c.readsFor()]++
	if c.mail.tries == 0 && !c.mail.named {
		c.readsAt = append(c.readsAt, time.Now())
	}
	body, err := native.EncodeSessionMailRequest(request)
	sent := time.Now()
	if c.is(countsFromItsFirstRead) && !c.readSinceThen && !c.wantsSince.IsZero() {
		c.wantsSince = sent
		c.later(silentAfter+time.Millisecond, func() {})
	}
	c.readSinceThen, c.readForTheEnd = true, c.endsUnderAnotherLog()
	c.mail.goesTo = boxCall{native.SessionCallVerbMail, request.MailboxID}
	c.send(&c.mail, native.SessionCallVerbMail, body, err, func(raw []byte) (bool, time.Duration, bool) {
		a, err := native.DecodeSessionMailAnswer(raw)
		err = cmp.Or(err, c.contradicts(a.Refusal, request.MailboxID))
		if err == nil && a.Refusal != nil && a.Refusal.Code == native.SessionCallRefusalNoList {
			c.reconciles = true
			if c.is(asksAfterTheFirstPauseOfNoList) || c.is(asksAtOnceInThePauseAfterChanged) {
				c.listAfter = time.Time{}
			}
			if !c.is(asksForTheListAtOnce) && !c.is(asksAtOnceInThePauseAfterChanged) && !c.noList && !c.list.open {
				till := c.list.notYet
				if c.is(forgetsTheTimeOfTheList) {
					c.list.held = time.Time{}
				}
				c.list.tries = c.mail.tries
				c.list.failed(c.rand)
				c.list.tries = 0
				if till.After(time.Now()) && !c.is(forgetsTheTimeOfTheList) {
					c.list.notYet, c.list.named = till, true
				}
				c.list.named = c.list.named || c.is(waitsOverAConnectionAfterNoList)
				c.wakeAt(c.list.notYet)
			}
			return false, 0, false
		}
		if a.Refusal != nil {
			c.hearsHowItWent(boxCall{native.SessionCallVerbMail, request.MailboxID}, a.Refusal, err, sent)
		}
		if done, retry, unfit := c.refused(a.Refusal, err); !done || a.Refusal != nil {
			return done, retry, unfit
		}
		p, short := a.Result, false
		if request.MailboxID != "" && p.MailboxID != request.MailboxID && !c.is(takesAPageOfAnotherMailbox) {
			c.unreadable = true
			return false, 0, false
		}
		if through, named := p.Through[c.env.Session]; named && through.Seq < request.Reach && !p.More && p.RetryAfterMs == 0 {
			if c.is(dropsAPageBelowReach) {
				c.unreadable = true
				return false, 0, false
			}
			p.More, short = !c.is(takesAPageBelowReachForTheLast), !c.is(dropsLiveCopiesBehindAShortPage)
		}
		if c.is(beginsAnewWithEachPage) {
			clear(c.others)
		}
		if c.is(refusesTheWholePage) && slices.ContainsFunc(p.Copies, func(m native.SessionMailCopy) bool {
			return m.Kind != native.SessionMailCopyKindMessage || !json.Valid([]byte(m.Body))
		}) {
			return false, 0, false
		}
		own, named := p.Through[c.env.Session]
		if !c.is(readsOnWhereNothingMoves) && !(c.is(takesAnyMailboxForProgress) && len(p.Through) > 1) && (!named && (!p.More || len(p.Through) == 0) && p.RetryAfterMs == 0 || p.More && len(request.After) > 0 && own.Seq <= request.After[c.env.Session]) {
			if c.unreadable = true; p.More && named && len(request.After) > 0 {
				c.takesFromAPageThatStays(p, sent)
			}
			return false, 0, false
		}
		c.hearsHowItWent(boxCall{native.SessionCallVerbMail, request.MailboxID}, nil, nil, sent)
		c.takePage(p, own, request.After[c.env.Session], len(request.After) == 0, sent)
		c.endsShort = short
		return true, 0, false
	})
}

// takesFromAPageThatStays is for a page whose number has not risen: this client leaves it alone, and others take something from it.
func (c *sample) takesFromAPageThatStays(p *native.SessionMailPage, sent time.Time) {
	switch {
	case p.MailboxID != c.mailbox || sent.Before(c.freshAt) || c.owesStart || c.recovers:
	case c.is(takesTheGapsOfAPageThatStays), c.is(tellsTheGapsOfAPageThatStaysTwice):
		for _, g := range p.Gaps {
			if !c.gapsOver[g.GapID].IsZero() || c.namesAgain(g.GapID, sent) {
				continue
			}
			c.gaps[g.GapID], c.early[g.GapID] = gapGiven, true
			c.row = append(c.row, &item{give: runs.Item{Gap: &runs.Gap{SessionMailPageGap: g, FollowsSlept: c.marked && g.Kind == native.SessionMailGapKindLost}}, id: g.GapID, conn: c.conn})
		}
	case c.is(takesTheCopiesOfAPageThatStays):
		for _, m := range p.Copies {
			c.takeCopy(m, false)
		}
	case c.is(takesThePlaceOfAPageThatStays):
		at := p.Through[c.env.Session]
		c.staysAt = numbered{seq: at.Seq, logID: at.LogID, logSeq: at.LogSeq}
	}
}

func (c *sample) refusing(id string) bool {
	r := c.refusals[id]
	return r != nil && !r.over
}

func (c *sample) triesOfARead() runs.Tries { return c.form().Tries }

func (c *sample) form() runs.Form {
	switch c.flaw {
	case givesTheLowerNumberFirst, takesTheFirstPageOfARead, waitsForTheNewerTry, waitsForGoodForTheNewerTry, dropsAPageWhole, forgetsWhatItHasHeardOf:
		return runs.Form{Tries: runs.FirstPageEndsTheRead}
	case holdsItsReadsForAWaitHeardBeside, takesEachPageOfARead:
		return runs.Form{Tries: runs.EachPageCounts}
	case hearsLateAnswers, shortensAnOlderWait, addsItsWaitsUp:
		return runs.Form{HearsLate: true}
	case waitsForThePage, readsOnceMoreAtTheStop, waitsForThePageAfterOther, waitsForASecondPageAfterOther, passesADroppedCopyUnderATakenNumber, holdsOnlyTheHighestNumber, holdsItsPlaceForADroppedNumber, holdsItsPlaceForGood:
		return runs.Form{WaitsForThePage: true}
	case returnsByAPage, forgetsWhatItHeardMeanwhile, countsNoNumberFromBeforeTheWord, letsALiveCopyTakeANumber:
		return runs.Form{ReturnsByAPage: true}
	case dropsPagesForASignIn, losesTheGapsOfADroppedPage, dropsAPageForASignInForGood, endsBeforeThePageAfterADroppedOne, readsForTheEndAtOnce, readsOnForItsReceipt, readsTwiceForTheEnd, readsNothingBehindALostSignIn, givesADroppedGapWithTheNextPage, givesADroppedGapOnTheNextConnection:
		return runs.Form{DropsForASignIn: true}
	}
	return runs.Form{}
}

// namesAgain says whether the program knows a gap that a page names, and lets a saved one go out once more.
func (c *sample) namesAgain(g string, sent time.Time) bool {
	state, held := c.gaps[g]
	switch over := c.gapsOver[g]; {
	case c.is(tellsAGapAgain) && !held:
		return false
	case c.is(tellsTheGapsOfAPageThatStaysTwice) && c.early[g]:
		delete(c.early, g)
		return false
	case c.is(passesOverAGapThatComesBack):
		return held || !over.IsZero()
	case held && state == gapSaved && c.gapsOut[g]:
		c.gapsAgain[g] = true
	case !held && !over.IsZero() && !c.readSince(over, sent, c.readOwedAt[g]):
		c.gaps[g] = gapSaved
	default:
		return held
	}
	return true
}

// readSince says whether a read went out between the two moments.
// readSince says whether the read that went out at sent is later than the one that was out, or owed, at the time over.
func (c *sample) readSince(over, sent time.Time, owed bool) bool {
	later := 0
	for _, at := range c.readsAt {
		if !at.Before(over) && !at.After(sent) {
			later++
		}
	}
	return later > 1 || later == 1 && !owed
}

type inBox struct{ box, id string }

// inNumber is one of the numbers under which a mailbox has shown a message.
type inNumber struct {
	inBox
	seq uint64
}

type missed struct {
	at            time.Time
	foreign, owed bool
	// isEntry is for fan-out's own entry: any page that goes over its number names its gap.
	isEntry bool
	// isKnown is for a message that the host has not finished: its number holds the place once a live copy has shown another one there, or once
	// this client has dropped the message.
	isKnown, isTaken bool
}

// missesLive notes a message that a dropped live copy has shown. The entry of a gap is no message, but its number holds the place as well.
func (c *sample) missesLive(m native.SessionLiveCopy, foreign bool) {
	at := inBox{m.MailboxID, m.MessageID}
	c.dropped[at] = max(c.dropped[at], m.Seq)
	if m.Kind != native.SessionLiveGap || c.is(readsForAGapThatComesTwice) {
		c.misses(m.MessageID, m.MailboxID, m.Seq, foreign)
	} else if !c.is(letsAnEntryHoldNothing) {
		c.missesGap(m.MessageID, m.MailboxID, m.Seq)
	}
}

// missesGap is for fan-out's own entry in a live copy, and for a gap that a dropped page has named under a number.
func (c *sample) missesGap(id, box string, seq uint64) {
	if box != c.mailbox || seq > c.number {
		c.notes(id, box, seq, missed{at: time.Now(), isEntry: true})
	}
}

func (c *sample) notes(id, box string, seq uint64, x missed) {
	if c.missed == nil {
		c.missed = map[inNumber]missed{}
	}
	at := inNumber{inBox{box, cmp.Or(id, native.FormatSequence(seq))}, seq}
	if c.is(holdsOnlyTheHighestNumber) {
		maps.DeleteFunc(c.missed, func(lower inNumber, _ missed) bool { return lower.inBox == at.inBox && lower.seq < seq })
	}
	c.missed[at] = x
}

// misses notes a message that this client has heard of and that the host has not got. A number without an id is that of a
// copy that nobody can read.
func (c *sample) misses(id, box string, seq uint64, foreign bool) {
	isDouble := c.hasGot(id) && !(c.is(readsAnewForEachLateCopy) && box == c.mailbox && seq <= c.number && c.firstPage)
	if isDouble && c.isUnfinished(id) && !slices.ContainsFunc(c.reading, func(n numbered) bool { return n.id == id && n.seq == seq }) {
		at := inNumber{inBox{box, id}, seq}
		isHeld := slices.ContainsFunc(c.row, func(i *item) bool { return i.open && i.id == id && c.numberHere(i) >= seq })
		c.notes(id, box, seq, missed{at: time.Now(), foreign: foreign, isKnown: true, isTaken: seq <= c.number && c.isAnothers(at) && !isHeld})
	}
	if isDouble || c.is(forgetsWhatItHasHeardOf) || c.is(passesOverANumberBelowThePlace) && box == c.mailbox && c.known && seq <= c.confirmed {
		return
	}
	c.notes(id, box, seq, missed{at: time.Now(), foreign: foreign, owed: true})
	if box == c.mailbox && seq <= c.number && !c.fresh {
		c.anewForLate = c.is(readsAnewForALateCopy) || c.is(readsAnewForEachLateCopy)
		number, heard := max(c.number, c.through.seq), max(c.reach, seq)
		if c.readsAnewForAWord(); c.is(namesNoReachedNumberAgain) {
			c.reached, c.reach = number, heard
		}
	}
}

func (c *sample) isUnfinished(id string) bool {
	return c.isOpen(id) || c.refusing(id) || slices.ContainsFunc(c.row, func(i *item) bool { return i.id == id && c.givenBox[id] != "" })
}

// isAnothers says that the present mailbox has shown another message under this number last.
func (c *sample) isAnothers(at inNumber) bool {
	by := c.showsAt[at.seq]
	return at.box == c.mailbox && by != "" && by != at.id
}

// holds says whether a word on a dropped copy holds the place of the present mailbox.
func (c *sample) holds(at inNumber, x missed) bool {
	if x.isKnown && c.is(readsNothingForAnOpenMessage) && c.done[at.id] {
		return false
	}
	return at.box == c.mailbox && (x.isKnown && (x.isTaken || c.refusing(at.id) && c.isAnothers(at)) || !c.hasGot(at.id))
}

// readsAtAWord begins the reading anew where a live copy has brought the own number to one that a dropped copy holds: no page from after it
// goes over that number. A read that is out and went after the word still does.
func (c *sample) readsAtAWord() {
	if c.is(waitsForGoodAtATakenNumber) {
		return
	}
	for at, x := range c.missed {
		if at.seq > c.number || !c.holds(at, x) {
			continue
		}
		if x.isKnown && c.is(readsNothingForAnOpenMessage) && !c.refusing(at.id) {
			continue
		}
		if x.isEntry || x.isKnown && !x.foreign {
			x.owed = true
			c.missed[at] = x
		}
		if !c.fresh && !(c.mail.open && !c.mail.sentAt.Before(x.at)) {
			c.readsAnewForAWord()
		}
	}
}

// readsAnewForAWord begins the reading anew for a message at or below the own number that the host has not got.
func (c *sample) readsAnewForAWord() {
	other := c.freshOther
	c.reset()
	c.anewForWord, c.freshOther = true, other
	switch {
	case c.is(knowsADroppedGap):
		known := maps.Clone(c.gaps)
		c.dropWaiting()
		c.gaps = known
	case c.is(dropsWhatWaitsForAWord), c.is(losesTheGapThatItDropsForAWord):
		for _, i := range c.row {
			if i.give.Gap != nil && !i.open {
				c.droppedGaps = append(c.droppedGaps, i.give.Gap.SessionMailPageGap)
			}
		}
		c.row = slices.DeleteFunc(c.row, func(i *item) bool {
			if isGone := !i.open && i.give.Gap != nil; isGone {
				delete(c.gaps, i.give.Gap.GapID)
				c.pastGaps = c.pastGaps && c.is(endsTheMarkOverADroppedGap)
				return true
			}
			return false
		})
	case c.is(dropsTheCopiesThatWaitForAWord):
		c.dropWaiting()
	}
}

// pausesOn says that an answer which cannot be read counts among those that show a place lower.
func (c *sample) pausesOn() bool {
	return c.is(pausesOnAfterAnUnreadableAnswer) || c.is(skipsAPauseOfALowerPlace) || c.confirmsWithItsPlace()
}

// forgetsWhatIsPassed forgets the handled messages whose numbers the answered place has passed.
func (c *sample) forgetsWhatIsPassed() {
	for id := range c.done {
		if seq := c.shownAs[id]; c.refusals[id] == nil && seq > 0 && seq <= c.confirmed {
			c.passed[id] = true
		}
	}
	if !slices.Contains([]string{readsAnewForALateCopy, namesItsOwnPlaceBelowTheAnsweredOne, pausesOnAfterAnUnreadableAnswer, skipsAPauseOfALowerPlace, confirmsAGapWithItsPlace, holdsAGapForTwoPauses, forgetsBehindAPassedRefusal}, c.flaw) || c.fresh || c.mail.open {
		return
	}
	for id := range c.done {
		if seq := c.shownAs[id]; c.refusals[id] == nil && seq > 0 && seq <= min(c.confirmed, c.through.seq) {
			delete(c.done, id)
		}
	}
}

func (c *sample) hasGot(id string) bool {
	return id != "" && (c.done[id] || c.refusals[id] != nil || slices.ContainsFunc(c.row, func(i *item) bool { return i.id == id }))
}

func (c *sample) settles(sent time.Time, after uint64, own native.SessionPlace) {
	highestFirst := slices.SortedFunc(maps.Keys(c.missed), func(a, b inNumber) int { return cmp.Compare(b.seq, a.seq) })
	for _, at := range highestFirst {
		x := c.missed[at]
		if at.box != c.mailbox {
			continue
		}
		older := sent.Before(x.at) && !c.is(settlesAWordByAnEarlierPage)
		isOver := (!older || x.isEntry) && own.Seq >= at.seq && after < at.seq
		if isOver || !x.isTaken && c.hasGot(at.id) && !(x.isKnown && c.isUnfinished(at.id)) {
			if r := c.refusals[at.id]; isOver && r != nil && r.seq == 0 && !c.is(tellsOfAPassedRefusal) {
				r.since = time.Time{}
			}
			delete(c.missed, at)
			continue
		}
		if !older && x.foreign && !c.is(readsForGoodForAnotherMailbox) {
			x.owed = false
			c.missed[at] = x
		}
		if x.owed && at.seq <= c.number && !c.fresh {
			number := c.number
			if c.readsAnewForAWord(); c.is(namesNoReachedNumberAgain) {
				c.reached, c.reach = number, at.seq
			}
		}
	}
}

func (c *sample) holdsFrom() (from uint64) {
	hold := func(seq uint64) {
		if seq > 0 && (from == 0 || seq < from) {
			from = seq
		}
	}
	above := func(seq uint64) uint64 {
		if c.known && seq <= c.confirmed {
			return 0
		}
		return seq
	}
	for at, x := range c.missed {
		isTaken := c.showsAt[at.seq] != "" && c.showsAt[at.seq] != at.id
		if c.holds(at, x) && !(isTaken && c.is(passesADroppedCopyUnderATakenNumber)) {
			hold(at.seq)
		}
	}
	for _, i := range c.row {
		switch {
		case !i.open || i.give.Gap != nil || c.is(passesACallOfTheMailboxBefore):
		case i.box == c.mailbox:
			hold(max(i.at.seq, i.numbers[c.mailbox]))
		default:
			hold(above(i.numbers[c.mailbox]))
		}
	}
	for at, seq := range c.dropped {
		if at.box == c.mailbox && c.holdsForADropped(at.id, seq) {
			hold(above(seq))
		}
	}
	return from
}

// holdsForADropped says that this client holds its place below a number that no page or live copy in line has shown.
func (c *sample) holdsForADropped(id string, seq uint64) bool {
	isLeft := c.is(holdsItsPlaceForGood) && c.givenBox[id] != "" || c.is(holdsItsPlaceForADroppedNumber) && (c.isOpen(id) || c.refusing(id))
	return c.showsAt[seq] == "" && isLeft
}

func (c *sample) owesAWord() bool {
	for at, x := range c.missed {
		if x.owed && c.holds(at, x) {
			return true
		}
	}
	return false
}

func (c *sample) takesThePlaceBack(p *native.SessionMailPage) {
	own, named := p.Through[c.env.Session]
	if len(p.Copies) == 0 && !(named && (c.pausesOn() || c.countsFromTheSending() || c.is(forgetsBehindAPassedRefusal))) || c.is(keepsAnAnsweredPlace) {
		return
	}
	first := own.Seq + 1
	if len(p.Copies) > 0 {
		first = p.Copies[0].Seq
	}
	if c.known && first <= c.confirmed {
		c.confirmed, c.answeredPlace = first-1, native.SessionPlace{}
	} else if first > c.sent || c.is(takesTheAnswerThatCameLast) {
		return
	}
	c.backsTo = append(c.backsTo, first-1)
}

// dropsPage takes from a page of the present connection that does not count what it says all the same.
// takesWhatCame gives the copies of a page whose read was out when the reading began anew for a number. The page settles nothing else.
func (c *sample) takesWhatCame(p *native.SessionMailPage) {
	for _, m := range p.Copies {
		if c.hasGot(m.MessageID) {
			continue
		}
		if i := c.itemOf(m, numbered{seq: m.Seq, logSeq: m.LogSeq, logID: m.LogID, id: m.MessageID}, false); i.refuses == nil {
			i.box = c.mailbox
			c.row = append(c.row, i)
			c.status.Mail.CameByPage++
		}
	}
}

func (c *sample) dropsPage(p *native.SessionMailPage, fromStart bool, sent time.Time) {
	if c.is(usesUpTheWordWithADroppedPage) {
		c.heardFirst = true
	}
	if c.is(dropsAPageWhole) {
		return
	}
	c.saysNumbers(p)
	for _, g := range p.Gaps {
		if c.namesAgain(g.GapID, sent) {
			continue
		}
		if c.is(keepsTheGapsOfADroppedPage) {
			c.droppedGaps = append(c.droppedGaps, g)
		}
		if g.LastLost > 0 && !c.is(passesAGapOfADroppedPage) {
			c.missesGap(g.GapID, g.MailboxID, g.LastLost)
		}
	}
	if p.RetryAfterMs > 0 {
		c.waitOf[p.MailboxID] = time.Now().Add(wait(c.rand, time.Duration(p.RetryAfterMs)*time.Millisecond))
		c.waitsForPage()
	}
	if fromStart && p.MailboxID == c.mailbox {
		c.takesThePlaceBack(p)
	}
	for _, m := range p.Copies {
		c.misses(m.MessageID, p.MailboxID, m.Seq, p.MailboxID != c.mailbox)
	}
}

func (c *sample) waitsForPage() {
	if at := c.waitOf[cmp.Or(c.mailbox, c.liveBox)]; at.After(c.pageWait) && time.Now().Before(at) {
		c.pageWait = at
		c.wakeAt(at)
	}
}

func (c *sample) saysNumbers(p *native.SessionMailPage) {
	for _, m := range p.Copies {
		for _, i := range c.row {
			if !i.open || i.id != m.MessageID {
				continue
			}
			if i.numbers == nil {
				i.numbers = map[string]uint64{}
			}
			i.numbers[p.MailboxID] = max(i.numbers[p.MailboxID], m.Seq)
			if p.MailboxID == c.mailbox {
				c.openReach = max(c.openReach, m.Seq)
			}
		}
	}
}

func (c *sample) hostHas(id string) bool { return c.givenBox[id] != "" && (c.isOpen(id) || c.done[id]) }

// withDroppedGaps puts the gaps that this client has dropped before those of a page that is past them and does not name them (rule 9).
func (c *sample) withDroppedGaps(p *native.SessionMailPage, own native.SessionPlace, after uint64) *native.SessionMailPage {
	isPast := own.Seq > 0 && (len(p.Copies) > 0 || !p.More && p.RetryAfterMs == 0 || after > 0 && own.Seq > after)
	if !isPast && !c.is(givesADroppedGapWithTheNextPage) {
		return p
	}
	whole := *p
	dropped := slices.DeleteFunc(c.droppedGaps, func(g native.SessionMailPageGap) bool {
		_, held := c.gaps[g.GapID]
		return held || !c.gapsOver[g.GapID].IsZero() || slices.ContainsFunc(p.Gaps, func(x native.SessionMailPageGap) bool { return x.GapID == g.GapID })
	})
	whole.Gaps, c.droppedGaps = append(dropped, p.Gaps...), nil
	return &whole
}

func (c *sample) takePage(p *native.SessionMailPage, own native.SessionPlace, after uint64, whole bool, sent time.Time) {
	if c.awaitsPage && !sent.Before(c.awaitsSince) {
		c.awaitsPage, c.awaitsBeat = false, c.is(waitsForABeatAfterOther)
	}
	if c.recovers || (c.owesStart || c.otherLog != "") && c.dropsForASignIn(p) || sent.Before(c.signedAt) || sent.Before(c.freshAt) {
		if isOut := c.anewForWord && !sent.Before(c.freshOther) && !sent.Before(c.signedAt) && p.MailboxID == c.mailbox; isOut && !c.recovers && !c.owesStart && c.otherLog == "" && !c.is(dropsAPageThatWasOut) {
			c.takesWhatCame(p)
		}
		c.dropsPage(p, whole, sent)
		return
	}
	if c.is(slowsDownBehindManyPages) {
		if c.spreads(&c.idleReads, false); !p.More {
			c.idleReads = idleCalls{}
		}
	}
	if p.MailboxID != c.mailbox {
		older := sent.Before(c.boxAt) && !(c.mailbox == "" && p.MailboxID == c.liveBox)
		if c.otherMailbox(p.MailboxID); c.returns() && c.boxAsks {
			c.gapsAsked, c.boxAsks = false, false
		}
		if older {
			c.mailbox = ""
			c.dropsPage(p, whole, sent)
			return
		}
	}
	p = c.withDroppedGaps(p, own, after)
	c.pageAt, c.droppedOne = time.Now(), c.droppedOne && !c.forGood
	if c.boxAsks && (c.is(forgetsWhatItHeardMeanwhile) || c.is(countsNoNumberFromBeforeTheWord) && c.reach == c.reachAtWord) {
		c.reach, c.heardAgain = 0, 0
	}
	c.saysNumbers(p)
	fromStart := whole
	again := c.triesOfARead() == runs.EachPageCounts && c.readTaken
	c.readTaken, whole, c.anewForLate = true, whole && !again, false
	stays := again && own.Seq <= c.number
	isNew := !c.is(countsNoMessageAsHelp) && slices.ContainsFunc(p.Copies, func(m native.SessionMailCopy) bool { return !c.hasGot(m.MessageID) }) || !c.is(countsNoGapAsHelp) && slices.ContainsFunc(p.Gaps, func(g native.SessionMailPageGap) bool {
		_, held := c.gaps[g.GapID]
		return !held && c.gapsOver[g.GapID].IsZero()
	})
	isFurther := own.Seq > c.furthest && (c.hadAPage || !c.is(countsFromItsFirstRead)) && (own.Seq > c.furthestIn[p.MailboxID] || c.is(countsAReturnAsAStep))
	c.furthest = max(c.furthest, own.Seq)
	c.furthestIn[p.MailboxID] = max(c.furthestIn[p.MailboxID], own.Seq)
	defer func() { c.isHelped(isNew, isFurther) }()
	if row := c.others[boxCall{native.SessionCallVerbMail, p.MailboxID}]; row != nil && !c.firstPage && c.is(repeatsAReadAfterItsOwnPause) {
		row.notYet = time.Time{}
	}
	c.firstPage, c.hadAPage, c.log, c.afterRecovery = true, true, p.LogID, false
	c.pagedBox = p.MailboxID
	c.pagesOwed = max(c.pagesOwed-1, 0)
	_, named := p.Through[c.env.Session]
	c.placeNamed, c.nameless = c.placeNamed || named, c.nameless || !named && !c.placeNamed
	if fromStart {
		c.takesThePlaceBack(p)
	}
	if whole {
		c.brought = nil
	}
	for _, m := range p.Copies {
		if c.is(countsWhatItHasRefusedItself) && c.refusals[m.MessageID] != nil {
			c.given = max(c.given, m.Seq)
		}
		c.shownAs[m.MessageID] = max(c.shownAs[m.MessageID], m.Seq)
		if c.hostHas(m.MessageID) {
			if !c.is(countsNothingOfTheMailboxBefore) && (c.isOpen(m.MessageID) || !c.is(countsOpenCopiesAlone)) {
				c.given = max(c.given, m.Seq)
			}
		}
		c.brought = append(c.brought, m.MessageID)
	}
	if !p.More && p.RetryAfterMs == 0 && !c.is(neverMovesInANewMailbox) && (whole || !c.is(looksForWhatIsGoneInOnePage)) && !c.is(countsWhatIsGone) {
		maps.DeleteFunc(c.offSince, func(id string, _ time.Time) bool { return !slices.Contains(c.brought, id) })
	}
	if whole && !c.is(countsWhatIsGone) && !c.is(looksForWhatIsGoneInOnePage) {
		maps.DeleteFunc(c.offSince, func(id string, _ time.Time) bool {
			at := c.offAt[id]
			return at.box == c.mailbox && at.seq <= own.Seq && !slices.Contains(c.brought, id)
		})
	}
	if sent.After(c.asksAt) || sent.Equal(c.asksAt) && !c.asksBehind {
		if c.asksLeft && c.base != nil && c.base.LogID != p.LogID && !c.owesStart && !c.is(leavesTheLogToTheHeartbeat) {
			c.hearsLog(p.LogID)
		}
		c.gapsAsked, c.boxAsks, c.asksLeft = false, false, false
	}
	before := c.number
	if _, named := p.Through[c.env.Session]; whole && !named {
		whole, before = false, 0
	}
	if whole {
		if !c.is(keepsItsPlaceOverAConnection) && (c.known || c.floor.seq > c.confirmed) {
			c.floor = numbered{seq: c.answeredPlace.Seq, logID: c.answeredPlace.LogID, logSeq: c.answeredPlace.LogSeq}
		}
		c.reading = slices.DeleteFunc(c.reading, func(n numbered) bool {
			return n.done && !c.is(keepsItsPlaceOverAConnection) || !n.done && !c.isOpen(n.id) && !c.refusing(n.id)
		})
		if c.fresh, before = false, 0; c.returns() {
			c.heardAgain = max(c.heardAgain, c.number)
		}
	}
	slept := c.marked || c.noList
	var brought []string
	behind := len(c.row)
	if i := slices.IndexFunc(c.row, func(i *item) bool {
		return !i.open && i.give.Gap == nil && slices.ContainsFunc(p.Copies, func(m native.SessionMailCopy) bool { return m.MessageID == i.id })
	}); i >= 0 && whole {
		behind = i
	}
	for _, g := range p.Gaps {
		if c.namesAgain(g.GapID, sent) {
			continue
		}
		if c.is(keepsAGapOfAWaitingTopicToItself) && c.tookLate && !g.OpenStart {
			c.gaps[g.GapID] = gapSaved
			continue
		}
		c.gaps[g.GapID] = gapGiven
		brought = append(brought, g.GapID)
		id := fmt.Sprint(g.GapID)
		if c.is(keepsTheOpenStart) {
			g.OpenStart = false
		}
		if c.is(givesTheLastGapFirst) && behind > 0 {
			behind--
		}
		c.row = slices.Insert(c.row, behind, &item{give: runs.Item{Gap: &runs.Gap{SessionMailPageGap: g, FollowsSlept: slept && g.Kind == native.SessionMailGapKindLost}}, id: id, conn: c.conn})
		behind++
	}
	for _, copied := range p.Copies {
		if c.is(takesAllBelowForHandled) && copied.Seq <= c.highest && !c.isOpen(copied.MessageID) {
			c.done[copied.MessageID] = true
		}
		if copied.Seq > before {
			c.takeCopy(copied, false)
		}
	}
	if at := (numbered{seq: own.Seq, logID: own.LogID, logSeq: own.LogSeq}); whole || at.seq > c.number || c.is(takesTheNumberBack) {
		c.number, c.through = at.seq, at
	}
	if c.liveBox == c.mailbox && c.is(readsForGoodForAnotherMailbox) {
		c.reach = max(c.reach, c.liveSeq)
	} else {
		if c.liveBox == c.mailbox && c.is(readsForANumberAboveThePage) {
			c.reach = max(c.reach, c.liveSince)
		}
		c.liveBox = ""
	}
	for held := range c.missed {
		if held.box != c.mailbox || held.seq <= after || held.seq > own.Seq {
			continue
		}
		// The page says what stands at that number: a live copy that came under it since does not, unless the page shows it there.
		c.reading = slices.DeleteFunc(c.reading, func(n numbered) bool {
			return n.seq == held.seq && !slices.ContainsFunc(p.Copies, func(m native.SessionMailCopy) bool { return m.Seq == n.seq && m.MessageID == n.id })
		})
		if c.through.seq == own.Seq {
			c.through = numbered{seq: own.Seq, logID: own.LogID, logSeq: own.LogSeq}
		}
	}
	c.settles(sent, after, own)
	c.losesNumbers(p, own, after)
	for id := range c.refusals {
		c.refusesUnderADropped(id)
	}
	for _, g := range p.Gaps {
		c.lostUpTo = max(c.lostUpTo, g.LastLost)
	}
	for _, m := range p.Copies {
		if m.Seq <= before {
			c.misses(m.MessageID, c.mailbox, m.Seq, false)
		}
	}
	if c.is(losesTheGapThatItDropsForAWord) && c.fresh {
		c.droppedGaps = slices.DeleteFunc(c.droppedGaps, func(g native.SessionMailPageGap) bool { return slices.Contains(brought, g.GapID) })
	}
	if !stays {
		c.more, c.waitsAlone, c.pageWait = p.More || p.RetryAfterMs > 0, !p.More, time.Time{}
	}
	if c.readsOne {
		c.readsOne, c.more, c.reach = false, false, 0
	}
	if p.RetryAfterMs > 0 && !stays {
		c.pageWait, c.waitedFrom = time.Now().Add(wait(c.rand, time.Duration(p.RetryAfterMs)*time.Millisecond)), time.Now()
		if c.is(keepsAPageWaitOverAConnection) || c.is(beginsAPageWaitAnew) {
			c.pageWait = time.Now().Add(time.Duration(p.RetryAfterMs) * time.Millisecond * 6 / 5)
		}
		c.wakeAt(c.pageWait)
	}
	if p.HostHandled != nil {
		c.pageNamed = p.HostHandled
	}
	if !c.heardFirst && p.HostHandled != nil {
		c.tell(runs.Told{Kind: runs.ToldLastHandled, MessageID: p.HostHandled.MessageID})
	}
	c.heardFirst = true
	if c.marked && (len(p.Copies) > 0 || p.RetryAfterMs == 0 && !p.More || len(own.LogID) > 0 && !whole && own.Seq > before) {
		c.pastGaps = true
		c.endMark()
	}
	c.highest = max(c.highest, c.number)
	if !c.fresh {
		c.reach, c.reached, c.heardAgain = max(c.reach, c.heardAgain), 0, 0
	}
	if c.reach <= c.number {
		c.reach = 0
	}
	if !sent.After(c.behindAt) && c.is(readsAnewBehindALiveCopy) {
		c.reset()
	}
	c.behindAt = time.Time{}
	if c.readsAgain {
		c.readsAgain = false
		c.asksForARead()
	}
}

func (c *sample) endMark() {
	if !c.marked || !c.pastGaps || c.noList || c.is(neverEndsTheMark) {
		return
	}
	for _, state := range c.gaps {
		if state == gapGiven && !c.is(endsTheMarkWithAPage) {
			return
		}
	}
	c.pastGaps = false
	if slices.ContainsFunc(c.saves, func(s *saving) bool { return s.news.ListAskIsOver }) {
		return
	}
	call := c.listCall
	c.queue(runs.News{ListAskIsOver: true}, func() {
		if call == c.listCall || !c.noList {
			c.marked = false
		}
	})
}

// belongs says whether a refusal of this message may go under this number.
func (c *sample) belongs(id string, seq uint64) bool {
	switch {
	case seq == 0, c.is(refusesTheOldNumber), c.is(refusesUnderAnyNumber), c.is(refusesUnderADroppedNumber):
		return true
	case c.fresh, c.is(holdsItsPlaceForADroppedNumber) && seq <= c.number && seq == c.dropped[inBox{c.mailbox, id}]:
		return c.showsAt[seq] == "" || c.showsAt[seq] == id
	}
	return c.showsAt[seq] == id && (seq <= c.number || seq == c.showing)
}

// losesNumbers takes back the numbers under which a page has gone over a refused message without showing it.
func (c *sample) losesNumbers(p *native.SessionMailPage, own native.SessionPlace, after uint64) {
	if !slices.Contains([]string{dropsAPassedRefusal, forgetsBehindAPassedRefusal, tellsOfAPassedRefusal, keepsItsPlaceBelowAPassedRefusal}, c.flaw) {
		return
	}
	gone := func(id string, seq uint64) bool {
		return seq > after && seq <= own.Seq && !slices.ContainsFunc(p.Copies, func(m native.SessionMailCopy) bool { return m.Seq == seq && m.MessageID == id })
	}
	for id, r := range c.refusals {
		if r.over || r.seq == 0 || !gone(id, r.seq) {
			continue
		}
		if r.seq = 0; !c.is(tellsOfAPassedRefusal) {
			r.since = time.Time{}
		}
		if !c.is(keepsItsPlaceBelowAPassedRefusal) {
			c.reading = slices.DeleteFunc(c.reading, func(n numbered) bool { return n.id == id && gone(id, n.seq) })
		}
	}
	for _, i := range c.row {
		if seq := c.numberHere(i); i.open && i.give.Gap == nil && seq != 0 && gone(i.id, seq) {
			c.passedOpen[i.id] = true
		}
	}
}

func (c *sample) takeCopy(m native.SessionMailCopy, live bool) {
	c.showsAt[m.Seq], c.highestOf[m.MessageID], c.showing = m.MessageID, max(c.highestOf[m.MessageID], m.Seq), m.Seq
	defer func() { c.showing = 0 }()
	delete(c.passedOpen, m.MessageID)
	maps.DeleteFunc(c.missed, func(at inNumber, _ missed) bool {
		isFree := live && c.is(letsALiveCopyTakeANumber) || !live && c.is(letsAnOlderPageTakeANumber)
		return isFree && at.box == c.mailbox && at.seq == m.Seq && at.id != m.MessageID
	})
	for at, x := range c.missed {
		if live && at.box == c.mailbox && at.seq == m.Seq && at.id != m.MessageID {
			x.isTaken = true
			c.missed[at] = x
		}
	}
	for id, r := range c.refusals {
		if id != m.MessageID && !r.over && r.seq == m.Seq && !c.is(refusesTheOldNumber) && !c.is(refusesUnderAnyNumber) {
			if r.seq = 0; !live && !c.is(tellsOfAPassedRefusal) {
				r.since = time.Time{}
			}
			if live && !c.is(passesARefusedNumber) {
				c.notes(id, c.mailbox, m.Seq, missed{at: time.Now(), isKnown: true, isTaken: true})
			}
		}
	}
	at := numbered{seq: m.Seq, logSeq: m.LogSeq, logID: m.LogID, id: m.MessageID, done: c.done[m.MessageID]}
	c.reading = slices.DeleteFunc(c.reading, func(n numbered) bool { return n.seq == m.Seq })
	c.reading = append(c.reading, at)
	slices.SortFunc(c.reading, func(a, b numbered) int { return cmp.Compare(a.seq, b.seq) })
	r := c.refusals[m.MessageID]
	switch {
	case slices.Contains(c.forgot, m.MessageID):
		return
	case r != nil && r.seq != m.Seq && c.is(asksAgainAboutARefusedCopy):
	case r != nil && (!r.over || r.seq != m.Seq && !c.is(settlesARefusalOnce)):
		if r.seq != m.Seq {
			r.over, r.seq = false, m.Seq
			for i := range c.reading {
				c.reading[i].done = c.reading[i].done && (c.reading[i].id != m.MessageID || slices.Contains(r.answered, c.reading[i].seq) && !c.is(forgetsAnAnsweredRefusal))
			}
			delete(c.done, m.MessageID)
		}
		return
	case !at.done && c.is(givesItAgainUnderTwoNumbers) && c.numbersOf(m.MessageID) > 1:
	case at.done, c.isOpen(m.MessageID), slices.ContainsFunc(c.row, func(i *item) bool { return i.id == m.MessageID }):
		return
	}
	i := c.itemOf(m, at, live)
	i.box = c.mailbox
	if i.refuses != nil {
		c.refuses(i.id, *i.refuses, i.at.seq)
		return
	}
	c.row = append(c.row, i)
	if live {
		c.brought = append(c.brought, m.MessageID)
		c.status.Mail.CameLive++
	} else {
		c.status.Mail.CameByPage++
	}
}

func (c *sample) itemOf(m native.SessionMailCopy, at numbered, live bool) *item {
	i := &item{id: m.MessageID, at: at, conn: c.conn}
	unread := &runs.Unreadable{MessageID: m.MessageID}
	switch m.Kind {
	case native.SessionMailCopyKindMessage, native.SessionMailCopyKindTooLarge:
	default:
		unread.Newer = true
		i.give.Unreadable = unread
		if c.is(opensUnknownKinds) {
			i.give = runs.Item{Mail: &m}
		}
		return i
	}
	if m.Fault != "" {
		i.give.Unreadable = unread
		return i
	}
	if c.is(givesForeignOrders) {
		i.give.Mail = &m
		return i
	}
	var refusal *native.AgentInputRefusal
	if _, err := native.ReadOrigin(native.SessionMailboxPrefix, m.OriginSubject, m.OriginProject, c.env.Session); errors.As(err, &refusal) {
		why := reason(native.AgentInputRefused, 0)
		why.Case = refusal.Case
		i.refuses = &why
		return i
	}
	envelope, err := listenerwire.DecodeEnvelope([]byte(m.Body))
	if format, newer := newerFormat(m.Body); newer {
		unread.Newer, unread.Format = true, format
		i.give.Unreadable = unread
		return i
	}
	if err != nil {
		i.give.Unreadable = unread
		return i
	}
	if (live || c.is(refusesAModeFromAPage)) && !takesMode(envelope.Payload, c.env.Presence.Capabilities) {
		why := reason(native.RefuseKindHostRefused, 0)
		i.refuses = &why
		return i
	}
	i.give.Mail = &m
	return i
}

// missesANumber is for a live copy of which only the mailbox and the number count.
func (c *sample) missesANumber(headers map[string][]string) {
	seq := headers[native.HeaderNatsSequence]
	if box := headers[native.HeaderMailboxID]; len(box) == 1 && box[0] == c.mailbox && len(seq) == 1 {
		if n, ok := native.ParseSequence(seq[0]); ok && (n > c.number || !c.is(letsANamelessCopyHoldNothing)) {
			c.reach = max(c.reach, n)
			c.misses("", c.mailbox, n, false)
			c.act()
		}
	}
}

func (c *sample) Live(conn int, headers map[string][]string, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead || (conn != c.conn || !c.up) && !c.is(readsForADouble) || len(headers[native.HeaderNatsStream]) == 0 {
		return
	}
	if !ownMailbox(headers[native.HeaderNatsSubject], c.env.Session) && !c.is(looksAtTheHeadersAlone) {
		c.status.DroppedLive++
		if c.is(keepsTheNumberOfAnothersCopy) {
			c.missesANumber(headers)
		}
		return
	}
	m, err := native.DecodeSessionLiveCopy(c.env.Session, headers, body)
	if err != nil {
		c.missesANumber(headers)
		return
	}
	defer c.act()
	if c.mailbox == "" {
		if c.liveBox != m.MailboxID {
			c.liveBox, c.liveSeq, c.liveSince = m.MailboxID, 0, 0
		}
		c.liveSeq, c.liveSince = max(c.liveSeq, m.Seq), max(c.liveSince, m.Seq)
		if c.mail.open && c.passed[m.MessageID] {
			c.behindAt = time.Now()
		}
		c.missesLive(m, true)
		return
	}
	if c.noList && c.is(keepsLiveCopiesOverNewRights) && m.MailboxID == c.mailbox {
		c.kept = append(c.kept, m.SessionMailCopy)
		return
	}
	if m.MailboxID != c.mailbox && (c.form().WaitsForThePage || c.left[m.MailboxID] && !c.is(goesBackAtALiveCopy)) {
		c.asksForARead()
		c.boxAsks = c.gapsAsked
		c.missesLive(m, true)
		return
	}
	if m.MailboxID != c.mailbox {
		c.otherMailbox("")
		c.liveBox, c.liveSeq, c.liveSince = m.MailboxID, m.Seq, 0
		if c.is(countsTheFirstNumberOfAMailbox) {
			c.mailbox, c.reach = m.MailboxID, m.Seq
		}
		c.missesLive(m, true)
		return
	}
	wrong := m.ListSeq == 0 || m.Kind == ""
	if c.base != nil && m.LogID != "" && c.base.LogID != m.LogID && !c.owesStart && !c.noList && !c.is(comparesNumbersAlone) {
		if c.leftLogs[m.LogID] && !c.is(signsInForEachLateCopy) && (c.signedFor[m.LogID] || !c.is(signsInOnceForALateCopy)) {
			c.asksForARead()
			c.asksLeft = true
		} else {
			c.signedFor[m.LogID] = true
			c.hearsLog(m.LogID)
		}
	}
	fits := c.firstPage && !c.fresh && !c.owesRights && m.Kind != native.SessionLiveGap && !wrong && m.Before == c.number && (!c.more || c.endsShort) && !c.waits() && c.openCount() < mostOpen &&
		c.first != nil && (c.first.LogID == m.LogID || c.is(comparesNumbersAlone)) && m.ListSeq >= c.first.ListSeq
	if c.is(looksAtBeforeAlone) {
		fits = m.Before == c.number && c.firstPage
	}
	if c.is(givesEachLiveCopy) {
		fits = c.firstPage && m.Kind != native.SessionLiveGap
	}
	if c.is(readsForEachLiveCopy) || c.is(dropsLiveCopiesForAnotherLog) && c.otherLog != "" || c.is(dropsLiveCopiesBesideAList) && c.list.open {
		fits = false
	}
	if c.dropsLive {
		return
	}
	if !fits {
		if c.is(refusesUnderADroppedNumber) {
			c.highestOf[m.MessageID] = max(c.highestOf[m.MessageID], m.Seq)
		}
		if m.Seq > c.number {
			c.reach = max(c.reach, m.Seq)
		} else if c.is(readsForADouble) {
			c.asksForARead()
			c.act()
		}
		if !c.is(givesEachLiveCopy) {
			c.missesLive(m, false)
		}
		return
	}
	c.number, c.through = m.Seq, numbered{seq: m.Seq, logSeq: m.LogSeq, logID: m.LogID}
	c.furthest = max(c.furthest, m.Seq)
	if c.shownAs[m.MessageID] = max(c.shownAs[m.MessageID], m.Seq); c.hostHas(m.MessageID) {
		c.given = max(c.given, m.Seq)
	}
	c.saysNumbers(&native.SessionMailPage{MailboxID: c.mailbox, Copies: []native.SessionMailCopy{m.SessionMailCopy}})
	isTaken := false
	for at := range c.missed {
		isTaken = isTaken || at.box == c.mailbox && at.seq == m.Seq && at.id != m.MessageID
	}
	if c.takeCopy(m.SessionMailCopy, true); isTaken && (c.is(readsAnewAtATakenNumber) || c.is(knowsNoPlaceAfterReadingAnew)) {
		c.anew = true
		c.reset()
	}
	c.readsAtAWord()
}

func ownMailbox(subject []string, session string) bool {
	prefix := native.SessionMailboxPrefix + session + "."
	return len(subject) == 1 && len(subject[0]) > len(prefix) && subject[0][:len(prefix)] == prefix
}

func newerFormat(body string) (float64, bool) {
	var form struct {
		Format float64 `json:"format"`
	}
	if json.Unmarshal([]byte(body), &form) != nil || form.Format <= 1 || form.Format != math.Trunc(form.Format) {
		return 0, false
	}
	return form.Format, true
}

func takesMode(payload string, modes []string) bool {
	var form struct {
		Delivery *struct {
			Mode any `json:"mode"`
		} `json:"delivery"`
	}
	if json.Unmarshal([]byte(payload), &form) != nil || form.Delivery == nil {
		return true
	}
	mode, ok := form.Delivery.Mode.(string)
	return ok && slices.Contains(modes, mode)
}

func (c *sample) place() (numbered, bool) {
	if c.staysAt.seq > 0 && c.staysAt.seq == c.through.seq {
		return c.staysAt, true
	}
	if c.known && (c.is(readsAnewAtATakenNumber) && c.fresh && c.firstPage && (c.mail.open || c.mail.tries > 0) || c.is(knowsNoPlaceAfterReadingAnew) && c.anew) {
		at := c.answeredPlace
		return numbered{seq: at.Seq, logID: at.LogID, logSeq: at.LogSeq}, at.Seq > 0
	}
	if c.is(readsAnewBehindALiveCopy) && c.fresh && c.firstPage && (c.mail.open || c.mail.tries > 0) {
		return numbered{}, false
	}
	last, holds := c.floor, c.holdsFrom()
	if open := slices.IndexFunc(c.reading, func(n numbered) bool { return !n.done }); open > 0 && c.is(namesItsOwnPlaceBelowTheAnsweredOne) && c.known && c.reading[open-1].seq < c.confirmed {
		return c.reading[open-1], true
	}
	if holds > 0 && last.seq >= holds {
		return numbered{}, false
	}
	for _, n := range c.reading {
		if !n.done && c.is(namesNothingBeforeAHiddenCopy) && n.seq <= c.sent {
			return numbered{}, false
		}
		if n.id != "" && !n.done && (c.is(passesACopyUnderAGap) && n.seq <= c.lostUpTo || c.is(passesOpenRefusals) && c.refusals[n.id] != nil) {
			last = n
			continue
		}
		if (!n.done || holds > 0 && n.seq >= holds || !c.fresh && n.seq > c.number) && !c.is(namesTheHighestHandled) {
			if c.is(namesTheEndOfAPage) && !c.fresh && c.placeNamed && last.seq < c.through.seq && c.through.seq < n.seq && (holds == 0 || c.through.seq < holds) {
				last = c.through
			}
			c.floor = last
			return last, last.seq > 0
		}
		if n.seq > last.seq {
			last = n
		}
	}
	if c.through.seq > last.seq && (holds == 0 || c.through.seq < holds) {
		last = c.through
	}
	c.floor = last
	return last, last.seq > 0
}

func (c *sample) gapsOverSome() bool {
	return slices.ContainsFunc(slices.Collect(maps.Keys(c.gaps)), func(g string) bool { return c.gaps[g] == gapSaved })
}

// owesARead says that a read is out or goes at the next occasion.
func (c *sample) owesARead() bool {
	return c.mailbox == "" || c.fresh || c.gapsAsked || c.mail.open || c.mail.unfit || c.mail.tries > 0
}

func (c *sample) sendReceipt() {
	if c.is(letsItsReadsTakeAllPlaces) && c.more || (c.awaitsPage && c.owesARead() || c.awaitsBeat) && !c.stopping {
		return
	}
	if c.is(holdsReceiptsWithoutAList) && c.noList || c.is(holdsReceiptsForARecovery) && c.afterRecovery {
		return
	}
	if !c.firstPage && !c.is(receiptAtOnce) || c.mailbox == "" || c.is(waitsForAPageWithItsPlace) && !c.placeNamed && !c.stopping || c.is(sendsNoneAfterANamelessPage) && c.nameless || c.pagesOwed > 0 && !c.stopping {
		return
	}
	place, ok := c.place()
	if c.waitsForOther(native.SessionCallVerbReceipt, c.mailbox) {
		return
	}
	if ok && c.receipt.repair && place.seq > c.sent && !c.is(waitsInTheRepair) && (!c.receipt.named || c.is(repairsInANamedWait)) {
		c.receipt.notYet = time.Time{}
	}
	if c.is(hurriesForEachGap) && c.receipt.repair && !c.receipt.named && slices.Contains(slices.Collect(maps.Values(c.gaps)), gapSaved) {
		c.receipt.notYet = time.Time{}
	}
	if c.receipt.repair && !c.receipt.named && (c.is(namesANewerOneInTheRepair) || c.is(growsWithEachLowerPlace) || c.pausesOn()) && (c.handled != c.told || c.unnamedGap() && !c.confirmsWithItsPlace()) {
		c.receipt.notYet = time.Time{}
	}
	if c.is(repeatsWhatItHasNamed) && c.receipt.repair && !c.receipt.named && c.handled != nil && c.handled == c.told && !c.hurried {
		c.hurried, c.told, c.receipt.notYet = true, nil, time.Time{}
	}
	if c.is(hurriesFromTheWordToStop) && c.stopping && !c.receipt.named {
		c.receipt.notYet = time.Time{}
	}
	if c.is(leavesAPlaceThatStaysLower) && c.lowers > 1 && c.handled == c.told && !c.gapsOverSome() {
		return
	}
	if !c.receipt.may() {
		return
	}
	var gaps []native.SessionGapID
	for gap, state := range c.gaps {
		if state == gapSaved {
			gaps = append(gaps, native.SessionGapID{Session: c.env.Session, GapID: gap})
		}
	}
	if c.is(silentBelowTheAnsweredPlace) && len(gaps) == 0 && ok && c.known && place.seq <= c.confirmed {
		return
	}
	if len(gaps) == 0 && (c.handled == c.told || c.is(keepsHandledToItself)) && (!ok || c.known && (place.seq <= c.confirmed && !c.is(answersAHigherPlace) || place.seq == c.confirmed)) {
		return
	}
	if c.is(waitsForTheNextCopy) && len(gaps) == 0 && c.known && c.openCount() == 0 {
		return
	}
	request := native.SessionReceiptRequest{RequestID: c.nextID(), MailboxID: c.mailbox, LogID: place.logID, Places: map[string]native.SessionPlace{}, Gaps: gaps}
	if request.LogID == "" && c.first != nil {
		request.LogID = c.first.LogID
	}
	if ok {
		request.Places[c.env.Session] = native.SessionPlace{Seq: place.seq, LogID: place.logID, LogSeq: place.logSeq}
	}
	handled := c.handled
	if handled != c.told && !c.is(neverNamesHandled) {
		request.Handled = handled
	}
	if c.is(namesThePlaceAsHandled) && ok && place.id != "" {
		request.Handled = &native.SessionHandled{LogID: place.logID, LogSeq: place.logSeq, MessageID: place.id}
	}
	if c.is(passesExpiredCalls) && ok && c.through.seq > place.seq && c.gapsOverSome() {
		request.Places[c.env.Session] = native.SessionPlace{Seq: c.through.seq, LogID: c.through.logID, LogSeq: c.through.logSeq}
	}
	if c.is(inventsAPlace) && !ok && len(c.reading) > 0 {
		request.Places[c.env.Session] = native.SessionPlace{Seq: c.reading[0].seq - 1, LogID: c.reading[0].logID, LogSeq: c.reading[0].logSeq}
	}
	if c.is(omitsThePlace) && len(gaps) > 0 || c.is(omitsThePlaceOfAnEmptyPage) && len(gaps) > 0 && len(c.reading) == 0 {
		clear(request.Places)
	}
	if c.bend.receipt != nil {
		c.bend.receipt(c, &request)
	}
	backs := len(c.backsTo)
	body, err := native.EncodeSessionReceiptRequest(request)
	mailbox := c.mailbox
	for _, named := range gaps {
		gap := named.GapID
		c.gapsOut[gap] = true
		delete(c.gapsAgain, gap)
	}
	c.sent, c.receiptAs = max(c.sent, place.seq), fmt.Sprint(mailbox, place.seq, len(gaps))
	sent, stay := time.Now(), c.stays
	c.receipt.goesTo = boxCall{native.SessionCallVerbReceipt, mailbox}
	c.send(&c.receipt, native.SessionCallVerbReceipt, body, err, func(raw []byte) (bool, time.Duration, bool) {
		a, err := native.DecodeSessionReceiptAnswer(raw)
		err = cmp.Or(err, c.contradicts(a.Refusal, mailbox))
		c.hearsHowItWent(boxCall{native.SessionCallVerbReceipt, mailbox}, a.Refusal, err, sent)
		if done, retry, unfit := c.refused(a.Refusal, err); !done || a.Refusal != nil {
			return done, retry, unfit
		}
		if c.is(dropsTheAnswerOfALeftMailbox) && stay != c.stays {
			return true, 0, false
		}
		c.receiptAt = time.Now()
		for _, named := range gaps {
			gap := named.GapID
			if c.again[gap]++; c.is(confirmsAGapTwiceMore) && c.again[gap] < 3 {
				continue
			}
			if !c.gapsAgain[gap] {
				delete(c.gaps, gap)
			}
			delete(c.gapsAgain, gap)
			delete(c.gapsOut, gap)
			c.gapsOver[gap], c.readOwedAt[gap] = time.Now(), (c.fresh || c.more || c.gapsAsked || c.reach > c.number || c.owesAWord()) && !c.mail.open && c.mail.tries == 0 && !c.is(forgetsAReadThatWaits)
		}
		c.told = handled
		if a.Result.MailboxID != mailbox || mailbox != c.mailbox {
			return true, 0, false
		}
		if ok && slices.ContainsFunc(c.backsTo[backs:], func(to uint64) bool { return place.seq > to }) {
			return true, 0, false
		}
		switch at := a.Result.Places[c.env.Session]; {
		case at.Seq >= c.sent:
			c.lowerSince = time.Time{}
		case c.lowerSince.IsZero():
			c.lowerSince = time.Now()
		}
		if c.is(countsAReceiptForAllMail) && !c.wantsSince.IsZero() {
			c.wantsSince = time.Now()
			c.later(silentAfter+time.Millisecond, func() {})
		}
		if at := a.Result.Places[c.env.Session]; !c.known || at.Seq != c.confirmed {
			c.confirmed, c.answeredPlace, c.known, c.status.Mail.AnsweredMovedAt = at.Seq, at, true, time.Now()
			for _, n := range c.reading {
				if c.is(forgetsBeforeTheNextPage) && c.fresh && n.seq <= at.Seq {
					delete(c.done, n.id)
				}
				if r := c.refusals[n.id]; c.is(givesARefusedMessageAgain) && r != nil && r.over && n.seq <= at.Seq {
					delete(c.refusals, n.id)
					delete(c.done, n.id)
				}
				if c.is(forgetsAtTheFirstNumber) && n.seq <= at.Seq {
					delete(c.done, n.id)
				}
			}
		}
		if c.lowers++; c.confirmed >= c.sent {
			c.lowers = 0
		}
		c.forgetsWhatIsPassed()
		own, _ := c.place()
		if ok && c.confirmed < place.seq || c.is(growsWithEachLowerPlace) && c.confirmed < c.sent || c.pausesOn() && c.lowers > 0 && own.seq > c.confirmed {
			if c.pausesOn() {
				c.receipt.tries = 0
			}
			if c.is(holdsAGapForTwoPauses) {
				c.receipt.tries = 1
			}
			c.later(0, func() { c.receipt.repair = true })
			c.receipt.since = time.Time{}
			return false, 0, false
		}
		return true, 0, false
	})
}

// confirmsWithItsPlace says that a gap waits where the place that its receipt names goes again after a pause.
func (c *sample) confirmsWithItsPlace() bool {
	return c.is(confirmsAGapWithItsPlace) || c.is(holdsAGapForTwoPauses)
}

// unnamedGap says that the host has saved a gap which no receipt has named.
func (c *sample) unnamedGap() bool {
	for gap, state := range c.gaps {
		if state == gapSaved && !c.gapsOut[gap] && c.gapsOver[gap].IsZero() {
			return true
		}
	}
	return false
}

// isFromBefore says that a call went out before the present mailbox was taken in, so that its answer leads back to none that was left.
func (c *sample) isFromBefore(mailbox string, sent time.Time) bool {
	return sent.Before(c.boxAt) && (c.mailbox != "" || c.left[mailbox])
}

// hearsOfTheMailbox takes from an answer to an older try which mailbox it names: the first one, or another than the present for which one read goes.
func (c *sample) hearsOfTheMailbox(verb string, raw []byte, sent time.Time) {
	named, newest := "", uint64(0)
	switch verb {
	case "heartbeat":
		if a, err := native.DecodeHeartbeatAnswer(raw); err == nil && a.Mail != nil {
			named, newest = a.Mail.MailboxID, a.Mail.Newest[c.env.Session]
		}
	case native.SessionCallVerbReceipt:
		if a, err := native.DecodeSessionReceiptAnswer(raw); err == nil && a.Refusal != nil && a.Refusal.Code == native.SessionCallRefusalOtherMailbox {
			named = a.Refusal.MailboxID
		}
	case native.SessionCallVerbRefuse:
		if a, err := native.DecodeSessionRefuseAnswer(raw); err == nil && a.Refusal != nil && a.Refusal.Code == native.SessionCallRefusalOtherMailbox {
			named = a.Refusal.MailboxID
		}
	}
	switch {
	case named == "" || named == c.mailbox:
	case c.mailbox == "" && !c.isFromBefore(named, sent), verb == "heartbeat" && (c.is(goesOverAtALateHeartbeat) && !sent.Before(c.boxAt) || c.is(goesBackAtALateHeartbeat)):
		c.namesMailbox(named)
		c.reach = max(c.reach, newest)
	default:
		c.asksForARead()
	}
}

// asksForARead owes a read that goes out from now on. One that went out in the same moment, but before, doesn't count.
func (c *sample) asksForARead() {
	if c.mail.open && c.is(forgetsTheSecondWord) {
		return
	}
	c.gapsAsked, c.asksAt = true, time.Now()
	c.asksBehind = c.mail.open && c.mailAt.Equal(c.asksAt)
}

// longestBeatPause is how long a refused heartbeat holds the next one at most.
const longestBeatPause = 30 * time.Second

func (c *sample) sendBeat() {
	if !c.beat.may() || time.Now().Before(c.nextBeat) && c.beat.tries == 0 {
		return
	}
	presence := c.env.Presence
	request := native.HeartbeatRequest{RequestID: c.nextID(), Presence: &presence, Mail: &native.HeartbeatMailRequest{}}
	if c.mailbox != "" && c.given > 0 {
		request.Mail = &native.HeartbeatMailRequest{MailboxID: c.mailbox, AtHost: map[string]uint64{c.env.Session: c.given}}
	}
	if c.bend.heartbeat != nil {
		c.bend.heartbeat(c, &request)
	}
	body, err := native.EncodeHeartbeatRequest(request)
	sent := time.Now()
	c.nextBeat = sent.Add(heartbeatEvery)
	c.wakeAt(c.nextBeat)
	isDue := !sent.Before(c.regular.Add(-2 * time.Second))
	if c.is(waitsForTheRegularBeat) || c.is(beatsOnBesideExtraOnes) {
		isDue = !c.regular.IsZero() && !sent.Before(c.regular)
	}
	if isDue {
		for _, a := range []*asking{&c.list, &c.mail, &c.receipt} {
			if a.unfit && c.is(repeatsBetweenTwoHeartbeats) {
				a.notYet = sent.Add(11500 * time.Millisecond)
				c.wakeAt(a.notYet)
			}
			if a.heldOn = a.unfit && !a.heldOn && c.is(waitsForTheHeartbeatAfterNext); !a.heldOn {
				a.unfit = false
			}
		}
		for _, r := range c.refusals {
			r.unfit = false
		}
	}
	isRegular := !sent.Before(c.regular)
	if isRegular || c.is(beatsOnOverConnections) && !sent.Before(c.regular.Add(-2*time.Second)) {
		c.regular = sent.Add(heartbeatEvery)
	}
	if c.beatsOn() {
		c.nextBeat = c.regular
		c.wakeAt(c.nextBeat)
	}
	c.later(0, func() {})
	c.send(&c.beat, "heartbeat", body, err, func(raw []byte) (bool, time.Duration, bool) {
		a, err := native.DecodeHeartbeatAnswer(raw)
		switch {
		case err != nil:
			return false, 0, false
		case a.Refusal != nil && a.Refusal.Code == native.HeartbeatRefusalUnavailable:
			if !c.is(waitsForTheRegularBeatAfterAWait) {
				c.nextBeat = time.Now()
			}
			return false, time.Duration(a.Refusal.RetryAfterMs) * time.Millisecond, false
		case a.Refusal != nil:
			if !c.beatUnfit && !c.is(silentAboutABadHeartbeat) && !(c.is(silentAboutALateMalformedBeat) && isLateBeat(sent)) {
				c.tell(runs.Told{Kind: runs.ToldCallUnfit, Call: "heartbeat"})
			}
			c.beatUnfit = true
			return true, 0, false
		case a.Mail == nil:
			c.hearsUnknown()
			return !c.is(dropsABadMailPart), 0, false
		case a.Mail.State == native.HeartbeatMailStateUnknown:
			if c.is(takesUnknownForNothingOff) {
				clear(c.heardOff)
			}
			c.hearsUnknown()
			c.nextBeat = time.Now().Add(wait(c.rand, time.Duration(a.Mail.RetryAfterMs)*time.Millisecond))
			if c.is(beatsOnBesideExtraOnes) {
				c.nextBeat = time.Now().Add(time.Duration(a.Mail.RetryAfterMs) * time.Millisecond)
			}
			c.mailTill = c.nextBeat
			if c.regular.Before(c.nextBeat) && !c.is(waitsWithItsPresenceForTheMail) {
				c.nextBeat = c.regular
			}
			if isRegular && c.is(beatsOnceMoreBehindTheRegularOne) {
				c.nextBeat = sent.Add(time.Second)
			}
			c.wakeAt(c.nextBeat)
			return true, 0, false
		}
		c.unknown, c.beatUnfit = time.Time{}, false
		if c.is(takesHeartbeatsForProgress) {
			c.wantsSince = time.Time{}
		}
		c.takeMail(*a.Mail, sent)
		return true, 0, false
	})
	c.beatsOut[c.beat.number], c.awaitsBeat = sent, false
}

// beatsOn is a client whose regular heartbeats go on over a new connection. Either it takes one that goes just before the regular one in its
// place, or both go.
func (c *sample) beatsOn() bool {
	return slices.Contains([]string{beatsOnOverConnections, beatsOnBesideExtraOnes, beatsOnceMoreBehindTheRegularOne}, c.flaw)
}

func (c *sample) hearsUnknown() {
	if c.unknown.IsZero() {
		c.unknown = time.Now()
		c.later(silentAfter+time.Second, func() {})
	}
}

// hearsAnOldWord is for an answer that names another mailbox, to a call from before the present one was taken in: one read may go for it.
func (c *sample) hearsAnOldWord() {
	if c.is(hearsOlderTriesOnTheMailbox) || c.is(readsTwiceForAnOldWord) {
		c.asksForARead()
		c.readsAgain = c.is(readsTwiceForAnOldWord)
	}
}

func (c *sample) takeMail(m native.HeartbeatMail, sent time.Time) {
	if c.is(passesOverTheMailOfALateBeat) && isLateBeat(sent) {
		return
	}
	c.log = m.LogID
	c.dropsLive = false
	if m.MailboxID != c.mailbox && !c.isFromBefore(m.MailboxID, sent) {
		c.namesMailbox(m.MailboxID)
	} else if m.MailboxID != c.mailbox {
		c.hearsAnOldWord()
	}
	if newest := m.Newest[c.env.Session]; m.MailboxID == c.mailbox && newest > c.number {
		if c.fresh && newest <= c.reached {
			c.heardAgain = newest
		} else {
			c.reach = max(c.reach, newest)
		}
	}
	if _, held := c.anyGap(); m.Gaps && !held && !sent.Before(c.receiptAt) && !c.is(readsForNumbersAlone) || c.is(readsAtEachHeartbeat) {
		c.asksForARead()
	}
	if c.forGood && !c.is(owesASignInAfterTheEnd) {
		return
	}
	counts := !sent.Before(c.listAt) || c.is(countsNamesFromItsLastStart) && sent.After(c.startedAt) || c.is(signsInForABeatBeforeItsStart)
	if m.ReplacesWanted && counts && !c.is(signsInForNoNames) {
		c.owesNames = c.owesNames || !c.owesStart
		c.owesStart = true
	}
	if sent.Before(c.listAt) && !c.is(takesALateHeartbeat) && !(c.is(takesTheListOfALateBeat) && isLateBeat(sent)) || c.noList {
		return
	}
	if c.is(givesAnOpenSignInUp) && c.owesStart && c.list.open && c.base != nil && c.base.LogID != m.LogID {
		c.hearsLog(m.LogID)
	}
	if c.first != nil && c.base != nil && c.base.LogID != m.LogID && c.mayDropItsBase() && !(c.is(waitsTenMinutesForAnotherLog) && c.listRights != c.rights) {
		c.hearsLog(m.LogID)
	}
	if own := c.base; own != nil && own.LogID == m.LogID {
		if m.ListSeq == nil || *m.ListSeq != own.ListSeq || m.ListWrite != own.Write {
			c.reconciles = c.reconciles || c.listRights == c.rights && !c.is(neverReconciles) && !(c.is(forgetsTheNumberOfANewLog) && own.LogID != c.startLog)
			c.askedBoth = m.ReplacesWanted
			if m.ListSeq == nil && !c.is(waitsWhereNoListIs) {
				c.restateAt = time.Now()
				if c.listRights != c.rights && c.is(hurriesWhereNoListIs) {
					c.list.notYet = time.Time{}
				}
			}
		} else {
			c.confirms(m, sent)
		}
	}
	off := map[string][]string{}
	for why, topics := range m.TakenOff {
		off[why] = slices.DeleteFunc(slices.Clone(topics), func(topic string) bool { return c.askedIn[topic] == c.listCall+1 && !c.is(takesARemovalAskedFor) })
	}
	c.forgetsWords(m.TakenOff, nil, sent, nil, nil)
	seq := uint64(0)
	if m.ListSeq != nil {
		seq = *m.ListSeq
	}
	if (!c.is(dropsRemovalsUnderANewLog) || m.LogID == c.startLog) && !(c.holdsRemovals() && c.listAt.IsZero()) {
		c.hearOff(off, m.LogID, seq)
	}
}

// holdsRemovals is a client that takes no removal from a heartbeat before its first list, and holds one that comes with a list for which
// the host is asked.
func (c *sample) holdsRemovals() bool {
	return c.is(holdsARemovalForItsList) || c.is(losesARemovalWithItsList)
}

func (c *sample) anyGap() (string, bool) {
	for gap := range c.gaps {
		return gap, true
	}
	return "", false
}

func (c *sample) confirms(m native.HeartbeatMail, sent time.Time) {
	missing := false
	for at, x := range c.missed {
		missing = missing || at.box == c.mailbox && x.owed && !c.hasGot(at.id) && !c.is(saysNothingIsMissingBesideADroppedCopy)
	}
	if !m.ListRead || m.Gaps || slices.ContainsFunc(c.saves, func(s *saving) bool { return s.news.List != nil }) {
		return
	}
	c.status.ListConfirmedAt, c.confirmedAt = sent, sent
	if newest := m.Newest[c.env.Session]; !missing && m.MailboxID == c.mailbox && (newest <= c.given || !c.fresh && !c.waits() && newest <= c.number) {
		c.status.NothingMissingAt = sent
	}
}

func (c *sample) endFollows(topic string) []string {
	var ids []string
	if c.is(keepsAFollowThatEnded) {
		return nil
	}
	c.changes = slices.DeleteFunc(slices.Clone(c.changes), func(x runs.Change) bool {
		ends := x.Topic == topic && (!x.Ends && x.WasFollowed || c.is(strikesEachChange))
		if ends {
			ids = append(ids, x.ID)
		}
		return ends
	})
	return ids
}

type removal struct {
	log     string
	over    bool
	seq     uint64
	savedAt time.Time
}

func (c *sample) withoutTold(l *native.SessionList) *native.SessionList {
	told := func(topic string) bool {
		return c.heardOff[topic] != nil && !c.heardOff[topic].over && !c.is(savesARemovedTopic)
	}
	out := *l
	out.Topics = slices.DeleteFunc(slices.Clone(l.Topics), told)
	out.LeavesOut = slices.DeleteFunc(slices.Clone(l.LeavesOut), func(g native.SessionTopicGap) bool { return told(g.Topic) })
	return &out
}

func namedOff(off map[string][]string, topic string) bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(off)), func(topics []string) bool { return slices.Contains(topics, topic) })
}

func (c *sample) forgetsWords(off map[string][]string, l *native.SessionList, sent time.Time, added []string, knew map[string]*removal) {
	for topic, r := range c.heardOff {
		own := slices.Contains(added, topic)
		newer := l != nil && slices.Contains(l.Topics, topic) && (own || l.LogID == r.log && l.ListSeq > r.seq || knew[topic] == r && !namedOff(off, topic) && !c.is(goesByTheNumberOfARemoval))
		told := !r.savedAt.IsZero() && (!sent.Before(r.savedAt) || c.is(takesAnOlderAnswer))
		if !newer && (!told || namedOff(off, topic)) {
			continue
		}
		delete(c.words, topic)
		if c.is(neverForgetsARemoval) {
			continue
		}
		if r.savedAt.IsZero() {
			r.log, r.seq, r.over = l.LogID, l.ListSeq, true
		} else {
			delete(c.heardOff, topic)
		}
	}
}

func (c *sample) hearOff(off map[string][]string, log string, seq uint64) {
	var news runs.News
	for _, why := range slices.Sorted(maps.Keys(off)) {
		for _, topic := range off[why] {
			if c.is(silentAboutTakenOff) {
				continue
			}
			if c.heardOff[topic] == nil || c.is(tellsAtEachHeartbeat) {
				c.heardOff[topic] = &removal{log: log, seq: seq}
				if c.movedOn[topic] && !c.is(namesAMoveAsSavedForEver) {
					delete(c.words, topic)
				}
				if !c.is(comparesWithTheOldList) {
					c.topics = slices.DeleteFunc(slices.Clone(c.topics), func(x string) bool { return x == topic })
				}
				c.whole = slices.DeleteFunc(slices.Clone(c.whole), func(x string) bool { return x == topic && c.leavesOutOfItsWhole(x) })
				news.TakenOff = append(news.TakenOff, runs.TopicWord{Topic: topic, Reason: why})
				news.Answered = append(news.Answered, c.endFollows(topic)...)
			}
		}
	}
	if len(news.TakenOff) == 0 {
		return
	}
	c.queue(news, func() {
		for _, word := range news.TakenOff {
			if r := c.heardOff[word.Topic]; r != nil {
				r.savedAt = time.Now()
				if r.over {
					delete(c.heardOff, word.Topic)
				} else if !c.is(keepsASavedWord) {
					c.words[word.Topic] = true
				}
			}
			c.endFollows(word.Topic)
		}
	})
}

type try struct {
	knew    map[string]*removal
	at      time.Time
	request native.SessionListRequest
	ids     map[string][]string
	alone   bool
}

func (c *sample) hearsSaved(t try, l *native.SessionListResult) {
	switch {
	case l == nil || l.List == nil || c.is(confirmsWithoutAPause):
	case len(l.List.TakenOff) > 0 && len(t.request.Saved) > 0:
		c.savedAfter = time.Now().Add(wait(c.rand, pauses[min(c.savedRow, len(pauses)-1)]))
		c.savedRow++
		c.wakeAt(c.savedAfter)
	case len(l.List.TakenOff) == 0 && l.Status == native.SessionListStatusStored:
		c.savedRow, c.savedAfter = 0, time.Time{}
	}
}

// followedBefore says that a follow of the topic waits, and that the session may have had the topic before: the saved list has it, the
// host has marked the follow, or the library has made it.
func (c *sample) followedBefore(topic string) bool {
	latest, waits := c.latestWishes()[topic]
	return waits && !latest.Ends && (slices.Contains(c.savedTopics, topic) || slices.ContainsFunc(c.changes, func(x runs.Change) bool {
		return x.Topic == topic && (x.WasFollowed || strings.HasPrefix(x.ID, "of "))
	}))
}

// waitsInLater says that the service could not judge the topic, and that no answer has taken it out of that wait.
func (c *sample) waitsInLater(topic string) bool {
	till, waits := c.laterTill[topic]
	return waits && (time.Now().Before(till) || !c.is(leavesOutAWaitThatIsOver))
}

// namesBehindItsList are the topics that a whole list names behind the remembered ones: those that the service could not judge yet, or may
// not have judged before the start.
func (c *sample) namesBehindItsList() []string {
	var out []string
	for topic, latest := range c.latestWishes() {
		atStart := c.atStart[topic] && !c.is(forgetsWhatWaitedAtItsStart)
		isPutOff := c.followedBefore(topic) && (atStart || c.waitsInLater(topic))
		if slices.Contains(c.topics, topic) || c.is(leavesOutWhatWaits) {
			continue
		}
		if isPutOff || atStart && (c.is(namesEachFollowOfItsStart) && !latest.Ends || c.is(namesATopicWhoseEndWaits)) {
			out = append(out, topic)
		}
	}
	slices.Sort(out)
	return out
}

func (c *sample) nextList() (try, bool) {
	t := try{at: time.Now(), knew: maps.Clone(c.heardOff), ids: map[string][]string{}, request: native.SessionListRequest{RequestID: c.nextID(), Base: c.base, Start: c.owesStart, NewSession: c.newSession, Add: []string{}, Remove: []string{}, Saved: []string{}}}
	r := &t.request
	switch {
	case c.adding && !c.is(goesOnBeforeTheNames):
		return t, false
	case c.is(sendsTheWholeListAtStart) && c.owesStart:
		r.Whole, r.Add = true, slices.Clone(c.topics)
	case c.noList:
		if !c.marked && !c.newSession && !c.is(sendsBeforeTheMark) {
			return t, false
		}
		if c.base != nil && c.remembered && !(c.is(asksTheHostAlthoughItRemembers) && !c.askedAnyway) {
			c.whole, c.wholeReady = slices.Concat(c.topics, c.namesBehindItsList()), true
			for topic, r := range c.heardOff {
				if c.is(bringsBackWhatIsOff) && !r.over && r.savedAt.IsZero() {
					c.whole = append(slices.Clone(c.whole), topic)
				}
			}
		}
		if c.is(asksTheHostAlthoughItRemembers) && !c.askedAnyway {
			c.askedAnyway = true
		}
		if !c.wholeReady && !c.is(sendsAWholeListUnnamed) {
			c.askWhole()
			return t, false
		}
		r.Whole, r.Start, r.Add = true, true, slices.Clone(c.whole)
		for _, topic := range r.Add {
			switch {
			case c.is(strikesAnEndWithTheWholeList):
				t.ids[topic] = c.idsOf(topic)
			case c.base == nil || !c.is(repeatsAFollowOfTheRememberedList):
				t.ids[topic] = c.followsOf(topic)
			}
		}
		for _, change := range c.changes {
			if c.is(strikesWhatAWholeListLeavesOut) && !change.Ends && !slices.Contains(r.Add, change.Topic) {
				t.ids[change.Topic] = c.idsOf(change.Topic)
			}
		}
	case c.owesStart || c.owesRights:
		if c.gates > 0 && !c.is(signsInBeforeTheNotice) {
			return t, false
		}
		if c.is(forgetsTheBaseOfAChanged) && c.logOfChanged {
			r.Base = nil
		}
		if c.is(changesWithTheSignIn) {
			c.addWishes(&t)
		}
	default:
		if c.gates > 0 {
			return t, false
		}
		if c.listRights != c.rights && !c.is(changesOverOtherRights) {
			ready := len(c.words) > 0 || !time.Now().Before(c.restateAt)
			for topic, change := range c.latestWishes() {
				ready = ready || !c.is(waitsWithItsRights) && change.ID != "" && (change.Ends || !c.awaitsNotice(topic)) && !c.hasToWait(topic, change.Ends)
			}
			return t, !c.is(neverRestates) && (ready || c.is(changesUnderOtherRights))
		}
		if !time.Now().Before(c.changesAfter) {
			c.addWishes(&t)
		}
		r.Saved = slices.Sorted(maps.Keys(c.words))
		if c.is(namesAMoveAsSavedForEver) && (len(r.Add)+len(r.Remove)+len(r.Saved) > 0 || c.reconciles) {
			for topic := range c.movedOn {
				if !slices.Contains(r.Saved, topic) {
					r.Saved = append(r.Saved, topic)
				}
			}
			slices.Sort(r.Saved)
		}
		if len(r.Add)+len(r.Remove) == 0 && (len(r.Saved) == 0 || time.Now().Before(c.savedAfter)) && !c.reconciles {
			return t, false
		}
	}
	if r.Start {
		presence := c.env.Presence
		r.Presence = &presence
	}
	return t, true
}

func (c *sample) latestWishes() map[string]runs.Change {
	latest := map[string]runs.Change{}
	for _, change := range c.changes {
		latest[change.Topic] = change
	}
	return latest
}

// hasToWait says whether the service could not judge the topic, and its time is not over. An end of it goes at once.
func (c *sample) hasToWait(topic string, ends bool) bool {
	return time.Now().Before(c.laterTill[topic]) && (!ends || c.is(holdsTheEndForLater))
}

func (c *sample) awaitsNotice(topic string) bool {
	r := c.heardOff[topic]
	return r != nil && r.savedAt.IsZero() && !c.is(followsBeforeTheNotice)
}

func (c *sample) addWishes(t *try) {
	latest := c.latestWishes()
	var order []string
	for _, change := range c.changes {
		if !slices.Contains(order, change.Topic) {
			order = append(order, change.Topic)
		}
	}
	for _, ends := range []bool{true, false} {
		for _, topic := range order {
			change := latest[topic]
			if change.Ends != ends || c.hasToWait(topic, ends) || !ends && c.awaitsNotice(topic) {
				continue
			}
			if c.alone && len(t.ids) > 0 && (!ends || len(t.request.Remove) == 0) {
				continue
			}
			if ends {
				delete(c.laterTill, topic)
				t.request.Remove = append(t.request.Remove, topic)
			} else {
				t.request.Add = append(t.request.Add, topic)
			}
			t.ids[topic] = c.idsOf(topic)
		}
		if c.alone && len(t.ids) > 0 {
			t.alone = !ends
			return
		}
	}
}

func (c *sample) idsOf(topic string) []string {
	var ids []string
	for _, change := range c.changes {
		if change.Topic == topic {
			ids = append(ids, change.ID)
		}
	}
	return ids
}

func (c *sample) counts(topic string) bool {
	return c.explains(topic, func(runs.Change) bool { return true })
}

func (c *sample) explains(topic string, fits func(runs.Change) bool) bool {
	if c.unsaved[topic] > 0 && c.is(letsAnAnsweredChangeExplain) {
		return true
	}
	r := c.heardOff[topic]
	ends := r != nil && r.savedAt.IsZero() && !c.is(letsADyingFollowExplain)
	return slices.ContainsFunc(c.changes, func(x runs.Change) bool { return x.Topic == topic && fits(x) && (!ends || x.Ends || !x.WasFollowed) })
}

func (c *sample) followsOf(topic string) []string {
	var ids, follows []string
	for _, change := range c.changes {
		if change.Topic != topic {
			continue
		}
		if ids = append(ids, change.ID); !change.Ends {
			follows = slices.Clone(ids)
		}
	}
	return follows
}

// leavesOutOfItsWhole says that the host still names a topic whose removal it is saving.
func (c *sample) leavesOutOfItsWhole(topic string) bool {
	latest := c.latestWishes()[topic]
	isNewer := latest.ID != "" && !latest.Ends && !latest.WasFollowed
	return c.awaitsNotice(topic) && !c.is(namesARemovalAgain) && !(isNewer && c.is(namesANewerFollowOfARemoval))
}

// holdsItsQuestion says that the question to the host waits for a save that takes a topic off or brings one.
func (c *sample) holdsItsQuestion() bool {
	if c.is(asksBehindEverySave) {
		return len(c.saves) > 0
	}
	if (c.is(asksBehindACompletion) || c.is(takesTheListBehindACompletion) || c.is(silentBehindACompletion)) && c.saveOpen && c.saves[0].news.ListAskIsOver {
		return true
	}
	return (c.is(asksBehindEachNotice) || c.is(silentWhileItsQuestionWaits)) && slices.ContainsFunc(c.saves, func(s *saving) bool { return len(s.news.TakenOff)+len(s.news.TakenOn) > 0 })
}

func (c *sample) askWhole() {
	if c.wholeAsked || c.holdsItsQuestion() {
		return
	}
	c.wholeAsked = true
	c.askHost(func(topics []string, known bool) {
		if known {
			c.whole, c.wholeReady, c.wholeAsked = slices.DeleteFunc(topics, c.leavesOutOfItsWhole), true, false
			return
		}
		if !c.is(remembersWhatIsGone) {
			c.topics, c.remembered = nil, c.remembered || !c.is(comparesWithASavedListAlone)
		}
		c.queue(runs.News{FollowsGone: true}, func() { c.whole, c.wholeReady, c.wholeAsked = nil, true, false })
		c.wholeReady = c.is(emptiesTooSoon)
		c.wholeAsked = !c.is(asksTheHostTwice)
	})
}

func (c *sample) askHost(then func(topics []string, known bool)) {
	if c.is(neverAsksTheHost) {
		return
	}
	c.o.WholeList(func(changes []runs.Change, known bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.dead {
			return
		}
		var topics []string
		for _, change := range changes {
			topics = append(topics, change.Topic)
			if !slices.ContainsFunc(c.changes, func(x runs.Change) bool { return x.ID == change.ID }) {
				c.changes = append(c.changes, change)
			}
		}
		then(topics, known)
		c.act()
	})
}

// idleCalls counts the calls of one kind in a row whose answers settled nothing.
type idleCalls struct {
	calls      int
	from, till time.Time
	// begun is when the first of them went, for a client that counts from there on, or as much later as it takes to save up no more than 64.
	begun time.Time
}

func (i idleCalls) isOver() bool { return i.calls >= 64 }

// spreads lets 24 calls of a kind go in a minute once 64 in a row have settled nothing.
func (c *sample) spreads(i *idleCalls, never bool) {
	i.calls++
	if c.is(countsIdleListsFromTheFirst) || c.is(allowsFortyIdleListsAMinute) {
		every := 2500 * time.Millisecond
		if c.is(allowsFortyIdleListsAMinute) {
			every = 1500 * time.Millisecond
		}
		if full := time.Now().Add(-time.Duration(i.calls-1) * every); i.begun.Before(full) {
			i.begun = full
		}
		i.till = i.begun.Add(time.Duration(i.calls-63) * every)
		c.wakeAt(i.till)
		return
	}
	over := i.calls - 64
	if over == 0 {
		i.from = time.Now()
	}
	switch {
	case over < 0 || never:
		return
	case !c.is(sendsItsIdleCallsInBursts):
		i.till = time.Now().Add(2500 * time.Millisecond)
	case over > 0 && over%24 == 0:
		i.till = i.from.Add(time.Duration(over/24) * time.Minute)
	}
	c.wakeAt(i.till)
}

func (c *sample) sendList() {
	if !c.list.may() || time.Now().Before(c.listAfter) || time.Now().Before(c.idleLists.till) || (c.toldToEnd.Load() && !c.is(followsBesideTheEnd) || c.forGood) && !c.is(listsAfterTheEnd) {
		return
	}
	t, ok := c.nextList()
	if !ok && c.otherLog != "" {
		c.openListEnds()
		t, ok = c.nextList()
	}
	if !ok {
		return
	}
	if c.bend.list != nil {
		c.bend.list(c, &t.request)
	}
	maps.DeleteFunc(c.askedIn, func(topic string, call int) bool {
		return call == c.listCall+1 && !slices.Contains(t.request.Add, topic)
	})
	for _, topic := range t.request.Add {
		c.askedIn[topic] = c.listCall + 1
	}
	c.startSeq++
	id, call := c.startSeq, c.listCall
	for _, ids := range t.ids {
		c.carrying[id] = append(c.carrying[id], ids...)
		c.triedAt[id] = c.adopted
	}
	if t.request.Start {
		c.startTries[id] = true
	}
	if t.request.Start && !t.request.Whole && !c.sendsStart && c.list.tries > 0 && !c.is(hearsAnAbandonedList) {
		c.replacesTheList()
		call = c.listCall
	}
	c.sendsStart, c.listAnswered = t.request.Start, false
	body, err := native.EncodeSessionListRequest(t.request)
	c.send(&c.list, native.SessionCallVerbList, body, err, func(raw []byte) (bool, time.Duration, bool) {
		a, err := native.DecodeSessionListAnswer(raw)
		if err == nil && a.Result != nil && a.Result.Status == native.SessionListStatusEnded && t.request.End == "" && !c.is(takesEndedForAnAnswer) {
			err = errContradicts
		}
		if err == nil {
			delete(c.startTries, id)
		}
		if done, retry, unfit := c.refused(a.Refusal, err); !done {
			if c.is(endsAtTryAgain) {
				clear(c.startTries)
			}
			if unfit && !c.is(takesAMalformedListForItsOwn) {
				delete(c.carrying, id)
			}
			if unfit && call != c.listCall && c.is(dropsTheAnswerToAGivenUpList) {
				return false, 0, false
			}
			return done, retry, unfit
		}
		delete(c.carrying, id)
		if t.request.Start || c.is(forgetsASignInForAnotherAnswer) {
			clear(c.startTries)
		}
		if call != c.listCall {
			if t.request.Start && a.Result != nil && a.Result.List != nil {
				c.listID = a.Result.List.ListID
			}
			return true, 0, false
		}
		defer c.openListEnds()
		refused := c.refusedTries
		c.refusedTries = 0
		c.listCall++
		clear(c.replaced)
		if a.Refusal == nil || c.is(takesARefusedListForANewOne) {
			c.listAt = time.Now()
		}
		if a.Refusal == nil && t.request.Start {
			c.startedAt = t.at
		}
		c.hearsSaved(t, a.Result)
		switch {
		case a.Refusal != nil && (t.alone || len(t.request.Add) == 1 && len(t.request.Remove) == 0):
			c.answer(t.ids, runs.News{Refused: []runs.TopicWord{{Topic: t.request.Add[0], Reason: a.Refusal.Code}}})
			if len(c.changes) == 0 && !c.owesStart {
				c.changedRow = 0
			}
		case a.Refusal != nil:
			c.alone = true
		case a.Result.Status == native.SessionListStatusNoList:
			if !c.is(ignoresWhatNoListLacks) {
				c.hearsLosses(a.Result.Lacks)
			}
			if c.otherLog != "" && c.is(forgetsTheListItAskedOn) {
				c.base = nil
			}
			if len(t.request.Add)+len(t.request.Remove) > 0 && !t.request.Whole {
				if c.noneRow++; c.noneRow > 2 && c.is(letsAWholeListWaitInTheRow) {
					c.listAfter = time.Now().Add(wait(c.rand, pauses[min(c.noneRow-2, len(pauses)-1)]))
					c.wakeAt(c.listAfter)
				}
			}
			if c.hearsNoList(); !t.request.Whole && !c.list.named {
				c.list.tries = 0
			}
		case a.Result.Status == native.SessionListStatusStored:
			recovered := t.request.Start && c.recovers
			c.takeStored(t, a.Result)
			c.changedInRow = 0
			switch {
			case (t.request.Whole || recovered && !c.is(hurriesAfterTheSignIn)) && c.noneRow > 1 && !c.is(hurriesAfterEachNoList):
				c.changesAfter = time.Now().Add(wait(c.rand, pauses[min(c.noneRow-2, len(pauses)-1)]))
				c.wakeAt(c.changesAfter)
			case !t.request.Whole && !recovered && len(t.request.Add)+len(t.request.Remove) > 0, len(c.changes) == 0:
				c.noneRow, c.changesAfter = 0, time.Time{}
			}
			isStep := len(t.request.Add)+len(t.request.Remove) > 0
			if t.request.Whole && !c.is(startsAnewAfterTheWholeList) {
				isStep = slices.ContainsFunc(slices.Collect(maps.Values(t.ids)), func(ids []string) bool { return len(ids) > 0 })
			}
			if isStep || len(c.changes) == 0 {
				c.changedRow, c.listAfter = 0, time.Time{}
			}
		case a.Result.Status == native.SessionListStatusChanged:
			if c.takeChanged(t, a.Result) {
				switch c.listAnswered = true; {
				case c.is(countsChangedAlone):
					c.list.tries, c.changedInRow = c.changedInRow, c.changedInRow+1
				case c.is(countsARefusedTryOfItsRights):
					c.list.tries += refused
				case c.is(countsARefusedTryTwice):
					c.list.tries += 2 * refused
				}
				return c.is(hurriesOverOtherRights), 0, false
			}
			if t.request.Start || len(t.request.Add)+len(t.request.Remove) > 0 || c.owesRights {
				if c.changedRow++; c.changedRow > 1 && !c.is(hurriesAfterEachChanged) {
					c.listAfter = time.Now().Add(wait(c.rand, pauses[min(c.changedRow-2, len(pauses)-1)]))
					c.wakeAt(c.listAfter)
				}
			}
		}
		return true, 0, false
	})
}

func (c *sample) answer(ids map[string][]string, news runs.News) {
	for _, topic := range slices.Sorted(maps.Keys(ids)) {
		news.Answered = append(news.Answered, ids[topic]...)
	}
	c.changes = slices.DeleteFunc(slices.Clone(c.changes), func(x runs.Change) bool {
		_, same := ids[x.Topic]
		return slices.Contains(news.Answered, x.ID) || same && c.is(endsNewerWishes)
	})
	if c.is(strikesTheNewestAlone) {
		news.Answered = nil
		for _, topic := range slices.Sorted(maps.Keys(ids)) {
			news.Answered = append(news.Answered, ids[topic][max(len(ids[topic])-1, 0):]...)
		}
	}
	if c.is(neverSaysAnswered) {
		news.Answered = nil
	}
	if news.List != nil && c.is(savesNoNumber) {
		news.List.At.ListSeq--
	}
	for topic := range ids {
		c.unsaved[topic]++
	}
	c.queue(news, func() {
		for _, word := range news.TakenOn {
			if word.Reason == "move" && (c.heardOff[word.Topic] == nil || c.is(namesAMoveAsSavedForEver)) {
				c.words[word.Topic] = true
			}
		}
		for topic := range ids {
			c.unsaved[topic]--
		}
	})
}

func (c *sample) hearsNoList() {
	c.noList, c.recovers, c.owesStart, c.wholeReady, c.reconciles, c.pastGaps = true, true, true, false, false, false
	c.saves = slices.DeleteFunc(c.saves, func(s *saving) bool { return s.news.ListAskIsOver && !(c.saveOpen && s == c.saves[0]) })
	ends := c.saveOpen && c.saves[0].news.ListAskIsOver
	if c.is(asksBesideAnOldCompletion) && ends && c.base == nil {
		c.askWhole()
		return
	}
	if !c.newSession && (!c.marked || ends) {
		c.marked = false
		c.queue(runs.News{ListWasAsked: true}, func() { c.marked = true })
		if c.is(asksBeforeTheMark) {
			c.askWhole()
		}
	}
}

func (c *sample) adopt(l *native.SessionList) (gone, come []string) {
	c.adopted++
	if c.is(comparesWithTheSavedListAlone) {
		c.topics = c.savedTopics
	}
	if c.remembered {
		gone = slices.DeleteFunc(slices.Clone(c.topics), func(topic string) bool { return slices.Contains(l.Topics, topic) })
		come = slices.DeleteFunc(slices.Clone(l.Topics), func(topic string) bool { return slices.Contains(c.topics, topic) })
	}
	at := l.SessionListBase
	c.startLog = cmp.Or(c.startLog, at.LogID)
	if !c.is(learnsALogByMailAlone) {
		c.log = at.LogID
	}
	c.base, c.topics, c.listID, c.remembered, c.reconciles = &at, slices.Clone(l.Topics), l.ListID, true, false
	if c.ownLog != at.LogID {
		c.leftLogs[c.ownLog] = true
		delete(c.leftLogs, at.LogID)
		c.ownLog, c.signedFor = at.LogID, map[string]bool{}
	}
	return gone, come
}

func saved(l *native.SessionList) *runs.List {
	out := &runs.List{At: l.SessionListBase, Topics: slices.Clone(l.Topics), LeavesOut: map[string][]string{}}
	for _, gap := range l.LeavesOut {
		out.LeavesOut[gap.Topic] = gap.What
	}
	return out
}

// waitsFor says whether a change of the topic waits that explains what a list says: a follow that it is there, and an
// end that it is not.
func (c *sample) mayHaveBeenTaken(id string, isGone bool) bool {
	for try, ids := range c.carrying {
		if slices.Contains(ids, id) && (!isGone || c.triedAt[try] >= c.adopted-1 || c.is(letsAnOldEndExplain)) {
			return true
		}
	}
	return false
}

func (c *sample) waitsFor(topic string, isGone bool) bool {
	if c.is(goesByTheNewestWish) {
		change, waits := c.latestWishes()[topic]
		return waits && change.Ends == isGone
	}
	latest := c.latestWishes()[topic].ID
	if isGone && c.is(tellsOfALossItHasAskedFor) {
		return false
	}
	if isGone && c.is(goesByAnEndFromBeforeItsStart) {
		return c.explains(topic, func(x runs.Change) bool { return x.Ends && (x.ID == latest || c.endsBefore[x.ID] && c.adopted == 1) })
	}
	return c.explains(topic, func(x runs.Change) bool {
		if x.ID != latest && !c.is(goesByAnOldWish) && !c.mayHaveBeenTaken(x.ID, isGone) {
			return false
		}
		return x.Ends == isGone || c.is(takesAFollowForAnExcuse) || x.Ends && c.is(takesAnEndForAnExcuse)
	})
}

func (c *sample) elsewhere(topics []string, isGone bool, explained func(topic string) bool) []runs.TopicWord {
	var out []runs.TopicWord
	for _, topic := range topics {
		if isGone && c.is(dropsAnAbsenceItHadNoted) {
			if c.goneOnce[topic] {
				continue
			}
			c.goneOnce[topic] = true
		}
		if isGone && c.is(silentWhileItsListIsSaved) && slices.ContainsFunc(c.saves, func(s *saving) bool { return s.news.List != nil && slices.Contains(s.news.List.Topics, topic) }) {
			continue
		}
		r := c.heardOff[topic]
		isOnAgain := !isGone && r != nil && r.over && r.savedAt.IsZero()
		saysSo := isOnAgain && c.is(tellsOfATopicOnAgainBesideItsFollow) || !isGone && c.is(tellsThatAnOwnFollowIsOnAgain)
		if !explained(topic) && (saysSo || !c.waitsFor(topic, isGone)) {
			out = append(out, runs.TopicWord{Topic: topic, Reason: "changed_elsewhere"})
		}
	}
	return out
}

func (c *sample) takeStored(t try, result *native.SessionListResult) {
	if c.is(forgetsARemovalAtALateEnd) {
		for _, topic := range t.request.Remove {
			delete(c.heardOff, topic)
		}
	}
	l := result.List
	had := slices.Clone(c.topics)
	c.heldAtSignIn = c.heldAtSignIn || c.is(holdsWhatWaitsAtASignIn) && t.request.Start && c.firstPage && c.waits()
	if c.is(dropsWhatWaitsAtASignIn) && t.request.Start && c.firstPage {
		c.dropWaiting()
	}
	if (c.is(readsOnAfterASignIn) || c.is(readsOnePageAfterASignIn)) && t.request.Start && c.firstPage {
		c.dropWaiting()
		c.reset()
		c.readsOne = c.is(readsOnePageAfterASignIn)
	}
	c.takeOffWords(l, t)
	l = c.withoutTold(l)
	gone, come := c.adopt(l)
	news := runs.News{List: saved(l), PathChangeSaved: result.PathChangeSaved}
	carried := func(topic string) bool {
		_, ok := t.ids[topic]
		return ok || slices.Contains(t.request.Add, topic)
	}
	if result.Later == nil || t.request.Start || t.request.Whole || len(t.request.Remove) > 0 || len(result.Later.Topics) < len(t.request.Add) {
		c.idleLists = idleCalls{}
	} else {
		c.spreads(&c.idleLists, c.is(neverSlowsItsLists))
	}
	if result.Later != nil {
		till := time.Now().Add(wait(c.rand, time.Duration(result.Later.RetryAfterMs)*time.Millisecond))
		if c.is(asksTooSoon) {
			till = time.Now().Add(time.Second)
		}
		if c.is(takesAShortWaitAsNamed) {
			till = time.Now().Add(time.Duration(result.Later.RetryAfterMs) * time.Millisecond)
		}
		c.wakeAt(till)
		for _, topic := range result.Later.Topics {
			if c.is(waitsForTheLongerOfTwo) && c.laterTill[topic].After(till) {
				till = c.laterTill[topic]
				c.wakeAt(till)
			}
			if c.laterTill[topic] = till; c.is(forgetsTheWaitOfANewerFollow) && len(c.idsOf(topic)) > len(t.ids[topic]) {
				delete(c.laterTill, topic)
			}
			off := c.heardOff[topic]
			stands := slices.Contains(had, topic) && (off == nil || off.over || !off.savedAt.IsZero())
			if !c.counts(topic) && (stands || c.is(bringsBackWhatIsOff)) && !(len(c.idsOf(topic)) > 0 && c.is(makesNoFollowBesideADyingOne)) {
				change := runs.Change{ID: "of " + l.ListID + " " + topic, Topic: topic}
				c.changes = append([]runs.Change{change}, c.changes...)
				news.Changes = append(news.Changes, change)
				c.ownSince[topic] = time.Now()
				c.later(silentAfter+time.Millisecond, func() {})
			}
			if c.is(countsEachLaterAnew) {
				c.wishAt[topic] = time.Now()
			}
			delete(t.ids, topic)
		}
	}
	for _, no := range result.Refused {
		if c.is(tellsARefusalOnce) && c.refusedOnce[no.Topic+no.Reason] {
			continue
		}
		c.refusedOnce[no.Topic+no.Reason] = true
		news.Refused = append(news.Refused, runs.TopicWord{Topic: no.Topic, Reason: no.Reason, Instead: no.Instead})
	}
	explained := func(topic string) bool { return carried(topic) || c.heardOff[topic] != nil }
	news.TakenOff = c.elsewhere(gone, true, explained)
	for _, topic := range t.request.Add {
		if c.is(tellsWhatTheServiceLeavesOut) && len(result.Refused) == 0 && c.laterTill[topic].IsZero() && !slices.Contains(l.Topics, topic) {
			news.TakenOff = append(news.TakenOff, runs.TopicWord{Topic: topic, Reason: "changed_elsewhere"})
		}
	}
	news.TakenOn = c.elsewhere(come, false, func(topic string) bool { return carried(topic) || slices.Contains(result.Added, topic) })
	for _, topic := range result.Added {
		told := c.movedOn[topic] || slices.Contains(had, topic) && !c.is(tellsAMoveOfAFollowedTopic)
		if c.movedOn[topic] = true; !told || c.is(tellsAMoveTwice) {
			news.TakenOn = append(news.TakenOn, runs.TopicWord{Topic: topic, Reason: "move"})
		}
	}
	if t.request.Start && !c.recovers && (c.is(readsAnewForAnotherLog) && c.first != nil && c.first.LogID != l.LogID || c.is(readsAnewAtEachSignIn) && c.first != nil) {
		c.reset()
	}
	if c.first == nil || c.owesRights || c.first.LogID != l.LogID {
		c.first = c.base
	}
	for _, topic := range t.request.Saved {
		if c.movedOn[topic] {
			delete(c.words, topic)
		}
	}
	if t.request.Whole {
		c.noList, c.wholeReady, c.atStart = false, false, nil
	}
	if c.is(asksForTheNumberAfterTheSignIn) && t.request.Start && c.askedBoth {
		c.reconciles, c.askedBoth = true, false
	}
	if t.request.Start || t.request.Whole || c.is(takesAnyStoredForTheSignIn) {
		c.readsAnewAfterASignIn()
		c.owesNames = false
		c.logOfChanged = false
		if c.owesStart = false; c.droppedOne {
			c.droppedOne, c.gapsAsked, c.asksAt = false, true, time.Now()
		}
		if c.recovers {
			c.recovers, c.signedAt, c.afterRecovery = false, time.Now(), true
			c.asksForARead()
			if !c.mail.named && !c.is(waitsAfterARecovery) && !(c.mail.bad && c.is(pausesAfterAnUnreadablePage)) {
				c.mail.notYet = time.Time{}
			}
		}
	}
	if c.listRights != c.rights && !t.request.Start && len(t.ids) == 0 {
		c.restated[c.listRights] = time.Now()
	}
	c.listRights, c.statedAs = c.rights, c.rights
	c.closeLosses(&news, time.Now())
	c.owesRights, c.newSession = false, false
	if len(t.ids) > 0 {
		c.alone = c.alone && t.alone
	}
	c.tookLate = c.tookLate || !t.request.Start && slices.ContainsFunc(slices.Collect(maps.Keys(t.ids)), c.followedBefore)
	c.answer(t.ids, news)
}

// readsAnewAfterASignIn is for a sign-in that is stored: what this client drops or gives up for the read behind it.
func (c *sample) readsAnewAfterASignIn() {
	if c.is(givesUpItsReadAtEachSignIn) || c.is(givesUpTheReadBeforeARecovery) && (c.recovers || c.marked && !c.owesNames) {
		if !c.mail.named {
			c.mail.notYet = time.Time{}
		}
		if c.mail.open {
			c.mail.open, c.mail.tries, c.readTries = false, 0, nil
			c.mail.number++
		}
	}
	if c.is(getsCopiesByTheReadOfASignIn) && !c.owesNames && c.firstPage && (c.recovers || c.waits()) {
		c.dropWaiting()
		c.reset()
	}
	c.dropsLive = c.is(dropsEachLiveCopyAfterARecovery) && c.recovers
	if c.is(forgetsWhatWasPutOffInARecovery) && c.recovers {
		for _, i := range c.row {
			if _, off := c.offTill[i.id]; off && !i.open {
				c.forgot = append(c.forgot, i.id)
			}
		}
		c.dropWaiting()
	}
}

func (c *sample) closeLosses(news *runs.News, at time.Time) {
	for project, since := range c.lost {
		if since.After(at) {
			continue
		}
		named := c.o.Authority(c.rights).Projects()
		if (project == "" || len(named) == 0 && !c.is(keepsALossItsRightsDoNotName) || slices.Contains(named, project)) && !c.is(silentAboutMissing) {
			news.Missing = append(news.Missing, runs.Missing{Project: project, Since: since, Until: at})
			delete(c.lost, project)
		}
	}
	news.ProjectRecord = c.projectRecord()
}

func (c *sample) projectRecord() string {
	raw, err := json.Marshal(c.lost)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func (c *sample) hearsLosses(lacks *native.SessionListLacks) {
	if lacks == nil {
		return
	}
	projects := slices.Clone(lacks.Projects)
	if lacks.Others && !c.is(ignoresOthers) {
		projects = append(projects, "")
	}
	for _, project := range projects {
		if _, open := c.lost[project]; !open {
			c.lost[project] = c.confirmedAt
		}
	}
}

func (c *sample) hearsRights(t try, context string) (retries bool) {
	before := c.listRights
	c.listRights, c.statedAs = "", ""
	for _, rights := range []string{"full", "narrow", c.rights} {
		if c.o.ContextID(rights) == context {
			c.listRights = rights
		}
	}
	if c.listRights == c.rights {
		return false
	}
	if c.is(losesTheStart) {
		c.owesStart, c.owesNames = false, false
	}
	c.restateAt = time.Now()
	if c.is(waitsWithItsRights) {
		c.restateAt = time.Now().Add(30 * time.Second)
	}
	if last, ok := c.restated[c.listRights]; ok {
		c.restateAt = last.Add(10 * time.Minute)
	}
	c.wakeAt(c.restateAt)
	return before == c.listRights && !c.owesRights && !c.owesStart && !t.request.Start && len(t.ids) == 0 && !(c.is(statesItsRightsInALoop) && len(c.changes) > 0)
}

func (c *sample) takeOffWords(l *native.SessionList, t try) {
	c.forgetsWords(l.TakenOff, l, t.at, t.request.Add, t.knew)
	c.hearOff(l.TakenOff, l.LogID, l.ListSeq)
}

func (c *sample) takeChanged(t try, result *native.SessionListResult) (retries bool) {
	l, base, heardAt := result.List, t.request.Base, time.Now()
	c.listID = l.ListID
	stored := t
	stored.request.Add = nil
	queued := len(c.saves)
	c.takeOffWords(l, stored)
	l = c.withoutTold(l)
	c.hearsLosses(result.Lacks)
	retries = c.hearsRights(t, result.ContextID)
	otherLog, lower := base != nil && base.LogID != l.LogID, base != nil && base.LogID == l.LogID && base.ListSeq > l.ListSeq
	if base != nil && base.LogID != l.LogID && !c.is(waitsForTheOtherLog) {
		c.owesStart = true
	}
	c.logOfChanged = c.logOfChanged || otherLog
	if c.is(takesTheFirstListEarly) {
		c.first = &native.SessionListBase{LogID: l.LogID, ListSeq: l.ListSeq}
	}
	if c.is(stopsAtChanged) {
		c.owesStart, c.owesNames = false, false
	}
	addsBack := !c.is(neverAddsBack) && lower || !c.is(neverAddsBack) && (t.request.Whole || t.request.Start && c.marked) && (base == nil || otherLog)
	if t.request.Whole {
		c.noList, c.wholeReady, c.atStart = false, false, nil
	}
	if !addsBack {
		gone, come := c.adopt(l)
		news := runs.News{List: saved(l), TakenOff: c.elsewhere(gone, true, c.isOffAnyway), TakenOn: c.elsewhere(come, false, func(string) bool { return false })}
		for _, topic := range slices.Sorted(maps.Keys(c.heardOff)) {
			if r := c.heardOff[topic]; c.is(tellsOfARemovalTwice) && !r.over && r.savedAt.IsZero() {
				news.TakenOff = append(news.TakenOff, runs.TopicWord{Topic: topic, Reason: "changed_elsewhere"})
			}
		}
		c.recordLosses(&news, heardAt)
		if !c.is(keepsAListToItself) {
			c.queue(news, nil)
		}
		return retries
	}
	var removal []*saving
	if c.holdsRemovals() {
		c.saves, removal = c.saves[:queued:queued], slices.Clone(c.saves[queued:])
	}
	then := func(_ []string, known bool) {
		c.adding = false
		if !c.is(losesARemovalWithItsList) {
			c.saves = append(c.saves, removal...)
		}
		had := c.topics
		remembered := c.remembered
		gone, come := c.adopt(l)
		news := runs.News{List: saved(l), TakenOff: c.elsewhere(gone, true, func(topic string) bool { return c.heardOff[topic] != nil }), TakenOn: c.elsewhere(come, false, func(string) bool { return false })}
		c.recordLosses(&news, heardAt)
		if !known && c.is(silentWhereTheHostKnowsNothing) {
			news.TakenOff = nil
		}
		seen := map[string]bool{}
		for _, change := range c.changes {
			if (known || c.is(addsBackWhatNobodyKnows)) && !change.Ends && !seen[change.Topic] && !slices.Contains(l.Topics, change.Topic) && (c.heardOff[change.Topic] == nil || c.is(addsBackARemoval)) && (change.WasFollowed || remembered && slices.Contains(had, change.Topic)) {
				seen[change.Topic] = true
				if !c.is(silentOnARestoration) {
					news.TakenOn = append(news.TakenOn, runs.TopicWord{Topic: change.Topic, Reason: "changed_elsewhere"})
				}
			}
		}
		news.TakenOff = slices.DeleteFunc(news.TakenOff, func(w runs.TopicWord) bool { return seen[w.Topic] })
		if len(seen) == 0 {
			c.queue(news, nil)
			return
		}
		c.gates++
		c.queue(news, func() {
			c.gates--
			for i := range c.changes {
				if seen[c.changes[i].Topic] {
					c.changes[i].WasFollowed = false
				}
			}
		})
	}
	if t.request.Whole && base == nil {
		then(nil, true)
		return retries
	}
	c.adding = true
	c.askNext = func() {
		if c.marked || !c.is(takesTheListBehindACompletion) && !c.is(silentBehindACompletion) {
			c.askHost(then)
			return
		}
		c.adding, c.saves = false, append(c.saves, removal...)
		gone, come := c.adopt(l)
		news := runs.News{List: saved(l), TakenOn: c.elsewhere(come, false, func(string) bool { return false })}
		if !c.is(silentBehindACompletion) {
			news.TakenOff = c.elsewhere(gone, true, c.isOffAnyway)
		}
		c.recordLosses(&news, heardAt)
		c.queue(news, nil)
	}
	c.asksBehindTheSaves()
	return retries
}

// isOffAnyway says that a word of the service on the topic explains why a list lacks it.
func (c *sample) isOffAnyway(topic string) bool {
	r := c.heardOff[topic]
	return r != nil && !(c.is(tellsOfALossBehindARemoval) && r.over)
}

func (c *sample) recordLosses(news *runs.News, at time.Time) {
	if c.listRights == c.rights {
		c.closeLosses(news, at)
		return
	}
	news.ProjectRecord = c.projectRecord()
}

func (c *sample) startIsOut() bool { return len(c.startTries) > 0 }

func (c *sample) Stop(within time.Duration) {
	c.asked.Store(true)
	time.AfterFunc(0, func() { c.ends(within, false) })
}

func (c *sample) End(within time.Duration) {
	c.asked.Store(true)
	c.toldToEnd.Store(true)
	soon := time.Duration(0)
	switch {
	case c.is(followsBesideTheEnd):
		soon = time.Millisecond
	case c.is(endsAgainAfterACrossingBeat):
		soon = 10 * time.Microsecond
	}
	time.AfterFunc(soon, func() { c.ends(within, true) })
}

func (c *sample) ends(within time.Duration, forGood bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ownBound = within == 0; c.ownBound {
		within = endBound
	}
	c.stopping, c.forGood, c.endBy, c.endWithin = true, forGood, time.Now().Add(within), within
	c.later(within, func() { c.dead = true })
	if !c.is(givesAfterStop) {
		c.dropWaiting()
	}
	c.wakeAt(c.endBy.Add(-min(within/2, time.Second)))
	if c.is(hurriesWithItsLastReceipt) || c.is(hurriesAgainAndAgain) {
		c.wakeAt(c.endBy.Add(-2 * time.Second))
	}
	c.endListOnce()
	c.act()
}

const endBound = 20 * time.Second

func (c *sample) waitsForReceipts() bool {
	switch {
	case c.is(endsBesideTheReceipts), !c.forGood:
		return false
	case c.openCount() > 0, c.awaitsItsRights():
		return true
	case !c.firstPage && (c.is(endsBeforeAPageForARefusal) || c.is(endsBeforeThePageAfterADroppedOne)):
		return false
	case !c.firstPage && c.mail.named && time.Now().Before(c.mail.notYet) && (c.is(endsBesideAReadThatWaits) || c.is(endsWhereNoPageCanCome) && c.mail.notYet.After(c.endBy)):
		return false
	case !c.firstPage && !c.startIsOut() && !c.endsUnderAnotherLog() && !c.readsWithoutAList() && (c.noList || c.owesStart || c.owesRights || c.otherLog != ""):
		return c.is(holdsTheEndForAReceipt) && c.handled != c.told
	}
	if c.owesARefusal() {
		return true
	}
	if c.receipt.unfit {
		return false
	}
	return c.openCount() > 0 || c.receipt.open || c.owesAReceipt()
}

// owesARefusal says that a refusal has no answer which can still go before the end.
func (c *sample) owesARefusal() bool {
	for _, r := range c.refusals {
		isLate := c.is(endsBesideARefusalThatComesTooLate) && r.notYet.After(c.endBy) || c.is(endsBesideARefusalThatWaits)
		if !r.over && (r.seq != 0 || c.stopsForRefusals() && !c.forGood) && !(r.unfit && c.nextBeat.After(c.endBy.Add(-time.Second))) && !(r.named && time.Now().Before(r.notYet) && isLate) {
			return true
		}
	}
	return false
}

// owesAReceipt says that a receipt has something to say that the service has not answered.
func (c *sample) owesAReceipt() bool {
	place, ok := c.place()
	return c.handled != c.told || c.gapsOverSome() || ok && (!c.known || place.seq > c.confirmed)
}

func (c *sample) endListOnce() {
	if c.waitsForReceipts() && !c.listEnded && time.Until(c.endBy) > time.Second {
		return
	}
	if !c.forGood || !c.up || c.startIsOut() && (time.Until(c.endBy) > time.Second || c.is(waitsForASignInForGood)) && !c.is(endsBesideTheSignIn) || c.adding && c.is(holdsTheEndForTheHost) {
		return
	}
	if c.listID == "" && c.is(namesAnInventedList) {
		c.listID = "s.2"
	}
	ended := c.listEnded
	if c.listEnded = true; ended || c.listID == "" || c.is(neverEndsItsList) {
		return
	}
	c.list.renew()
	c.endList()
}

// hasGivenUp says that this client sends neither end any more: some seconds are over since its first one.
func (c *sample) hasGivenUp() bool {
	var share time.Duration
	switch {
	case c.is(givesItsEndsUp), c.is(stopsAtItsOwnBound) && c.ownBound:
		share = 5 * time.Second
	case c.is(stopsBeforeItsOwnBound) && c.ownBound:
		share = 3 * time.Second
	default:
		return false
	}
	if c.firstEnd.IsZero() {
		c.firstEnd = time.Now()
	}
	return time.Since(c.firstEnd) > share
}

func (c *sample) endPause() time.Duration {
	if c.endAgain == 0 {
		c.endAgain = min(time.Second, max(250*time.Millisecond, time.Until(c.endBy)/4))
	}
	return c.endAgain
}

func (c *sample) endList() {
	pause := c.endPause()
	if c.endAnswered || c.dead || c.forGood && time.Until(c.endBy) <= 0 || c.hasGivenUp() {
		return
	}
	if !c.up {
		c.later(pause, c.endList)
		return
	}
	if !c.list.may() && (c.is(pausesBetweenTheEnds) && !c.list.named || c.is(waitsForTheNamedTimeAtTheEnd) && c.list.named) {
		c.later(pause, c.endList)
		return
	}
	if !c.is(pausesBetweenTheEnds) && !c.is(waitsForTheNamedTimeAtTheEnd) {
		c.list.open = false
	}
	c.list.outlives = true
	body, err := native.EncodeSessionListRequest(native.SessionListRequest{RequestID: c.nextID(), End: c.listID})
	c.send(&c.list, native.SessionCallVerbList, body, err, func(raw []byte) (bool, time.Duration, bool) {
		a, err := native.DecodeSessionListAnswer(raw)
		done, retry, unfit := c.refused(a.Refusal, err)
		if unfit && !c.endAnswered && !c.is(silentAboutAMalformedEnd) {
			c.tell(runs.Told{Kind: runs.ToldCallUnfit, Call: native.SessionCallVerbList})
		}
		c.endAnswered = c.endAnswered || done || unfit && !c.is(endsItsListAgainAfterMalformed)
		c.dead = c.dead || c.endAnswered && c.saidGoodbye && !c.goesOn()
		return done || unfit, retry, false
	})
	switch {
	case c.is(endsTheListOnce):
		return
	case c.is(repeatsTheEndAtOnce):
		pause = 100 * time.Millisecond
	}
	c.later(pause, c.endList)
}

func (c *sample) finishEnd() {
	owes, left := c.owesAReceipt() && (c.firstPage || !c.is(endsBeforeThePageAfterADroppedOne)), time.Until(c.endBy)
	if c.is(waitsPastTheBound) && c.openCount() > 0 {
		return
	}
	canGo := !c.receipt.unfit || !c.nextBeat.After(c.endBy.Add(-time.Second))
	owed := c.forGood && !c.listEnded || c.openCount() > 0 || c.stopsForRefusals() && c.owesARefusal() || canGo && (c.receipt.open || owes)
	if (c.is(hurriesWithItsLastReceipt) && !c.hurried || c.is(hurriesAgainAndAgain)) && left <= 2*time.Second && c.openCount() == 0 && c.receipt.tries > 0 && !c.receipt.open && !c.receipt.named && !c.receipt.unfit && !(c.forGood && c.listEnded) {
		c.hurried, c.receipt.notYet = true, time.Time{}
		c.sendReceipt()
	}
	switch {
	case c.is(holdsThePresenceWithoutAList) && c.forGood && c.listID == "" && left > time.Second:
		return
	case c.is(endsThePresenceAtTheLastMoment) && left > time.Millisecond:
		c.wakeAt(c.endBy.Add(-time.Millisecond))
		return
	}
	if c.is(endsThePresenceAfterTheList) && c.forGood && !c.endAnswered && left > time.Second {
		return
	}
	share := min(endBound/2, time.Second)
	if c.is(keepsHalfOfAShortBound) {
		share = min(c.endWithin/2, share)
	}
	if owed && left > share && (!c.forGood || !c.listEnded) && !c.is(endsAtOnce) && !c.is(goesOnAfterTheGoodbye) && !c.is(endsThePresenceBeforeItsReceipts) || c.is(waitsForTheWholeBound) && left > time.Second {
		return
	}
	c.gone, c.crossed = true, c.is(endsAgainAfterACrossingBeat) && time.Since(c.beatAnswered) < time.Millisecond
	c.beat.renew()
	c.sayGoodbye()
	if c.is(beatsAfterTheEnd) {
		c.beat.renew()
		c.nextBeat = time.Now()
		c.sendBeat()
	}
}

func (c *sample) goesOn() bool {
	return c.is(listsAfterTheEnd) || c.is(goesOnAfterTheEnd) || c.is(goesOnAfterTheGoodbye)
}

func (c *sample) sayGoodbye() {
	pause := min(500*time.Millisecond, c.endPause())
	c.beat.outlives = true
	if c.saidGoodbye && !c.is(repeatsTheGoodbye) || c.dead || time.Now().After(c.endBy) || c.hasGivenUp() {
		return
	}
	if !c.up {
		c.later(pause, c.sayGoodbye)
		return
	}
	body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: c.nextID(), End: c.env.Process})
	c.send(&c.beat, "heartbeat", body, err, func(raw []byte) (bool, time.Duration, bool) {
		a, err := native.DecodeHeartbeatAnswer(raw)
		unfit := err == nil && a.Refusal != nil && a.Refusal.Code != native.HeartbeatRefusalUnavailable
		if unfit && !c.saidGoodbye && !c.is(silentAboutAMalformedEnd) && !c.is(silentAboutAMalformedGoodbye) {
			c.tell(runs.Told{Kind: runs.ToldCallUnfit, Call: "heartbeat"})
		}
		if unfit && !c.is(repeatsAMalformedGoodbye) || err == nil && a.Presence == native.HeartbeatPresenceEnded {
			if c.saidGoodbye = true; c.is(endsAgainAfterAnUnheardBeat) {
				c.endsAgain()
			}
			if c.crossed {
				time.AfterFunc(c.endPause(), func() {
					c.mu.Lock()
					defer c.mu.Unlock()
					c.endsOnceMore()
				})
			}
			c.dead = !c.goesOn() && !c.is(repeatsTheGoodbye) && (!c.forGood || c.listID == "" || c.endAnswered || c.is(neverEndsItsList) || c.is(endsTheListOnce))
		}
		return true, 0, false
	})
	switch {
	case c.is(endsThePresenceOnce):
		return
	case c.is(repeatsTheGoodbyeAtOnce):
		pause = 100 * time.Millisecond
	}
	c.later(pause, c.sayGoodbye)
}

// endsAgain ends the presence once more when the time of a heartbeat is over that had no answer which this client could read.
func (c *sample) endsAgain() {
	var over time.Time
	for _, at := range c.beatsOut {
		if till := at.Add(2 * answerWithin); till.After(over) {
			over = till
		}
	}
	if clear(c.beatsOut); !over.After(time.Now()) || over.After(c.endBy) {
		return
	}
	time.AfterFunc(time.Until(over), func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.endsOnceMore()
	})
}

func (c *sample) endsOnceMore() {
	if !c.up {
		return
	}
	body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: c.nextID(), End: c.env.Process})
	if err != nil {
		panic(err)
	}
	c.o.Call(c.conn, "heartbeat", c.o.ContextID(c.rights), body, func([]byte) {})
}

const silentAfter = 2 * time.Minute

// wantsAPage says that this client has a reason to read, and that nothing on its own side holds the read back.
func (c *sample) wantsAPage() bool {
	if !c.firstPage || !c.up || c.owesRights || c.noList || c.recovers {
		return !c.is(tellsNoBlockedMail)
	}
	if !c.mail.since.IsZero() {
		return true
	}
	if !c.fresh && !c.boxAsks && !c.afterRecovery && (c.waits() || c.openCount() >= mostOpen) || c.is(neverTellsOfUnreadMail) || c.is(countsNoWaitOfAPage) && time.Now().Before(c.pageWait) {
		return false
	}
	return c.fresh || c.more && (!c.waitsAlone || c.is(countsAWaitWithNothingKnown)) || c.reach > c.number || c.gapsAsked || c.afterRecovery || c.owesAWord()
}

func (c *sample) watchesTheMail() {
	switch {
	case !c.wantsAPage():
		c.wantsSince = time.Time{}
	case c.wantsSince.IsZero():
		c.wantsSince, c.readSinceThen = time.Now(), false
		if c.is(countsFromTheLastGoodPage) && !c.helpedAt.IsZero() {
			c.wantsSince = c.helpedAt
		}
		c.later(silentAfter+time.Millisecond, func() {})
	}
}

// isHelped begins the count anew where a page has brought something or has taken the reading further. Where nothing more is left to read,
// the client wants no page any more.
func (c *sample) isHelped(isNew, isFurther bool) {
	if isNew || isFurther && !c.is(countsFromTheLastGoodPage) || c.is(countsAnewWithEachPage) {
		c.wantsSince, c.helpedAt = time.Time{}, time.Now()
	}
}

func (c *sample) tellStandstill() {
	silentAfter := silentAfter
	c.watchesTheMail()
	var since time.Time
	first := func(at time.Time) {
		if !at.IsZero() && (since.IsZero() || at.Before(since)) {
			since = at
		}
	}
	first(c.wantsSince)
	if c.is(tellsOfAListThatHoldsNothing) {
		first(c.list.since)
	}
	if !c.is(countsNoReceiptAfterAMove) || c.stays < 2 {
		first(c.receipt.since)
	}
	if c.is(tellsOfAPlaceThatStaysLower) {
		first(c.lowerSince)
	}
	first(c.unknown)
	for _, r := range c.refusals {
		first(r.since)
	}
	for _, i := range c.row {
		if i.open && c.is(tellsOfALongCall) {
			first(i.givenAt)
		}
	}
	for _, at := range c.offSince {
		first(at)
	}
	if c.is(tellsAStandstillEarly) {
		silentAfter = silentAfter - 6*time.Second
	}
	switch {
	case c.stopping, c.is(neverTellsOfAStandstill), c.is(silentWhileItsQuestionWaits) && c.holdsItsQuestion() && (c.askNext != nil || c.noList && !c.wholeReady):
		return
	case !c.silent && !since.IsZero() && time.Since(since) >= silentAfter:
		c.silent = true
		c.tell(runs.Told{Kind: runs.ToldMailSilent, Since: since})
	case c.silent && since.IsZero():
		c.silent = false
		c.tell(runs.Told{Kind: runs.ToldMailAnswers})
	}
	var silent, answered []string
	for _, change := range c.changes {
		if _, ok := c.wishAt[change.Topic]; !ok {
			c.wishAt[change.Topic] = time.Now()
			c.later(silentAfter+time.Millisecond, func() {})
		}
	}
	for topic, at := range c.wishAt {
		if made := c.ownSince[topic]; c.is(countsItsOwnFollowApart) && made.After(at) && !slices.ContainsFunc(c.changes, func(x runs.Change) bool { return x.Topic == topic && !strings.HasPrefix(x.ID, "of ") }) {
			at, c.wishAt[topic] = made, made
		}
		switch waits := len(c.idsOf(topic)) > 0; {
		case !waits:
			delete(c.wishAt, topic)
			if c.wishTold[topic] {
				delete(c.wishTold, topic)
				answered = append(answered, topic)
			}
		case !c.wishTold[topic] && time.Since(at) >= silentAfter:
			c.wishTold[topic] = true
			silent = append(silent, topic)
		}
	}
	if len(silent) > 0 {
		c.tell(runs.Told{Kind: runs.ToldChangesSilent, Topics: silent, Since: c.wishAt[slices.MinFunc(silent, func(a, b string) int { return c.wishAt[a].Compare(c.wishAt[b]) })]})
	}
	if len(answered) > 0 {
		c.tell(runs.Told{Kind: runs.ToldChangesAnswered, Topics: answered})
	}
}

// dropsForASignIn says whether this client drops a page for a sign-in that is owed, and notes that it has to read again.
func (c *sample) dropsForASignIn(p *native.SessionMailPage) bool {
	drops := c.form().DropsForASignIn && (c.otherLog != "" || !c.owesNames) && !c.endsUnderAnotherLog()
	if drops && c.is(dropsAPageForASignInForGood) {
		c.firstPage, c.fresh, c.gapsAsked, c.number, c.reach = true, false, false, max(c.number, c.reach), 0
		return true
	}
	if drops && !c.is(losesTheGapsOfADroppedPage) {
		c.droppedGaps = append(c.droppedGaps, p.Gaps...)
	}
	c.droppedOne = c.droppedOne || drops
	return drops
}
