package nativeclient

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/runclock"
	"github.com/sjawhar/envoy/internal/sessionmailruns"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// thinClient plays the shared runs straight on the core. It carries out what the core says is due and does what the
// session does beside it: heartbeats, the end, and the words of a standstill. All of it happens in the goroutine of the
// run: what comes in is posted, and pump works until nothing is left.
type thinClient struct {
	out    *sessionmailruns.Outside
	env    sessionmailruns.Env
	times  Times
	core   *mailCore
	judges func(native.SessionMailCopy) *mailFault

	// netLast says that what goes to the service in this moment goes after what goes to the host.
	posted   []func()
	toHost   []thinHostCall
	toNet    []func()
	netLast  bool
	hostBusy bool
	pumping  bool
	over     bool
	wakesAt  time.Time

	rights     string
	change     int
	conn, link int
	signed     int

	ids             map[uint64]string
	taken, putOffs  uint64
	askAgain        time.Time
	dropped         uint64
	record          thinRecord
	list            *sessionmailruns.List
	silent, delayed map[string]time.Time
	opened          map[string]time.Time
	unfit, topics   map[string]bool
	still           bool
	stillAt         time.Time
	answeredMovedAt time.Time

	beat        int
	beatTries   int
	beatOpen    bool
	regular     time.Time
	beatRefused string
	shown       bool

	stopping, mailEnds, forGood bool
	leaving, saidEnd, heardEnd  bool
	bounded                     bool
	readyBy, endsBy             time.Time
	pause                       time.Duration
	saysAt                      time.Time
	// saidAt and saidOn are the time and the connection of the last goodbye.
	saidAt                       time.Time
	saidOn                       int
	farewell                     int
	saysAgain, waitsForTheAnswer bool
}

type thinHostCall struct {
	do     func()
	give   *boxGive
	change int
}

// thinRecord stands in the runs' project record, as for the client on the whole session: the runs' host has no field for
// the topics of a list that were taken off.
type thinRecord struct {
	Projects string
	TakenOff map[string]string
}

var (
	thinRandom   = rand.New(rand.NewPCG(1, 1))
	thinRequests uint64
	// thinCoreAlone lets calls go after the end of the presence, which the session otherwise holds back for the core.
	thinCoreAlone = os.Getenv("CORE_ALONE") != ""
	// thinPlant names a fault that this client has of its own, to see that the judge still finds it: rights for one that
	// never sees other rights, at_host for one that counts what only waits, still for one that speaks of a standstill after
	// a minute, and gap for one whose receipts name no gap.
	thinPlant = os.Getenv("PLANT")
	// thinLate lets one call in four that hands an item to the host still run when the host says its word.
	thinLate = os.Getenv("LATE") != ""
	// thinUnsafe counts how often the core itself said that its own check before a receipt failed.
	thinUnsafe   int
	thinContexts = map[string]string{}
	thinProjects = map[string][]string{}
)

func thinRequestID() string {
	thinRequests++
	return fmt.Sprintf("%032x", thinRequests)
}

func thinSpread(d time.Duration) time.Duration {
	if thinFixed {
		return d + d/8
	}
	return d + time.Duration(thinRandom.Int64N(int64(d)/4+1))
}

func (c *thinClient) quickWait(tries int) time.Duration {
	most := doubled(c.times.Redial, tries, c.times.HeartbeatMost)
	if thinFixed {
		return min(most, time.Second+most/2)
	}
	return min(most, time.Second+time.Duration(thinRandom.Int64N(int64(most))))
}

func startThinClient(out *sessionmailruns.Outside, env sessionmailruns.Env) sessionmailruns.Client {
	times := DefaultTimes()
	if thinPlant == "still" {
		times.Still = time.Minute
	}
	c := &thinClient{
		out: out, env: env, times: times, judges: mailJudge(env.Session, env.Presence.Capabilities), rights: env.Rights,
		ids: map[uint64]string{}, silent: map[string]time.Time{}, delayed: map[string]time.Time{}, opened: map[string]time.Time{},
		unfit: map[string]bool{}, topics: map[string]bool{},
	}
	if saved := env.Saved.ProjectRecord; saved != "" {
		if err := json.Unmarshal([]byte(saved), &c.record); err != nil {
			panic(err)
		}
	}
	list, most := env.Saved.List, min(c.times.RepeatMost, 30*time.Second)
	follows := thinFollows(env.Session, followLimits{
		putOff: c.times.PutOff, repeat: c.times.Repeat, repeatMost: most, stalled: c.times.Still, spread: thinSpread,
	}, env.Saved, c.record.TakenOff, c.numbered(env.Saved.Changes, 0, runclock.Now()))
	box := newInbox(env.Session, boxLimits{open: mostOpen, putOff: c.times.PutOff, repeat: c.times.Repeat, repeatMost: most, spread: thinSpread, judge: c.judges})
	c.list, c.core = list, newMailCore(follows, box, newCoverage(env.Saved.ListConfirmedAt, c.record.Projects))
	c.pump()
	return c
}

