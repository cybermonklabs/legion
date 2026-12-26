//go:build natslive

package scan_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestTheEndsFrontierPrecedesRecoveryAndOrdinaryProcessing(t *testing.T) {
	t.Parallel()
	for _, stored := range []bool{false, true} {
		name := "absent"
		if stored {
			name = "stored"
		}
		for _, routed := range []bool{false, true} {
			arm := "scan"
			if routed {
				arm = "routed"
			}
			t.Run(name+"/"+arm, func(t *testing.T) {
				w := startMarksWorld(t, fanouttest.Options{})
				ctx := testnats.Context(t)
				live := w.sessionIn(t, "ses_frontier_order_mail", 0)
				retiring := w.sessionIn(t, "ses_frontier_order_retire", 0)
				c := w.owned(t, live, ctxN(1), 1)
				retiredContext := w.owned(t, retiring, ctxN(1), 1)
				requireCopies := func(what string, want ...uint64) {
					t.Helper()
					var got []uint64
					for _, msg := range w.mailboxCopies(t, c) {
						header := natsgo.Header(msg.Header)
						seq, valid := native.ParseSequence(header.Get(native.HeaderSourceSeq))
						if !valid || header.Get(native.HeaderSourceStreamID) != w.notifications {
							t.Fatalf("%s: mailbox copy names invalid source %q/%q", what, header.Get(native.HeaderSourceStreamID), header.Get(native.HeaderSourceSeq))
						}
						got = append(got, seq)
					}
					if !slices.Equal(got, want) {
						t.Fatalf("%s: mailbox %s/%s holds copies %v, want %v", what, c.SID, c.Ctx, got, want)
					}
				}
				seed := w.marksConfig("fanout-order-seed", marksOn())
				seed.FenceRefreshEvery, seed.Authority.PassEvery = time.Hour, time.Hour
				if stored {
					listing := newSeamHold(t)
					seed.MarksHooks.BeforeMarkcopyListing = listing.wait
				}
				first := w.stepped(t, seed)
				stepThrough(t, first, w.lastSeq(t))
				if !stored {
					drainUntil(t, first, "the seed activation's hold to end", false)
					if err := first.CommitStep(ctx); err != nil {
						t.Fatalf("commit the seed without a frontier: %v", err)
					}
				}
				baseline := w.directMail(t, live)
				stepThrough(t, first, baseline)
				snapshot, err := testnats.SnapshotStream(ctx, w.ops.Conn(native.MailboxStream), native.MailboxStream)
				if err != nil {
					t.Fatalf("snapshot the mailbox before the replay source: %v", err)
				}
				replay := w.directMail(t, live)
				stepThrough(t, first, replay)
				checkpoint, ok := w.checkpointRecord(t, 0)
				if !ok || checkpoint.SourceStreamID != w.notifications || checkpoint.SourceSeq != replay || checkpoint.LowestHeldSeq != nil || checkpoint.EndsFrontierAt.IsZero() == stored {
					t.Fatalf("the recovered checkpoint is %+v (present %t), want through %s/%d, no held source, frontier present %t", checkpoint, ok, w.notifications, replay, stored)
				}
				first.Close()
				retirement := retiredContext.Retire()
				retirementSubject, err := native.ContextSubject(retiring, retiredContext.Ctx)
				if err != nil {
					t.Fatalf("the retiring context's source subject: %v", err)
				}
				owed := w.sourceAt(t, w.notifications, checkpoint.SourceSeq+1)
				if owed.Seq != retirement || owed.Subject != retirementSubject {
					t.Fatalf("the source owed above the checkpoint is %+v, want the retirement at %d of %s/%s", owed, retirement, retiring, retiredContext.Ctx)
				}
				want := owed.StoredAt
				if stored {
					want = checkpoint.EndsFrontierAt
				}
				if want.IsZero() || want.After(owed.StoredAt) {
					t.Fatalf("the expected frontier %s is unset or after the relevant owed retirement stored at %s", want, owed.StoredAt)
				}
				fanouttest.RestoreMailbox(t, w.ops, snapshot, "mailboxes-frontier-order")
				requireCopies("after the mailbox restore", baseline)

				type boundary struct {
					ordinal  int
					phase    string
					applied  protocol.Position
					frontier time.Time
					started  bool
				}
				type observation struct {
					decision scan.Decision
					before   boundary
					ordinal  int
				}
				var p *scan.Partition
				var observations []observation
				var latest boundary
				var ordinal, previousDecision int
				var previousSeq uint64
				var started bool
				phase := "activation"
				var stopRun context.CancelFunc
				var runThrough uint64
				checkFrontier := func(where string) time.Time {
					t.Helper()
					at, set := p.EndsFrontier()
					if !set || at.IsZero() || !at.Equal(want) || at.After(owed.StoredAt) || !p.HoldsEnds() {
						t.Errorf("%s: frontier %s (set %t), holding %t; want %s at/before relevant owed %s/%d stored at %s", where, at, set, p.HoldsEnds(), want, owed.StreamID, owed.Seq, owed.StoredAt)
					}
					return at
				}
				listing := newSeamHold(t)
				cfg := w.marksConfig("fanout-order-owner", marksOn())
				cfg.FenceRefreshEvery, cfg.Authority.PassEvery, cfg.LagReadEvery = time.Hour, time.Hour, time.Hour
				cfg.MarksHooks.BeforeMarkcopyListing = listing.wait
				cfg.MarksHooks.HoldViews = func(partition uint32) {
					ordinal++
					latest = boundary{ordinal: ordinal, phase: phase, applied: p.State().Applied, frontier: checkFrontier("before the views hand-off"), started: started}
					if partition != 0 || p.Identity() != w.notifications {
						t.Errorf("the processing boundary names partition %d, source identity %q; want 0 and %q", partition, p.Identity(), w.notifications)
					}
					t.Logf("frontier_boundary ordinal=%d phase=%s started=%t applied=%s/%d frontier=%s relevant_owed=%s/%d relevant_stored_at=%s", latest.ordinal, phase, started, latest.applied.StreamID, latest.applied.Seq, latest.frontier.Format(time.RFC3339Nano), owed.StreamID, owed.Seq, owed.StoredAt.Format(time.RFC3339Nano))
					if phase == "run" && p.Settled() >= runThrough {
						stopRun()
					}
				}
				cfg.OnDecided = func(d scan.Decision) {
					ordinal++
					resumed := d.Seq == previousSeq
					if latest.phase != phase || !resumed && (latest.ordinal <= previousDecision || latest.applied.Seq >= d.Seq) {
						t.Errorf("source %d decided at ordinal %d after boundary %+v, previous decision ordinal %d of source %d", d.Seq, ordinal, latest, previousDecision, previousSeq)
					}
					checkFrontier("at the source decision")
					observations = append(observations, observation{decision: d, before: latest, ordinal: ordinal})
					previousDecision, previousSeq = ordinal, d.Seq
				}
				conn, proxy := w.rig.ConnectFanout(t, 0)
				contend := scan.Contend
				if routed {
					contend = scan.ContendRouted
				}
				a, err := contend(ctx, conn, w.pinnedThrough(t, proxy, cfg), 0)
				if err != nil {
					t.Fatalf("contend for the recovered partition: %v", err)
				}
				t.Cleanup(a.Close)
				p = a.Partition()
				if at, set := p.EndsFrontier(); set || !at.IsZero() {
					t.Fatalf("the acquisition starts with frontier %s (set %t), want unset", at, set)
				}
				for _, step := range []func(context.Context) error{a.TakeOwnerKey, a.InstallCopyFence, a.InstallMailboxFence, a.InstallControlFence} {
					if err := step(ctx); err != nil {
						t.Fatalf("an acquisition step: %v", err)
					}
				}
				if _, err := a.Activate(ctx); err != nil {
					t.Fatalf("activate the recovered partition: %v", err)
				}
				listing.await(t, "the new activation's listing to remain held")
				if ordinal != 0 || len(observations) != 0 {
					t.Fatal("the acquisition decided a source before its explicit rebuild steps")
				}
				checkFrontier("after acquisition activation")
				if !stored {
					read, answered := p.LastOwedRead()
					if !answered || read.Answered != scan.OwedSource || read.StreamID != owed.StreamID || read.Seq != owed.Seq || !read.StoredAt.Equal(owed.StoredAt) {
						t.Fatalf("the activation's owed read is %+v (answered %t), want the retirement source %+v", read, answered, owed)
					}
				}
				t.Logf("frontier_initial stored=%t routed=%t recovered_source=%s/%d recovered_frontier=%s relevant_owed=%s/%d relevant_stored_at=%s initialized_frontier=%s", stored, routed, checkpoint.SourceStreamID, checkpoint.SourceSeq, checkpoint.EndsFrontierAt.Format(time.RFC3339Nano), owed.StreamID, owed.Seq, owed.StoredAt.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
				phase = "recovery"
				for done := false; !done; {
					if done, err = p.RebuildStep(ctx); err != nil {
						t.Fatalf("a recovery rebuild step: %v", err)
					}
				}
				if p.State().Applied.StreamID != w.notifications || p.State().Applied.Seq != replay || len(observations) == 0 {
					t.Fatalf("recovery ended at %+v with %d decisions, want real processing through %s/%d", p.State().Applied, len(observations), w.notifications, replay)
				}
				beforeRefusals := ordinal
				for _, step := range []func(context.Context) error{p.CopyStep, p.Run, p.Turn} {
					if err := step(ctx); err == nil {
						t.Fatal("ordinary processing before Start was accepted")
					}
				}
				if ordinal != beforeRefusals {
					t.Fatal("an ordinary entry point processed a source before Start")
				}
				phase = "start"
				if err := p.Start(ctx); err != nil {
					t.Fatalf("start after recovery processing: %v", err)
				}
				started = true
				var copied []uint64
				if routed {
					phase = "turn"
					copied = append(copied, w.directMail(t, live))
					w.routeThrough(t, p, copied[0])
				} else {
					phase = "copy"
					copied = append(copied, w.directMail(t, live))
					stepThrough(t, p, copied[0])
					phase = "run"
					runThrough = w.directMail(t, live)
					copied = append(copied, runThrough)
					runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
					defer cancel()
					stopRun = cancel
					if err := p.Run(runCtx); !errors.Is(err, context.Canceled) || p.Settled() < runThrough {
						t.Fatalf("the ordinary run ended at %d: %v; want cancellation after settling %d", p.Settled(), err, runThrough)
					}
				}
				if err := p.CommitStep(ctx); err != nil {
					t.Fatalf("commit the ordinary sources: %v", err)
				}
				wantCopies := append([]uint64{baseline, replay}, copied...)
				requireCopies("after recovery and ordinary processing", wantCopies...)
				retired, ok := p.State().Contexts[protocol.ContextKey{Session: retiring, Context: retiredContext.Ctx}]
				if !ok || retired.Status != listenerwire.FanoutContextStatusRetired || retired.RetiredSeq != retirement {
					t.Errorf("the retirement source left context state %+v (present %t), want retired at %d", retired, ok, retirement)
				}
				landed, ok := w.checkpointRecord(t, 0)
				if !ok || landed.SourceStreamID != w.notifications || landed.SourceSeq < copied[len(copied)-1] || !landed.EndsFrontierAt.Equal(want) {
					t.Errorf("the ordinary checkpoint is %+v (present %t), want through %d carrying %s", landed, ok, copied[len(copied)-1], want)
				}
				seen := map[uint64]int{}
				for _, got := range observations {
					d := got.decision
					src := w.sourceAt(t, w.notifications, d.Seq)
					if src.Subject != d.Subject || got.before.applied.StreamID != src.StreamID || got.before.started != (got.before.phase != "recovery") {
						t.Errorf("source %+v has decision %+v at boundary %+v", src, d, got.before)
					}
					if d.Seq <= replay && got.before.phase != "recovery" || d.Seq > replay && got.before.phase == "recovery" {
						t.Errorf("source %d was processed in phase %s across recovery boundary %d", d.Seq, got.before.phase, replay)
					}
					if d.Seq == replay || slices.Contains(copied, d.Seq) {
						if d.Decision != scan.DecisionCopied || !slices.Equal(d.Recipients, []protocol.ContextKey{{Session: live, Context: c.Ctx}}) {
							t.Errorf("mail source %d was decided %+v, want a copy to %s/%s", d.Seq, d, live, c.Ctx)
						}
					}
					seen[d.Seq]++
					t.Logf("frontier_processing boundary_ordinal=%d decision_ordinal=%d phase=%s started=%t source=%s/%d subject=%s source_stored_at=%s frontier=%s relevant_owed=%s/%d relevant_stored_at=%s decision=%s", got.before.ordinal, got.ordinal, got.before.phase, got.before.started, src.StreamID, src.Seq, src.Subject, src.StoredAt.Format(time.RFC3339Nano), got.before.frontier.Format(time.RFC3339Nano), owed.StreamID, owed.Seq, owed.StoredAt.Format(time.RFC3339Nano), d.Decision)
				}
				for _, seq := range append([]uint64{replay, retirement}, copied...) {
					if seen[seq] != 1 {
						t.Errorf("source %s/%d was observed %d times, want once", w.notifications, seq, seen[seq])
					}
				}
			})
		}
	}
}
