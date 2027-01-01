//go:build natslive && unix

package slice

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestAFirstListCountsFromTheFirstDirectMailThatWaited(t *testing.T) {
	rig := newRig(t)
	waiting, quiet, late := rig.name(0), rig.name(1), rig.name(2)
	rig.mail(late, "ended before the first list")
	begun := rig.mail(rig.foreign(), "the first message that stands")
	rig.endLogBelow(begun)
	dispatch, err := native.DispatchAgentSubject("ACME", waiting)
	if err != nil {
		t.Fatal(err)
	}
	mail := []string{jsonNumber(rig.mail(waiting, "one")), jsonNumber(rig.publish(dispatch, "two")), jsonNumber(rig.mail(waiting, "three"))}
	counted := make(map[string]native.FanoutBehind)
	var mu sync.Mutex
	run := rig.served(rig.take("first"), nil)
	run.holds.beforeCompare = func(session string) {
		mark, _, err := rig.states.ReadBehind(rig.ctx, rig.slice, session)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		defer mu.Unlock()
		counted[session] = mark
	}
	looked := make(chan string, 8)
	run.holds.afterCount = func(session string) { looked <- session }
	run.begin()
	want := map[string][]string{waiting: mail}
	sessions := []string{waiting, quiet, late}
	for _, session := range sessions {
		rig.list(session)
		testwait.Receive(t, "the count of the mail that waits for "+session, looked)
	}
	for _, session := range sessions {
		want[session] = append(want[session], jsonNumber(rig.mail(session, "after its first list")))
	}
	for session, entries := range want {
		rig.untilEntries(session, entries...)
	}
	mu.Lock()
	defer mu.Unlock()
	mark, ok := counted[waiting]
	if len(counted) != 1 || !ok || mark.NewSession == nil {
		t.Fatalf("the counts were stored for %v, want one mark, of %s", counted, waiting)
	}
	if agent, dispatch := mark.NewSession.Counts[0], mark.NewSession.Counts[1]; agent.Count != 2 || dispatch.Count != 1 || mark.NewSession.LogFirst != begun {
		t.Errorf("the mark counts %+v and the log's first number %d, want 2 and 1 messages and %d", mark.NewSession.Counts, mark.NewSession.LogFirst, begun)
	}
}

func TestWaitingMailThatEndsBeforeItsTurnIsToldBeforeTheFirstCopy(t *testing.T) {
	for _, takeover := range []bool{false, true} {
		t.Run(fmt.Sprintf("takeover %v", takeover), func(t *testing.T) {
			rig := newRig(t)
			hurt, whole := rig.name(0), rig.name(1)
			ended := rig.mail(hurt, "ends before its turn")
			mail := map[string][]string{hurt: {jsonNumber(rig.mail(hurt, "stands"))}, whole: {jsonNumber(rig.mail(whole, "stands"))}}
			run := rig.served(rig.take("first"), nil)
			due, release := make(chan string, 8), make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			run.holds.beforeCompare = func(session string) {
				due <- session
				<-release
			}
			run.begin()
			rig.list(hurt)
			rig.list(whole)
			testwait.Receive(t, "the first look at the waiting mail", due)
			testwait.Receive(t, "the second look at the waiting mail", due)
			passing := rig.mail(rig.foreign(), "passes both lists")
			rig.passed(passing)
			rig.endLogBelow(ended + 1)
			if takeover {
				run.passes()
				run.kill()
				once.Do(func() { close(release) })
				testwait.Receive(t, "the first owner to end", run.ended)
				run = rig.served(rig.take("second"), nil)
				run.begin()
			}
			once.Do(func() { close(release) })
			for session := range mail {
				mail[session] = append(mail[session], jsonNumber(rig.mail(session, "after the look")))
			}
			rig.untilEntries(hurt, slices.Insert(mail[hurt], 0, native.FanoutGapBeforeFirstCopy)...)
			rig.untilEntries(whole, mail[whole]...)
			if gaps := gapsOf(t, rig, hurt); len(gaps) != 1 || gaps[0].LastLostLogSeq != ended {
				t.Errorf("the gaps are %+v, want one that names message %d, below the first waiting copy", gaps, ended)
			}
		})
	}
}

func (r *rig) mailMany(session string, count int) (last uint64) {
	r.t.Helper()
	subject := contracts.AgentTopicPrefix + session
	acks := make([]nats.PubAckFuture, count)
	for i := range acks {
		text := fmt.Sprintf("many-%d", i)
		body, err := json.Marshal(listenerwire.Envelope{EventID: text, Source: "agent", SourceEventID: text, Topic: subject, DedupeKey: text, IssuedAt: time.Now().UnixMilli(), PayloadSummary: text, TraceID: text})
		if err != nil {
			r.t.Fatal(err)
		}
		if acks[i], err = r.raw.PublishMsgAsync(&nats.Msg{Subject: subject, Data: body}); err != nil {
			r.t.Fatal(err)
		}
	}
	for _, ack := range acks {
		select {
		case stored := <-ack.Ok():
			last = max(last, stored.Sequence)
		case err := <-ack.Err():
			r.t.Fatal(err)
		case <-r.ctx.Done():
			r.t.Fatal(r.ctx.Err())
		}
	}
	return last
}

func TestARiseOfTheLogsFirstNumberTellsALossOnlyAboveAThousandWaitingMessages(t *testing.T) {
	rig := newRig(t)
	many, few := rig.name(0), rig.name(1)
	first := rig.mail(rig.foreign(), "ends beside the waiting mail")
	one := rig.mail(few, "waits alone")
	rig.mailMany(many, countedMail+1)
	run := rig.runner(rig.take("first"), nil)
	marks := tellMarks(&run.d)
	due, release := make(chan string, 8), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	run.Runner = New(run.cfg, run.d)
	run.holds.beforeCompare = func(session string) {
		due <- session
		<-release
	}
	run.begin()
	rig.list(many)
	rig.list(few)
	testwait.Receive(t, "the first look at the waiting mail", due)
	testwait.Receive(t, "the second look at the waiting mail", due)
	rig.endLogBelow(first + 1)
	once.Do(func() { close(release) })
	for range 2 {
		m := testwait.Receive(t, "a start to reach the old-log pass", marks)
		want := map[string]int{many: 1}[m.session]
		if m.session == few && m.mark.LogSeq != one {
			t.Errorf("%s starts at %d, want %d", few, m.mark.LogSeq, one)
		}
		if got := testwait.Until(t, "the gap of a start", func() (int, bool) {
			got := len(gapsOf(t, rig, m.session))
			return got, got >= want
		}); got != want {
			t.Errorf("%s was told %d gaps after the log's first number rose, want %d", m.session, got, want)
		}
	}
	if _, err := rig.raw.GetMsg(bus.Stream, one, nats.Context(rig.ctx)); err != nil {
		t.Fatal(err)
	}
}
