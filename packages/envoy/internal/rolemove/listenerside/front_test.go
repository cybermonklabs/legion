package listenerside

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolenotice"
)

func (f *fixture) leaderStartsAt(first uint64) (lift func()) {
	f.Helper()
	return f.intercept(func(subject, question string) (*nats.Msg, error) {
		switch subject {
		case "$JS.API.STREAM.MSG.GET." + bus.Stream:
			var asked struct {
				Seq uint64 `json:"seq"`
			}
			if err := json.Unmarshal([]byte(question), &asked); err != nil || asked.Seq >= first {
				return nil, err
			}
			return answerWith(noMessageFound)
		case "$JS.API.STREAM.INFO." + bus.Stream:
			info, err := f.js.StreamInfo(bus.Stream)
			if err != nil {
				return nil, err
			}
			return answerWith(fmt.Sprintf(`{"state":{"messages":%d,"first_seq":%d,"last_seq":%d}}`, info.State.LastSeq+1-first, first, info.State.LastSeq))
		}
		return nil, nil
	})
}

func TestAWholeLeaderGivesBackTheFrontThatADamagedOneLacked(t *testing.T) {
	for name, isWholeFirst := range map[string]bool{"after a whole reading": true, "in the very first reading": false} {
		t.Run(name, func(t *testing.T) {
			f := start(t)
			f.keep(envelope("publish.a", "event-a"))
			f.forward("ses_gone", envelope("publish.b", "event-b"))
			first := f.keep(envelope("publish.c", "event-c"))
			whole := func() {
				t.Helper()
				read := f.read()
				f.owes(read, "publish.a", "publish.b", "publish.c")
				if at := read.Positions[numberOf(reviewer)]; at.Listed != 3 || at.Read != 3 || len(read.Gaps) != 0 {
					t.Errorf("the position is %+v with the gaps %+v, want three messages and no gap", at, read.Gaps)
				}
			}
			if isWholeFirst {
				whole()
			}
			for range 2 {
				lift := f.leaderStartsAt(first)
				f.owes(f.read(), "publish.c")
				lift()
				whole()
			}
		})
	}
}

func TestAFrontThatIsReadAgainHidesNoUnreadableMessage(t *testing.T) {
	f := start(t)
	f.keep(envelope("publish.a", "event-a"))
	broken := f.keep(envelope("publish.b", "event-b"))
	first := f.keep(envelope("publish.c", "event-c"))
	f.owes(f.read(), "publish.a", "publish.b", "publish.c")
	lift := f.leaderStartsAt(first)
	f.owes(f.read(), "publish.c")
	lift()
	f.intercept(func(subject, question string) (*nats.Msg, error) {
		if subject == "$JS.API.STREAM.MSG.GET."+bus.Stream && question == fmt.Sprintf(`{"seq":%d}`, broken) {
			return answerWith(noMessageFound)
		}
		return nil, nil
	})
	read := f.read()
	f.owes(read, "publish.a", "publish.c")
	want := []rolemove.Gap{{Role: reviewer, Stream: bus.Stream, First: broken, Last: broken}}
	if at := read.Positions[numberOf(reviewer)]; at.Listed != 3 || at.Read != 2 || !slices.Equal(read.Gaps, want) {
		t.Errorf("the position is %+v with the gaps %+v, want the message %d named", at, read.Gaps, broken)
	}
}

func TestTheMarkBeforeACutoffCountsAlsoInAFrontThatIsReadAgain(t *testing.T) {
	f := start(t)
	done := f.keep(envelope("publish.a", "event-a"))
	late := f.keep(envelope("publish.b", "event-b"))
	f.mark(bus.KeptRoleCursor{Kept: done})
	mine := f.cut(logAt, 7, 0)
	first := f.mark(bus.KeptRoleCursor{Kept: late})
	f.owes(f.read(mine), "publish.b")
	lift := f.leaderStartsAt(first)
	if read := f.readSoon(mine); read.State != rolemove.ReadUnknown {
		t.Errorf("a leader that lacks the cutoff gives %d", read.State)
	}
	lift()
	f.owes(f.read(mine), "publish.b")
}

func TestAnEndStaysToldOnceTheEarlierOfTwoEqualNoticesExpires(t *testing.T) {
	f := start(t)
	log, err := f.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	log.Config.Duplicates = 100 * time.Millisecond
	if _, err := f.js.UpdateStream(&log.Config); err != nil {
		t.Fatal(err)
	}
	early := f.notice(nonceOfTheNotice, 1)
	kept := f.keep(envelope("publish.a", "event-a"))
	f.mark(bus.KeptRoleCursor{Claiming: kept, DeadLetter: string(rolenotice.Expired), Notice: beganOf(nonceOfTheNotice)})
	for late := early; late == early; {
		late = f.notice(nonceOfTheNotice, kept)
	}
	sent := sentBy(sessionSends, "publish.a")
	lift := f.leaderStartsAt(early + 1)
	f.hasEnded("the damaged leader has the later notice alone", asks{}, sent, true)
	lift()
	f.hasEnded("the whole leader has both", asks{}, sent, true)
	if err := f.js.PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Sequence: early + 1}); err != nil {
		t.Fatal(err)
	}
	f.hasEnded("the earlier notice has expired", asks{}, sent, true)
}

// TestTheNextReadingGoesOnBackWhereTheLeaderFellSilent has a lost front of two parts, and one message of the earlier part without an answer.
func TestTheNextReadingGoesOnBackWhereTheLeaderFellSilent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const last, unanswered = 2*readChunk + 1, 7
		var mu sync.Mutex
		asked := map[uint64]int{}
		first, isSilent := uint64(last), true
		side, err := newSide(silentListeners{}, func(ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
			switch {
			case !strings.HasSuffix(message.Subject, "."+bus.Stream):
				return emptyStream(message)
			case strings.Contains(message.Subject, ".INFO."):
				return answerWith(fmt.Sprintf(`{"state":{"messages":%d,"first_seq":%d,"last_seq":%d}}`, last+1-first, first, last))
			}
			var question struct {
				Seq uint64 `json:"seq"`
			}
			if err := json.Unmarshal(message.Data, &question); err != nil {
				return nil, err
			}
			mu.Lock()
			asked[question.Seq]++
			mu.Unlock()
			if isSilent && question.Seq == unanswered {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return answerWith(fmt.Sprintf(`{"message":{"subject":"other","seq":%d}}`, question.Seq))
		}, nil, rolemove.SideOptions{Group: contracts.CutoffRest, Now: time.Now, Private: silentList})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
		defer cancel()
		side.Read(ctx, rolemove.ReadRequest{})
		if len(asked) != 1 || asked[last] != 1 {
			t.Fatalf("the damaged leader is asked for %d messages, want the last alone", len(asked))
		}
		first = 1
		cut := side.Read(ctx, rolemove.ReadRequest{})
		if want := fmt.Sprintf("the log is read back to %d of 1", readChunk+1); cut.State != rolemove.ReadUnknown || !strings.Contains(cut.Cause, want) {
			t.Errorf("the reading is %d: %s, want none and %q", cut.State, cut.Cause, want)
		}
		clear(asked)
		isSilent = false
		next := side.Read(ctx, rolemove.ReadRequest{})
		if len(asked) != readChunk || asked[1] != 1 || asked[readChunk] != 1 {
			t.Errorf("the next reading asks for %d messages, want the first %d: %s", len(asked), readChunk, next.Cause)
		}
	})
}
