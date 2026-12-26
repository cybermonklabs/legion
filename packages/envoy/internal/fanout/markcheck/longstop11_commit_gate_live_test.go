//go:build natslive

package markcheck

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type ls11CommitPoint struct {
	Mark int
	At   time.Time
}

type ls11CommitReturn struct {
	ls11CommitPoint
	Error       string
	Unavailable bool
	Stopped     bool
	Cancelled   bool
}

type ls11CommitInvocation struct {
	ID        uint64
	Partition uint32
	Admission string
	Refusal   string
	Entered   ls11CommitPoint
	Returns   []ls11CommitReturn
}

type ls11CommitLedger struct {
	State       string
	Armed       *ls11CommitPoint
	Opened      *ls11CommitPoint
	Selected    uint64
	Invocations []ls11CommitInvocation
}

func TestLongStop11FullRetryFamilyGateArmsOnlyWithoutActiveWork(t *testing.T) {
	t.Parallel()
	gate := ls11NewCommitGate(&fanouttest.SocketTrace{})
	first := ls11GateAdmit(t, gate, 0)
	second := ls11GateAdmit(t, gate, 1)
	if gate.arm() {
		t.Fatal("armed across an admitted pre-arm invocation")
	}
	testwait.Returns(t, "the first pre-arm done callback", func() { first(nil) })
	testwait.Returns(t, "a duplicate pre-arm done callback", func() { first(store.ErrWriteUnavailable) })
	if gate.arm() {
		t.Fatal("duplicate done hid another active invocation")
	}
	testwait.Returns(t, "the remaining pre-arm done callback", func() { second(nil) })
	if !gate.arm() {
		t.Fatal("did not arm after every admitted invocation returned")
	}
	ledger := gate.ledger()
	if ledger.State != "armed" || ledger.Armed == nil || len(ledger.Invocations) != 2 ||
		len(ledger.Invocations[0].Returns) != 2 || ledger.Invocations[1].Partition != 1 {
		t.Fatalf("lost the complete pre-arm ledger: %+v", ledger)
	}
	ledger.Invocations[0].Returns[0].Error = "changed"
	ledger.Invocations[0].Admission = "changed"
	ledger.Armed.Mark++
	original := gate.ledger()
	if original.Invocations[0].Admission != "unarmed" || original.Invocations[0].Returns[0].Error != "" || original.Armed.Mark == ledger.Armed.Mark {
		t.Fatal("exported evidence aliases the recorder")
	}
}

func TestLongStop11FullRetryFamilyGateSelectsRefusesAndOpens(t *testing.T) {
	t.Parallel()
	gate := ls11NewCommitGate(&fanouttest.SocketTrace{})
	if !gate.arm() {
		t.Fatal("empty gate did not arm")
	}
	selected := ls11GateAdmit(t, gate, 0)
	if gate.arm() {
		t.Fatal("selected gate armed again")
	}
	const callers = 8
	type result struct {
		done func(error)
		err  error
	}
	results := make(chan result, callers)
	for partition := range uint32(callers) {
		go func() {
			done, err := gate.enter(partition)
			results <- result{done, err}
		}()
	}
	for range callers {
		got := testwait.Receive(t, "a closed-gate callback without waiting for the selected return", results)
		if got.done != nil || !errors.Is(got.err, ls11CommitGateRefused) {
			t.Fatalf("closed gate admitted a later invocation: %v", got.err)
		}
	}
	testwait.Returns(t, "the selected terminal callback", func() { selected(fmt.Errorf("checkpoint: %w", store.ErrWriteUnavailable)) })
	closed := gate.ledger()
	if closed.State != "closed" || closed.Selected != 1 || len(closed.Invocations) != callers+1 ||
		closed.Invocations[0].Admission != "selected" || len(closed.Invocations[0].Returns) != 1 || !closed.Invocations[0].Returns[0].Unavailable {
		t.Fatalf("lost selected invocation or concurrent refusals: %+v", closed)
	}
	for i, invocation := range closed.Invocations {
		if invocation.ID != uint64(i+1) || i > 0 && (invocation.Admission != "refused" || len(invocation.Returns) != 0) {
			t.Fatalf("entry escaped the closed ledger: %+v", invocation)
		}
	}
	testwait.Returns(t, "opening without waiting for a caller", gate.open)
	testwait.Returns(t, "opening an already open gate", gate.open)
	later := ls11GateAdmit(t, gate, 0)
	testwait.Returns(t, "the admitted post-open return", func() { later(nil) })
	opened := gate.ledger()
	last := opened.Invocations[len(opened.Invocations)-1]
	if opened.State != "open" || opened.Opened == nil || last.ID == closed.Selected || last.Admission != "opened" ||
		len(last.Returns) != 1 || last.Returns[0].Error != "" || opened.Selected != closed.Selected {
		t.Fatalf("opening lost a real later invocation: %+v", opened)
	}
}

func TestLongStop11FullRetryFamilyGateArmEntryRace(t *testing.T) {
	t.Parallel()
	for range 32 {
		gate := ls11NewCommitGate(&fanouttest.SocketTrace{})
		start := make(chan struct{})
		armed := make(chan bool, 1)
		type admission struct {
			done func(error)
			err  error
		}
		entered := make(chan admission, 1)
		go func() {
			<-start
			armed <- gate.arm()
		}()
		go func() {
			<-start
			done, err := gate.enter(0)
			entered <- admission{done, err}
		}()
		close(start)
		didArm := testwait.Receive(t, "the racing arm to return", armed)
		got := testwait.Receive(t, "the racing invocation to enter without waiting", entered)
		if got.err != nil || got.done == nil {
			t.Fatalf("first racing entry was refused: %v", got.err)
		}
		ledger := gate.ledger()
		if len(ledger.Invocations) != 1 || didArm != (ledger.Invocations[0].Admission == "selected") ||
			!didArm && ledger.Invocations[0].Admission != "unarmed" {
			t.Fatalf("arm crossed an unrecorded invocation: armed=%t, %+v", didArm, ledger)
		}
		testwait.Returns(t, "the racing invocation's done callback", func() { got.done(nil) })
		if !didArm && !gate.arm() {
			t.Fatal("completed pre-arm race never became armable")
		}
	}
}

