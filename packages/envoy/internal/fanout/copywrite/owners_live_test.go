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
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/seededcases"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestTwoOwnersStoreEachOwedWordOnceInOrder lets two processes take one session's slice in turns. Both owe
// the same words in the same order: messages, gaps and removals, some with one log number, over several
// stays. A case's number decides everything that happens in it: which writes and answers are lost, which
// writes land late, when the other process writes between two requests, and when a process stops.
func TestTwoOwnersStoreEachOwedWordOnceInOrder(t *testing.T) {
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
	seededcases.Run(t, func(number uint64) seededcases.Played {
		c := newOwnersCase(number, js, reads)
		c.play()
		return seededcases.Played{Steps: c.steps, Fault: c.fault}
	})
}

type owedWord struct {
	copy    route.Copy
	message route.Message
	lost    uint64
	shown   string
}

func (w owedWord) gap() bool { return w.copy.Kind == native.SessionLiveGap }

func owedWords(r *rand.Rand, session string, atLeast int) ([]owedWord, error) {
	var words []owedWord
	var failed error
	stay, at := uint64(1), uint64(10)
	removals := map[uint64]int{}
	add := func(kind string, id, lost uint64, body []byte, err error, shown string) {
		failed = errors.Join(failed, err)
		words = append(words, owedWord{
			copy:    route.Copy{Session: session, Context: strings.Repeat(strconv.FormatUint(stay%2, 10), 64), Kind: kind, ListSeq: 1, Change: stay, MessageID: fmt.Sprintf("%064x", id), Body: body},
			message: route.Message{LogID: "log", Seq: at, StoredAt: int64(at)}, lost: lost,
			shown: fmt.Sprintf("%s of stay %d", shown, stay),
		})
	}
	for len(words) < atLeast {
		if len(words) > 0 && r.IntN(4) == 0 {
			stay++
			at = 10 + r.Uint64N(at-9)
		} else {
			at += 1 + r.Uint64N(2)
		}
		if r.IntN(4) == 0 {
			lost := r.Uint64N(2) * (at - 1)
			body, err := native.FanoutGap{Reason: native.FanoutGapListChainBroken, LastLostLogSeq: lost, Since: 1}.Encode()
			add(native.SessionLiveGap, 1_000_000*stay+at, lost, body, err, fmt.Sprintf("the gap at %d (lost up to %d)", at, lost))
		}
		if _, drawn := removals[at]; !drawn {
			removals[at] = max(0, r.IntN(6)-2)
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
	ended, stopped bool
}

type mailboxEntry struct {
	number uint64
	word   int
}

type ownersCase struct {
	r         *rand.Rand
	js        jetstream.JetStream
	reads     nats.JetStreamContext
	session   string
	words     []owedWord
	index     map[string]int
	entries   []mailboxEntry
	late      []*nats.Msg
	processes [2]*sliceProcess
	owner     *sliceProcess
	nested    bool
	calm      bool
	requests  int
	steps     []string
	fault     string
}

func newOwnersCase(number uint64, js jetstream.JetStream, reads nats.JetStreamContext) *ownersCase {
	c := &ownersCase{r: rand.New(rand.NewPCG(number, 0)), js: js, reads: reads, session: fmt.Sprintf("case-%d", number), index: map[string]int{}}
	words, err := owedWords(c.r, c.session, 1+c.r.IntN(8))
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
	indent := ""
	if c.nested {
		indent = "    "
	}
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
	for range 1 + c.r.IntN(4) {
		if c.fault == "" {
			c.turn(c.r.IntN(2))
		}
	}
	if c.fault == "" {
		c.calm = true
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

func (c *ownersCase) turn(n int) {
	p := c.processes[n]
	if p == nil || p.ended || c.oneIn(3) {
		c.take(n)
	} else if p != c.owner {
		c.say("%s goes on, and does not know that it lost the slice", p.name)
	}
	c.run(c.processes[n], 1+c.r.IntN(4))
}

// take gives the slice to a process, which starts from some earlier state of the session's row: with the
// word after the entry that the row names.
func (c *ownersCase) take(n int) {
	var row mailboxEntry
	row.word = -1
	if len(c.entries) > 0 && !c.oneIn(3) {
		row = c.entries[len(c.entries)-1]
		if c.oneIn(2) {
			row = c.entries[c.r.IntN(len(c.entries))]
		}
	}
	p := c.processes[n]
	how := "with the writer it had"
	if p == nil || p.ended || c.oneIn(2) {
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
	c.owner, p.next = p, row.word+1
	c.say("%s takes the slice %s; its row names %s", p.name, how, c.entry(row.number))
	p.w.Known(c.session, row.number, time.Now().UnixNano())
}

func (c *ownersCase) run(p *sliceProcess, words int) {
	for words > 0 && !p.ended && p.next < len(c.words) && c.fault == "" {
		batch := min(1+c.r.IntN(3), words, len(c.words)-p.next)
		words -= batch
		from, left, done := p.next, batch, make(chan struct{})
		for i := from; i < from+batch; i++ {
			p.w.Send(c.words[i].copy, c.words[i].message, func(got Result) {
				c.result(p, i, got)
				if left--; left == 0 || p.ended {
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
	if got.Answer.Outcome != Stored {
		p.ended = true
		c.say("%s ends at %s: %v", p.name, word.shown, got.Err)
		if !p.stopped && c.owner == p {
			c.fail("the owner holds a session that lost nothing")
		}
		return
	}
	p.next = i + 1
	c.say("%s has %s reported as stored, as %s", p.name, word.shown, c.entry(got.Answer.Seq))
	if !c.stands(i) {
		c.fail("a word is reported as stored and stands nowhere")
	}
	named := slices.IndexFunc(c.entries, func(e mailboxEntry) bool { return e.number == got.Answer.Seq })
	if named < 0 {
		c.fail("a result names an entry that does not stand")
	} else if entry := c.words[c.entries[named].word].copy; got.Header.MessageID != entry.MessageID || got.Header.Change != entry.Change || got.Header.Kind != entry.Kind {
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

// stands says whether the session has word i: as an entry, which for a removal can be of any stay, or as mail
// that a gap of its stay counts as lost.
func (c *ownersCase) stands(i int) bool {
	word := c.words[i]
	return c.removalShown(i) || slices.ContainsFunc(c.entries, func(e mailboxEntry) bool {
		entry := c.words[e.word]
		return e.word == i || !word.gap() && entry.gap() && entry.copy.Change == word.copy.Change && entry.lost >= word.message.Seq
	})
}

// removalShown says whether word i is a removal that an entry of any stay shows already, under the same id.
func (c *ownersCase) removalShown(i int) bool {
	word := c.words[i].copy
	return word.Kind == native.SessionMailCopyKindProjectRemoved && slices.ContainsFunc(c.entries, func(e mailboxEntry) bool {
		return c.words[e.word].copy.MessageID == word.MessageID
	})
}

// store checks each write that the server takes. A removal that an earlier stay's entry shows already can be
// stored once more for its own stay, and then in any place: its reader knows it by its id.
func (c *ownersCase) store(who string, msg *nats.Msg) (*jetstream.PubAck, error) {
	i := c.index[msg.Header.Get(native.HeaderMessageID)+msg.Header.Get(native.HeaderChange)]
	word := c.words[i]
	ack, err := c.js.PublishMsg(context.Background(), msg, jetstream.WithRetryAttempts(0))
	if err != nil {
		c.say("%s %s is refused", who, word.shown)
		return ack, err
	}
	shown, twice, newest := c.removalShown(i), false, -1
	for _, e := range c.entries {
		twice, newest = twice || e.word == i, max(newest, e.word)
	}
	c.entries = append(c.entries, mailboxEntry{ack.Sequence, i})
	c.say("%s %s is stored as %s", who, word.shown, c.entry(ack.Sequence))
	switch {
	case newest >= 0 && c.words[newest].copy.Change > word.copy.Change:
		c.fail("a word of an older stay is stored behind a newer stay (twice: %t)", twice)
	case twice && word.gap():
		c.fail("a gap stands twice")
	case twice:
		c.fail("a word stands twice")
	case newest > i && !shown:
		c.fail("a word is stored behind a later one")
	}
	for earlier := range i {
		if !c.stands(earlier) {
			c.fail("a word is stored before an earlier one that stands nowhere")
		}
	}
	return ack, nil
}

func (c *ownersCase) landLate() {
	msg := c.late[0]
	c.late = c.late[1:]
	_, _ = c.store("late, the write of", msg)
}

func (c *ownersCase) otherProcess(p *sliceProcess, when string) {
	if c.nested || c.calm || c.fault != "" {
		return
	}
	c.say("%s:", when)
	n := 0
	if c.processes[0] == p {
		n = 1
	}
	c.nested = true
	c.turn(n)
	c.nested = false
}

func (c *ownersCase) read(p *sliceProcess) error {
	if c.requests++; c.calm || c.requests > 60 {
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
	if c.requests++; c.calm || c.requests > 60 || c.fault != "" {
		return c.store(who, msg)
	}
	shown := c.words[c.index[msg.Header.Get(native.HeaderMessageID)+msg.Header.Get(native.HeaderChange)]].shown
	if c.oneIn(4) {
		c.otherProcess(p, fmt.Sprintf("before %s's write of %s", p.name, shown))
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

func refusesWithANumber(err error) bool {
	_, numbered := refusedAt(err)
	return numbered
}

func (c *ownersCase) check() {
	var stored []mailboxEntry
	raw, err := c.reads.GetLastMsg("ENVOY_MAILBOXES", native.SessionMailboxPrefix+c.session+".*")
	for err == nil {
		var header native.CopyHeader
		if header, err = native.ParseCopyHeader(raw.Header); err != nil {
			break
		}
		stored = append(stored, mailboxEntry{raw.Sequence, c.index[header.MessageID+strconv.FormatUint(header.Change, 10)]})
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
		if !c.stands(i) {
			c.fail("a word stands nowhere at the end")
		}
	}
}