func thinSaved(list *sessionmailruns.List, takenOff map[string]string, path string) followed {
	saved := followed{path: path}
	if list != nil {
		saved.topics, saved.leaves, saved.takenOff = slices.Clone(list.Topics), maps.Clone(list.LeavesOut), maps.Clone(takenOff)
		if list.At.Write != "" {
			at := list.At
			saved.at = &at
		}
	}
	return saved
}

func (c *thinClient) context() string {
	id := thinContexts[c.rights]
	if id == "" {
		id = c.out.ContextID(c.rights)
		thinContexts[c.rights], thinProjects[c.rights] = id, c.out.Authority(c.rights).Projects()
	}
	return id
}

func (c *thinClient) post(do func()) { c.posted = append(c.posted, do) }

func (c *thinClient) tell(told sessionmailruns.Told) {
	c.toHost = append(c.toHost, thinHostCall{do: func() { c.out.Tell(told) }})
}

func (c *thinClient) pump() {
	if c.pumping || c.over {
		return
	}
	c.pumping = true
	c.netLast = !thinFixed && thinRandom.IntN(2) == 0
	for c.step(); !c.over && (len(c.posted)+len(c.toNet) > 0 || len(c.toHost) > 0 && !c.hostBusy); {
		if c.goesRound("turns the client's loop", roundTurnsInAMoment, roundTurnsInAMinute) {
			break
		}
		if len(c.posted) > 0 {
			all := c.posted
			c.posted = nil
			for _, do := range all {
				do()
			}
			c.step()
			continue
		}
		if len(c.toHost) == 0 || c.hostBusy {
			send := c.toNet[0]
			c.toNet = c.toNet[1:]
			send()
			continue
		}
		call := c.toHost[0]
		c.toHost = c.toHost[1:]
		if g := call.give; g != nil && (c.stopping || call.change != c.change) {
			c.post(func() { c.core.box.gave(g.key, g.given, true, runclock.Now()) })
			continue
		}
		if c.goesRound("hands the host something", roundCallsInAMoment, roundCallsInAMinute) {
			break
		}
		call.do()
	}
	c.pumping = false
}

