//go:build natslive

package copywrite

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/seededcases"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ownersReach bounds what the cases of one test can hold. A narrow test meets the short orders often, and a
// wide one meets orders that need three owners or a new log.
type ownersReach struct {
	processes, words, turns, requests int
	newLogs, refusals                 bool
}

func TestTwoOwnersStoreEachOwedWordOnceInOrder(t *testing.T) {
	playOwners(t, ownersReach{processes: 2, words: 8, turns: 4, requests: 60})
}

func TestThreeOwnersStoreEachOwedWordOnceInOrder(t *testing.T) {
	playOwners(t, ownersReach{processes: 3, words: 14, turns: 8, requests: 150, newLogs: true, refusals: true})
}

// playOwners lets processes take one session's slice in turns. All owe the same words in the same order:
// messages, gaps and removals, several with one log number, over several stays. A case's number decides
// everything that happens in it: which writes and answers are lost, which writes land late, which the
// server refuses for good, when another process writes between two requests, when a process stops, and when
// the log gets a new identity while an earlier owner still has old copies to send. In every third case a
// process can also take a message or a removal for served that stands nowhere, and go on past it.
func playOwners(t *testing.T, reach ownersReach) {
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "ENVOY_MAILBOXES", Subjects: []string{native.SessionMailboxPrefix + ">"}, Storage: jetstream.MemoryStorage, AllowDirect: true}); err != nil {
		t.Fatal(err)
	}
	reads, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	var late, again atomic.Int64
	seededcases.Run(t, func(number uint64) seededcases.Played {
		c := newOwnersCase(number, reach, js, reads)
		c.play()
		late.Add(int64(len(c.behindGap)))
		again.Add(int64(c.gapsAgain))
		return seededcases.Played{Steps: c.steps, Fault: c.fault}
	})
	t.Logf("%d messages were stored behind a gap without a number, and %d such gaps a second time", late.Load(), again.Load())
}

type owedWord struct {
	copy    route.Copy
	message route.Message
	lost    uint64
	shown   string
}

func (w owedWord) gap() bool { return w.copy.Kind == native.SessionLiveGap }

func (w owedWord) removal() bool { return w.copy.Kind == native.SessionMailCopyKindProjectRemoved }

func owedWords(r *rand.Rand, session string, atLeast int) ([]owedWord, error) {
	var words []owedWord
	var failed error
	stay, at := uint64(1), uint64(10)
	removals := map[uint64]int{}
	add := func(kind string, id, lost uint64, body []byte, err error, shown string) {
		failed = errors.Join(failed, err)
		words = append(words, owedWord{
			copy:    route.Copy{Session: session, Context: strings.Repeat(strconv.FormatUint(stay%2, 10), 64), Kind: kind, ListSeq: 1, Change: stay, MessageID: fmt.Sprintf("%064x", id), Body: body},
			message: route.Message{Seq: at, StoredAt: int64(at)}, lost: lost,
			shown: fmt.Sprintf("%s of stay %d", shown, stay),
		})
	}
	for len(words) < atLeast {
		if len(words) > 0 && r.IntN(3) == 0 {
			stay++
			at = 10 + r.Uint64N(at-9)
		} else {
			at += 1 + r.Uint64N(2)
		}
		for n := range r.IntN(3) * r.IntN(2) {
			lost := r.Uint64N(2) * (at - 1)
			body, err := native.FanoutGap{Reason: native.FanoutGapListChainBroken, LastLostLogSeq: lost, Since: 1}.Encode()
			add(native.SessionLiveGap, 1_000_000*stay+1000*at+uint64(n), lost, body, err, fmt.Sprintf("gap %d at %d (lost up to %d)", n, at, lost))
		}
		if _, drawn := removals[at]; !drawn {
			removals[at] = max(0, r.IntN(5)-1)
		}
		for n := range removals[at] {
			project := string(rune('A'+n)) + "PROJECT"
			body, err := native.RemovalBody{FirstAt: at, OriginProject: project}.Encode()
			add(native.SessionMailCopyKindProjectRemoved, 1000*at+uint64(n), 0, body, err, fmt.Sprintf("removal %s at %d", project, at))
		}
		if removals[at] == 0 {
			add(native.SessionMailCopyKindMessage, at, 0, []byte(`{"body":{"text":"hello"}}`), nil, fmt.Sprintf("message %d", at))
		}
	}
	return words, failed
}

