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
}

type refusing struct {
	asking
	reason native.SessionRefuseReason
	seq    uint64
	over   bool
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
	beside         bool
	told           bool
	long           bool
	since          time.Time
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
	forGood   bool
	listEnded bool
	endBy     time.Time
	gone      bool

	beat, list, mail, receipt asking
	nextBeat                  time.Time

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

	mailbox   string
	liveBox   string
	liveSeq   uint64
	boxAt     time.Time
	number    uint64
	reach     uint64
	fresh     bool
	offWait   time.Time
	freshAt   time.Time
	firstPage bool
	more      bool
	pageWait  time.Time
	unknown   time.Time
	offSince  map[string]time.Time
	silent    bool
	wishAt    map[string]time.Time
	wishTold  map[string]bool
	gapsAsked bool
	row       []*item
	putOffs   int
	reading   []numbered
	through   numbered
	floor     numbered
	done      map[string]bool
	offTill   map[string]time.Time
	refusals  map[string]*refusing
	gaps      map[native.SessionMailGap]gapState
	gapsOver  map[native.SessionMailGap]time.Time
	confirmed uint64
	known     bool
	handled   *native.SessionHandled
	told      *native.SessionHandled
	receiptAt time.Time
	status    runs.Status
	given     uint64
	highest   uint64
	oldest    *native.SessionPlace
	sent      uint64
	asksAt    time.Time

	heardFirst  bool
	listRights  string
	restated    map[string]time.Time
	startLog    string
	refusedOnce map[string]bool
	askedBoth   bool
	lowerSince  time.Time
	openReach   uint64
	restateAt   time.Time
	lost        map[string]time.Time
	confirmedAt time.Time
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
			laterTill: map[string]time.Time{}, heardOff: map[string]*removal{}, unsaved: map[string]int{}, askedIn: map[string]int{}, words: map[string]bool{}, done: map[string]bool{}, offTill: map[string]time.Time{}, offSince: map[string]time.Time{}, wishAt: map[string]time.Time{}, wishTold: map[string]bool{},
			reads: map[string]uint64{}, startTries: map[int]bool{}, restated: map[string]time.Time{}, refusedOnce: map[string]bool{}, lost: map[string]time.Time{}, confirmedAt: s.ListConfirmedAt, listRights: env.Rights,
			refusals: map[string]*refusing{}, gaps: map[native.SessionMailGap]gapState{}, gapsOver: map[native.SessionMailGap]time.Time{},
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
		return c
	}
}

func (c *sample) tell(word runs.Told) {
	if c.bend.tell == nil || c.bend.tell(c, &word) {
		c.o.Tell(word)
	}
}

func (c *sample) is(flaw string) bool { return c.flaw == flaw }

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
	c.newConnection()
	for _, a := range []*asking{&c.beat, &c.list, &c.mail, &c.receipt} {
		a.renew()
	}
	for _, r := range c.refusals {
		r.renew()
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
	open := c.list.open || c.list.tries > 0
	switch {
	case open && c.is(readsBesideAnOpenList):
		return
	case open && !c.givesUpAnOpenList():
		c.otherLog = id
		return
	case open:
		if c.is(losesWhatAnOpenListCarried) {
			c.changes = slices.DeleteFunc(slices.Clone(c.changes), func(x runs.Change) bool { return c.askedIn[x.Topic] == c.listCall+1 })
		}
		c.listCall++
		c.list.tries = 0
	}
	c.base, c.owesStart = nil, true
}

func (c *sample) givesUpAnOpenList() bool {
	return c.is(givesUpTheOpenList) || c.is(losesWhatAnOpenListCarried)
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
	c.firstPage, c.more, c.offWait, c.pageWait = c.is(receiptAtOnce), false, time.Time{}, time.Time{}
	if !c.is(givesTheOldPage) {
		c.dropWaiting()
	}
	if c.is(countsOnEachConnection) {
		clear(c.offSince)
		c.mail.since, c.receipt.since = time.Time{}, time.Time{}
	}
	c.reset()
}

func (c *sample) Down(int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.up = false
	c.newConnection()
}