func (c *thinClient) step() {
	now := runclock.Now()
	if !c.askAgain.IsZero() && !now.Before(c.askAgain) {
		c.askAgain = time.Time{}
		if c.core.list.asksHost {
			c.asksHost()
		}
	}
	for !c.over && c.carriesOut(c.core.next(now), now) && !c.goesRound("asks the core what is due", roundTurnsInAMoment, roundTurnsInAMinute) {
	}
	c.watch(now)
	c.leaves(now)
	next := time.Time{}
	for _, at := range []time.Time{c.core.wake(now), c.askAgain, c.stillAt, c.leavesAt()} {
		if at.After(now) && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	if next.IsZero() || next.Equal(c.wakesAt) {
		return
	}
	c.wakesAt = next
	runclock.AfterFunc(next.Sub(now), func() {
		if c.wakesAt.Equal(next) && !c.goesRound("wakes", roundCallsInAMoment, roundTurnsInAMinute) {
			c.wakesAt = time.Time{}
			c.pump()
		}
	})
}

func (c *thinClient) carriesOut(due mailDue, now time.Time) (some bool) {
	if h := due.lastHandled; h != nil {
		some = true
		c.tell(sessionmailruns.Told{Kind: sessionmailruns.ToldLastHandled, MessageID: h.MessageID})
	}
	if due.save != nil {
		some = true
		c.saves(due.save)
	}
	if due.list.asksHost {
		some = true
		c.askAgain = time.Time{}
		c.asksHost()
	}
	if due.list.token {
		some = true
		c.toHost = append(c.toHost, thinHostCall{do: func() { c.Rights(c.rights) }})
	}
	if due.list.refused != "" {
		some = true
		c.isUnfit(native.SessionCallVerbList)
	}
	if len(due.list.waits) > 0 {
		some = true
		c.topicsWait(due.list.waits)
	}
	if due.list.list != nil {
		some = true
		c.states(*due.list.list)
	}
	if due.box.mail != nil {
		some = true
		c.reads(*due.box.mail)
	}
	if due.box.unsafe {
		some = true
		thinUnsafe++
	}
	if due.box.receipt != nil {
		some = true
		c.confirms(*due.box.receipt)
	}
	for _, r := range due.box.refusals {
		some = true
		c.refuses(r)
	}
	for _, g := range due.box.gives {
		some = true
		c.gives(g, now)
	}
	return some
}

// calls sends one call on the connection that the core knows, and hands its first answer to take, or nil where nothing
// can be read in it. What comes after that connection has gone counts for nothing.
func (c *thinClient) calls(verb string, isEnd bool, body []byte, err error, take func(raw []byte)) {
	if err != nil || c.link == 0 || c.link != c.conn || c.saidEnd && !isEnd && !thinCoreAlone {
		c.post(func() { take(nil) })
		return
	}
	link, heard := c.link, false
	if c.goesRound("calls "+verb, roundCallsInAMoment, roundCallsInAMinute) {
		return
	}
	send := func() {
		if c.link != link || c.conn != link {
			c.post(func() { take(nil) })
			return
		}
		c.out.Call(link, verb, c.context(), body, func(raw []byte) {
			if heard || c.link != link || c.conn != link {
				return
			}
			heard = true
			c.post(func() { take(raw) })
			c.pump()
		})
	}
	if c.netLast {
		c.toNet = append(c.toNet, send)
		return
	}
	send()
}

func thinAnswer[T any](raw []byte, id string, decode func([]byte) (native.SessionCallAnswer[T], error)) *native.SessionCallAnswer[T] {
	if raw == nil {
		return nil
	}
	a, err := decode(raw)
	if err != nil || a.RequestID != id {
		return nil
	}
	a.RequestID = ""
	return &a
}

func (c *thinClient) states(r native.SessionListRequest) {
	number := c.core.list.calls
	if r.Start {
		presence := c.env.Presence
		r.Presence = &presence
	}
	r.RequestID = thinRequestID()
	body, err := native.EncodeSessionListRequest(r)
	c.calls(native.SessionCallVerbList, r.End != "", body, err, func(raw []byte) {
		if !slices.ContainsFunc(c.core.list.tries, func(s followSent) bool { return s.number == number }) {
			return
		}
		a := thinAnswer(raw, r.RequestID, native.DecodeSessionListAnswer)
		c.core.listed(number, a, runclock.Now())
		if a != nil && a.Result != nil {
			delete(c.unfit, native.SessionCallVerbList)
		}
	})
}

func (c *thinClient) reads(r native.SessionMailRequest) {
	number := c.core.box.read.number
	r.RequestID = thinRequestID()
	body, err := native.EncodeSessionMailRequest(r)
	c.calls(native.SessionCallVerbMail, false, body, err, func(raw []byte) {
		b, a := c.core.box, thinAnswer(raw, r.RequestID, native.DecodeSessionMailAnswer)
		if a == nil || b.read.number != number {
			return
		}
		before := b.number
		if c.core.paged(number, a, runclock.Now()) != nil {
			return
		}
		c.hears(native.SessionCallVerbMail, a.Refusal, b.read.beat)
		if b.reading == readingStands && a.Refusal == nil && (b.number != before || !b.rests()) {
			delete(c.silent, native.SessionCallVerbMail)
		}
	})
}

func (c *thinClient) confirms(r native.SessionReceiptRequest) {
	number := c.core.box.receipt.number
	if thinPlant == "gap" {
		r.Gaps = nil
	}
	r.RequestID = thinRequestID()
	body, err := native.EncodeSessionReceiptRequest(r)
	c.calls(native.SessionCallVerbReceipt, false, body, err, func(raw []byte) {
		b, a := c.core.box, thinAnswer(raw, r.RequestID, native.DecodeSessionReceiptAnswer)
		if a == nil || b.receipt.number != number {
			return
		}
		before := b.stands
		b.receipted(number, a, runclock.Now())
		if b.stands != before {
			c.answeredMovedAt = runclock.Now()
		}
		c.hears(native.SessionCallVerbReceipt, a.Refusal, b.receipt.beat)
		if a.Refusal == nil || a.Refusal.Code == native.SessionCallRefusalOtherMailbox {
			delete(c.silent, native.SessionCallVerbReceipt)
		}
	})
}

func (c *thinClient) refuses(r native.SessionRefuseRequest) {
	b := c.core.box
	var message string
	var number uint64
	for id, refusal := range b.refusals {
		if callID(refusal.number) == r.RequestID {
			message, number = id, refusal.number
		}
	}
	r.RequestID = thinRequestID()
	body, err := native.EncodeSessionRefuseRequest(r)
	c.calls(native.SessionCallVerbRefuse, false, body, err, func(raw []byte) {
		refusal, a := b.refusals[message], thinAnswer(raw, r.RequestID, native.DecodeSessionRefuseAnswer)
		if a == nil || refusal == nil || refusal.number != number {
			return
		}
		b.refusalAnswered(message, number, a, runclock.Now())
		c.hears(native.SessionCallVerbRefuse, a.Refusal, refusal.beat)
		if a.Refusal == nil || a.Refusal.Code == native.SessionCallRefusalOtherMailbox {
			delete(c.silent, native.SessionCallVerbRefuse)
		}
	})
}

func (c *thinClient) hears(verb string, refusal *native.SessionCallRefusal, malformed bool) {
	switch {
	case refusal == nil:
		delete(c.unfit, verb)
	case malformed:
		c.isUnfit(verb)
	}
}

func (c *thinClient) isUnfit(verb string) {
	if !c.unfit[verb] {
		c.unfit[verb] = true
		c.tell(sessionmailruns.Told{Kind: sessionmailruns.ToldCallUnfit, Call: verb})
	}
}

func (c *thinClient) Up(conn int) {
	if c.over {
		return
	}
	c.conn = conn
	c.beatTries, c.regular = 0, time.Time{}
	change := c.change
	c.beats()
	c.post(func() {
		if c.conn != conn {
			return
		}
		now := runclock.Now()
		c.link = conn
		context, projects := c.context(), thinProjects[c.rights]
		if thinPlant == "rights" {
			context, projects = "always the same", thinProjects["full"]
		}
		thinConnects(c.core, context, projects, change != c.signed, now)
		c.signed = change
	})
	c.pump()
}

func (c *thinClient) breaks() {
	c.conn, c.beatOpen = 0, false
	c.beat++
	c.post(func() {
		if c.link != 0 {
			c.link = 0
			c.core.disconnect()
		}
	})
}

func (c *thinClient) Down(int) {
	if c.over || c.conn == 0 {
		return
	}
	c.breaks()
	c.pump()
}

func (c *thinClient) Rights(rights string) {
	if rights != c.rights {
		c.rights = rights
		c.change++
		c.breaks()
	} else {
		c.post(func() {
			if c.core.list.tokenAsked {
				c.core.list.renewed(c.context(), runclock.Now())
			}
		})
	}
	c.pump()
}

func (c *thinClient) Live(conn int, headers map[string][]string, body []byte) {
	if c.over || conn != c.conn {
		return
	}
	c.post(func() {
		if conn != c.link || conn != c.conn {
			return
		}
		live, whole, ok := c.readLive(headers, body)
		if !ok {
			c.dropped++
			return
		}
		c.core.live(live, whole, runclock.Now())
	})
	c.pump()
}

func (c *thinClient) readLive(headers map[string][]string, body []byte) (live liveCopy, whole native.SessionMailCopy, ok bool) {
	session := c.env.Session
	if subject := headers[native.HeaderNatsSubject]; len(subject) == 0 || !strings.HasPrefix(subject[0], native.SessionMailboxPrefix+session+".") {
		return liveCopy{}, native.SessionMailCopy{}, false
	}
	l, err := native.DecodeSessionLiveCopy(session, headers, body)
	if err != nil {
		named := map[string][]string{
			native.HeaderNatsSequence: headers[native.HeaderNatsSequence], native.HeaderMailboxID: headers[native.HeaderMailboxID],
			native.HeaderKind: {native.SessionLiveGap},
		}
		if l, err = native.DecodeSessionLiveCopy(session, named, nil); err != nil {
			return liveCopy{}, native.SessionMailCopy{}, false
		}
		return liveCopy{seenCopy: seenCopy{spot: spot{Seq: l.Seq}}, store: l.MailboxID}, native.SessionMailCopy{}, true
	}
	return liveCopy{
		seenCopy: seenCopy{spot{Seq: l.Seq, LogID: l.LogID, LogSeq: l.LogSeq}, l.MessageID}, store: l.MailboxID, before: l.Before,
		list: listNumber{l.LogID, l.ListSeq}, isGap: l.Kind == native.SessionLiveGap,
	}, l.SessionMailCopy, true
}

func (c *thinClient) gives(g boxGive, now time.Time) {
	i := c.core.box.items[slices.IndexFunc(c.core.box.items, func(i *boxItem) bool { return i.key == g.key })]
	var item sessionmailruns.Item
	switch {
	case i.gap != nil:
		item.Gap = &sessionmailruns.Gap{SessionMailPageGap: *i.gap, FollowsSlept: i.slept}
	case i.fault != nil:
		item.Unreadable = &sessionmailruns.Unreadable{MessageID: i.key, Newer: i.fault.reason.Kind == native.RefuseKindNewerFormat, Format: i.fault.format}
	default:
		if _, err := listenerwire.DecodeEnvelope([]byte(i.copy.Body)); err != nil {
			panic("the core gives a message that cannot be read: " + err.Error())
		}
		mail := *i.copy
		item.Mail = &mail
	}
	number := c.taken
	c.opened[g.key] = now
	c.toHost = append(c.toHost, thinHostCall{give: &g, change: c.signed, do: func() { c.givesItem(g, item, number) }})
}

func (c *thinClient) givesItem(g boxGive, item sessionmailruns.Item, number uint64) {
	said := false
	answers := func(isPutOff bool, take func()) int {
		if !said {
			said = true
			if isPutOff {
				c.putOffs++
			}
			c.post(take)
		}
		return int(c.putOffs)
	}
	failed := false
	var onWord func()
	if !c.out.Give(item, int(number), func(a sessionmailruns.Answer) int {
		isPutOff := a == sessionmailruns.NotNow || item.Mail == nil && a != sessionmailruns.Handled
		n := answers(isPutOff, func() { c.isAnswered(g, a, isPutOff) })
		if onWord != nil {
			onWord()
			onWord = nil
		}
		c.pump()
		return n
	}) {
		answers(true, func() {
			failed = true
			c.isPutOff(g.key)
			c.taken++
		})
	}
	returns := func() { c.post(func() { c.core.box.gave(g.key, g.given, failed, runclock.Now()) }) }
	if !thinLate || failed || thinRandom.IntN(4) != 0 {
		returns()
		return
	}
	// The host may say its word before its call returns, and nothing else is handed to it until then. The call returns with
	// the word, once the receipt for it can have been answered, or after a while of its own.
	c.hostBusy = true
	over := func() {
		c.hostBusy = false
		returns()
		c.pump()
	}
	switch thinRandom.IntN(4) {
	case 0:
		onWord = over
	case 1:
		onWord = func() { runclock.AfterFunc(150*time.Millisecond, over) }
	case 2:
		onWord = func() { runclock.AfterFunc(8*time.Second, over) }
	default:
		runclock.AfterFunc([]time.Duration{50 * time.Millisecond, 350 * time.Millisecond, 2 * time.Second}[thinRandom.IntN(3)], over)
	}
}

func (c *thinClient) isPutOff(key string) {
	delete(c.opened, key)
	if _, known := c.delayed[key]; !known {
		c.delayed[key] = runclock.Now()
	}
}

func (c *thinClient) isAnswered(g boxGive, a sessionmailruns.Answer, isPutOff bool) {
	word := boxNever
	switch {
	case isPutOff:
		word = boxNotNow
		c.taken++
		c.isPutOff(g.key)
	case a == sessionmailruns.Handled:
		word = boxHandled
	}
	if !isPutOff {
		delete(c.opened, g.key)
		delete(c.delayed, g.key)
	}
	c.core.said(g.key, g.given, word, native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: native.RefuseKindHostRefused}}, runclock.Now())
}