type sliceProcess struct {
	name           string
	w              *Writer
	next           int
	again          []int
	queued         int
	full           int
	log            string
	ended, stopped bool
}

type mailboxEntry struct {
	number uint64
	word   int
	log    string
}

type ownersCase struct {
	r, passes *rand.Rand
	js        jetstream.JetStream
	reads     nats.JetStreamContext
	session   string
	words     []owedWord
	index     map[string]int
	entries   []mailboxEntry
	passing   bool
	passed    map[int]bool
	heldAt    int
	behindGap map[uint64]bool
	gapsAgain int
	late      []*nats.Msg
	reach     ownersReach
	processes []*sliceProcess
	active    []*sliceProcess
	owner     *sliceProcess
	depth     int
	calm      bool
	requests  int
	steps     []string
	fault     string
	log       int
}

func newOwnersCase(number uint64, reach ownersReach, js jetstream.JetStream, reads nats.JetStreamContext) *ownersCase {
	c := &ownersCase{
		reach: reach, processes: make([]*sliceProcess, reach.processes), r: rand.New(rand.NewPCG(number, 0)), passes: rand.New(rand.NewPCG(number, 1)),
		js: js, reads: reads, session: fmt.Sprintf("case-%d", number), index: map[string]int{}, log: 1,
		passed: map[int]bool{}, heldAt: -1, behindGap: map[uint64]bool{},
	}
	c.passing = c.passes.IntN(3) == 0
	words, err := owedWords(c.r, c.session, 1+c.r.IntN(reach.words))
	if err != nil {
		c.fail("the case itself: %v", err)
	}
	c.words = words
	owed := make([]string, len(words))
	for i, w := range words {
		c.index[w.copy.MessageID+strconv.FormatUint(w.copy.Change, 10)] = i
		owed[i] = w.shown
	}
	c.say("owed: %s", strings.Join(owed, ", "))
	return c
}

func (c *ownersCase) say(format string, args ...any) {
	indent := strings.Repeat("    ", c.depth)
	c.steps = append(c.steps, "  "+indent+fmt.Sprintf(format, args...))
}

func (c *ownersCase) fail(format string, args ...any) {
	if c.fault == "" {
		c.fault = fmt.Sprintf(format, args...)
		c.say("FAULT: %s", c.fault)
	}
}

func (c *ownersCase) oneIn(n int) bool { return c.r.IntN(n) == 0 }

func (c *ownersCase) play() {
	for range 1 + c.r.IntN(c.reach.turns) {
		if c.fault == "" {
			c.turn(c.r.IntN(len(c.processes)))
		}
	}
	if c.fault == "" {
		c.calm, c.heldAt = true, -1
		c.say("no more faults")
		c.take(0)
		c.run(c.processes[0], len(c.words))
		for len(c.late) > 0 {
			c.landLate()
		}
	}
	if c.fault == "" {
		c.check()
	}
	for _, p := range c.processes {
		if p != nil {
			p.w.cancel()
		}
	}
}

func (c *ownersCase) logID() string { return fmt.Sprintf("log-%02d", c.log) }

// turn lets one process go on. Now and then the log gets a new identity first: each process then keeps the
// one that it started with, and has lost the slice, until it takes the slice again.
func (c *ownersCase) turn(n int) {
	if c.reach.newLogs && len(c.entries) > 0 && c.oneIn(8) {
		c.log++
		c.owner = nil
		c.say("the log gets a new identity: %s", c.logID())
	}
	p := c.processes[n]
	if p == nil || p.ended || c.oneIn(3) {
		c.take(n)
	} else if p != c.owner {
		c.say("%s goes on, and does not know that it lost the slice", p.name)
	}
	c.run(c.processes[n], 1+c.r.IntN(4))
}

