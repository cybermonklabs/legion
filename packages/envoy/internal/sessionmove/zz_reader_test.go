package sessionmove_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestZReaderA(t *testing.T) {
	for _, row := range []struct {
		name string
		also []func(n *nativeSide)
	}{
		{"unread left", nil},
		{"all read, list stands", []func(*nativeSide){func(n *nativeSide) { n.finished = len(n.copies) }}},
		{"all read, list ended", []func(*nativeSide){func(n *nativeSide) { n.finished = len(n.copies) }, endedList}},
		{"all read, list ended, consumer stands", []func(*nativeSide){func(n *nativeSide) { n.finished = len(n.copies); n.consumer, n.stay, n.comesAfter = true, 2, 0 }, endedList}},
		{"all read, list ended, loss of the move untold", []func(*nativeSide){func(n *nativeSide) { n.finished = len(n.copies); n.lostOf = 1 }, endedList}},
	} {
		n := damaged(wentBackBefore, row.also...)(t)
		out := n.repairs(context.Background(), sessionmove.Repair{Session: session})
		t.Logf("RESULT A %s: code %d\n%s%s\nrecord %s", row.name, out.Code, out.progress, out.Text, n.raw)
	}
}

func TestZReaderB(t *testing.T) {
	n := neverMoved(t)
	n.store(native.Transfer{
		State: native.TransferOpen, SessionID: session, TransferID: otherMove, To: native.SideNative, OpenedAt: morning, Run: otherMove, Log: n.world.log,
		Step: native.TransferStepAsk, StepSince: morning, PathLink: n.Link, Request: &native.TransferRequest{To: native.SideNative, After: n.Link},
	})
	n.Path, n.Link = "native", n.NewLink()
	for i := range 3 {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		out := n.repairs(ctx, sessionmove.Repair{Session: session})
		cancel()
		t.Logf("RESULT B run %d: code %d\n%s%s\nrecord %s", i, out.Code, out.progress, out.Text, n.raw)
	}
	out := n.run(context.Background(), sessionmove.Command{})
	t.Logf("RESULT B session move: code %d\n%s%s", out.Code, out.progress, out.Text)
}

func TestZReaderC(t *testing.T) {
	for _, hurt := range []bool{false, true} {
		n := wentBackBefore(t)
		endedList(n)
		left := uint64(2)
		_ = listentry.List{LeftBy: &left}
		n.Path, n.Link = "native", n.NewLink()
		if hurt {
			n.damage("{")
		}
		out := n.repairs(context.Background(), sessionmove.Repair{Session: session})
		t.Logf("RESULT C damaged=%v: code %d\n%s%s\nrecord %s", hurt, out.Code, out.progress, out.Text, n.raw)
	}
}

func TestZReaderF(t *testing.T) {
	open := neverMoved(t)
	open.store(native.Transfer{
		State: native.TransferOpen, SessionID: session, TransferID: otherMove, To: native.SideNative, OpenedAt: morning, Run: otherMove, Log: open.world.log,
		Step: native.TransferStepAsk, StepSince: morning, PathLink: open.Link, Request: &native.TransferRequest{To: native.SideNative, After: open.Link},
	})
	s := newStack(t, map[string]*nativeSide{"ses_open": open})
	s.restored()
	for i := range 4 {
		if i == 2 {
			s.restoring = false
			open.Path, open.Link = "legacy", open.NewLink()
		}
		out := s.repairs(context.Background(), sessionmove.RepairAll{})
		t.Logf("RESULT F run %d, restoring %v: code %d\n%s%s\nrecord %s", i, s.restoring, out.Code, out.progress, out.Text, open.raw)
	}
}

func TestZReaderD(t *testing.T) {
	n := wentBackBefore(t)
	n.store(native.Transfer{
		State: native.TransferClosed, SessionID: session, TransferID: wayBack, To: native.SideLegacy, OpenedAt: morning.Add(-time.Hour), Run: wayBack, Log: n.world.log,
		Change: &native.TransferChange{TransferID: wayBack, Place: 2, Link: n.Changes[1].Link, At: n.Changes[1].At, Side: native.SideLegacy,
			Start: &native.TransferStart{Seq: 610, Source: native.StartSourceNewSide, Log: n.world.log, Topics: []string{taken}, Back: &native.TransferBack{EndOwed: &native.TransferEndOwed{Stay: 1, LogID: logID, LogSeq: n.last().Seq}}}},
	})
	s := newStack(t, map[string]*nativeSide{"ses_owed": n})
	out := s.repairs(context.Background(), sessionmove.RepairAll{})
	t.Logf("RESULT D all: code %d\n%s%s\nrecord %s", out.Code, out.progress, out.Text, n.raw)
	one := n.repairs(context.Background(), sessionmove.Repair{Session: session})
	t.Logf("RESULT D one: code %d\n%s%s\nrecord %s", one.Code, one.progress, one.Text, n.raw)
}

func TestZReaderG(t *testing.T) {
	open := neverMoved(t)
	open.store(native.Transfer{
		State: native.TransferOpen, SessionID: session, TransferID: otherMove, To: native.SideNative, OpenedAt: morning, Run: otherMove, Log: open.world.log,
		Step: native.TransferStepAsk, StepSince: morning, PathLink: open.Link, Request: &native.TransferRequest{To: native.SideNative, After: open.Link},
	})
	s := newStack(t, map[string]*nativeSide{"ses_open": open})
	s.restored()
	for i := range 5 {
		if i == 2 {
			s.restoring = false
			open.Path, open.Link = "native", open.NewLink()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		out := s.repairs(ctx, sessionmove.RepairAll{OldPathEnded: true})
		cancel()
		t.Logf("RESULT G run %d, restoring %v: code %d\n%s%s\nrecord %s", i, s.restoring, out.Code, out.progress, out.Text, open.raw)
	}
}
