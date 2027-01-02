package service

import (
	"errors"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/oldlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/slice"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
)

type handed struct {
	oldlog.Slice
	took []uint64
	anew []uint64
}

func (h *handed) Owed(_ string, _ uint64, m route.Message, _ []route.Copy, _ func(error)) {
	h.took = append(h.took, m.Seq)
}

func (h *handed) OwedAnew(_ string, turn uint64) { h.anew = append(h.anew, turn) }

type everything struct{}

func (everything) Judge(route.Judgement) visible.Verdict {
	return visible.Verdict{Answer: visible.Whole}
}

func TestMailThatThePassJudgedBeforeAMoveIsAskedAgain(t *testing.T) {
	c := newCopying(Values{}, clock.Real())
	before, after := &Stores{}, &Stores{QuietCopies: 1}
	c.on.Store(before)
	to := &handed{}
	s := &copier{of: c, next: before}
	pass := passMail{passSlice: to, Visibility: everything{}, of: s, judged: map[string]*Stores{}}
	judge := func(session string) { pass.Judge(route.Judgement{Session: session}) }
	var gaveBack []error
	give := func(session string, seq uint64, kind string) {
		pass.Owed(session, 7, route.Message{Seq: seq}, []route.Copy{{Session: session, Kind: kind}}, func(err error) { gaveBack = append(gaveBack, err) })
	}
	judge("ses_a")
	give("ses_a", 1, route.KindMessage)
	judge("ses_a")
	judge("ses_b")
	c.goOnWith(after)
	give("ses_a", 2, route.KindMessage)
	s.next = after
	give("ses_b", 3, route.KindMessage)
	give("ses_b", 4, route.KindProjectRemoved)
	judge("ses_b")
	give("ses_b", 5, route.KindMessage)
	if len(pass.judged) != 0 {
		t.Errorf("the pass still holds the connections of %d judgements whose copies it has handed over", len(pass.judged))
	}
	if want := []uint64{1, 2, 4, 5}; !slices.Equal(to.took, want) {
		t.Errorf("the slice got the messages %v, want %v: 3 was judged on connections that it had left", to.took, want)
	}
	if len(gaveBack) != 1 || !errors.Is(gaveBack[0], slice.ErrOwedAgain) || !slices.Equal(to.anew, []uint64{7}) {
		t.Errorf("the pass got %v back and was asked anew for the turns %v, want message 3 owed again for turn 7", gaveBack, to.anew)
	}
}