// judged is what an owner's row can name: the entries before the first one that stands past a missing word.
func (c *ownersCase) judged() []mailboxEntry {
	for missing := range c.words {
		if c.passed[missing] && !c.stands(missing) {
			if past := slices.IndexFunc(c.entries, func(e mailboxEntry) bool { return e.word > missing }); past >= 0 {
				return c.entries[:past]
			}
			break
		}
	}
	return c.entries
}

// take gives the slice to a process, which starts from some earlier state of the session's row: with the
// word after the last one that stands at or below the row's entry.
func (c *ownersCase) take(n int) {
	var row mailboxEntry
	row.word = -1
	entries := c.judged()
	if len(entries) > 0 && !c.oneIn(3) {
		row = entries[len(entries)-1]
		if c.oneIn(2) {
			row = entries[c.r.IntN(len(entries))]
		}
	}
	p := c.processes[n]
	how := "with the writer it had"
	if p == nil || p.stopped || p.queued > 0 || c.oneIn(2) {
		how = "as a new process"
		if p != nil {
			p.stopped = true
			p.w.cancel()
		}
		p = &sliceProcess{name: string(rune('A' + n))}
		p.w = New(intercepted{JetStream: c.js, publish: func(ctx context.Context, msg *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
			return c.publish(ctx, p, msg)
		}}, Config{MailboxID: "mailbox", RequestTimeout: time.Minute, Owned: func(string) error {
			if c.owner != p {
				return errors.New("another process has the slice")
			}
			return nil
		}})
		p.w.reads = checkedReads{c.reads, func() error { return c.read(p) }}
		c.processes[n] = p
	}
	// A takeover reads what stands under an earlier identity, whatever the row names.
	for _, e := range entries {
		if e.log != c.logID() && e.number > row.number {
			row = e
		}
	}
	next := row.word
	for _, e := range entries {
		if e.number <= row.number {
			next = max(next, e.word)
		}
	}
	c.owner, p.next, p.again, p.ended, p.full, p.log = p, next+1, nil, false, -1, c.logID()
	if c.oneIn(2) {
		p.again = c.mayStand(next)
	}
	c.say("%s takes the slice %s under %s; its row names %s; it sends %d earlier words again", p.name, how, p.log, c.entry(row.number), len(p.again))
	p.w.Known(c.session, row.number, time.Now().UnixNano())
}

// mayStand gives the gaps and removals that the next owner cannot tell from its row, whose number is that of
// word: the gaps of that log entry, and the removals of the highest number that the row can hold. A gap's
// id holds the log's identity, so one that stands under an earlier identity is none of the present log's.
func (c *ownersCase) mayStand(word int) []int {
	var number uint64
	var again []int
	for i := word; i >= 0 && c.words[i].copy.Change == c.words[word].copy.Change; i-- {
		w := c.words[i]
		if w.gap() {
			number = max(number, w.lost)
			earlier := slices.ContainsFunc(c.entries, func(e mailboxEntry) bool { return e.word == i && e.log != c.logID() })
			if w.message.Seq == c.words[word].message.Seq && !earlier {
				again = append(again, i)
			}
			continue
		}
		if number = max(number, w.message.Seq); w.message.Seq < number {
			break
		}
		if w.copy.Kind == native.SessionMailCopyKindProjectRemoved {
			again = append(again, i)
		}
	}
	slices.Reverse(again)
	return again
}

func (c *ownersCase) passesOver(p *sliceProcess) bool {
	if p.next == len(c.words) {
		return false
	}
	word := c.words[p.next]
	if !c.passing || c.calm || c.passes.IntN(4) != 0 || word.gap() || c.stands(p.next) {
		return false
	}
	c.say("%s takes %s for served, and it stands nowhere", p.name, word.shown)
	c.passed[p.next] = true
	p.next++
	return true
}