func TestLongStop11FullRetryFamilyGateRecordsTerminalResults(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                            string
		err                             error
		unavailable, stopped, cancelled bool
	}{
		{name: "success"},
		{name: "unavailable", err: fmt.Errorf("checkpoint: %w", store.ErrWriteUnavailable), unavailable: true},
		{name: "stop", err: &store.StopError{Cause: store.ErrStateWriteRefused, Err: store.ErrWriteUnavailable}, unavailable: true, stopped: true},
		{name: "cancelled", err: fmt.Errorf("%w: %w", store.ErrWriteUnavailable, context.Canceled), unavailable: true, cancelled: true},
		{name: "deadline", err: context.DeadlineExceeded, cancelled: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			gate := ls11NewCommitGate(&fanouttest.SocketTrace{})
			if !gate.arm() {
				t.Fatal("empty gate did not arm")
			}
			done := ls11GateAdmit(t, gate, 0)
			testwait.Returns(t, "the terminal callback without any owner or storage wait", func() { done(row.err) })
			invocation := gate.ledger().Invocations[0]
			if len(invocation.Returns) != 1 {
				t.Fatalf("terminal callback count: %+v", invocation)
			}
			got := invocation.Returns[0]
			if got.Unavailable != row.unavailable || got.Stopped != row.stopped || got.Cancelled != row.cancelled ||
				(got.Error == "") != (row.err == nil) || got.At.Before(invocation.Entered.At) || got.Mark < invocation.Entered.Mark {
				t.Fatalf("terminal result %+v does not describe %v", got, row.err)
			}
		})
	}
}

func ls11GateAdmit(t *testing.T, gate *ls11CommitGate, partition uint32) func(error) {
	t.Helper()
	var done func(error)
	var err error
	testwait.Returns(t, "an admitted callback without an owner or storage wait", func() { done, err = gate.enter(partition) })
	if err != nil || done == nil {
		t.Fatalf("invocation admission: done=%t, err=%v", done != nil, err)
	}
	return done
}

var ls11CommitGateRefused = errors.New("the checkpoint observation gate is closed")

type ls11CommitGate struct {
	mu     sync.Mutex
	trace  *fanouttest.SocketTrace
	record ls11CommitLedger
	active int
}

func ls11NewCommitGate(trace *fanouttest.SocketTrace) *ls11CommitGate {
	return &ls11CommitGate{trace: trace, record: ls11CommitLedger{State: "unarmed"}}
}

func (g *ls11CommitGate) point() ls11CommitPoint {
	return ls11CommitPoint{Mark: g.trace.Mark(), At: time.Now()}
}

func (g *ls11CommitGate) arm() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.record.State != "unarmed" || g.active != 0 {
		return false
	}
	point := g.point()
	g.record.Armed, g.record.State = &point, "armed"
	return true
}

func (g *ls11CommitGate) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.record.State == "open" {
		return
	}
	point := g.point()
	g.record.Opened, g.record.State = &point, "open"
}

func (g *ls11CommitGate) enter(partition uint32) (func(error), error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	index := len(g.record.Invocations)
	invocation := ls11CommitInvocation{ID: uint64(index + 1), Partition: partition, Entered: g.point()}
	switch g.record.State {
	case "armed":
		invocation.Admission = "selected"
		g.record.Selected, g.record.State = invocation.ID, "closed"
	case "closed":
		invocation.Admission = "refused"
		invocation.Refusal = ls11CommitGateRefused.Error()
	case "open":
		invocation.Admission = "opened"
	default:
		invocation.Admission = "unarmed"
	}
	g.record.Invocations = append(g.record.Invocations, invocation)
	if invocation.Admission == "refused" {
		return nil, ls11CommitGateRefused
	}
	g.active++
	return func(err error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		terminal := ls11CommitReturn{ls11CommitPoint: g.point(), Unavailable: errors.Is(err, store.ErrWriteUnavailable),
			Cancelled: errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)}
		var stop *store.StopError
		terminal.Stopped = errors.As(err, &stop)
		if err != nil {
			terminal.Error = err.Error()
		}
		entry := &g.record.Invocations[index]
		if len(entry.Returns) == 0 {
			g.active--
		}
		entry.Returns = append(entry.Returns, terminal)
	}, nil
}

func (g *ls11CommitGate) ledger() ls11CommitLedger {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.record
	if out.Armed != nil {
		point := *out.Armed
		out.Armed = &point
	}
	if out.Opened != nil {
		point := *out.Opened
		out.Opened = &point
	}
	out.Invocations = slices.Clone(out.Invocations)
	for i := range out.Invocations {
		out.Invocations[i].Returns = slices.Clone(out.Invocations[i].Returns)
	}
	return out
}

func ls11ArmCommitGate(t *testing.T, gate *ls11CommitGate) {
	t.Helper()
	testwait.Until(t, "every pre-arm invocation to return before selecting a checkpoint", func() (ls11CommitLedger, bool) {
		armed := gate.arm()
		return gate.ledger(), armed
	})
}
