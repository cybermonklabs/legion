//go:build natslive

package scan_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestZZTakeoverBreakdown(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_loss", 0)
	w.register(t, sid, ctxN(1), alpha)
	a := w.startArm(t, 0, w.config("replica-a", unbounded))
	w.awaitOwned(t, a.Arm, "replica A to own the partition")
	w.awaitMarker(t, sid, ctxN(1))
	mailboxFence := fanouttest.LastOn(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, native.MailboxFenceSubject(0)).Sequence
	renewed := fanouttest.AwaitRenewal(t, w.ops, 0)
	a.crash(t)
	src := w.directMail(t, sid)
	leftover, copyFence := fanouttest.StoreLeftover(t, w.ops.Leader(bus.Stream), w.ops.JetStream(bus.Stream), bus.Stream, native.CopyFenceSubject(0))
	testwait.Pause(time.Until(renewed.Add(fanouttest.SurvivorStart)))
	cfg := w.config("replica-b", unbounded)
	cfg.ContendEvery = 0
	trace := &fanouttest.SocketTrace{}
	conn, proxy := w.rig.ConnectFanout(t, 1, trace.Dialer())
	w.startArmOn(t, conn, proxy, cfg)
	proxy.SetLatency(fanouttest.TakeoverRoundTrip)
	fanouttest.LoseDeleteAnswers(proxy, bus.Stream, copyFence, 0)
	fanouttest.LoseDeleteAnswers(proxy, native.MailboxStream, mailboxFence, 0)
	fanouttest.LoseDeleteAnswers(proxy, bus.Stream, leftover, 1)
	held := fanouttest.HoldDelete(proxy, bus.Stream, leftover)
	fanouttest.AwaitLeftoverDelete(t, w.ops.Leader(bus.Stream), held, bus.Stream, native.CopyFenceSubject(0), leftover, copyFence)
	w.awaitCopies(t, "after replica B's takeover", sid, ctxN(1), src)
	took := fanouttest.CopiedAt(t, w.ops.Leader(native.MailboxStream), mailboxOf(t, sid, ctxN(1)), src).Sub(renewed)
	window := fanouttest.TakeoverWindow(t, trace.Exchanges(), 0, mailboxOf(t, sid, ctxN(1)), src)
	origin := window[0].WroteAt
	ms := func(at time.Time) string { return fmt.Sprintf("%8.1f", float64(at.Sub(origin).Microseconds())/1000) }
	var out strings.Builder
	serial := 0
	fmt.Fprintf(&out, "renewal->copy %v; gone-read written at %s after renewal\n", took, window[0].WroteAt.Sub(renewed))
	for i, e := range window {
		kind := "first"
		if i > 0 {
			prev := window[i-1]
			switch {
			case len(prev.Replies) == 0:
				kind = "after-unanswered"
			case e.Wrote > prev.Replies[0].Read:
				kind = "serial"
			default:
				kind = "overlap"
			}
		}
		if kind != "overlap" {
			serial++
		}
		answered, rtt, status := "       -", "       -", "(no answer)"
		if len(e.Replies) > 0 {
			r := e.Replies[0]
			answered, rtt, status = ms(r.ReadAt), fmt.Sprintf("%8.1f", float64(r.ReadAt.Sub(e.WroteAt).Microseconds())/1000), r.Status
		}
		data := strings.ReplaceAll(string(e.Data), "\r\n", " ")
		if len(data) > 70 {
			data = data[:70] + "…"
		}
		fmt.Fprintf(&out, "%3d %-16s start %s answer %s rtt %s  %s %q %q\n", i, kind, ms(e.WroteAt), answered, rtt, strings.TrimPrefix(e.Subject, "$JS.API."), status, data)
	}
	last := window[len(window)-1]
	fmt.Fprintf(&out, "requests %d, steps not overlapping the previous request %d, gone-read write to copy answer %s ms\n", len(window), serial, ms(last.Replies[len(last.Replies)-1].ReadAt))
	t.Log("\n" + out.String())
}