func (c *ownersCase) run(p *sliceProcess, words int) {
	c.active = append(c.active, p)
	defer func() { c.active = c.active[:len(c.active)-1] }()
	for words > 0 && !p.ended && (p.next < len(c.words) || len(p.again) > 0) && c.fault == "" {
		batch := p.again
		p.again = nil
		for range 1 + c.r.IntN(4) {
			for c.passesOver(p) {
			}
			if p.next < len(c.words) && words > 0 {
				batch, p.next, words = append(batch, p.next), p.next+1, words-1
			}
		}
		if len(batch) == 0 {
			continue
		}
		done := make(chan struct{})
		p.queued = len(batch)
		for _, i := range batch {
			message := c.words[i].message
			message.LogID = p.log
			p.w.Send(c.words[i].copy, message, func(got Result) {
				p.queued--
				c.result(p, i, got)
				if p.queued == 0 || p.ended {
					close(done)
				}
			})
		}
		<-done
		for busy := true; busy; {
			p.w.mu.Lock()
			busy = p.w.sessions[c.session].busy
			p.w.mu.Unlock()
			if busy {
				time.Sleep(20 * time.Microsecond)
			}
		}
	}
}

func (c *ownersCase) result(p *sliceProcess, i int, got Result) {
	word := c.words[i]
	if got.Answer.Outcome == HeldBack || errors.Is(got.Err, errLaterStay) && c.passed[i] {
		p.ended = true
		c.say("%s holds %s back: %s, %v", p.name, word.shown, c.entry(got.Answer.Seq), got.Err)
		c.heldBack(p, i, got)
		return
	}
	if got.Answer.Outcome != Stored {
		p.ended = true
		c.say("%s ends at %s: %v", p.name, word.shown, got.Err)
		if refused := got.Answer.Outcome == Refused; !p.stopped && refused != (p.full == i) && (refused || c.owner == p) {
			c.fail("a refusal of the server is reported as another outcome")
		}
		if !p.stopped && p.full != i && c.owner == p {
			c.fail("the owner holds a session that lost nothing")
		}
		return
	}
	c.say("%s has %s reported as stored, as %s", p.name, word.shown, c.entry(got.Answer.Seq))
	if !c.stands(i) {
		c.fail("a word is reported as stored and stands nowhere")
	}
	c.names(got)
}

// heldBack judges a result by what p had read: another process can have written since.
func (c *ownersCase) heldBack(p *sliceProcess, i int, got Result) {
	word := c.words[i]
	c.heldAt = i
	p.w.mu.Lock()
	newest := p.w.sessions[c.session].seq
	p.w.mu.Unlock()
	read := slices.DeleteFunc(slices.Clone(c.entries), func(e mailboxEntry) bool { return e.number > newest })
	later := slices.ContainsFunc(read, func(e mailboxEntry) bool { return c.words[e.word].copy.Change > word.copy.Change })
	switch {
	case !c.passed[i] || c.standsIn(read, i):
		c.fail("a word is held back that nobody passed over or that stands")
	case got.Answer.Outcome != HeldBack && !later:
		c.fail("a word is held back for a later stay that does not stand")
	case got.Answer.Outcome == HeldBack && (word.gap() || word.removal()):
		c.fail("a gap or a removal is held back")
	case got.Answer.Outcome == HeldBack:
		c.names(got)
		if got.Header.LogID != p.log || got.Header.Change != word.copy.Change || max(got.Header.LogSeq, got.Gap.LastLostLogSeq) < word.message.Seq {
			c.fail("a message is held back for an entry that is not later")
		}
	}
}

func (c *ownersCase) names(got Result) {
	named := slices.IndexFunc(c.entries, func(e mailboxEntry) bool { return e.number == got.Answer.Seq })
	if named < 0 {
		c.fail("a result names an entry that does not stand")
	} else if entry := c.words[c.entries[named].word].copy; got.Header.MessageID != entry.MessageID || got.Header.Change != entry.Change || got.Header.Kind != entry.Kind || got.Header.LogID != c.entries[named].log {
		c.fail("a result names an entry with the header of another")
	}
}

// entry names a mailbox number by its place among the session's own entries, which no other case changes.
func (c *ownersCase) entry(number uint64) string {
	if number == 0 {
		return "no entry"
	}
	return fmt.Sprintf("entry %d", 1+slices.IndexFunc(c.entries, func(e mailboxEntry) bool { return e.number == number }))
}