func (c *sample) Rights(rights string) {
	if c.is(neverStatesNewRights) {
		defer func() { c.owesRights = false }()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.up, c.conn, c.rights, c.owesRights, c.first = false, -1, rights, true, nil
	c.newConnection()
}

func (c *sample) Change(changes ...runs.Change) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.changes = append(c.changes, changes...)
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
	a.open, a.named, a.repair = false, false, false
	a.tries++
	if a.keeps {
		a.tries = max(a.tries, a.was)
	}
	a.notYet = time.Now().Add(p + time.Duration(r.Int64N(int64(p)/4)))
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
	number, conn, call, ended, first, isEnd := a.number, c.conn, c.listCall, c.listEnded, true, a.outlives && !c.is(countsTheNewestEndAlone)
	mine := func() bool {
		if c.is(takesBothAnswers) {
			return c.conn == conn && c.up
		}
		return c.conn == conn && c.up && (a.open && a.number == number || isEnd || a == &c.list && call == c.listCall && ended == c.listEnded && !(a.outlives && !isEnd)) || c.is(takesOldAnswers) && !(c.conn == conn && c.up)
	}
	named, rights := conn, c.rights
	if c.bend.call != nil && !c.bend.call(c, verb, &named, &rights) {
		a.open = false
		return
	}
	c.o.Call(named, verb, c.o.ContextID(rights), body, func(raw []byte) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.dead || c.gone && !a.outlives && !c.goesOn() || !first && !c.is(takesBothAnswers) || !mine() {
			return
		}
		first = false
		latest := a.number == number
		ok, retry, unfit := take(raw)
		switch {
		case ok:
			a.open, a.named, a.notYet, a.told, a.since = false, false, time.Time{}, false, time.Time{}
			a.tries, a.was = 0, max(a.was, a.tries)
			a.number++
		case !latest:
		case unfit:
			a.open, a.unfit = false, !c.is(repeatsMalformedCalls)
			if !a.told {
				a.told = true
				c.tell(runs.Told{Kind: runs.ToldCallUnfit, Call: verb})
			}
		case retry > 0:
			a.open, a.named, a.notYet = false, true, time.Now().Add(c.wait(retry))
		default:
			a.failed(c.rand)
		}
		c.wakeAt(a.notYet)
		c.act()
	})
	c.later(answerWithin, func() {
		if a.open && a.number == number && c.conn == conn && c.up {
			a.failed(c.rand)
			c.wakeAt(a.notYet)
		}
	})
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
		if s.then != nil {
			s.then()
		}
		c.act()
	})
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
			delete(c.gaps, i.give.Gap.SessionMailGap)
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

