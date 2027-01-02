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

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"

	runs "github.com/cybermonklabs/legion/packages/envoy/internal/sessionmailruns"
)

const (
	mostOpen       = 16
	offFor         = 5 * time.Second
	heartbeatEvery = 90 * time.Second
	answerWithin   = 5 * time.Second
	day            = 24 * time.Hour
)

var (
	pauses       = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}
	unheardLists = []time.Duration{10 * time.Second, 20 * time.Second, 30 * time.Second}
)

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
	missed     map[inBox]missed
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
	startedAt                                                 time.Time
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
	blockedSince                   time.Time
	asksBehind                     bool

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
			o: o, env: env, startedAt: time.Now(), rand: rand.New(rand.NewPCG(1, uint64(crc32.ChecksumIEEE([]byte(env.Process))))), flaw: flaw, bend: bent, rights: env.Rights, changes: s.Changes, owesStart: true, owesRights: true, newSession: s.IsNew, marked: s.ListWasAsked,
			laterTill: map[string]time.Time{}, heardOff: map[string]*removal{}, unsaved: map[string]int{}, askedIn: map[string]int{}, words: map[string]bool{}, done: map[string]bool{}, offTill: map[string]time.Time{}, offSince: map[string]time.Time{}, offAt: map[string]offPlace{}, wishAt: map[string]time.Time{}, wishTold: map[string]bool{},
			reads: map[string]uint64{}, givenBox: map[string]string{}, shownAs: map[string]uint64{}, showsAt: map[uint64]string{}, highestOf: map[string]uint64{}, carrying: map[int][]string{}, movedOn: map[string]bool{}, startTries: map[int]bool{}, others: map[boxCall]*otherRow{}, restated: map[string]time.Time{}, refusedOnce: map[string]bool{}, triedAt: map[int]int{}, goneOnce: map[string]bool{}, lost: map[string]time.Time{}, confirmedAt: s.ListConfirmedAt, listRights: env.Rights,
			refusals: map[string]*refusing{}, waitOf: map[string]time.Time{}, gaps: map[string]gapState{}, gapsOver: map[string]time.Time{}, gapsOut: map[string]bool{}, gapsAgain: map[string]bool{}, readOwedAt: map[string]bool{},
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
			c.base, c.topics, c.remembered = &at, s.List.Topics, true
		}
		if bent.later != nil {
			c.later(bentAt, func() { bent.later(c) })
		}
		c.beatsOut, c.endsBefore = map[int]time.Time{}, map[string]bool{}
		for _, x := range s.Changes {
			c.endsBefore[x.ID] = x.Ends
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

func (c *sample) returns() bool {
	return c.is(returnsByAPage) || c.is(forgetsWhatItHeardMeanwhile) || c.is(countsNoNumberFromBeforeTheWord)
}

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
	if (c.is(bringsNoPresenceWhileTheMailWaits) || c.is(holdsItsConnectionWhileTheMailWaits)) && c.mailTill.After(c.nextBeat) {
		c.nextBeat = c.mailTill
		c.wakeAt(c.nextBeat)
	}
	if !c.is(countsRegularOverConnections) && !c.is(beatsOnOverConnections) {
		c.regular = time.Time{}
	}
	c.boxAsks = false
	c.mayKeep = c.mayKeep && !c.owesRights
	c.newConnection()
	for _, m := range c.kept {
		c.takeCopy(m, true)
	}
	c.kept = nil
	for _, a := range []*asking{&c.beat, &c.list, &c.mail, &c.receipt} {
		a.renew()
		if !c.is(keepsItsRowOverAConnection) && (a != &c.list || c.changedRow == 0 && c.listRights == c.rights) {
			a.tries = 0
		}
	}
	for _, r := range c.refusals {
		r.renew()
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
		c.listCall++
		c.list.tries = 0
	}
	c.base, c.owesStart = nil, true
}

func (c *sample) givesUpAnOpenList() bool {
	return c.is(givesUpTheOpenList) || c.is(losesWhatAnOpenListCarried) || c.is(leavesOutTheNewestWait) || c.is(cutsAHeardWaitShort)
}