// stands says whether the session has word i, under whatever log identity: as an entry, which for a removal
// can be of any stay, or as a message that a gap of its stay counts as lost.
func (c *ownersCase) stands(i int) bool { return c.standsIn(c.entries, i) }

func (c *ownersCase) standsIn(entries []mailboxEntry, i int) bool {
	word := c.words[i]
	return slices.ContainsFunc(entries, func(e mailboxEntry) bool {
		entry := c.words[e.word]
		removal := word.removal() && entry.copy.MessageID == word.copy.MessageID
		return e.word == i || removal || !word.gap() && !word.removal() && entry.gap() && entry.copy.Change == word.copy.Change && entry.lost >= word.message.Seq
	})
}

func (c *ownersCase) store(who string, msg *nats.Msg) (*jetstream.PubAck, error) {
	i := c.index[msg.Header.Get(native.HeaderMessageID)+msg.Header.Get(native.HeaderChange)]
	word := c.words[i]
	ack, err := c.js.PublishMsg(context.Background(), msg, jetstream.WithRetryAttempts(0))
	if err != nil {
		c.say("%s %s is refused", who, word.shown)
		return ack, err
	}
	log := msg.Header.Get(native.HeaderLogID)
	twice, newer, elsewhere, newest := false, false, false, -1
	missing, onlyGaps, lateAbove := !c.stands(i), true, false
	for _, e := range c.entries {
		newer = newer || e.log > log
		if e.log == log {
			twice, newest = twice || e.word == i, max(newest, e.word)
			lateAbove = lateAbove || twice && c.behindGap[e.number]
			onlyGaps = onlyGaps && (e.word <= i || c.gapWithoutNumber(e.word))
		}
		elsewhere = elsewhere || c.words[e.word].copy.MessageID == word.copy.MessageID
	}
	// A word that stands only in an earlier stay is written once more for the present one, also behind a later word.
	again := elsewhere && word.removal() && c.words[max(newest, 0)].copy.Change == word.copy.Change
	c.entries = append(c.entries, mailboxEntry{ack.Sequence, i, log})
	c.say("%s %s is stored as %s", who, word.shown, c.entry(ack.Sequence))
	switch {
	case newer, newest >= 0 && c.words[newest].copy.Change > word.copy.Change:
	case newest > i && missing && c.passed[i] && !word.gap() && !word.removal() && onlyGaps:
		c.behindGap[ack.Sequence] = true
	case twice && lateAbove && c.gapWithoutNumber(i):
		c.gapsAgain++
		twice, again = false, true
	}
	switch {
	case newer:
		c.fail("a word of an older log is stored behind a newer log")
	case newest >= 0 && c.words[newest].copy.Change > word.copy.Change:
		c.fail("a word of an older stay is stored behind a newer stay (twice: %t)", twice)
	case twice && word.gap():
		c.fail("a gap stands twice")
	case twice:
		c.fail("a word stands twice")
	case newest > i && !again && !c.behindGap[ack.Sequence] && !(word.removal() && missing):
		c.fail("a word is stored behind a later one")
	}
	for earlier := range i {
		if !c.stands(earlier) && !c.passed[earlier] {
			c.fail("a word is stored before an earlier one that stands nowhere")
		}
	}
	return ack, nil
}

func (c *ownersCase) gapWithoutNumber(i int) bool { return c.words[i].gap() && c.words[i].lost == 0 }

func (c *ownersCase) landLate() {
	msg := c.late[0]
	c.late = c.late[1:]
	_, _ = c.store("late, the write of", msg)
}

func (c *ownersCase) otherProcess(p *sliceProcess, when string) {
	if len(c.active) == len(c.processes) || c.calm || c.fault != "" {
		return
	}
	n := c.r.IntN(len(c.processes))
	for c.processes[n] != nil && slices.Contains(c.active, c.processes[n]) {
		n = (n + 1) % len(c.processes)
	}
	c.say("%s:", when)
	c.depth++
	c.turn(n)
	c.depth--
}

