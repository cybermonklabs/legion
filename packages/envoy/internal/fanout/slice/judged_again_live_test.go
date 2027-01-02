//go:build natslive && unix

package slice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/copywrite"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func standsNow() native.FanoutStop {
	return native.FanoutStop{Cause: native.FanoutStopHubRefused, Since: time.Now().UnixNano()}
}

func (r *rig) holdsOnly(session string, names map[string]rightsOf, want ...string) {
	r.t.Helper()
	if got := r.heldBy(session, names); !slices.Equal(got, want) {
		r.t.Errorf("the mailbox of %s holds\n%s\nwant\n%s", session, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestACopyThatWaitsOverAMoveIsJudgedAgain(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	outside, inside, replaced, heir := rig.name(0), rig.name(1), rig.name(2), rig.name(3)
	both, one, names := rig.twoRights("a session")
	byOutside, byInside := rig.listWith(outside, one), rig.listWith(inside, both)
	rig.handover(replaced, heir, nil)
	byHeir := rig.listWith(heir, one, topic)
	var private atomic.Pointer[visible.PrivateList]
	private.Store(&visible.PrivateList{State: visible.ListWhole})
	run := rig.served(rig.take("first"), withPrivateList(func() visible.PrivateList { return *private.Load() }))
	run.begin()
	stop := standsNow()
	run.Stand(stop)
	rig.stoppedFor(stop.Cause)

	beta := rig.issueEvent("BETA")
	acme := rig.issueEventOf("ACME", "comment.created",
		`{"id":"c1","author":{"kind":"user","id":"alice"},"body":"a plain reply","reply_block":{"node":"comment/1#b2","block_id":"b2","text":"a quoted secret"}}`)
	mail := rig.mail(replaced, "to the session that was replaced")
	narrowed := rig.listWith(inside, one)
	run.reads(narrowed)
	private.Store(&visible.PrivateList{State: visible.ListWhole, Projects: []string{"BETA"}})
	run.Move(func() {})
	rig.passed(narrowed)

	rig.holdsOnly(outside, names, fmt.Sprintf("message of %d by list %d under one", acme, byOutside))
	rig.holdsOnly(inside, names,
		fmt.Sprintf("message of %d by list %d under both", beta, byInside),
		fmt.Sprintf("message of %d by list %d under both", acme, byInside),
		fmt.Sprintf("project_removed BETA of %d by list %d under one", narrowed, narrowed))
	rig.holdsOnly(heir, names, fmt.Sprintf("message of %d by list %d under one", mail, byHeir))
	if t.Failed() {
		return
	}
	raw, err := rig.raw.GetMsg(native.MailboxStream, rig.copies(outside)[0].seq, nats.Context(rig.ctx))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw.Data, []byte("a plain reply")) || bytes.Contains(raw.Data, []byte("a quoted secret")) {
		t.Errorf("the copy of the event that quotes is %s, want its text without the quote", raw.Data)
	}
}

func TestACopyThatWaitsOverAMoveWaitsForTheListOfTheNewConnections(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	late, live := rig.name(0), rig.name(1)
	_, one, names := rig.twoRights("a session")
	byLate, byLive := rig.listWith(late, one, "notifications.dispatch.issue.BETA.>", "notifications.dispatch.issue.ACME.>"), rig.listWith(live, one, "notifications.dispatch.issue.GAMMA.>")
	var private atomic.Pointer[visible.PrivateList]
	unread := &visible.PrivateList{State: visible.ListUnread}
	private.Store(unread)
	turns := make(chan uint64, 2)
	var judged atomic.Int32
	run := rig.served(rig.take("first"), func(cfg *Config, d *Dependencies) {
		withPrivateList(func() visible.PrivateList {
			list := *private.Load()
			if list.State == visible.ListWhole {
				judged.Add(1)
			}
			return list
		})(cfg, d)
		joins := d.Marked
		d.Marked = func(session string, mark native.FanoutBehind, turn uint64) {
			joins(session, mark, turn)
			select {
			case turns <- turn:
			default:
			}
		}
	})
	run.readable = func() bool { return private.Load().State == visible.ListWhole }
	run.begin()
	beta, acme := rig.issueEvent("BETA"), rig.issueEvent("ACME")
	if mark := rig.markOf(late); mark.LogSeq != beta {
		t.Fatalf("the session that waits for the list is marked at message %d, want %d", mark.LogSeq, beta)
	}
	turn := testwait.Receive(t, "the pass to be asked for the session", turns)
	run.OwedAnew(late, turn)
	if again := testwait.Receive(t, "the pass to be asked anew", turns); again != turn+1 {
		t.Fatalf("the pass was asked anew for turn %d after turn %d", again, turn)
	}
	stop := standsNow()
	run.Stand(stop)
	rig.stoppedFor(stop.Cause)
	run.reads(acme)
	private.Store(&visible.PrivateList{State: visible.ListWhole})
	testwait.Until(t, "the pass to judge both messages that the session is owed", func() (int32, bool) { n := judged.Load(); return n, n >= 2 })
	gamma := rig.issueEvent("GAMMA")
	run.reads(gamma)

	private.Store(unread)
	run.Move(func() {})
	run.looksOn()
	rig.holdsOnly(late, names)
	rig.holdsOnly(live, names)
	if t.Failed() {
		return
	}
	if mark := rig.markOf(live); mark.LogSeq != gamma || mark.Reason != native.FanoutBehindRightsNotReadable {
		t.Errorf("the copy that waited is marked with %+v, want message %d for its rights", mark, gamma)
	}
	private.Store(&visible.PrivateList{State: visible.ListWhole, Projects: []string{"BETA", "GAMMA"}})
	mail := rig.mail(live, "after the list was read")
	rig.passed(mail)
	for _, session := range []string{late, live} {
		testwait.Until(t, "the mark of "+session+" to end", func() (bool, bool) {
			has := rig.hasMark(session)
			return has, !has
		})
	}
	rig.holdsOnly(late, names, fmt.Sprintf("message of %d by list %d under one", acme, byLate))
	rig.holdsOnly(live, names, fmt.Sprintf("message of %d by list %d under one", mail, byLive))
}

// unansweredCopies gives no answer to a write before its end, stores it only for one session, and takes it no more
// after its end, as the connections of the program do.
type unansweredCopies struct {
	jetstream.JetStream
	stores  string
	before  *sync.Map
	written chan struct{}
	over    chan struct{}
}

func (u unansweredCopies) PublishMsg(ctx context.Context, msg *nats.Msg, options ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	select {
	case <-u.over:
		if _, was := u.before.Load(msg.Subject + string(msg.Data)); was {
			return nil, errors.New("the slice has other connections")
		}
		return u.JetStream.PublishMsg(ctx, msg, options...)
	default:
	}
	u.before.Store(msg.Subject+string(msg.Data), true)
	if strings.HasPrefix(msg.Subject, native.SessionMailboxPrefix+u.stores+".") {
		if _, err := u.JetStream.PublishMsg(ctx, msg, options...); err != nil {
			return nil, err
		}
	}
	u.written <- struct{}{}
	<-u.over
	return nil, nats.ErrTimeout
}

func TestACopyWithoutAnAnswerAtAMoveCountsWhereItStandsAndIsElseJudgedAgain(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	stored, absent := rig.name(0), rig.name(1)
	_, one, names := rig.twoRights("a session")
	byStored, byAbsent := rig.listWith(stored, one), rig.listWith(absent, one)
	var private atomic.Pointer[visible.PrivateList]
	private.Store(&visible.PrivateList{State: visible.ListWhole})
	js := unansweredCopies{JetStream: rig.js, stores: stored, before: new(sync.Map), written: make(chan struct{}, 2), over: make(chan struct{})}
	writer := closedAtTheEnd(t, copywrite.New(js, copywrite.Config{MailboxID: rig.mailboxID, QuietOpen: 2}))
	run := rig.served(rig.take("first"), func(cfg *Config, d *Dependencies) {
		withPrivateList(func() visible.PrivateList { return *private.Load() })(cfg, d)
		d.Writer = writer
	})
	run.begin()
	beta := rig.issueEvent("BETA")
	for range 2 {
		testwait.Receive(t, "a write without an answer", js.written)
	}
	private.Store(&visible.PrivateList{State: visible.ListWhole, Projects: []string{"BETA"}})
	run.Move(func() { close(js.over) })
	testwait.Until(t, "the row to name the copy that stands", func() (uint64, bool) {
		row, _ := rig.row(stored)
		return row.LogSeq, row.LogSeq == beta
	})
	acme := rig.issueEvent("ACME")
	rig.passed(acme)
	for _, session := range []string{stored, absent} {
		testwait.Until(t, "the copy of message "+jsonNumber(acme)+" for "+session, func() (int, bool) { made := rig.madeOf(session, acme); return made, made > 0 })
	}
	rig.holdsOnly(stored, names, fmt.Sprintf("message of %d by list %d under one", beta, byStored), fmt.Sprintf("message of %d by list %d under one", acme, byStored))
	rig.holdsOnly(absent, names, fmt.Sprintf("message of %d by list %d under one", acme, byAbsent))
}

func closedAtTheEnd(t *testing.T, writer *copywrite.Writer) *copywrite.Writer {
	t.Cleanup(func() {
		ended, end := context.WithCancel(context.Background())
		end()
		_ = writer.Close(ended)
	})
	return writer
}

type gatedCopies struct {
	jetstream.JetStream
	reached chan struct{}
	open    chan struct{}
}

func (g gatedCopies) PublishMsg(ctx context.Context, msg *nats.Msg, options ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	select {
	case g.reached <- struct{}{}:
	default:
	}
	select {
	case <-g.open:
		return g.JetStream.PublishMsg(ctx, msg, options...)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestAStopTakesBackTheCopiesInTheWritersQueue(t *testing.T) {
	for name, stops := range map[string]func(*rig, *running) (cause string, end func()){
		"a stand": func(_ *rig, run *running) (string, func()) {
			stop := standsNow()
			run.Stand(stop)
			return stop.Cause, func() { run.Move(func() {}) }
		},
		"a sign of loss": func(rig *rig, _ *running) (string, func()) {
			note := rig.otherSign(rig.slice+1, native.FanoutSign{Store: rig.mailboxID, Seq: 1, PublicationDigest: messageID, StoredAt: 1})
			return native.FanoutStopSignNote, func() { rig.endSign(rig.slice+1, note) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newRig(t)
			written, queued := rig.name(0), rig.name(1)
			rig.list(written)
			rig.list(queued)
			gate := gatedCopies{JetStream: rig.js, reached: make(chan struct{}, 1), open: make(chan struct{})}
			writer := closedAtTheEnd(t, copywrite.New(gate, copywrite.Config{MailboxID: rig.mailboxID, QuietOpen: 1}))
			run := rig.runner(rig.start("first"), func(_ *Config, d *Dependencies) { d.Writer = writer })
			sent := make(chan struct{}, 1)
			run.holds.beforeCopy = func(session string, _ uint64) {
				if session == queued {
					select {
					case sent <- struct{}{}:
					default:
					}
				}
			}
			run.begin()
			under := rig.mail(written, "under way")
			testwait.Receive(t, "the copy that fills the writer's limit", gate.reached)
			first, second := rig.mail(queued, "first"), rig.mail(queued, "second")
			testwait.Receive(t, "the copy that waits in the writer", sent)
			run.reads(second)
			cause, end := stops(rig, run)
			rig.stoppedFor(cause)
			close(gate.open)
			testwait.Until(t, "the copy that was under way", func() (int, bool) { made := rig.madeOf(written, under); return made, made == 1 })
			run.looksOn()
			if got := sourcesOf(rig.copies(queued)); len(got) != 0 {
				t.Fatalf("while the slice stands still the writer stored copies of %v from its queue", got)
			}
			end()
			rig.passed(second)
			if got, want := sourcesOf(rig.copies(queued)), []uint64{first, second}; !slices.Equal(got, want) {
				t.Errorf("after the stop the mailbox holds %v, want %v", got, want)
			}
		})
	}
}

// gatedMailbox lets the copies for every other session through.
type gatedMailbox struct {
	gatedCopies
	session string
}

func (g gatedMailbox) PublishMsg(ctx context.Context, msg *nats.Msg, options ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	if name, _ := mailboxSession(msg.Subject); name != g.session {
		return g.JetStream.PublishMsg(ctx, msg, options...)
	}
	return g.gatedCopies.PublishMsg(ctx, msg, options...)
}

type askedWriter struct {
	Writer
	busy chan struct{}
}

func (w askedWriter) Known(session string, seq uint64, at int64) bool {
	taken := w.Writer.Known(session, seq, at)
	if !taken {
		select {
		case w.busy <- struct{}{}:
		default:
		}
	}
	return taken
}

func TestASliceTakenAgainWaitsForTheCopyThatItsEarlierRunGaveTheWriter(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	held, other := rig.name(0), rig.name(1)
	rig.list(held)
	rig.list(other)
	gate := gatedMailbox{gatedCopies{JetStream: rig.js, reached: make(chan struct{}, 1), open: make(chan struct{})}, held}
	writer := askedWriter{closedAtTheEnd(t, copywrite.New(gate, copywrite.Config{MailboxID: rig.mailboxID, QuietOpen: 2})), make(chan struct{}, 1)}
	ofTheProcess := func(_ *Config, d *Dependencies) { d.Writer = writer }
	first := rig.runner(rig.take("first"), ofTheProcess)
	first.begin()
	one := rig.mail(held, "one")
	testwait.Receive(t, "the write that the gate holds", gate.reached)
	first.stop()
	rig.runner(rig.take("first"), ofTheProcess).begin()
	testwait.Receive(t, "the writer to refuse the number of the session with a copy under way", writer.busy)
	beside := rig.mail(other, "beside it")
	testwait.Until(t, "the copy for another session meanwhile", func() (int, bool) { made := rig.madeOf(other, beside); return made, made == 1 })
	close(gate.open)
	two := rig.mail(held, "two")
	rig.passed(two)
	if got, want := sourcesOf(rig.copies(held)), []uint64{one, two}; !slices.Equal(got, want) {
		t.Errorf("the mailbox of the session with the copy under way holds copies of %v, want %v", got, want)
	}
}