func (c *sample) openListEnds() {
	log := c.otherLog
	c.otherLog = ""
	if log != "" && !c.noList && !c.owesStart && c.base != nil && c.base.LogID != log && !c.is(forgetsTheOtherLog) {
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
	c.listAfter = time.Time{}
	c.firstPage, c.more, c.offWait, c.pageWait = c.is(receiptAtOnce), false, time.Time{}, time.Time{}
	if !c.is(givesTheOldPage) {
		c.dropWaiting()
	}
	if c.is(countsOnEachConnection) {
		clear(c.offSince)
		c.mail.since, c.receipt.since, c.blockedSince = time.Time{}, time.Time{}, time.Time{}
	}
	c.reset()
	c.placeNamed, c.nameless, c.reached, c.heardAgain = false, false, 0, 0
}

func (c *sample) Down(int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.up, c.keptList = false, false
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
	c.changes, c.listAfter, c.changesAfter = append(c.changes, changes...), time.Time{}, time.Time{}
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

func (a *asking) failed(r *rand.Rand) { a.failedAfter(r, pauses) }

func (a *asking) failedAfter(r *rand.Rand, pauses []time.Duration) {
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
	a.number++
	if a.since.IsZero() {
		a.since = time.Now()
		c.later(silentAfter+time.Second, func() {})
	}
	tryFresh, sentAt := c.fresh, time.Now()
	number, conn, call, ended, first, isEnd := a.number, c.conn, c.listCall, c.listEnded, true, a.outlives && !c.is(countsTheNewestEndAlone)
	if a == &c.mail {
		c.mailAt = sentAt
		if c.readTries == nil || a.tries == 0 || c.fresh != c.readFresh || c.readTaken && c.waitsForNewer() {
			c.readTries, c.readFresh, c.readTaken = map[int]bool{}, c.fresh, false
		}
		c.readTries[number] = true
	}
	starts := a == &c.list && c.sendsStart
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
		if c.is(hearsLateAnswers) && a.number == number && !isEnd && a != &c.beat {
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
			delete(c.beatsOut, number)
		}
		if c.dead || c.gone && !a.outlives && !c.goesOn() || !first && !c.is(takesBothAnswers) || a == &c.list && !a.open && c.is(hearsNoTryThatItGaveUp) {
			return
		}
		if a == &c.mail && a.number == number && c.readTaken && c.waitsForNewer() && c.conn == conn && c.up {
			first = false
			c.endsTheNewerTry(raw, tryFresh, sentAt)
			return
		}
		if a == &c.mail && c.conn == conn && c.up && !(a.open && a.number == number) {
			page, err := native.DecodeSessionMailAnswer(raw)
			if (err != nil || page.Result == nil) && !(c.is(hearsLateAnswers) && a.number == number) {
				first = false
				if err == nil && (c.is(keepsTheWaitOfAnOlderTry) || c.is(readsNoMoreAfterALateWait) || c.is(holdsLaterReadsForALateWait)) {
					c.keepsTheWait(page.Refusal)
				}
				return
			}
			if !mine() && page.Result != nil && c.triesOfARead() == runs.FirstPageEndsTheRead {
				c.dropsPage(page.Result, tryFresh, sentAt)
				c.act()
			}
		}
		if !mine() {
			if h, err := native.DecodeHeartbeatAnswer(raw); a == &c.beat && c.is(confirmsWhatIsNotSaved) && err == nil && h.Mail != nil && h.Mail.ListRead {
				c.status.ListConfirmedAt = sentAt
			}
			if a == &c.list && c.is(forgetsASignInForAnotherAnswer) {
				clear(c.startTries)
			}
			if a == &c.list && !a.open && c.owesStart && c.is(leavesOutTheNewestWait) {
				a.notYet = time.Time{}
				c.act()
			}
			if (c.is(hearsOlderTriesOnTheMailbox) || c.is(pausesAfterALateOtherMailbox)) && first && c.conn == conn && c.up {
				c.hearsOfTheMailbox(verb, raw)
				if a, err := native.DecodeSessionReceiptAnswer(raw); verb == native.SessionCallVerbReceipt && err == nil && a.Refusal != nil && c.is(pausesAfterALateOtherMailbox) {
					c.hearsHowItWent(boxCall{verb, box}, a.Refusal, nil, sentAt)
				}
				first = false
				c.act()
			}
			return
		}
		first = false
		latest := a.number == number
		late := latest && !a.open && c.is(hearsLateAnswers)
		if late {
			a.tries = max(0, a.tries-1)
		}
		c.unreadable, c.askedAt = false, sentAt
		ok, retry, unfit := take(raw)
		if a == &c.list && (c.otherLog != "" && c.is(repeatsAListWithinItsWait) || starts && c.is(repeatsASignInWithinItsWait)) {
			retry = 0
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
			if a.held = time.Now().Add(c.wait(retry)); !a.open && a.held.After(a.notYet) {
				a.notYet, a.named = a.held, true
			}
		case !latest:
		case unfit:
			a.open, a.unfit = false, !c.is(repeatsMalformedCalls)
			if c.is(pausesAnewAfterMalformed) {
				a.tries, a.was = 0, 0
			}
			if !a.told {
				a.told = true
				c.tell(runs.Told{Kind: runs.ToldCallUnfit, Call: verb})
			}
		case retry > 0:
			until := time.Now().Add(c.wait(retry))
			if !a.open && !c.is(hearsLateAnswers) && a.notYet.After(until) {
				until = a.notYet
			}
			a.open, a.named, a.notYet, a.held = false, true, until, until
		case a.open || !c.unreadable || c.is(countsATryAsFailedTwice):
			a.failed(c.rand)
			a.bad = c.unreadable
		case late:
			a.tries++
		}
		c.wakeAt(a.notYet)
		c.act()
	})
	within, unheard := answerWithin, pauses
	switch {
	case verb == "heartbeat":
		within = 2 * answerWithin
	case a == &c.list && !isEnd && !c.is(givesAListFiveSeconds):
		within, unheard = 2*answerWithin+time.Millisecond, unheardLists
	}
	c.later(within, func() {
		if a.open && a.number == number && c.conn == conn && c.up && !(a == &c.mail && c.readTaken && c.is(waitsForGoodForTheNewerTry)) {
			if a.failedAfter(c.rand, unheard); !a.named && a != &c.beat && c.countsFromTheSending() {
				if a.notYet = a.notYet.Add(-within); a.held.After(a.notYet) {
					a.notYet, a.named = a.held, true
				}
			}
			// The page of the older try was an answer: the pauses begin anew behind the newer one.
			if a == &c.mail && c.readTaken && c.waitsForNewer() {
				a.tries = 0
			}
			c.wakeAt(a.notYet)
		}
	})
}

// keepsTheWait holds the next read for a wait that the answer to an older try names.
func (c *sample) keepsTheWait(r *native.SessionCallRefusal) {
	if r == nil || r.Code != native.SessionCallRefusalUnavailable {
		return
	}
	a, until := &c.mail, time.Now().Add(c.wait(time.Duration(r.RetryAfterMs)*time.Millisecond))
	if c.is(holdsLaterReadsForALateWait) {
		c.lateWait = until
		return
	}
	if c.is(readsNoMoreAfterALateWait) {
		until = time.Now().Add(day)
	}
	if until.After(a.held) {
		a.held = until
	}
	if !a.open && a.held.After(a.notYet) {
		a.notYet, a.named = a.held, true
		c.wakeAt(a.notYet)
	}
}

// countsFromTheSending says that the pause after a call without an answer counts from when it went out, and not from when it was given up.
func (c *sample) countsFromTheSending() bool {
	return c.waitsForNewer() || c.waitsForItsPlace() || c.is(givesAListFiveSeconds)
}