func (c *thinClient) saves(n *mailSave) {
	news := sessionmailruns.News{
		FollowsGone: n.gone, ListWasAsked: n.listWasAsked, ListAskIsOver: n.listAskIsOver, TakenOff: thinWords(n.takenOff), TakenOn: thinWords(n.takenOn),
	}
	for _, a := range n.answered {
		if id := c.ids[a.number]; id != "" {
			news.Answered = append(news.Answered, id)
		}
		if no := a.refused; no != nil && !slices.ContainsFunc(news.Refused, func(r sessionmailruns.TopicWord) bool { return r.Topic == no.Topic }) {
			news.Refused = append(news.Refused, sessionmailruns.TopicWord{Topic: no.Topic, Reason: no.Reason, Instead: no.Instead})
		}
	}
	for _, change := range n.changes {
		c.ids[change.number] = change.id
		news.Changes = append(news.Changes, sessionmailruns.Change{ID: change.id, Topic: change.topic, Ends: change.ends, WasFollowed: change.wasFollowed})
	}
	for _, m := range n.missing {
		news.Missing = append(news.Missing, sessionmailruns.Missing{Project: m.project, Since: m.since, Until: m.until})
	}
	record, had := c.record, c.list
	if n.projectRecord != "" {
		record.Projects = n.projectRecord
	}
	if n.gone && had != nil {
		had = &sessionmailruns.List{At: had.At}
	}
	if l := n.list; l != nil {
		news.PathChangeSaved = l.path
		list := &sessionmailruns.List{Topics: slices.Clone(l.topics), LeavesOut: maps.Clone(l.leaves)}
		if l.at != nil {
			list.At = *l.at
		}
		if !thinLacksOnly(list, had, n.takenOff) {
			news.List = list
		}
		record.TakenOff, had = maps.Clone(l.takenOff), list
	}
	text, err := json.Marshal(record)
	if err != nil {
		panic(err)
	}
	news.ProjectRecord = string(text)
	number, answered := n.number, n.answered
	c.toHost = append(c.toHost, thinHostCall{do: func() {
		c.out.Save(news, func(err error) {
			if err == nil {
				c.record, c.list = record, had
			}
			c.post(func() {
				if err != nil {
					c.core.isPutOff(number, runclock.Now())
					return
				}
				c.core.isSaved(number, runclock.Now())
				for _, a := range answered {
					delete(c.ids, a.number)
				}
			})
			c.pump()
		})
	}})
}