func (c *ownersCase) read(p *sliceProcess) error {
	if c.requests++; c.calm || c.requests > c.reach.requests {
		return nil
	}
	if c.oneIn(12) {
		c.otherProcess(p, "before a read of "+p.name)
	}
	if c.oneIn(12) {
		c.say("a read of %s gets no answer", p.name)
		return nats.ErrNoResponders
	}
	return nil
}

func (c *ownersCase) publish(ctx context.Context, p *sliceProcess, msg *nats.Msg) (*jetstream.PubAck, error) {
	who := p.name + "'s write of"
	if len(c.late) > 0 && c.oneIn(3) {
		c.landLate()
	}
	if c.requests++; c.calm || c.requests > c.reach.requests || c.fault != "" {
		return c.store(who, msg)
	}
	word := c.index[msg.Header.Get(native.HeaderMessageID)+msg.Header.Get(native.HeaderChange)]
	shown := c.words[word].shown
	if p.full == word {
		c.fail("a word is sent again after the server refused it for good")
	}
	if c.oneIn(4) {
		c.otherProcess(p, fmt.Sprintf("before %s's write of %s", p.name, shown))
	}
	if c.reach.refusals && c.oneIn(20) {
		c.say("the server is full for %s's write of %s", p.name, shown)
		p.full = word
		return nil, &jetstream.APIError{Code: 503, ErrorCode: 10077, Description: "maximum bytes exceeded"}
	}
	if c.reach.refusals && c.oneIn(20) {
		c.say("the server cannot take %s's write of %s for now", p.name, shown)
		return nil, &jetstream.APIError{Code: 503, ErrorCode: 10023, Description: "insufficient resources"}
	}
	fate := c.r.IntN(10)
	var ack *jetstream.PubAck
	var err error
	switch fate {
	case 0, 1:
		c.say("%s's write of %s is lost", p.name, shown)
		ack, err = nil, nats.ErrTimeout
	case 2:
		c.say("%s's write of %s gets no answer yet", p.name, shown)
		c.late = append(c.late, &nats.Msg{Subject: msg.Subject, Header: maps.Clone(msg.Header), Data: msg.Data})
		ack, err = nil, nats.ErrTimeout
	default:
		ack, err = c.store(who, msg)
	}
	if fate > 1 && c.oneIn(6) {
		c.otherProcess(p, "before "+p.name+" hears of it")
	}
	switch {
	case fate == 3 || fate == 4:
		c.say("the answer is lost")
		return nil, nats.ErrTimeout
	case c.oneIn(12):
		c.say("%s stops", p.name)
		p.stopped = true
		p.w.cancel()
		return nil, context.Canceled
	case c.oneIn(4) && refusesWithANumber(err):
		c.say("the refusal names no number")
		return nil, &jetstream.APIError{Code: 400, ErrorCode: jetstream.JSErrCodeStreamWrongLastSequenceConstant, Description: "wrong last sequence"}
	}
	return ack, err
}

func (c *ownersCase) check() {
	var stored []mailboxEntry
	raw, err := c.reads.GetLastMsg("ENVOY_MAILBOXES", native.SessionMailboxPrefix+c.session+".*")
	for err == nil {
		var header native.CopyHeader
		if header, err = native.ParseCopyHeader(raw.Header); err != nil {
			break
		}
		stored = append(stored, mailboxEntry{raw.Sequence, c.index[header.MessageID+strconv.FormatUint(header.Change, 10)], header.LogID})
		if header.MailboxBefore == 0 {
			break
		}
		raw, err = c.reads.GetMsg("ENVOY_MAILBOXES", header.MailboxBefore)
	}
	slices.Reverse(stored)
	if err != nil {
		c.fail("the mailbox is not readable: %v", err)
	} else if !slices.Equal(stored, c.entries) {
		c.fail("the mailbox's chain is not what was stored")
	}
	for i := range c.words {
		if !c.stands(i) && (c.heldAt < 0 || i < c.heldAt) {
			c.fail("a word stands nowhere at the end")
		}
	}
}

func refusesWithANumber(err error) bool {
	_, numbered := refusedAt(err)
	return numbered
}