func (c *sample) giveNext() {
	for c.up && (!c.stopping && !c.asked.Load() || c.is(givesAfterStop)) {
		at := slices.IndexFunc(c.row, func(i *item) bool { return !i.open })
		if last := len(c.row) - 1; at >= 0 && c.is(givesTheNewestFirst) && !c.row[last].open {
			at = last
		}
		if at < 0 || c.openCount() >= mostOpen && !c.is(givesTooMany) {
			return
		}
		next := c.row[at]
		if left := time.Until(c.offTill[next.id]); left > 0 && !c.is(givesAgainAtOnce) {
			return
		} else if left > 0 {
			delete(c.offTill, next.id)
			c.later(time.Second, func() {})
			return
		}
		next.open, next.givenAt = true, time.Now()
		c.given = max(c.given, next.at.seq)
		if last := c.row[len(c.row)-1]; c.is(namesBufferedCopies) {
			c.given = max(c.given, last.at.seq)
		}
		if next.give.Gap != nil && c.is(confirmsOnDelivery) {
			c.gaps[next.give.Gap.SessionMailGap] = gapSaved
		}
		if why := next.give.Unreadable; why != nil && c.is(refusesBeforeTheSave) {
			c.refuses(next.id, reason(native.RefuseKindUnreadable, 0), next.at.seq)
		}
		give := next.give
		if c.bend.give != nil {
			c.bend.give(c, &give)
		}
		if !c.o.Give(give, c.putOffs, func(a runs.Answer) int { return c.answered(next, a) }) {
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
	if a == runs.NotNow || a == runs.Never && i.give.Mail == nil {
		c.firstPage = c.firstPage || c.is(putOffEndsTheWait)
		c.putOff(i)
		c.act()
		return c.putOffs
	}
	c.row = slices.DeleteFunc(c.row, func(x *item) bool { return x == i })
	delete(c.offSince, i.id)
	switch {
	case i.give.Gap != nil:
		c.gaps[i.give.Gap.SessionMailGap] = gapSaved
		c.endMark()
	case i.give.Unreadable != nil && c.is(passesUnreadable):
		c.finish(i.id)
	case i.give.Unreadable != nil && i.give.Unreadable.Newer:
		c.refuses(i.id, reason(native.RefuseKindNewerFormat, c.sendable(i.give.Unreadable.Format)), i.at.seq)
	case i.give.Unreadable != nil:
		c.refuses(i.id, reason(native.RefuseKindUnreadable, 0), i.at.seq)
	case a == runs.Never:
		c.refuses(i.id, reason(native.RefuseKindHostRefused, 0), i.at.seq)
	default:
		c.finish(i.id)
		if at := (&native.SessionHandled{LogID: i.at.logID, LogSeq: i.at.logSeq, MessageID: i.id}); c.handled == nil || at.LogID == c.handled.LogID && at.LogSeq > c.handled.LogSeq || at.LogID != c.handled.LogID && (at.LogID == c.log || c.is(namesTheOlderLog)) {
			c.handled = at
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

func (c *sample) putOff(i *item) {
	c.putOffs++
	i.open = false
	till := time.Now().Add(offFor)
	c.offTill[i.id] = till
	if _, ok := c.offSince[i.id]; !ok {
		c.offSince[i.id] = time.Now()
		c.later(silentAfter+time.Second, func() {})
	}
	c.wakeAt(till)
	if c.is(neverGivesAgain) {
		c.row = slices.DeleteFunc(c.row, func(x *item) bool { return x == i })
		return
	}
	if i.conn == c.conn && !c.fresh || c.is(givesAgainFromMemory) {
		return
	}
	c.dropWaiting()
	if c.is(asksFromItsOldNumber) {
		c.more = true
		return
	}
	c.reset()
	if c.firstPage {
		c.offWait = till
	}
}

func (c *sample) refuses(id string, why native.SessionRefuseReason, seq uint64) {
	if !c.is(refusesTheOldNumber) {
		for _, n := range c.reading {
			if n.id == id {
				seq = n.seq
			}
		}
	}
	c.refusals[id] = &refusing{reason: why, seq: seq}
}

func (c *sample) sendRefusals() {
	if !c.firstPage && !c.is(refusesAtOnce) {
		return
	}
	for _, id := range slices.Sorted(maps.Keys(c.refusals)) {
		r := c.refusals[id]
		if r.over || r.seq == 0 || !r.may() {
			continue
		}
		request := native.SessionRefuseRequest{RequestID: c.nextID(), MailboxID: c.mailbox, Session: c.env.Session, Seq: r.seq, Reason: r.reason}
		if c.bend.refuse != nil {
			c.bend.refuse(c, &request)
		}
		body, err := native.EncodeSessionRefuseRequest(request)
		c.send(&r.asking, native.SessionCallVerbRefuse, body, err, func(raw []byte) (bool, time.Duration, bool) {
			a, err := native.DecodeSessionRefuseAnswer(raw)
			if done, retry, unfit := c.refused(a.Refusal, err); !done {
				return false, retry, unfit
			}
			if a.Refusal == nil && a.Result.Status == native.SessionRefuseStatusNotHere && c.is(waitsForRefused) {
				return false, 0, false
			}
			if a.Refusal == nil {
				r.over = true
				if c.is(namesTheRefused) {
					c.handled = &native.SessionHandled{LogID: c.first.LogID, LogSeq: r.seq + 1_000_000, MessageID: id}
				}
				c.finish(id)
			}
			return true, 0, false
		})
	}
}

func (c *sample) refused(r *native.SessionCallRefusal, err error) (done bool, retry time.Duration, unfit bool) {
	switch {
	case err != nil:
		return false, 0, false
	case r == nil:
		return true, 0, false
	case r.Code == native.SessionCallRefusalUnavailable:
		return false, time.Duration(r.RetryAfterMs) * time.Millisecond, false
	case r.Code == native.SessionCallRefusalOtherMailbox:
		c.otherMailbox(r.MailboxID)
		return true, 0, false
	case r.Code == native.SessionCallRefusalNoList, r.Code == native.SessionCallRefusalListTooLarge:
		return true, 0, false
	}
	return false, 0, true
}

func (c *sample) otherMailbox(id string) {
	c.boxAt = time.Now()
	if id == c.mailbox {
		return
	}
	c.openReach = 0
	for _, i := range c.row {
		if i.open && i.box == id && !c.is(forgetsWhatIsOpenInAMailbox) {
			c.openReach = max(c.openReach, i.at.seq)
		}
	}
	if c.mailbox == "" && c.given == 0 && len(c.reading) == 0 {
		c.mailbox = id
		return
	}
	c.sent = 0
	c.mailbox, c.floor, c.reach, c.through, c.confirmed, c.known, c.reading, c.given = id, numbered{}, 0, numbered{}, 0, false, nil, 0
	c.number = 0
	c.dropWaiting()
	c.reset()
	c.reach = 0
	if c.is(forgetsOpenCalls) {
		c.row = nil
	}
	for _, r := range c.refusals {
		if !r.over {
			r.seq = 0
			r.renew()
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

func (c *sample) sendRead() {
	if c.is(readsBeforeTheSignIn) && c.owesStart && c.mail.may() && c.mail.number <= 1 {
		body, err := native.EncodeSessionMailRequest(native.SessionMailRequest{RequestID: c.nextID()})
		c.send(&c.mail, native.SessionCallVerbMail, body, err, func([]byte) (bool, time.Duration, bool) { return true, 0, false })
		return
	}
	if (c.stopping || c.asked.Load()) && c.firstPage && !c.is(readsAfterStop) || c.owesStart || c.owesRights || c.noList || c.otherLog != "" || c.adding || !c.mail.may() {
		return
	}
	if c.is(readsAhead) && c.waits() || c.is(readsAfterStop) && c.stopping {
		c.gapsAsked, c.asksAt = true, time.Now()
	}
	if c.firstPage && (c.waits() && !c.is(readsAhead) || c.openCount() >= mostOpen && !c.fresh && !c.is(readsWithAFullRow) && !c.is(readsAhead)) {
		return
	}
	if time.Now().Before(c.pageWait) && !c.is(readsBeforeTheWait) || time.Now().Before(c.offWait) {
		return
	}
	if !c.fresh && !c.more && c.reach <= c.number && !c.gapsAsked {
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
	if c.bend.mail != nil {
		c.bend.mail(c, &request)
	}
	c.reads[c.readsFor()]++
	body, err := native.EncodeSessionMailRequest(request)
	sent := time.Now()
	c.send(&c.mail, native.SessionCallVerbMail, body, err, func(raw []byte) (bool, time.Duration, bool) {
		a, err := native.DecodeSessionMailAnswer(raw)
		if err == nil && a.Refusal != nil && a.Refusal.Code == native.SessionCallRefusalNoList {
			c.reconciles = true
			if !c.is(asksForTheListAtOnce) {
				till := c.list.notYet
				c.list.tries = c.mail.tries
				c.list.failed(c.rand)
				if till.After(time.Now()) && !c.is(forgetsTheTimeOfTheList) {
					c.list.notYet, c.list.named = till, true
				}
				c.wakeAt(c.list.notYet)
			}
			return false, 0, false
		}
		if done, retry, unfit := c.refused(a.Refusal, err); !done || a.Refusal != nil {
			return done, retry, unfit
		}
		p := a.Result
		if c.is(refusesTheWholePage) && slices.ContainsFunc(p.Copies, func(m native.SessionMailCopy) bool {
			return m.Kind != native.SessionMailCopyKindMessage || !json.Valid([]byte(m.Body))
		}) {
			return false, 0, false
		}
		own, named := p.Through[c.env.Session]
		if !named && !p.More && p.RetryAfterMs == 0 || p.More && len(request.After) > 0 && own.Seq <= request.After[c.env.Session] {
			return false, 0, false
		}
		c.takePage(p, own, len(request.After) == 0, sent)
		return true, 0, false
	})
}

func (c *sample) refusing(id string) bool {
	r := c.refusals[id]
	return r != nil && !r.over && !c.is(passesOpenRefusals)
}

func (c *sample) takePage(p *native.SessionMailPage, own native.SessionPlace, whole bool, sent time.Time) {
	if c.recovers || c.owesStart && c.is(dropsPagesForASignIn) || sent.Before(c.signedAt) || sent.Before(c.freshAt) {
		return
	}
	if p.MailboxID != c.mailbox {
		older := sent.Before(c.boxAt)
		c.otherMailbox(p.MailboxID)
		if older {
			c.mailbox = ""
			return
		}
	}
	c.firstPage, c.log = true, p.LogID
	if !p.More && p.RetryAfterMs == 0 && !c.is(countsWhatIsGone) {
		maps.DeleteFunc(c.offSince, func(id string, _ time.Time) bool {
			return whole && !slices.ContainsFunc(p.Copies, func(m native.SessionMailCopy) bool { return m.MessageID == id })
		})
	}
	if !sent.Before(c.asksAt) {
		c.gapsAsked = false
	}
	before := c.number
	if whole {
		c.reading = slices.DeleteFunc(c.reading, func(n numbered) bool { return n.done || !c.isOpen(n.id) && !c.refusing(n.id) })
		c.fresh, before = false, 0
	}
	slept := c.marked || c.noList
	for _, g := range p.Gaps {
		if _, held := c.gaps[g.SessionMailGap]; held || sent.Before(c.gapsOver[g.SessionMailGap]) {
			continue
		}
		c.gaps[g.SessionMailGap] = gapGiven
		id := fmt.Sprint(g.SessionMailGap)
		if c.is(keepsTheOpenStart) {
			g.OpenStart = false
		}
		c.row = append(c.row, &item{give: runs.Item{Gap: &runs.Gap{SessionMailPageGap: g, FollowsSlept: slept && g.Kind == native.SessionMailGapKindLost}}, id: id, conn: c.conn})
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
	if c.liveBox == c.mailbox {
		c.reach, c.liveBox = max(c.reach, c.liveSeq), ""
	}
	c.more, c.pageWait = p.More || p.RetryAfterMs > 0, time.Time{}
	if p.RetryAfterMs > 0 {
		c.pageWait = time.Now().Add(wait(c.rand, time.Duration(p.RetryAfterMs)*time.Millisecond))
		c.wakeAt(c.pageWait)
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

func (c *sample) takeCopy(m native.SessionMailCopy, live bool) {
	at := numbered{seq: m.Seq, logSeq: m.LogSeq, logID: m.LogID, id: m.MessageID, done: c.done[m.MessageID]}
	c.reading = slices.DeleteFunc(c.reading, func(n numbered) bool { return n.seq == m.Seq })
	c.reading = append(c.reading, at)
	slices.SortFunc(c.reading, func(a, b numbered) int { return cmp.Compare(a.seq, b.seq) })
	r := c.refusals[m.MessageID]
	switch {
	case r != nil && (!r.over || r.seq != m.Seq):
		if r.seq != m.Seq {
			r.over, r.seq = false, m.Seq
			c.reading[slices.IndexFunc(c.reading, func(n numbered) bool { return n.seq == m.Seq })].done = false
			delete(c.done, m.MessageID)
		}
		return
	case !at.done && c.is(givesItAgainUnderTwoNumbers) && c.numbersOf(m.MessageID) > 1:
	case at.done, c.isOpen(m.MessageID), slices.ContainsFunc(c.row, func(i *item) bool { return i.id == m.MessageID }):
		return
	}
	i := c.itemOf(m, at)
	i.box = c.mailbox
	if i.refuses != nil {
		c.refuses(i.id, *i.refuses, i.at.seq)
		return
	}
	c.row = append(c.row, i)
	if live {
		c.status.Mail.CameLive++
	} else {
		c.status.Mail.CameByPage++
	}
}

func (c *sample) itemOf(m native.SessionMailCopy, at numbered) *item {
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
	if !takesMode(envelope.Payload, c.env.Presence.Capabilities) {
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
			if n, ok := native.ParseSequence(seq[0]); ok && n > c.number {
				c.reach = max(c.reach, n)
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
		return
	}
	if m.MailboxID != c.mailbox {
		c.otherMailbox("")
		c.liveBox, c.liveSeq = m.MailboxID, m.Seq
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
		if m.Seq > c.number {
			c.reach = max(c.reach, m.Seq)
		} else if c.is(readsForADouble) {
			c.gapsAsked, c.asksAt = true, time.Now()
			c.act()
		}
		return
	}
	c.number, c.through = m.Seq, numbered{seq: m.Seq, logSeq: m.LogSeq, logID: m.LogID}
	c.takeCopy(m.SessionMailCopy, true)
}

func ownMailbox(subject []string, session string) bool {
	prefix := native.SessionMailboxPrefix + session + "."
	return len(subject) == 1 && len(subject[0]) > len(prefix) && subject[0][:len(prefix)] == prefix
}

func newerFormat(body string) (float64, bool) {
	var form struct {
		Format float64 `json:"format"`
	}
	if json.Unmarshal([]byte(body), &form) != nil || form.Format <= 1 {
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
	last := c.floor
	for _, n := range c.reading {
		if !n.done && c.is(namesNothingBeforeAHiddenCopy) && n.seq <= c.sent {
			return numbered{}, false
		}
		if !n.done && !c.is(namesTheHighestHandled) {
			c.floor = last
			return last, last.seq > 0
		}
		if n.seq > last.seq {
			last = n
		}
	}
	if c.through.seq > last.seq {
		last = c.through
	}
	c.floor = last
	return last, last.seq > 0
}

func (c *sample) gapsOverSome() bool {
	return slices.ContainsFunc(slices.Collect(maps.Keys(c.gaps)), func(g native.SessionMailGap) bool { return c.gaps[g] == gapSaved })
}

func (c *sample) sendReceipt() {
	if !c.firstPage && !c.is(receiptAtOnce) || c.mailbox == "" {
		return
	}
	place, ok := c.place()
	if ok && c.receipt.repair && place.seq > c.sent && !c.is(waitsInTheRepair) {
		c.receipt.notYet = time.Time{}
	}
	if !c.receipt.may() {
		return
	}
	var gaps []native.SessionMailGap
	for gap, state := range c.gaps {
		if state == gapSaved {
			gaps = append(gaps, gap)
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
	if c.is(omitsThePlace) && len(gaps) > 0 {
		clear(request.Places)
	}
	if c.bend.receipt != nil {
		c.bend.receipt(c, &request)
	}
	body, err := native.EncodeSessionReceiptRequest(request)
	mailbox := c.mailbox
	c.sent = max(c.sent, place.seq)
	c.send(&c.receipt, native.SessionCallVerbReceipt, body, err, func(raw []byte) (bool, time.Duration, bool) {
		a, err := native.DecodeSessionReceiptAnswer(raw)
		if done, retry, unfit := c.refused(a.Refusal, err); !done || a.Refusal != nil {
			return done, retry, unfit
		}
		c.receiptAt = time.Now()
		for _, gap := range gaps {
			delete(c.gaps, gap)
			c.gapsOver[gap] = time.Now()
		}
		c.told = handled
		if a.Result.MailboxID != mailbox || mailbox != c.mailbox {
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
		}
		if ok && c.confirmed < place.seq {
			c.later(0, func() { c.receipt.repair = true })
			c.receipt.since = time.Time{}
			return false, 0, false
		}
		return true, 0, false
	})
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
	for _, a := range []*asking{&c.list, &c.mail, &c.receipt} {
		a.unfit = false
	}
	for _, r := range c.refusals {
		r.unfit = false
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
		c.otherMailbox(m.MailboxID)
	}
	if newest := m.Newest[c.env.Session]; m.MailboxID == c.mailbox && newest > c.number {
		c.reach = max(c.reach, newest)
	}
	if _, held := c.anyGap(); m.Gaps && !held && !sent.Before(c.receiptAt) && !c.is(readsForNumbersAlone) || c.is(readsAtEachHeartbeat) {
		c.gapsAsked, c.asksAt = true, time.Now()
	}
	if m.ReplacesWanted {
		c.owesStart = true
	}
	if sent.Before(c.listAt) && !c.is(takesALateHeartbeat) || c.noList {
		return
	}
	if c.first != nil && c.base != nil && c.base.LogID != m.LogID && !c.owesStart {
		c.hearsLog(m.LogID)
	}
	if own := c.base; own != nil && own.LogID == m.LogID {
		if m.ListSeq == nil || *m.ListSeq != own.ListSeq {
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
	c.forgetsWords(m.TakenOff, nil, sent, nil)
	seq := uint64(0)
	if m.ListSeq != nil {
		seq = *m.ListSeq
	}
	c.hearOff(off, m.LogID, seq)
}

func (c *sample) anyGap() (native.SessionMailGap, bool) {
	for gap := range c.gaps {
		return gap, true
	}
	return native.SessionMailGap{}, false
}

func (c *sample) confirms(m native.HeartbeatMail, sent time.Time) {
	if !m.ListRead || m.Gaps || len(c.saves) > 0 {
		return
	}
	c.status.ListConfirmedAt, c.confirmedAt = sent, sent
	if newest := m.Newest[c.env.Session]; newest <= c.given || !c.fresh && !c.waits() && newest <= c.number {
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

func (c *sample) forgetsWords(off map[string][]string, l *native.SessionList, sent time.Time, added []string) {
	for topic, r := range c.heardOff {
		own := slices.Contains(added, topic) && !c.is(leavesItsOwnTopicOut)
		newer := l != nil && slices.Contains(l.Topics, topic) && (own || l.LogID == r.log && l.ListSeq > r.seq)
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
	at      time.Time
	request native.SessionListRequest
	ids     map[string][]string
	alone   bool
}

func (c *sample) nextList() (try, bool) {
	t := try{at: time.Now(), ids: map[string][]string{}, request: native.SessionListRequest{RequestID: c.nextID(), Base: c.base, Start: c.owesStart, NewSession: c.newSession, Add: []string{}, Remove: []string{}, Saved: []string{}}}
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
			case c.base == nil || !c.is(followsAgainWhatTheWholeListHad):
				t.ids[topic] = c.followsOf(topic)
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
				ready = ready || change.ID != "" && (change.Ends || !c.awaitsNotice(topic)) && !time.Now().Before(c.laterTill[topic])
			}
			return t, !c.is(neverRestates) && (ready || c.is(changesUnderOtherRights))
		}
		c.addWishes(&t)
		r.Saved = slices.Sorted(maps.Keys(c.words))
		if len(r.Add)+len(r.Remove)+len(r.Saved) == 0 && !c.reconciles {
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
			if change.Ends != ends || time.Now().Before(c.laterTill[topic]) || !ends && c.awaitsNotice(topic) {
				continue
			}
			if c.alone && len(t.ids) > 0 && (!ends || len(t.request.Remove) == 0) {
				continue
			}
			if ends {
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
	if c.unsaved[topic] > 0 && c.is(letsAnAnsweredChangeExplain) {
		return true
	}
	r := c.heardOff[topic]
	ends := r != nil && r.savedAt.IsZero() && !c.is(letsADyingFollowExplain)
	return slices.ContainsFunc(c.changes, func(x runs.Change) bool { return x.Topic == topic && (!ends || x.Ends || !x.WasFollowed) })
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
	if !c.list.may() || c.forGood && !c.is(listsAfterTheEnd) {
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
	for _, topic := range t.request.Add {
		c.askedIn[topic] = c.listCall + 1
	}
	c.startSeq++
	id, call := c.startSeq, c.listCall
	if t.request.Start {
		c.startTries[id] = true
	}
	body, err := native.EncodeSessionListRequest(t.request)
	c.send(&c.list, native.SessionCallVerbList, body, err, func(raw []byte) (bool, time.Duration, bool) {
		a, err := native.DecodeSessionListAnswer(raw)
		delete(c.startTries, id)
		if done, retry, unfit := c.refused(a.Refusal, err); !done {
			if c.is(endsAtTryAgain) {
				clear(c.startTries)
			}
			return done, retry, unfit
		}
		if call != c.listCall {
			return true, 0, false
		}
		defer c.openListEnds()
		clear(c.startTries)
		c.listCall++
		c.listAt = time.Now()
		switch {
		case a.Refusal != nil && t.alone:
			c.answer(t.ids, runs.News{Refused: []runs.TopicWord{{Topic: t.request.Add[0], Reason: a.Refusal.Code}}})
		case a.Refusal != nil:
			c.alone = true
		case a.Result.Status == native.SessionListStatusNoList:
			if !c.is(ignoresWhatNoListLacks) {
				c.hearsLosses(a.Result.Lacks)
			}
			if c.otherLog != "" && c.is(forgetsTheListItAskedOn) {
				c.base = nil
			}
			c.hearsNoList()
		case a.Result.Status == native.SessionListStatusStored:
			c.takeStored(t, a.Result)
		case a.Result.Status == native.SessionListStatusChanged:
			if c.takeChanged(t, a.Result) {
				return false, 0, false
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
	if c.remembered {
		gone = slices.DeleteFunc(slices.Clone(c.topics), func(topic string) bool { return slices.Contains(l.Topics, topic) })
		come = slices.DeleteFunc(slices.Clone(l.Topics), func(topic string) bool { return slices.Contains(c.topics, topic) })
	}
	at := l.SessionListBase
	c.startLog = cmp.Or(c.startLog, at.LogID)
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

func (c *sample) elsewhere(topics []string, explained func(topic string) bool) []runs.TopicWord {
	var out []runs.TopicWord
	for _, topic := range topics {
		if !explained(topic) && !c.counts(topic) {
			out = append(out, runs.TopicWord{Topic: topic, Reason: "changed_elsewhere"})
		}
	}
	return out
}

func (c *sample) takeStored(t try, result *native.SessionListResult) {
	l := result.List
	had := slices.Clone(c.topics)
	c.takeOffWords(l, t.at, t.request.Add)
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
		c.wakeAt(till)
		for _, topic := range result.Later.Topics {
			c.laterTill[topic] = till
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
	news.TakenOff = c.elsewhere(gone, explained)
	news.TakenOn = c.elsewhere(come, carried)
	if c.first == nil || c.owesRights || c.first.LogID != l.LogID {
		c.first = c.base
	}
	if t.request.Whole {
		c.noList, c.wholeReady = false, false
	}
	if c.is(asksForTheNumberAfterTheSignIn) && t.request.Start && c.askedBoth {
		c.reconciles, c.askedBoth = true, false
	}
	if t.request.Start || t.request.Whole || c.is(takesAnyStoredForTheSignIn) {
		c.owesStart = false
		if c.recovers {
			c.recovers, c.signedAt = false, time.Now()
			c.gapsAsked, c.asksAt = true, time.Now()
		}
	}
	if c.listRights != c.rights && !t.request.Start && len(t.ids) == 0 {
		c.restated[c.listRights] = time.Now()
	}
	c.listRights = c.rights
	c.closeLosses(&news)
	c.owesRights, c.newSession = false, false
	if len(t.ids) > 0 {
		c.alone = c.alone && t.alone
	}
	c.answer(t.ids, news)
}

func (c *sample) closeLosses(news *runs.News) {
	for project, since := range c.lost {
		named := c.o.Authority(c.rights).Projects()
		if (project == "" || len(named) == 0 && !c.is(keepsALossItsRightsDoNotName) || slices.Contains(named, project)) && !c.is(silentAboutMissing) {
			news.Missing = append(news.Missing, runs.Missing{Project: project, Since: since, Until: time.Now()})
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
	c.listRights = ""
	for _, rights := range []string{"full", "narrow", c.rights} {
		if c.o.ContextID(rights) == context {
			c.listRights = rights
		}
	}
	if c.listRights == c.rights {
		return false
	}
	if c.is(losesTheStart) {
		c.owesStart = false
	}
	c.restateAt = time.Now()
	if last, ok := c.restated[c.listRights]; ok {
		c.restateAt = last.Add(10 * time.Minute)
	}
	c.wakeAt(c.restateAt)
	return before == c.listRights && !t.request.Start && len(t.ids) == 0
}

func (c *sample) takeOffWords(l *native.SessionList, sent time.Time, added []string) {
	c.forgetsWords(l.TakenOff, l, sent, added)
	c.hearOff(l.TakenOff, l.LogID, l.ListSeq)
}

func (c *sample) takeChanged(t try, result *native.SessionListResult) (retries bool) {
	l, base := result.List, t.request.Base
	c.listID = l.ListID
	c.takeOffWords(l, t.at, nil)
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
		c.owesStart = false
	}
	addsBack := !c.is(neverAddsBack) && lower || !c.is(neverAddsBack) && (t.request.Whole || t.request.Start && c.marked) && (base == nil || otherLog)
	if t.request.Whole {
		c.noList, c.wholeReady = false, false
	}
	if !addsBack {
		gone, come := c.adopt(l)
		news := runs.News{List: saved(l), TakenOff: c.elsewhere(gone, func(topic string) bool { return c.heardOff[topic] != nil }), TakenOn: c.elsewhere(come, func(string) bool { return false })}
		c.recordLosses(&news)
		if !c.is(keepsAListToItself) {
			c.queue(news, nil)
		}
		return retries
	}
	then := func([]string, bool) {
		c.adding = false
		had := c.topics
		remembered := c.remembered
		gone, come := c.adopt(l)
		news := runs.News{List: saved(l), TakenOff: c.elsewhere(gone, func(topic string) bool { return c.heardOff[topic] != nil }), TakenOn: c.elsewhere(come, func(string) bool { return false })}
		c.recordLosses(&news)
		seen := map[string]bool{}
		for _, change := range c.changes {
			if !change.Ends && !seen[change.Topic] && !slices.Contains(l.Topics, change.Topic) && (c.heardOff[change.Topic] == nil || c.is(addsBackARemoval)) && (change.WasFollowed || remembered && slices.Contains(had, change.Topic)) {
				seen[change.Topic] = true
				news.TakenOn = append(news.TakenOn, runs.TopicWord{Topic: change.Topic, Reason: "changed_elsewhere"})
			}
		}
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
	c.askHost(then)
	return retries
}

func (c *sample) recordLosses(news *runs.News) {
	if c.listRights == c.rights {
		c.closeLosses(news)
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
	time.AfterFunc(0, func() { c.ends(within, true) })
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
	c.endListOnce()
	c.act()
}

const endBound = 20 * time.Second

func (c *sample) endListOnce() {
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

func (c *sample) endPause() time.Duration {
	if c.endAgain == 0 {
		c.endAgain = min(time.Second, max(250*time.Millisecond, time.Until(c.endBy)/4))
	}
	return c.endAgain
}

func (c *sample) endList() {
	pause := c.endPause()
	if c.endAnswered || c.dead || c.forGood && time.Until(c.endBy) <= 0 {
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
	owed := c.forGood && !c.listEnded || c.openCount() > 0 || c.handled != c.told || c.gapsOverSome() || c.receipt.open || ok && (!c.known || place.seq > c.confirmed)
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
	if owed && left > min(endBound/2, time.Second) && (!c.forGood || !c.listEnded) && !c.is(endsAtOnce) && !c.is(goesOnAfterTheGoodbye) || c.is(waitsForTheWholeBound) && left > time.Second {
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
	if c.saidGoodbye && !c.is(repeatsTheGoodbye) || c.dead || time.Now().After(c.endBy) {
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
			c.saidGoodbye = true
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

const silentAfter = 2 * time.Minute

func (c *sample) tellStandstill() {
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
	for _, r := range c.refusals {
		first(r.since)
	}
	for _, at := range c.offSince {
		first(at)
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
			c.later(silentAfter+time.Second, func() {})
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