// thinLacksOnly says that l is the list that the host has, without the topics of off: the runs' host takes those out of
// its list by itself, and their judge takes each list in a save for one that an answer has just brought.
func thinLacksOnly(l, had *sessionmailruns.List, off map[string]string) bool {
	if had == nil || had.At != l.At || len(off) == 0 {
		return false
	}
	topics, leaves := slices.DeleteFunc(slices.Clone(had.Topics), func(t string) bool { return off[t] != "" }), maps.Clone(had.LeavesOut)
	maps.DeleteFunc(leaves, func(t string, _ []string) bool { return off[t] != "" })
	return slices.Equal(topics, l.Topics) && maps.EqualFunc(leaves, l.LeavesOut, slices.Equal)
}

func thinWords(topics map[string]string) (words []sessionmailruns.TopicWord) {
	for _, topic := range slices.Sorted(maps.Keys(topics)) {
		words = append(words, sessionmailruns.TopicWord{Topic: topic, Reason: topics[topic]})
	}
	return words
}

func (c *thinClient) asksHost() {
	c.toHost = append(c.toHost, thinHostCall{do: func() {
		c.out.WholeList(func(changes []sessionmailruns.Change, known bool) {
			c.post(func() {
				now := runclock.Now()
				c.core.list.hostList(c.numbered(changes, c.core.list.numbers, now), known, now)
			})
			c.pump()
		})
	}})
}

