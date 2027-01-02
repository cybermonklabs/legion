package driver

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestALeaveEndsASlowCome(t *testing.T) {
	d, err := New(Config{Servers: []string{"nats://127.0.0.1:1"}, Sessions: 3, Out: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	came := make(chan error, 1)
	go func() { came <- d.Come(time.Hour) }()
	testwait.UntilPolling(t, time.Millisecond, "the first session to come", func() (State, bool) {
		state := d.State()
		return state, state.Here == 1
	})
	left := make(chan error, 1)
	go func() { left <- d.Leave() }()
	if err := testwait.Receive(t, "the leave to end", left); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the come to end", came); err == nil {
		t.Error("the come does not say that not all came")
	}
	if state := d.State(); state.Here != 0 {
		t.Fatalf("after the leave %d sessions are here", state.Here)
	}
	if err := d.End(); err != nil {
		t.Fatal(err)
	}
}

func TestTheRecordIsWholeOnceEndHasAnswered(t *testing.T) {
	out := t.TempDir()
	d, err := New(Config{Servers: []string{"nats://127.0.0.1:1"}, Sessions: 3, Out: out, Word: "w"})
	if err != nil {
		t.Fatal(err)
	}
	isOver := false
	server := httptest.NewServer(d.Handler(func() { isOver = true }))
	if _, err := Tell(testwait.Context(t), strings.TrimPrefix(server.URL, "http://"), "w", AskEnd, Ask{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, MachineFile)); err != nil {
		t.Errorf("the record lacks its last file: %v", err)
	}
	if server.Close(); !isOver {
		t.Error("nobody hears that the driver has ended")
	}
	if err := d.End(); err != nil {
		t.Fatal(err)
	}
}

func TestASessionThatEndsAndComesAgainInOneMomentIsHere(t *testing.T) {
	d, err := New(Config{Servers: []string{"nats://127.0.0.1:1"}, Sessions: 20, Out: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Come(0); err != nil {
		t.Fatal(err)
	}
	for _, s := range d.sessions {
		s.changes = []change{{list: fanouttest.ReplayList{Kind: fanouttest.OwnEndKind}}, {list: fanouttest.ReplayList{Topics: []string{"notifications.ci.failure"}}}}
		s.listed(native.SessionListResult{List: &native.SessionList{}})
	}
	if err := d.Play(time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	testwait.UntilPolling(t, time.Millisecond, "each session to be here again after its end", func() (here int, all bool) {
		for _, s := range d.sessions {
			s.turn.Lock()
			if s.isHere() && len(s.day) == 1 {
				here++
			}
			s.turn.Unlock()
		}
		return here, here == len(d.sessions)
	})
	if err := d.End(); err != nil {
		t.Fatal(err)
	}
}

type played struct {
	*Driver
	*session
	t   *testing.T
	out string
}

func returned(t *testing.T) *played {
	t.Helper()
	out := t.TempDir()
	d, err := New(Config{Servers: []string{"nats://127.0.0.1:1"}, Sessions: 1, Out: out})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := errors.Join(d.Leave(), d.Come(0)); err != nil {
			t.Fatal(err)
		}
	}
	return &played{d, d.sessions[0], t, out}
}

func (p *played) reads(mailbox string, more uint64, seqs ...uint64) {
	p.t.Helper()
	page := native.SessionMailPage{MailboxID: mailbox, RetryAfterMs: more}
	for _, seq := range seqs {
		page.Copies = append(page.Copies, native.SessionMailCopy{Session: p.name, Seq: seq, LogSeq: seq, MessageID: fmt.Sprint(mailbox, seq)})
	}
	p.paged(page, time.Now())
	for _, c := range page.Copies {
		item := nativeclient.Item{Mail: &nativeclient.SessionItem{Message: &nativeclient.SessionMessage{Mail: c}}}
		if err := p.Give(p.t.Context(), item, func(nativeclient.Answer) uint64 { return 0 }); err != nil {
			p.t.Fatal(err)
		}
	}
}

func (p *played) confirms(mailbox string, seq uint64) {
	p.receipted(native.SessionPlaces{MailboxID: mailbox, Places: map[string]native.SessionPlace{p.name: {Seq: seq}}}, nil, time.Now())
}

func (p *played) rows(name string) (all []map[string]string) {
	p.t.Helper()
	if err := p.End(); err != nil {
		p.t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(p.out, name))
	if err != nil {
		p.t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	names := strings.Split(lines[0], "\t")
	for _, line := range lines[1:] {
		row := map[string]string{}
		for i, value := range strings.Split(line, "\t") {
			row[names[i]] = value
		}
		all = append(all, row)
	}
	return all
}

func TestAReceiptClosesTheMessagesOfItsOwnMailboxAlone(t *testing.T) {
	p := returned(t)
	p.reads("a", 0, 1, 500)
	p.confirms("a", 1)
	p.reads("b", 0, 1, 2, 3)
	p.confirms("b", 1)
	if open := p.State().Returning; open != 1 {
		t.Errorf("%d sessions are returning, and one waits for the receipts of 2 and 3", open)
	}
	p.confirms("b", 2)
	p.confirms("a", 500)
	if len(p.open) != 1 || p.open[0].id != "b3" {
		t.Errorf("the messages without a receipt are %v, want b3 alone", p.open)
	}
	p.confirms("b", 3)
	if open := p.State().Returning; open != 0 {
		t.Errorf("%d sessions are returning, and all mail of the new mailbox has its receipt", open)
	}
}

func TestAReturnHasAllItsMailWhenTheLastMessageThatWaitedComes(t *testing.T) {
	for with, run := range map[string]struct {
		plays func(*played)
		last  string
	}{
		"an empty last page": {func(p *played) {
			p.reads("a", 1000, 7)
			p.confirms("a", 7)
			if open := p.State().Returning; open != 1 {
				p.t.Errorf("%d sessions are returning, and the service has named more mail for one", open)
			}
			p.reads("a", 0)
		}, "a7"},
		"a mailbox made anew": {func(p *played) {
			p.reads("a", 0, 7)
			p.reads("b", 0, 3)
			p.confirms("b", 3)
		}, "b3"},
	} {
		t.Run(with, func(t *testing.T) {
			p := returned(t)
			run.plays(p)
			if open := p.State().Returning; open != 0 {
				t.Errorf("%d sessions are returning, and all mail has its receipt", open)
			}
			got := map[string]string{}
			for _, row := range p.rows(MessagesFile) {
				got[row["message_id"]] = row["got_ns"]
			}
			if rows := p.rows(ReturnsFile); len(rows) != 1 || got[run.last] == "" || rows[0]["all_ns"] != got[run.last] || rows[0]["receipt_ns"] == "" {
				t.Errorf("the returns are %v, want one that has all its mail when %s came, at %s, and its receipt", rows, run.last, got[run.last])
			}
		})
	}
}

func TestAReturnWaitsForTheMailThatIsGivenAgain(t *testing.T) {
	p := returned(t)
	again := native.SessionGivenCopy{GivenAt: 5, SessionMailCopy: native.SessionMailCopy{Session: p.name, Seq: 3, LogSeq: 3, MessageID: "again"}}
	p.paged(native.SessionMailPage{MailboxID: "a", GivenAgain: []native.SessionGivenCopy{again}}, time.Now())
	item := nativeclient.Item{Mail: &nativeclient.SessionItem{Message: &nativeclient.SessionMessage{Mail: again.SessionMailCopy, GivenAt: again.GivenAt}}}
	if err := p.Give(t.Context(), item, func(nativeclient.Answer) uint64 { return 0 }); err != nil {
		t.Fatal(err)
	}
	if open := p.State().Returning; open != 1 {
		t.Errorf("%d sessions are returning, and mail that is given again has no receipt yet", open)
	}
	p.receipted(native.SessionPlaces{MailboxID: "a"}, []native.SessionGivenID{{GivenAt: 5, Session: p.name, Seq: 3}}, time.Now())
	if open := p.State().Returning; open != 0 {
		t.Errorf("%d sessions are returning, and all mail has its receipt", open)
	}
	if rows := p.rows(ReturnsFile); len(rows) != 1 || rows[0]["all_ns"] == "" || rows[0]["receipt_ns"] == "" {
		t.Errorf("the returns are %v, want one with its mail and its receipt", rows)
	}
}

func TestASessionOwesItsEndUntilTheReadServiceHasEndedItsList(t *testing.T) {
	p := returned(t)
	isOwed := func() bool {
		p.session.turn.Lock()
		defer p.session.turn.Unlock()
		return p.owesEnd
	}
	p.follow([]string{"a"})
	if err := errors.Join(p.Leave(), p.takes(fanouttest.ReplayList{Kind: fanouttest.OwnEndKind})); err != nil {
		t.Fatal(err)
	}
	isGone := func() {
		t.Helper()
		testwait.UntilPolling(t, time.Millisecond, "the session to go", func() (State, bool) { return p.State(), p.State().Here == 0 })
	}
	if err := errors.Join(p.Come(0), p.Leave()); err != nil || !isOwed() {
		t.Fatalf("the session left before it had its list, and owes its end: %t (%v)", isOwed(), err)
	}
	if err := p.Come(0); err != nil {
		t.Fatal(err)
	}
	p.listed(native.SessionListResult{List: &native.SessionList{}})
	if isGone(); !isOwed() {
		t.Error("the read service has not answered the end, and the session owes none")
	}
	if err := p.Come(0); err != nil {
		t.Fatal(err)
	}
	p.listed(native.SessionListResult{List: &native.SessionList{}, Status: native.SessionListStatusEnded})
	if isGone(); isOwed() || len(p.follows) != 0 {
		t.Errorf("the read service has ended the list, and the session owes its end: %t, and follows %q", isOwed(), p.follows)
	}
	isTold := false
	for _, row := range p.rows(WordsFile) {
		isTold = isTold || row["word"] == "not ended"
	}
	if !isTold {
		t.Error("the record does not say that an end did not get through")
	}
}

func TestATopicStaysWhereAFollowOfItWaits(t *testing.T) {
	for with, news := range map[string]nativeclient.SessionNews{
		"taken off": {TakenOff: []nativeclient.TopicNotice{{Topic: "a", Reason: "no_right"}}},
		"refused":   {Refused: []nativeclient.TopicRefusal{{Topic: "a", Reason: "no_right"}}},
	} {
		t.Run(with, func(t *testing.T) {
			p := returned(t)
			p.follow([]string{"a"})
			p.Save(t.Context(), news, func(error) {})
			p.WholeList(t.Context(), func(all []nativeclient.TopicChange, isKnown bool, err error) {
				if len(all) != 1 || all[0].Topic != "a" || !isKnown || err != nil {
					t.Errorf("the session names %v, %t (%v), and its follow of a waits", all, isKnown, err)
				}
				if p.mu.TryLock() {
					p.mu.Unlock()
					t.Error("a change of the day can come before the whole list")
				}
			})
			if err := p.End(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestACommandAfterTheEndIsRefused(t *testing.T) {
	p := returned(t)
	if err := p.End(); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{AskCome: p.Come(0), AskPlay: p.Play(time.Now()), AskSend: p.Send(t.Context(), 1)} {
		if !errors.Is(err, errOver) {
			t.Errorf("%s after the end says %v", name, err)
		}
	}
	if here := p.State().Here; here != 0 {
		t.Errorf("%d sessions came after the end", here)
	}
}

type silentLog struct{ jetstream.JetStream }

func (silentLog) PublishAsync(string, []byte, ...jetstream.PublishOpt) (jetstream.PubAckFuture, error) {
	return noAnswer{}, nil
}

type noAnswer struct{ jetstream.PubAckFuture }

func (noAnswer) Ok() <-chan *jetstream.PubAck { return nil }

func (noAnswer) Err() <-chan error { return nil }

func TestASendEndsWhereTheLogDoesNotAnswer(t *testing.T) {
	p := returned(t)
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		if err := p.sends(t.Context(), silentLog{}, p.sessions); err == nil || time.Since(began) != sentWithin {
			t.Errorf("the send ended after %s with %v, want an error after %s", time.Since(began), err, sentWithin)
		}
	})
	if err := p.End(); err != nil {
		t.Fatal(err)
	}
}