// waitsForItsPlace is a client whose first read of a connection waits for a not now, so that a page without a place can come first.
func (c *sample) waitsForItsPlace() bool {
	return c.is(waitsForAPageWithItsPlace) || c.is(sendsNoneAfterANamelessPage)
}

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
	if c.is(savesWaitingListsTogether) || c.is(passesOverALossBehindAnOwnEnd) || c.is(tellsALossThatIsOver) {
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
				c.saves = c.saves[1:]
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
		b.TakenOff, b.TakenOn = slices.Concat(without(a.TakenOff), b.TakenOff), slices.Concat(without(a.TakenOn), b.TakenOn)
		b.Answered, b.Changes, b.Missing, b.Refused = slices.Concat(a.Answered, b.Answered), slices.Concat(a.Changes, b.Changes), slices.Concat(a.Missing, b.Missing), slices.Concat(a.Refused, b.Refused)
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
	if c.askNext == nil || strikes {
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
	c.fresh, c.freshAt, c.more = true, time.Now(), false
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
			return i.open && i.number() > next.number() && c.givenBox[i.id] == c.mailbox
		}) {
			return
		}
		if left := time.Until(c.offTill[next.id]); left > 0 && !c.is(givesAgainAtOnce) {
			return
		} else if left > 0 {
			delete(c.offTill, next.id)
			c.later(time.Second, func() {})
			return
		}
		next.open, next.givenAt = true, time.Now()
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
	c.row = append(gaps, c.row...)
	if c.is(asksFromItsOldNumber) {
		c.more = true
		return
	}
	c.reset()
	if c.firstPage || c.waitsForItsPlace() {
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
	if !c.belongs(id, seq) {
		seq = 0
	}
	if c.is(refusesUnderAnyNumber) || c.is(refusesUnderADroppedNumber) {
		seq = c.highestOf[id]
	}
	c.refusals[id] = &refusing{reason: why, seq: seq}
}

func (c *sample) sendRefusals() {
	if c.is(holdsRefusalsWithoutAList) && c.noList {
		return
	}
	if !c.firstPage && !c.is(refusesAtOnce) || c.mailbox == "" {
		return
	}
	for _, id := range slices.Sorted(maps.Keys(c.refusals)) {
		r := c.refusals[id]
		if r.over || r.seq == 0 || !r.may() || c.waitsForOther(native.SessionCallVerbRefuse, c.mailbox) || !c.belongs(id, r.seq) {
			continue
		}
		request := native.SessionRefuseRequest{RequestID: c.nextID(), MailboxID: c.mailbox, Session: c.env.Session, Seq: r.seq, Reason: r.reason}
		if c.bend.refuse != nil {
			c.bend.refuse(c, &request)
		}
		body, err := native.EncodeSessionRefuseRequest(request)
		sent := time.Now()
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
			c.namesMailbox(r.MailboxID)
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
		c.wakeAt(row.notYet)
	}
}