func (c *thinClient) numbered(changes []sessionmailruns.Change, from uint64, now time.Time) []followChange {
	all := make([]followChange, 0, len(changes))
	for _, one := range changes {
		number, known := c.numberOf(one.ID)
		if !known {
			from++
			number = from
			c.ids[number] = one.ID
		}
		change := followChange{topic: one.Topic, ends: one.Ends, number: number, since: now, wasFollowed: one.WasFollowed}
		if number&madeHere != 0 {
			change.id = one.ID
		}
		all = append(all, change)
	}
	return all
}

func (c *thinClient) numberOf(id string) (uint64, bool) {
	for number, known := range c.ids {
		if known == id {
			return number, true
		}
	}
	return 0, false
}

func (c *thinClient) Change(changes ...sessionmailruns.Change) {
	c.post(func() {
		for _, one := range changes {
			if _, known := c.numberOf(one.ID); known {
				continue
			}
			if number := c.core.list.wishes(one.Topic, one.Ends, one.WasFollowed, runclock.Now()); number != 0 {
				c.ids[number] = one.ID
			}
		}
	})
	c.pump()
}

func (c *thinClient) waitsFor(what string, now time.Time) {
	if _, known := c.silent[what]; !known {
		c.silent[what] = now
	}
}

func (c *thinClient) watch(now time.Time) {
	b := c.core.box
	c.stillAt = time.Time{}
	if c.mailEnds {
		return
	}
	if b.reading != readingStands || !c.core.list.mail().reads || b.read.number != 0 {
		c.waitsFor(native.SessionCallVerbMail, now)
	} else if !b.isMore() {
		delete(c.silent, native.SessionCallVerbMail)
	}
	if _, owes := b.confirms(); !owes {
		delete(c.silent, native.SessionCallVerbReceipt)
	} else if b.receipt.number != 0 {
		c.waitsFor(native.SessionCallVerbReceipt, now)
	}
	if len(b.refusals) == 0 {
		delete(c.silent, native.SessionCallVerbRefuse)
	}
	for _, r := range b.refusals {
		if r.number != 0 {
			c.waitsFor(native.SessionCallVerbRefuse, now)
		}
	}
	if b.reading == readingStands && !b.isMore() {
		maps.DeleteFunc(c.delayed, func(key string, _ time.Time) bool {
			return !slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.key == key })
		})
	}
	since := time.Time{}
	for _, of := range []map[string]time.Time{c.silent, c.delayed} {
		for _, at := range of {
			if since.IsZero() || at.Before(since) {
				since = at
			}
		}
	}
	still := !since.IsZero() && !now.Before(since.Add(c.times.Still))
	if !since.IsZero() && !still {
		c.stillAt = since.Add(c.times.Still)
	}
	if still != c.still {
		c.still = still
		if still {
			c.tell(sessionmailruns.Told{Kind: sessionmailruns.ToldMailSilent, Since: since})
		} else {
			c.tell(sessionmailruns.Told{Kind: sessionmailruns.ToldMailAnswers})
		}
	}
	c.topicsAnswered()
}

func (c *thinClient) topicsWait(waits []followWait) {
	told := sessionmailruns.Told{Kind: sessionmailruns.ToldChangesSilent}
	for _, w := range waits {
		if c.topics[w.topic] {
			continue
		}
		c.topics[w.topic] = true
		told.Topics = append(told.Topics, w.topic)
		if told.Since.IsZero() || w.since.Before(told.Since) {
			told.Since = w.since
		}
	}
	if len(told.Topics) > 0 {
		c.tell(told)
	}
}

func (c *thinClient) topicsAnswered() {
	told := sessionmailruns.Told{Kind: sessionmailruns.ToldChangesAnswered}
	for _, topic := range slices.Sorted(maps.Keys(c.topics)) {
		if c.core.list.pending(topic) == nil {
			delete(c.topics, topic)
			told.Topics = append(told.Topics, topic)
		}
	}
	if len(told.Topics) > 0 {
		c.tell(told)
	}
}

