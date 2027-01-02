//go:build natslive && unix

package slice

import (
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	mail := []string{jsonNumber(rig.mail(waiting, "one")), jsonNumber(rig.publish(dispatch, "two"))}
	rig.publish(topic, "on the topic, from before its first list")
	mail = append(mail, jsonNumber(rig.mail(waiting, "three")))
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
		rig.list(session, topic)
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