func (c *sample) waitsForOther(verb, box string) bool {
	row := c.others[boxCall{verb, box}]
	switch {
	case row == nil || c.stopping:
		return false
	case c.is(neverAsksAgainAfterOther):
		return true
	case c.is(repeatsAReceiptAfterOther) && verb == native.SessionCallVerbReceipt, c.is(repeatsARefusalAfterOther) && verb == native.SessionCallVerbRefuse, c.is(repeatsAReadAfterOther) && verb == native.SessionCallVerbMail:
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
			x.foreign, x.owed = true, true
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
	c.mailbox, c.floor, c.reach, c.through, c.confirmed, c.known, c.reading, c.given = id, numbered{}, 0, numbered{}, 0, false, nil, 0
	c.number, c.lostUpTo = 0, 0
	clear(c.shownAs)
	clear(c.showsAt)
	c.dropWaiting()
	c.reset()
	c.waitsForPage()
	c.reach = 0
	if c.is(forgetsOpenCalls) {
		c.row = nil
	}
	for _, r := range c.refusals {
		if r.answered = nil; !r.over {
			r.seq, r.tries = 0, 0
			r.renew()
			if !c.is(waitsForARefusalOfAnOldMailbox) {
				r.since = time.Time{}
			}
		}
	}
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

// readsOnForARefusal says that a page which the last one announces may show a refused message, and that its refusal can still go before the end.
func (c *sample) readsOnForARefusal() bool {
	if !c.forGood || !c.more || c.waits() || c.is(readsNoFurtherAtTheEnd) {
		return false
	}
	for _, r := range c.refusals {
		if !r.over && r.seq > c.number && !r.notYet.After(c.endBy) && !(r.unfit && c.nextBeat.After(c.endBy)) {
			return true
		}
	}
	return false
}

func (c *sample) sendRead() {
	if c.is(readsBeforeTheSignIn) && c.owesStart && c.mail.may() && c.mail.number <= 1 {
		body, err := native.EncodeSessionMailRequest(native.SessionMailRequest{RequestID: c.nextID()})
		c.send(&c.mail, native.SessionCallVerbMail, body, err, func([]byte) (bool, time.Duration, bool) { return true, 0, false })
		return
	}
	if (c.stopping || c.asked.Load()) && c.firstPage && !c.is(readsAfterStop) && !c.readsOnForARefusal() || c.owesStart || c.owesRights || c.noList || c.otherLog != "" || c.adding || c.heldAtSignIn || !c.mail.may() {
		return
	}
	switch now := time.Now(); {
	case c.is(holdsLaterReadsForALateWait) && c.mail.tries == 0 && now.Before(c.lateWait), c.is(holdsItsConnectionWhileTheMailWaits) && !c.firstPage && now.Before(c.nextBeat) && now.Before(c.mailTill),
		c.keptList && !c.firstPage && (c.list.open || c.list.unfit || now.Before(c.list.notYet)):
		return
	}
	if c.is(readsAhead) && c.waits() || c.is(readsAfterStop) && c.stopping {
		c.asksForARead()
	}
	atOnce := c.afterRecovery && !c.is(waitsForANotNowAfterARecovery)
	inFull := c.afterRecovery && !c.is(waitsForAFullRowAfterARecovery)
	if (c.is(waitsForASlotAfterAFailedRead) && c.mail.tries > 0 || c.is(waitsForASlotAtAnotherMailbox) && c.boxAsks) && c.openCount() >= mostOpen {
		return
	}
	if c.firstPage && (c.waits() && !c.is(readsAhead) && !atOnce || c.openCount() >= mostOpen && !c.fresh && !c.boxAsks && !c.is(readsWithAFullRow) && !c.is(readsAhead) && !inFull) {
		return
	}
	if time.Now().Before(c.pageWait) && !c.is(readsBeforeTheWait) || time.Now().Before(c.offWait) && !atOnce {
		return
	}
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
		if c.firstPage || c.is(waitsWithAFirstRead) {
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
	c.send(&c.mail, native.SessionCallVerbMail, body, err, func(raw []byte) (bool, time.Duration, bool) {
		a, err := native.DecodeSessionMailAnswer(raw)
		err = cmp.Or(err, c.contradicts(a.Refusal, request.MailboxID))
		if err == nil && a.Refusal != nil && a.Refusal.Code == native.SessionCallRefusalNoList {
			c.reconciles = true
			if !c.is(asksForTheListAtOnce) && !c.noList && !c.list.open {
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
		p := a.Result
		if request.MailboxID != "" && p.MailboxID != request.MailboxID && !c.is(takesAPageOfAnotherMailbox) {
			c.unreadable = true
			return false, 0, false
		}
		if through, named := p.Through[c.env.Session]; named && through.Seq < request.Reach && !p.More && p.RetryAfterMs == 0 {
			if c.is(dropsAPageBelowReach) {
				c.unreadable = true
				return false, 0, false
			}
			p.More = !c.is(takesAPageBelowReachForTheLast)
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
			c.unreadable = true
			return false, 0, false
		}
		c.hearsHowItWent(boxCall{native.SessionCallVerbMail, request.MailboxID}, nil, nil, sent)
		c.takePage(p, own, request.After[c.env.Session], len(request.After) == 0, sent)
		return true, 0, false
	})
}

func (c *sample) refusing(id string) bool {
	r := c.refusals[id]
	return r != nil && !r.over
}

func (c *sample) triesOfARead() runs.Tries { return c.form().Tries }

func (c *sample) form() runs.Form {
	switch c.flaw {
	case takesTheFirstPageOfARead, waitsForTheNewerTry, waitsForGoodForTheNewerTry, dropsAPageWhole, forgetsWhatItHasHeardOf:
		return runs.Form{Tries: runs.FirstPageEndsTheRead}
	case takesEachPageOfARead:
		return runs.Form{Tries: runs.EachPageCounts}
	case hearsLateAnswers:
		return runs.Form{HearsLate: true}
	case waitsForThePage:
		return runs.Form{WaitsForThePage: true}
	case returnsByAPage, forgetsWhatItHeardMeanwhile, countsNoNumberFromBeforeTheWord:
		return runs.Form{ReturnsByAPage: true}
	case dropsPagesForASignIn:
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

type missed struct {
	seq           uint64
	at, since     time.Time
	foreign, owed bool
}

// misses notes a message that this client has heard of and that the host has not got. A number without an id is that of a
// copy that nobody can read.
// missesLive notes a message that a dropped live copy has shown. The entry of a gap is no message: only the place of a
// page names it.
func (c *sample) missesLive(m native.SessionLiveCopy, foreign bool) {
	if m.Kind != native.SessionLiveGap || c.is(readsForAGapThatComesTwice) {
		c.misses(m.MessageID, m.MailboxID, m.Seq, foreign)
	}
}

func (c *sample) misses(id, box string, seq uint64, foreign bool) {
	if c.hasGot(id) || c.is(forgetsWhatItHasHeardOf) || c.is(passesOverANumberBelowThePlace) && box == c.mailbox && c.known && seq <= c.confirmed {
		return
	}
	at := inBox{box: box, id: cmp.Or(id, native.FormatSequence(seq))}
	if c.missed == nil {
		c.missed = map[inBox]missed{}
	}
	since := c.missed[at].since
	if since.IsZero() {
		since = time.Now()
		c.later(silentAfter+time.Millisecond, func() {})
	}
	c.missed[at] = missed{seq: max(seq, c.missed[at].seq), at: time.Now(), since: since, foreign: foreign, owed: true}
	if box == c.mailbox && seq <= c.number && !c.fresh {
		number, heard := max(c.number, c.through.seq), max(c.reach, seq)
		if c.reset(); c.is(namesNoReachedNumberAgain) {
			c.reached, c.reach = number, heard
		}
	}
}

func (c *sample) hasGot(id string) bool {
	return id != "" && (c.done[id] || c.refusals[id] != nil || slices.ContainsFunc(c.row, func(i *item) bool { return i.id == id }))
}

func (c *sample) settles(sent time.Time, after uint64, own native.SessionPlace) {
	for at, x := range c.missed {
		if at.box != c.mailbox {
			continue
		}
		older := sent.Before(x.at) && !c.is(settlesAWordByAnEarlierPage)
		if c.hasGot(at.id) || !older && own.Seq >= x.seq && after < x.seq {
			delete(c.missed, at)
			continue
		}
		if !older && x.foreign && !c.is(readsForGoodForAnotherMailbox) {
			x.owed = false
			c.missed[at] = x
		}
		if x.owed && x.seq <= c.number && !c.fresh {
			c.reset()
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
		if at.box == c.mailbox && !c.hasGot(at.id) {
			hold(x.seq)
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
	return from
}

func (c *sample) owesAWord() bool {
	for at, x := range c.missed {
		if at.box == c.mailbox && x.owed && !c.hasGot(at.id) {
			return true
		}
	}
	return false
}

func (c *sample) takesThePlaceBack(p *native.SessionMailPage) {
	if len(p.Copies) == 0 || c.is(keepsAnAnsweredPlace) {
		return
	}
	first := p.Copies[0].Seq
	if c.known && first <= c.confirmed {
		c.confirmed, c.answeredPlace = first-1, native.SessionPlace{}
	} else if first > c.sent || c.is(takesTheAnswerThatCameLast) {
		return
	}
	c.backsTo = append(c.backsTo, first-1)
}

// dropsPage takes from a page of the present connection that does not count what it says all the same.
func (c *sample) dropsPage(p *native.SessionMailPage, fromStart bool, sent time.Time) {
	if c.is(usesUpTheWordWithADroppedPage) {
		c.heardFirst = true
	}
	if c.is(dropsAPageWhole) {
		return
	}
	c.saysNumbers(p)
	for _, g := range p.Gaps {
		c.namesAgain(g.GapID, sent)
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

func (c *sample) takePage(p *native.SessionMailPage, own native.SessionPlace, after uint64, whole bool, sent time.Time) {
	if c.recovers || (c.owesStart || c.otherLog != "") && c.dropsForASignIn() || sent.Before(c.signedAt) || sent.Before(c.freshAt) {
		c.dropsPage(p, whole, sent)
		return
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
	c.pageAt = time.Now()
	if c.boxAsks && (c.is(forgetsWhatItHeardMeanwhile) || c.is(countsNoNumberFromBeforeTheWord) && c.reach == c.reachAtWord) {
		c.reach, c.heardAgain = 0, 0
	}
	c.saysNumbers(p)
	fromStart := whole
	again := c.triesOfARead() == runs.EachPageCounts && c.readTaken
	c.readTaken, whole = true, whole && !again
	stays := again && own.Seq <= c.number
	c.firstPage, c.hadAPage, c.log, c.afterRecovery, c.blockedSince = true, true, p.LogID, false, time.Time{}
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
		c.gapsAsked, c.boxAsks = false, false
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
		c.gaps[g.GapID] = gapGiven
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
		c.liveBox = ""
	}
	c.settles(sent, after, own)
	c.losesNumbers(p, own, after)
	for _, g := range p.Gaps {
		c.lostUpTo = max(c.lostUpTo, g.LastLost)
	}
	for _, m := range p.Copies {
		if m.Seq <= before {
			c.misses(m.MessageID, c.mailbox, m.Seq, false)
		}
	}
	if !stays {
		c.more, c.pageWait = p.More || p.RetryAfterMs > 0, time.Time{}
	}
	if p.RetryAfterMs > 0 && !stays {
		c.pageWait = time.Now().Add(wait(c.rand, time.Duration(p.RetryAfterMs)*time.Millisecond))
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
	case c.fresh:
		return c.showsAt[seq] == "" || c.showsAt[seq] == id
	}
	return c.showsAt[seq] == id && (seq <= c.number || seq == c.showing)
}

// losesNumbers takes back the numbers under which a page has gone over a refused message without showing it.
func (c *sample) losesNumbers(p *native.SessionMailPage, own native.SessionPlace, after uint64) {
	if !c.is(dropsAPassedRefusal) {
		return
	}
	gone := func(id string, seq uint64) bool {
		return seq > after && seq <= own.Seq && !slices.ContainsFunc(p.Copies, func(m native.SessionMailCopy) bool { return m.Seq == seq && m.MessageID == id })
	}
	for id, r := range c.refusals {
		if !r.over && r.seq != 0 && gone(id, r.seq) {
			r.seq = 0
			c.reading = slices.DeleteFunc(c.reading, func(n numbered) bool { return n.id == id && gone(id, n.seq) })
		}
	}
}

func (c *sample) takeCopy(m native.SessionMailCopy, live bool) {
	c.showsAt[m.Seq], c.highestOf[m.MessageID], c.showing = m.MessageID, max(c.highestOf[m.MessageID], m.Seq), m.Seq
	defer func() { c.showing = 0 }()
	maps.DeleteFunc(c.missed, func(at inBox, x missed) bool {
		return at.box == c.mailbox && x.seq == m.Seq && at.id != m.MessageID
	})
	for id, r := range c.refusals {
		if id != m.MessageID && !r.over && r.seq == m.Seq && !c.is(refusesTheOldNumber) && !c.is(refusesUnderAnyNumber) {
			r.seq = 0
		}
	}
	at := numbered{seq: m.Seq, logSeq: m.LogSeq, logID: m.LogID, id: m.MessageID, done: c.done[m.MessageID]}
	c.reading = slices.DeleteFunc(c.reading, func(n numbered) bool { return n.seq == m.Seq })
	c.reading = append(c.reading, at)
	slices.SortFunc(c.reading, func(a, b numbered) int { return cmp.Compare(a.seq, b.seq) })
	r := c.refusals[m.MessageID]
	switch {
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

func (c *sample) Live(conn int, headers map[string][]string, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead || (conn != c.conn || !c.up) && !c.is(readsForADouble) || len(headers[native.HeaderNatsStream]) == 0 {
		return
	}
	if !ownMailbox(headers[native.HeaderNatsSubject], c.env.Session) {
		c.status.DroppedLive++
		return
	}
	m, err := native.DecodeSessionLiveCopy(c.env.Session, headers, body)
	if err != nil {
		seq := headers[native.HeaderNatsSequence]
		if box := headers[native.HeaderMailboxID]; len(box) == 1 && box[0] == c.mailbox && len(seq) == 1 {
			if n, ok := native.ParseSequence(seq[0]); ok && (n > c.number || !c.is(letsANamelessCopyHoldNothing)) {
				c.reach = max(c.reach, n)
				c.misses("", c.mailbox, n, false)
				c.act()
			}
		}
		return
	}
	defer c.act()
	if c.mailbox == "" {
		if c.liveBox != m.MailboxID {
			c.liveBox, c.liveSeq = m.MailboxID, 0
		}
		c.liveSeq = max(c.liveSeq, m.Seq)
		c.missesLive(m, true)
		return
	}
	if c.noList && c.is(keepsLiveCopiesOverNewRights) && m.MailboxID == c.mailbox {
		c.kept = append(c.kept, m.SessionMailCopy)
		return
	}
	if m.MailboxID != c.mailbox && (c.is(waitsForThePage) || c.left[m.MailboxID] && !c.is(goesBackAtALiveCopy)) {
		c.asksForARead()
		c.boxAsks = c.gapsAsked
		c.missesLive(m, true)
		return
	}
	if m.MailboxID != c.mailbox {
		c.otherMailbox("")
		c.liveBox, c.liveSeq = m.MailboxID, m.Seq
		if c.is(countsTheFirstNumberOfAMailbox) {
			c.mailbox, c.reach = m.MailboxID, m.Seq
		}
		c.missesLive(m, true)
		return
	}
	wrong := m.ListSeq == 0 || m.Kind == ""
	if c.base != nil && m.LogID != "" && c.base.LogID != m.LogID && !c.owesStart && !c.noList && !c.is(comparesNumbersAlone) {
		c.hearsLog(m.LogID)
	}
	fits := c.firstPage && !c.fresh && !c.owesRights && m.Kind != native.SessionLiveGap && !wrong && m.Before == c.number && !c.more && !c.waits() && c.openCount() < mostOpen &&
		c.first != nil && (c.first.LogID == m.LogID || c.is(comparesNumbersAlone)) && m.ListSeq >= c.first.ListSeq
	if c.is(looksAtBeforeAlone) {
		fits = m.Before == c.number && c.firstPage
	}
	if c.is(givesEachLiveCopy) {
		fits = c.firstPage && m.Kind != native.SessionLiveGap
	}
	if c.is(readsForEachLiveCopy) {
		fits = false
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
	if c.shownAs[m.MessageID] = max(c.shownAs[m.MessageID], m.Seq); c.hostHas(m.MessageID) {
		c.given = max(c.given, m.Seq)
	}
	c.saysNumbers(&native.SessionMailPage{MailboxID: c.mailbox, Copies: []native.SessionMailCopy{m.SessionMailCopy}})
	isTaken := false
	for at, x := range c.missed {
		isTaken = isTaken || at.box == c.mailbox && x.seq == m.Seq && at.id != m.MessageID
	}
	if c.takeCopy(m.SessionMailCopy, true); isTaken && (c.is(readsAnewAtATakenNumber) || c.is(knowsNoPlaceAfterReadingAnew)) {
		c.anew = true
		c.reset()
	}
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
	if c.known && (c.is(readsAnewAtATakenNumber) && c.fresh && c.firstPage && (c.mail.open || c.mail.tries > 0) || c.is(knowsNoPlaceAfterReadingAnew) && c.anew) {
		at := c.answeredPlace
		return numbered{seq: at.Seq, logID: at.LogID, logSeq: at.LogSeq}, at.Seq > 0
	}
	last, holds := c.floor, c.holdsFrom()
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

func (c *sample) sendReceipt() {
	if c.is(holdsReceiptsWithoutAList) && c.noList || c.is(holdsReceiptsForARecovery) && c.afterRecovery {
		return
	}
	if !c.firstPage && !c.is(receiptAtOnce) || c.mailbox == "" || c.is(waitsForAPageWithItsPlace) && !c.placeNamed && !c.stopping || c.is(sendsNoneAfterANamelessPage) && c.nameless {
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
	if c.receipt.repair && !c.receipt.named && (c.is(namesANewerOneInTheRepair) || c.is(growsWithEachLowerPlace)) && (c.handled != c.told || c.unnamedGap()) {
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
	c.sent = max(c.sent, place.seq)
	sent := time.Now()
	c.send(&c.receipt, native.SessionCallVerbReceipt, body, err, func(raw []byte) (bool, time.Duration, bool) {
		a, err := native.DecodeSessionReceiptAnswer(raw)
		err = cmp.Or(err, c.contradicts(a.Refusal, mailbox))
		c.hearsHowItWent(boxCall{native.SessionCallVerbReceipt, mailbox}, a.Refusal, err, sent)
		if done, retry, unfit := c.refused(a.Refusal, err); !done || a.Refusal != nil {
			return done, retry, unfit
		}
		c.receiptAt = time.Now()
		for _, named := range gaps {
			gap := named.GapID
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
		if c.is(countsAReceiptForAllMail) && !c.mail.since.IsZero() {
			c.mail.since = time.Now()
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
		if c.confirmed < c.sent {
			c.lowers++
		}
		if ok && c.confirmed < place.seq || c.is(growsWithEachLowerPlace) && c.confirmed < c.sent {
			c.later(0, func() { c.receipt.repair = true })
			c.receipt.since = time.Time{}
			return false, 0, false
		}
		return true, 0, false
	})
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

// hearsOfTheMailbox takes from an answer to an older try which mailbox it names: the first one, or another than the present for which one read goes.
func (c *sample) hearsOfTheMailbox(verb string, raw []byte) {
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
	case c.mailbox == "":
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
	slack := 2 * time.Second
	if c.is(waitsForTheRegularBeat) {
		slack = 0
	}
	if !sent.Before(c.regular.Add(-slack)) && !(c.regular.IsZero() && c.is(waitsForTheRegularBeat)) {
		for _, a := range []*asking{&c.list, &c.mail, &c.receipt} {
			if a.heldOn = a.unfit && !a.heldOn && c.is(waitsForTheHeartbeatAfterNext); !a.heldOn {
				a.unfit = false
			}
		}
		for _, r := range c.refusals {
			r.unfit = false
		}
	}
	if !sent.Before(c.regular) || c.is(beatsOnOverConnections) && !sent.Before(c.regular.Add(-2*time.Second)) {
		c.regular = sent.Add(heartbeatEvery)
	}
	if c.is(beatsOnOverConnections) {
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
			return false, time.Duration(a.Refusal.RetryAfterMs) * time.Millisecond, false
		case a.Refusal != nil:
			if !c.beatUnfit && !c.is(silentAboutABadHeartbeat) {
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
			c.mailTill = c.nextBeat
			if c.regular.Before(c.nextBeat) && !c.is(waitsWithItsPresenceForTheMail) {
				c.nextBeat = c.regular
			}
			c.wakeAt(c.nextBeat)
			return true, 0, false
		}
		c.unknown, c.beatUnfit = time.Time{}, false
		if c.is(takesHeartbeatsForProgress) {
			c.mail.since = time.Time{}
		}
		c.takeMail(*a.Mail, sent)
		return true, 0, false
	})
	c.beatsOut[c.beat.number] = sent
}

func (c *sample) hearsUnknown() {
	if c.unknown.IsZero() {
		c.unknown = time.Now()
		c.later(silentAfter+time.Second, func() {})
	}
}

func (c *sample) takeMail(m native.HeartbeatMail, sent time.Time) {
	c.log = m.LogID
	if c.mailbox != "" && m.MailboxID != c.mailbox && !sent.Before(c.boxAt) || c.mailbox == "" {
		c.namesMailbox(m.MailboxID)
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
	if m.ReplacesWanted {
		c.owesNames = c.owesNames || !c.owesStart
		c.owesStart = true
	}
	if sent.Before(c.listAt) && !c.is(takesALateHeartbeat) || c.noList {
		return
	}
	if c.first != nil && c.base != nil && c.base.LogID != m.LogID && !c.owesStart && !(c.is(waitsTenMinutesForAnotherLog) && c.listRights != c.rights) {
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
	if !c.is(dropsRemovalsUnderANewLog) || m.LogID == c.startLog {
		c.hearOff(off, m.LogID, seq)
	}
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
	if newest := m.Newest[c.env.Session]; !missing && (newest <= c.given || !c.fresh && !c.waits() && newest <= c.number) {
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
			c.whole, c.wholeReady = c.topics, true
			for _, topic := range slices.Sorted(maps.Keys(c.laterTill)) {
				if c.followedBefore(topic) && time.Now().Before(c.laterTill[topic]) && !slices.Contains(c.whole, topic) && !c.is(leavesOutWhatWaits) {
					c.whole = append(slices.Clone(c.whole), topic)
				}
			}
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

func (c *sample) askWhole() {
	if c.wholeAsked {
		return
	}
	c.wholeAsked = true
	c.askHost(func(topics []string, known bool) {
		if known {
			c.whole, c.wholeReady, c.wholeAsked = topics, true, false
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

func (c *sample) sendList() {
	if !c.list.may() || time.Now().Before(c.listAfter) || (c.toldToEnd.Load() && !c.is(followsBesideTheEnd) || c.forGood) && !c.is(listsAfterTheEnd) {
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
		c.listCall++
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
		c.listCall++
		c.listAt = time.Now()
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
				c.noneRow++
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
				if c.listAnswered = true; c.is(countsChangedAlone) {
					c.list.tries, c.changedInRow = c.changedInRow, c.changedInRow+1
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
		if !explained(topic) && !c.waitsFor(topic, isGone) {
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
	c.takeOffWords(l, t)
	l = c.withoutTold(l)
	gone, come := c.adopt(l)
	news := runs.News{List: saved(l), PathChangeSaved: result.PathChangeSaved}
	carried := func(topic string) bool {
		_, ok := t.ids[topic]
		return ok || slices.Contains(t.request.Add, topic)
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
	if c.first == nil || c.owesRights || c.first.LogID != l.LogID {
		c.first = c.base
	}
	for _, topic := range t.request.Saved {
		if c.movedOn[topic] {
			delete(c.words, topic)
		}
	}
	if t.request.Whole {
		c.noList, c.wholeReady = false, false
	}
	if c.is(asksForTheNumberAfterTheSignIn) && t.request.Start && c.askedBoth {
		c.reconciles, c.askedBoth = true, false
	}
	if t.request.Start || t.request.Whole || c.is(takesAnyStoredForTheSignIn) {
		c.owesNames = false
		if c.owesStart = false; c.droppedOne {
			c.droppedOne, c.gapsAsked, c.asksAt = false, true, time.Now()
		}
		if c.recovers {
			c.recovers, c.signedAt, c.afterRecovery = false, time.Now(), true
			c.asksForARead()
			if !c.mail.named && !c.is(waitsAfterARecovery) && !(c.mail.bad && c.is(pausesAfterAnUnreadablePage)) {
				c.mail.notYet = time.Time{}
			}
			if c.is(givesUpTheReadBeforeARecovery) && c.mail.open {
				c.mail.open, c.mail.tries, c.readTries = false, 0, nil
				c.mail.number++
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
	c.answer(t.ids, news)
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
	c.takeOffWords(l, stored)
	l = c.withoutTold(l)
	c.hearsLosses(result.Lacks)
	retries = c.hearsRights(t, result.ContextID)
	otherLog, lower := base != nil && base.LogID != l.LogID, base != nil && base.LogID == l.LogID && base.ListSeq > l.ListSeq
	if base != nil && base.LogID != l.LogID && !c.is(waitsForTheOtherLog) {
		c.owesStart = true
	}
	if c.is(takesTheFirstListEarly) {
		c.first = &native.SessionListBase{LogID: l.LogID, ListSeq: l.ListSeq}
	}
	if c.is(stopsAtChanged) {
		c.owesStart, c.owesNames = false, false
	}
	addsBack := !c.is(neverAddsBack) && lower || !c.is(neverAddsBack) && (t.request.Whole || t.request.Start && c.marked) && (base == nil || otherLog)
	if t.request.Whole {
		c.noList, c.wholeReady = false, false
	}
	if !addsBack {
		gone, come := c.adopt(l)
		news := runs.News{List: saved(l), TakenOff: c.elsewhere(gone, true, func(topic string) bool { return c.heardOff[topic] != nil }), TakenOn: c.elsewhere(come, false, func(string) bool { return false })}
		c.recordLosses(&news, heardAt)
		if !c.is(keepsAListToItself) {
			c.queue(news, nil)
		}
		return retries
	}
	then := func(_ []string, known bool) {
		c.adding = false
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
	c.askNext = func() { c.askHost(then) }
	c.asksBehindTheSaves()
	return retries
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
	if c.is(followsBesideTheEnd) {
		soon = time.Millisecond
	}
	time.AfterFunc(soon, func() { c.ends(within, true) })
}

func (c *sample) ends(within time.Duration, forGood bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if within == 0 {
		within = endBound
	}
	c.stopping, c.forGood, c.endBy = true, forGood, time.Now().Add(within)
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
	case c.openCount() > 0:
		return true
	case !c.firstPage && c.is(endsBeforeAPageForARefusal):
		return false
	case !c.firstPage && !c.startIsOut() && (c.noList || c.owesStart || c.owesRights || c.otherLog != ""):
		return c.is(holdsTheEndForAReceipt) && c.handled != c.told
	}
	for _, r := range c.refusals {
		if !r.over && r.seq != 0 && !(r.unfit && c.nextBeat.After(c.endBy.Add(-time.Second))) {
			return true
		}
	}
	place, ok := c.place()
	if c.receipt.unfit {
		return false
	}
	return c.openCount() > 0 || c.handled != c.told || c.gapsOverSome() || c.receipt.open || ok && (!c.known || place.seq > c.confirmed)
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

// gaveUpAt is five seconds after the first end.
func (c *sample) gaveUpAt() time.Time {
	if c.firstEnd.IsZero() {
		c.firstEnd = time.Now()
	}
	return c.firstEnd.Add(5 * time.Second)
}

func (c *sample) endPause() time.Duration {
	if c.endAgain == 0 {
		c.endAgain = min(time.Second, max(250*time.Millisecond, time.Until(c.endBy)/4))
	}
	return c.endAgain
}

func (c *sample) endList() {
	pause := c.endPause()
	if c.endAnswered || c.dead || c.forGood && time.Until(c.endBy) <= 0 || c.is(givesItsEndsUp) && time.Now().After(c.gaveUpAt()) {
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
		c.endAnswered = c.endAnswered || done
		c.dead = c.dead || c.endAnswered && c.saidGoodbye && !c.goesOn()
		return done, retry, unfit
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
	place, ok := c.place()
	left := time.Until(c.endBy)
	if c.is(waitsPastTheBound) && c.openCount() > 0 {
		return
	}
	canGo := !c.receipt.unfit || !c.nextBeat.After(c.endBy.Add(-time.Second))
	owed := c.forGood && !c.listEnded || c.openCount() > 0 || canGo && (c.handled != c.told || c.gapsOverSome() || c.receipt.open || ok && (!c.known || place.seq > c.confirmed))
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
	if owed && left > min(endBound/2, time.Second) && (!c.forGood || !c.listEnded) && !c.is(endsAtOnce) && !c.is(goesOnAfterTheGoodbye) && !c.is(endsThePresenceBeforeItsReceipts) || c.is(waitsForTheWholeBound) && left > time.Second {
		return
	}
	c.gone = true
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
	if c.saidGoodbye && !c.is(repeatsTheGoodbye) || c.dead || time.Now().After(c.endBy) || c.is(givesItsEndsUp) && time.Now().After(c.gaveUpAt()) {
		return
	}
	if !c.up {
		c.later(pause, c.sayGoodbye)
		return
	}
	body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: c.nextID(), End: c.env.Process})
	c.send(&c.beat, "heartbeat", body, err, func(raw []byte) (bool, time.Duration, bool) {
		a, err := native.DecodeHeartbeatAnswer(raw)
		if err == nil && a.Presence == native.HeartbeatPresenceEnded {
			if c.saidGoodbye = true; c.is(endsAgainAfterAnUnheardBeat) {
				c.endsAgain()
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
		if !c.up {
			return
		}
		body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: c.nextID(), End: c.env.Process})
		if err != nil {
			panic(err)
		}
		c.o.Call(c.conn, "heartbeat", c.o.ContextID(c.rights), body, func([]byte) {})
	})
}

const silentAfter = 2 * time.Minute

func (c *sample) tellStandstill() {
	silentAfter := silentAfter
	var since time.Time
	first := func(at time.Time) {
		if !at.IsZero() && (since.IsZero() || at.Before(since)) {
			since = at
		}
	}
	first(c.mail.since)
	first(c.receipt.since)
	if c.is(tellsOfAPlaceThatStaysLower) {
		first(c.lowerSince)
	}
	first(c.unknown)
	if c.firstPage && c.up && !c.owesStart && !c.owesRights && !c.noList {
		c.blockedSince = time.Time{}
	} else if c.blockedSince.IsZero() {
		c.blockedSince = time.Now()
		c.later(silentAfter+time.Second, func() {})
	}
	if !c.is(tellsNoBlockedMail) {
		first(c.blockedSince)
	}
	if !c.hadAPage {
		first(c.startedAt)
	}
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
	for at, x := range c.missed {
		if at.box == c.mailbox && x.owed && !x.foreign && !c.hasGot(at.id) && !c.is(neverTellsOfUnreadMail) {
			first(x.since)
		}
	}
	if c.is(tellsAStandstillEarly) {
		silentAfter = silentAfter - 6*time.Second
	}
	switch {
	case c.stopping, c.is(neverTellsOfAStandstill):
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
func (c *sample) dropsForASignIn() bool {
	drops := c.is(dropsPagesForASignIn) && (c.otherLog != "" || !c.owesNames)
	c.droppedOne = c.droppedOne || drops
	return drops
}