func (c *thinClient) Status() sessionmailruns.Status {
	b := c.core.box
	s := sessionmailruns.Status{
		ListConfirmedAt: c.core.list.confirmedAt(), NothingMissingAt: b.nothingMissing, DroppedLive: c.dropped,
		Mail: sessionmailruns.MailStatus{
			Number: b.number.Seq, Reach: max(b.reach, b.number.Seq), Answered: b.stands.Seq, AnsweredMovedAt: c.answeredMovedAt,
			CameLive: b.came[1], CameByPage: b.came[0], Reads: map[string]uint64{},
		},
	}
	for _, at := range c.opened {
		if s.Mail.OldestOpenSince.IsZero() || at.Before(s.Mail.OldestOpenSince) {
			s.Mail.OldestOpenSince = at
		}
	}
	s.Mail.HandledAbove = thinHandledAbove(b)
	for why, name := range []string{"first page", "higher number", "more", "gap", "put off", "again"} {
		if n := b.readsGone[why]; n != 0 {
			s.Mail.Reads[name] = n
		}
	}
	return s
}

// beats sends a heartbeat, and plans the next one from its answer.
func (c *thinClient) beats() {
	if c.over || c.conn == 0 || c.saidEnd {
		return
	}
	c.beat++
	this, conn, at := c.beat, c.conn, runclock.Now()
	if !at.Before(c.regular) {
		c.regular = at.Add(c.times.Heartbeat)
		c.post(func() { c.core.beatGoes(runclock.Now()) })
	}
	b, presence := c.core.box, c.env.Presence
	answers, saves, receipts := c.core.list.answers, c.core.list.saves, b.receipts
	mail := &native.HeartbeatMailRequest{}
	n := b.atHost()
	if thinPlant == "at_host" {
		n = b.number.Seq
	}
	if n != 0 {
		mail.MailboxID, mail.AtHost = b.store, map[string]uint64{c.env.Session: n}
	}
	id := thinRequestID()
	body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: id, Presence: &presence, Mail: mail})
	if err != nil {
		panic(err)
	}
	c.shown, c.beatOpen = true, true
	heard := false
	fails := func(refusal *native.HeartbeatRefusal) {
		pause := c.quickWait(c.beatTries)
		if refusal != nil {
			pause = max(pause, min(waitOf(refusal.RetryAfterMs).wait, c.times.HeartbeatMost))
		}
		c.beatTries++
		c.beatsAgain(this, pause)
	}
	ends := func() bool {
		if heard || c.over || c.beat != this || c.conn != conn {
			return false
		}
		heard, c.beatOpen = true, false
		if c.waitsForTheAnswer {
			c.waitsForTheAnswer, c.saysAgain = false, true
		}
		return true
	}
	runclock.AfterFunc(c.times.HeartbeatAnswer, func() {
		if ends() {
			fails(nil)
			c.pump()
		}
	})
	c.out.Call(conn, native.HeartbeatVerb, c.context(), body, func(raw []byte) {
		if !ends() {
			return
		}
		a, err := native.DecodeHeartbeatAnswer(raw)
		if err != nil || a.RequestID != id || a.Refusal != nil && a.Refusal.Code == native.HeartbeatRefusalUnavailable {
			fails(a.Refusal)
			c.pump()
			return
		}
		c.beatTries = 0
		why := ""
		if a.Refusal != nil {
			why = string(a.Refusal.Code)
		}
		if why != "" && why != c.beatRefused {
			c.tell(sessionmailruns.Told{Kind: sessionmailruns.ToldCallUnfit, Call: native.HeartbeatVerb})
		}
		c.beatRefused = why
		next := at.Add(c.times.Heartbeat)
		if a.Refusal == nil {
			c.post(func() { c.beaten(conn, at, answers, saves, receipts, a.Mail) })
			if m := a.Mail; m != nil && m.State == native.HeartbeatMailStateUnknown {
				if again := runclock.Now().Add(max(c.times.PauseLeast, namedWait(waitOf(m.RetryAfterMs).wait, thinSpread))); again.Before(next) {
					next = again
				}
			}
		}
		c.beatsAgain(this, next.Sub(runclock.Now()))
		c.pump()
	})
}

func (c *thinClient) beatsAgain(this int, after time.Duration) {
	runclock.AfterFunc(after, func() {
		if c.beat == this {
			c.beats()
			c.pump()
		}
	})
}

func (c *thinClient) beaten(conn int, at time.Time, answers, saves, receipts uint64, mail *native.HeartbeatMail) {
	if c.link != conn || c.conn != conn {
		return
	}
	if mail == nil || mail.State != native.HeartbeatMailStateKnown {
		c.waitsFor(native.HeartbeatVerb, runclock.Now())
		c.core.beats(followBeat{}, boxBeat{at: at, unknown: true}, runclock.Now())
		return
	}
	delete(c.silent, native.HeartbeatVerb)
	list := listNumber{logID: mail.LogID}
	if mail.ListSeq != nil {
		list.seq = *mail.ListSeq
	}
	c.core.beats(followBeat{
		list: list, takenOff: mail.TakenOff, names: mail.ReplacesWanted, answers: answers, write: mail.ListWrite, listRead: mail.ListRead,
		gaps: mail.Gaps, saves: saves, sent: at,
	}, boxBeat{at: at, store: mail.MailboxID, newest: mail.Newest[c.env.Session], gaps: mail.Gaps, receipts: receipts}, runclock.Now())
}

