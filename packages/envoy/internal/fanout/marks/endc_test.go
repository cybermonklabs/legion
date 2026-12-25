package marks_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire"
)

func head(ctx, o string, binding, revision uint64, state marks.HeadLife) marks.HeadState {
	return marks.HeadState{Context: ctx, Owner: o, Binding: binding, Projects: []string{"INFRA"}, Revision: revision, State: state}
}

var (
	ownRetired = listenerwire.CatchupContextHead{Status: listenerwire.CatchupStatusRetired}
	keptLost   = listenerwire.CatchupContextHead{Status: listenerwire.CatchupStatusRetired, Lost: listenerwire.CatchupLostKept}
	requested  = listenerwire.CatchupContextHead{Status: listenerwire.CatchupStatusRetired, Retirement: &listenerwire.CatchupHeadRetirement{Term: 3, Revision: 40}}
)

func TestHeadLifeOfReadsTheRawStatusAndRetirementAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		head listenerwire.CatchupContextHead
		want marks.HeadLife
	}{
		{"registered", listenerwire.CatchupContextHead{Status: listenerwire.CatchupStatusRegistered}, marks.Live},
		{"registered and keeping Lost", listenerwire.CatchupContextHead{Status: listenerwire.CatchupStatusRegistered, Lost: listenerwire.CatchupLostStale}, marks.Live},
		{"retired with no Retirement", ownRetired, marks.RetiredOwn},
		{"retired with no Retirement, keeping Lost", keptLost, marks.RetiredOwn},
		{"retired by a request", requested, marks.RetiredOther},
	} {
		if got := marks.HeadLifeOf(row.head); got != row.want {
			t.Errorf("%s: HeadLifeOf = %d, want %d", row.name, got, row.want)
		}
	}
}

func TestEndCDueTable(t *testing.T) {
	t.Parallel()
	own, lost, byRequest := marks.HeadLifeOf(ownRetired), marks.HeadLifeOf(keptLost), marks.HeadLifeOf(requested)
	for _, row := range []struct {
		name         string
		heads        []marks.HeadState
		unattributed bool
		want         bool
	}{
		{"the binding's contexts all retired by their own retirement", []marks.HeadState{head("c1", owner, 2, 40, own), head("c2", owner, 2, 41, own)}, false, true},
		{"one of the binding's contexts live", []marks.HeadState{head("c1", owner, 2, 40, own), head("c2", owner, 2, 41, marks.Live)}, false, false},
		{"one retired by a partition's request", []marks.HeadState{head("c1", owner, 2, 40, own), head("c2", owner, 2, 41, byRequest)}, false, false},
		{"the binding's contexts all retired by their own retirement before the mark applied", []marks.HeadState{head("c1", owner, 2, 3, own), head("c2", owner, 2, 4, own), head("c3", owner, 1, 90, marks.Live)}, false, true},
		{"an own-retired head that keeps Lost", []marks.HeadState{head("c1", owner, 2, 40, own), head("c2", owner, 2, 41, lost)}, false, true},
		{"no context of the binding and the owner's generation-0 contexts all own-retired", []marks.HeadState{head("c1", owner, 0, 40, own), head("c2", owner, 0, 41, lost), head("c3", other, 2, 42, marks.Live)}, false, true},
		{"no context of the binding and one generation-0 context live", []marks.HeadState{head("c1", owner, 0, 40, own), head("c2", owner, 0, 41, marks.Live)}, false, false},
		{"neither the binding's nor generation-0 contexts", []marks.HeadState{head("c1", owner, 1, 40, own), head("c2", owner, 3, 41, own)}, false, false},
		{"a generation-0 context of another owner not counted", []marks.HeadState{head("c1", other, 0, 40, own)}, false, false},
		{"an Unreadable head of the binding beside own-retired ones", []marks.HeadState{head("c1", owner, 2, 40, own), head("c2", owner, 2, 41, marks.Unreadable)}, false, false},
		{"own-retired heads of the binding with unattributed set", []marks.HeadState{head("c1", owner, 2, 40, own), head("c2", owner, 2, 41, own)}, true, false},
		{"every head of the binding and of generation 0 collected", nil, false, false},
	} {
		if got := marks.EndCDue(owner, 2, row.heads, row.unattributed); got != row.want {
			t.Errorf("%s: EndCDue = %t, want %t", row.name, got, row.want)
		}
	}
}