func (c *thinClient) Stop(within time.Duration) { c.ends(within, false) }

func (c *thinClient) End(within time.Duration) { c.ends(within, true) }

func (c *thinClient) Crash() { c.over = true }

// ends begins the end: until readyBy the core may finish what the host has open, and then both ends go out until endsBy.
func (c *thinClient) ends(within time.Duration, forGood bool) {
	if c.over || c.stopping {
		return
	}
	now, wait := runclock.Now(), c.times.End
	if c.bounded = within > 0; c.bounded {
		wait = within - min(c.times.Farewell, within/2)
		c.endsBy = now.Add(within)
	}
	c.stopping, c.forGood, c.readyBy = true, forGood, now.Add(wait)
	until, left := c.readyBy, c.times.Farewell
	if c.bounded {
		left = c.endsBy.Sub(until)
	}
	c.post(func() {
		c.mailEnds = true
		if forGood {
			thinEnds(c.core, until, thinPause(left))
		} else {
			c.core.stops()
		}
	})
	c.pump()
}

// thinPause is the pause between two tries of an end that has left to go through.
func thinPause(left time.Duration) time.Duration {
	return min(time.Second, max(250*time.Millisecond, left/4))
}

func (c *thinClient) leavesAt() time.Time {
	switch {
	case !c.mailEnds:
		return time.Time{}
	case !c.leaving:
		return c.readyBy
	}
	return c.endsBy
}

func (c *thinClient) leaves(now time.Time) {
	if !c.mailEnds || c.over {
		return
	}
	if !c.leaving {
		if c.core.isBusy() && now.Before(c.readyBy) {
			return
		}
		c.leaving = true
		if !c.bounded {
			c.endsBy = now.Add(c.times.Farewell)
		}
		c.pause = thinPause(c.endsBy.Sub(now))
		if c.forGood {
			c.post(func() { thinLetsEnd(c.core, runclock.Now(), c.pause) })
		}
		c.saysAgain = true
	}
	// Where a try is due in the instant of the bound, the session's select takes either one.
	if at := c.saysAt; !at.IsZero() && !now.Before(at) && !c.waitsForTheAnswer && (thinFixed || thinRandom.IntN(2) == 0) {
		c.saysAgain = true
	}
	if c.saysAgain && !c.heardEnd && !c.waitsToSay(now) {
		c.saysAgain = false
		c.saysGoodbye(now)
	}
	if !now.Before(c.endsBy) || c.heardEnd && (!c.forGood || c.core.list.ended) {
		c.over = true
	}
}

// waitsToSay holds the next goodbye until the shortest pause after the last one on the same connection is over.
func (c *thinClient) waitsToSay(now time.Time) bool {
	due := c.saidAt.Add(250 * time.Millisecond)
	if c.saidOn != c.conn || !now.Before(due) {
		return false
	}
	runclock.AfterFunc(due.Sub(now), c.pump)
	return true
}

func (c *thinClient) saysGoodbye(now time.Time) {
	if !c.shown {
		c.saidEnd, c.heardEnd = true, true
		return
	}
	c.farewell++
	c.saysAt = now.Add(c.pause)
	this := c.farewell
	runclock.AfterFunc(c.pause, func() {
		if c.farewell == this && !c.waitsForTheAnswer {
			c.saysAgain = true
			c.pump()
		}
	})
	if c.conn == 0 || c.link != c.conn {
		return
	}
	id := thinRequestID()
	body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: id, End: c.env.Process})
	if err != nil {
		panic(err)
	}
	c.saidEnd, c.saidAt, c.saidOn = true, now, c.conn
	wasOpen, heard, conn := c.beatOpen, false, c.conn
	c.out.Call(conn, native.HeartbeatVerb, c.context(), body, func(raw []byte) {
		if heard || c.over || c.conn != conn {
			return
		}
		heard = true
		a, err := native.DecodeHeartbeatAnswer(raw)
		switch {
		case err != nil || a.RequestID != id || a.Refusal != nil && a.Refusal.Code == native.HeartbeatRefusalUnavailable:
			return
		case a.Refusal == nil && a.Presence != native.HeartbeatPresenceEnded:
			return
		case a.Refusal != nil || !wasOpen:
			c.heardEnd = true
		case c.beatOpen:
			c.waitsForTheAnswer = true
		default:
			c.saysAgain = true
		}
		c.pump()
	})
}
