//go:build natslive

package scan_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestFirstAcquisitionCorrelatesEveryCheckpointWithRealHoldSettlement(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	ctx := testnats.Context(t)
	live := w.sessionIn(t, "ses_correlation_mail", 0)
	held := w.sessionIn(t, "ses_correlation_held", 0)
	retiringSession := w.sessionIn(t, "ses_correlation_retire", 0)
	mailbox := w.owned(t, live, ctxN(1), 1)
	retiring := w.owned(t, retiringSession, ctxN(1), 1)
	w.owned(t, held, ctxN(1), 1)
	record := w.listedRecord(t, held)
	seedConfig := w.marksConfig("fanout-correlation-seed", marksOn())
	seedConfig.FenceRefreshEvery, seedConfig.Authority.PassEvery = time.Hour, time.Hour
	seed := w.stepped(t, seedConfig)
	stepThrough(t, seed, w.lastSeq(t))
	awaitGate(t, seed)
	drainUntil(t, seed, "the seed to hold no ends", false)
	baselineMail := w.directMail(t, live)
	stepThrough(t, seed, baselineMail)
	snapshot, err := testnats.SnapshotStream(ctx, w.ops.Conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		t.Fatalf("snapshot the mailbox before recovery replay: %v", err)
	}
	replay := w.directMail(t, live)
	stepThrough(t, seed, replay)
	seed.Close()
	stateStream := "KV_" + native.FanoutBucket
	checkpointSubject := "$KV." + native.FanoutBucket + "." + listenerwire.CheckpointKey(0)
	ownerSubject := "$KV." + native.FanoutBucket + "." + store.OwnerKey(0)
	readRaw := func(subject string) fanouttest.RawWrite {
		t.Helper()
		msg, err := w.ops.Leader(stateStream).LastBySubject(ctx, stateStream, subject)
		if err != nil {
			t.Fatalf("read stopped owner provenance on %s: %v", subject, err)
		}
		gotSubject := msg.Subject
		if gotSubject == "" {
			gotSubject = subject
		}
		return fanouttest.RawWrite{Stream: stateStream, Subject: gotSubject, StreamSequence: msg.Sequence, StoredAt: msg.Time, Header: natsgo.Header(msg.Header), Data: bytes.Clone(msg.Data)}
	}
	baseline := fanouttest.AcquisitionBaseline{StreamID: w.streamIdentity(t, stateStream), Checkpoint: readRaw(checkpointSubject), Owner: readRaw(ownerSubject)}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](baseline.Checkpoint.Data)
	if err != nil || checkpoint.SourceSeq != replay || checkpoint.SourceStreamID != w.notifications || !checkpoint.EndsFrontierAt.IsZero() || checkpoint.LowestHeldSeq != nil {
		t.Fatalf("the real stopped checkpoint is %+v, %v; want frontier-free source %s/%d without a held source", checkpoint, err, w.notifications, replay)
	}
	logCorrelation(t, "stopped-baseline", baseline)
	retirement := retiring.Retire()
	owed := w.sourceAt(t, w.notifications, checkpoint.SourceSeq+1)
	if owed.Seq != retirement || owed.StoredAt.IsZero() {
		t.Fatalf("first owed source %+v is not retirement %d", owed, retirement)
	}
	recordBytes, err := native.EncodeMarkRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+held, undecodable)
	fanouttest.RestoreMailbox(t, w.ops, snapshot, "mailboxes-correlation-recovery")
	watch, err := fanouttest.WatchRawWrites(ctx, w.ops.JetStream(stateStream), stateStream, "$KV."+native.FanoutBucket+".>")
	if err != nil {
		t.Fatalf("start the ordered raw state consumer: %v", err)
	}
	defer watch.Stop()
	trace := &fanouttest.SocketTrace{}
	defer func() {
		logCorrelation(t, "connections", trace.Connections())
		for _, publication := range trace.Publications() {
			logCorrelation(t, "wire", publication)
		}
		writes, err := watch.Seen()
		logCorrelation(t, "raw-consumer-error", fmt.Sprint(err))
		for _, write := range writes {
			logCorrelation(t, "raw-write", write)
		}
	}()
	conn, proxy := w.rig.ConnectFanout(t, 0, trace.DialerFor("storage"))
	listing := newSeamHold(t)
	defer listing.Release()
	cfg := w.marksConfig("fanout-correlation-first", marksOn())
	cfg.Pinned = w.rig.KeepPinnedTraced(t, trace, proxy.URL())
	defer cfg.Pinned.Close()
	cfg.FenceRefreshEvery, cfg.Authority.PassEvery, cfg.LagReadEvery = time.Hour, time.Hour, time.Hour
	cfg.MarksHooks.BeforeMarkcopyListing = listing.wait
	var p *scan.Partition
	phase, started := "activation", false
	var boundaries, decisions, recoveryCopies int
	var latestBoundary int
	cfg.MarksHooks.HoldViews = func(partition uint32) {
		boundaries++
		latestBoundary = trace.Mark()
		at, set := p.EndsFrontier()
		if partition != 0 {
			t.Errorf("processing partition %d, want 0", partition)
		}
		if phase == "recovery" || phase == "start" || phase == "ordinary" || phase == "held" {
			if !set || !at.Equal(owed.StoredAt) || !p.HoldsEnds() {
				t.Errorf("processing entry phase=%s started=%t frontier=%s set=%t holds=%t, want initialized frontier %s", phase, started, at, set, p.HoldsEnds(), owed.StoredAt)
			}
		}
		logCorrelation(t, "processing-entry", map[string]any{"phase": phase, "started": started, "ordinal": boundaries, "trace_mark": latestBoundary, "applied": p.State().Applied, "frontier": at, "frontier_set": set, "holds_ends": p.HoldsEnds()})
	}
	cfg.OnDecided = func(decision scan.Decision) {
		decisions++
		at, set := p.EndsFrontier()
		if latestBoundary == 0 || !set || !at.Equal(owed.StoredAt) || !p.HoldsEnds() {
			t.Errorf("decision before initialized processing entry: %+v frontier=%s set=%t holds=%t", decision, at, set, p.HoldsEnds())
		}
		if phase == "recovery" && decision.Seq == replay && decision.Decision == scan.DecisionCopied {
			recoveryCopies++
		}
		logCorrelation(t, "processing-decision", map[string]any{"phase": phase, "started": started, "entry_mark": latestBoundary, "trace_mark": trace.Mark(), "decision": decision, "frontier": at, "holds_ends": p.HoldsEnds()})
	}
	acquisitionStart := trace.Mark()
	acquisition, err := scan.Contend(ctx, conn, cfg, 0)
	if err != nil {
		t.Fatalf("create the first post-stop acquisition: %v", err)
	}
	defer acquisition.Close()
	p = acquisition.Partition()
	for _, step := range []func(context.Context) error{acquisition.TakeOwnerKey, acquisition.InstallCopyFence, acquisition.InstallMailboxFence, acquisition.InstallControlFence} {
		if err := step(ctx); err != nil {
			t.Fatalf("first acquisition step: %v", err)
		}
	}
	activationStart := trace.Mark()
	if _, err := acquisition.Activate(ctx); err != nil {
		t.Fatalf("activate the first post-stop acquisition: %v", err)
	}
	activationReturned := trace.Mark()
	listing.await(t, "the first acquisition's real markcopy listing to stay held")
	evidence, err := fanouttest.FirstAcquisition(trace.Publications(), 0, baseline, acquisitionStart, activationReturned)
	if err != nil {
		t.Fatalf("first acquisition provenance: %v", err)
	}
	if len(evidence.WitnessAttempts) != 1 {
		t.Fatal("first acquisition did not retain its sole exact witness pair")
	}
	witness := evidence.WitnessAttempts[0]
	if evidence.Owner.Term != acquisition.Term() || evidence.Owner.Term != p.Term() || evidence.Owner.Holder != cfg.Holder || evidence.Active.Wrote < activationStart {
		t.Fatalf("wire acquisition %+v does not name the actual activated term %d", evidence, p.Term())
	}
	if !slices.ContainsFunc(trace.Connections(), func(connection fanouttest.TraceConnection) bool {
		return connection.Connection == evidence.Active.Connection && connection.Role == "storage"
	}) {
		t.Fatalf("the acquisition connection %d is not the actual traced storage socket", evidence.Active.Connection)
	}
	fanouttest.RequireStateFromTheWitnessedCheckpoint(t, fanouttest.Since(trace.Exchanges(), acquisitionStart), 0)
	logCorrelation(t, "first-acquisition", evidence)
	logCorrelation(t, "diagnostic-trace-route", map[string]any{"classification": "explicitly selected healthy-link correlation diagnostic; not either required ninth fixture", "storage": "ConnectFanout with SocketTrace", "pinned": "KeepPinnedTraced InProcessServer", "limit": "bypasses bus-private severable dial handling; no equivalence claimed for required deployment-style dials"})
	logCorrelation(t, "preactivation-publication-census", map[string]any{"from_mark": acquisitionStart, "through_active_write_position": evidence.Active.Wrote, "source": "complete SocketTrace.Publications", "exact_checkpoint_publications": witness.Witnesses})
	logCorrelation(t, "preactivation-witness-interval", map[string]any{"acquisition_term": evidence.Owner.Term, "holder": evidence.Owner.Holder, "batch": witness.Batch, "member_sequences_from_batch_ack": []uint64{witness.WitnessSequence - 1, witness.WitnessSequence}, "active_owner_revision": evidence.ActiveRevision, "active_write_position": evidence.Active.Wrote, "activation_return_mark": activationReturned, "excluded_only_from_this_new_tests_active_interval": true, "complete_bodies_equal_stopped_checkpoint": true})
	awaitRaw := func(publication fanouttest.Exchange) {
		t.Helper()
		ack, err := fanouttest.AcceptedAck(publication)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the raw consumer to retain checkpoint "+strconv.FormatUint(ack.Sequence, 10), func() (bool, bool) {
			writes, err := watch.Seen()
			if err != nil {
				t.Fatalf("raw consumer metadata: %v", err)
			}
			for _, write := range writes {
				if write.StreamSequence == ack.Sequence {
					if write.Subject != publication.Subject || !bytes.Equal(write.Data, publication.Data) {
						t.Fatalf("raw checkpoint differs from accepted request at sequence %d", ack.Sequence)
					}
					requestHeader, err := fanouttest.WireHeaders(publication.Header)
					if err != nil {
						t.Fatal(err)
					}
					storedHeader := map[string]string{}
					for name, values := range write.Header {
						if len(values) != 1 {
							t.Fatalf("raw accepted header %s has %d values", name, len(values))
						}
						storedHeader[strings.ToLower(name)] = values[0]
					}
					for name, value := range requestHeader {
						if storedHeader[name] != value {
							t.Fatalf("raw accepted header %s=%q, want request value %q at sequence %d", name, storedHeader[name], value, ack.Sequence)
						}
					}
					return true, true
				}
			}
			return false, false
		})
	}
	awaitRaw(witness.Witnesses[1])
	if at, set := p.EndsFrontier(); !set || !at.Equal(owed.StoredAt) || !p.HoldsEnds() || decisions != 0 || boundaries != 0 {
		t.Fatalf("after activation frontier=%s set=%t holds=%t decisions=%d boundaries=%d; want initialized frontier before processing", at, set, p.HoldsEnds(), decisions, boundaries)
	}

	type interval struct {
		Phase  string `json:"phase"`
		From   int    `json:"from_mark"`
		To     int    `json:"to_mark"`
		Before bool   `json:"holds_before"`
		After  bool   `json:"holds_after"`
		Source uint64 `json:"source_after"`
	}
	var intervals []interval
	operation := func(name string, holding bool, run func() error) {
		t.Helper()
		phase = name
		current := interval{Phase: name, From: trace.Mark(), Before: p.HoldsEnds()}
		if current.Before != holding {
			t.Fatalf("before %s complete HoldsEnds=%t, want %t", name, current.Before, holding)
		}
		if err := run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		current.To, current.After, current.Source = trace.Mark(), p.HoldsEnds(), p.Committed()
		if current.After != holding {
			t.Fatalf("after %s complete HoldsEnds=%t, want %t", name, current.After, holding)
		}
		intervals = append(intervals, current)
		logCorrelation(t, "owning-step", current)
		for _, publication := range trace.Publications() {
			if publication.Subject == checkpointSubject && publication.Wrote >= current.From && publication.Wrote < current.To {
				awaitRaw(publication)
			}
		}
	}
	operation("recovery", true, func() error {
		for done := false; !done; {
			var err error
			if done, err = p.RebuildStep(ctx); err != nil {
				return err
			}
		}
		return nil
	})
	if recoveryCopies != 1 || p.State().Applied.Seq != replay {
		t.Fatalf("recovery copied replay source %d %d times and ended at %+v", replay, recoveryCopies, p.State().Applied)
	}
	operation("start", true, func() error { err := p.Start(ctx); started = err == nil; return err })
	if p.Committed() != checkpoint.SourceSeq {
		t.Fatalf("normal first Start committed source %d, want unchanged source %d", p.Committed(), checkpoint.SourceSeq)
	}
	ordinary := w.directMail(t, live)
	operation("ordinary", true, func() error { stepThrough(t, p, ordinary); return nil })
	if state, found := p.State().Contexts[protocol.ContextKey{Session: retiringSession, Context: retiring.Ctx}]; !found || state.RetiredSeq != retirement {
		t.Fatalf("retirement source did not take effect while held: %+v, present=%t", state, found)
	}
	copies := w.mailboxCopies(t, mailbox)
	var copySequences []uint64
	for _, copy := range copies {
		seq, _ := native.ParseSequence(natsgo.Header(copy.Header).Get(native.HeaderSourceSeq))
		copySequences = append(copySequences, seq)
	}
	if !slices.Equal(copySequences, []uint64{baselineMail, replay, ordinary}) {
		t.Fatalf("real mailbox copies=%v, want baseline/recovery/ordinary %v", copySequences, []uint64{baselineMail, replay, ordinary})
	}
	listing.Release()
	phase = "held"
	testwait.Until(t, "the released listing to create both real hold markers", func() (bool, bool) {
		p.DrainMarks(ctx)
		_, markheld := w.fanoutKey(t, native.MarkHeldKeyPrefix+held)
		_, heldKey := w.marksKey(t, native.HeldKeyPrefix+held)
		pending := p.MarkPending(held)
		ready := markheld && heldKey && pending == (marks.ReconcileUnsettled{}) && p.HoldsEnds()
		return ready, ready
	})
	operation("held", true, func() error { return p.CommitStep(ctx) })
	cutoff := time.Now()
	cutoffMark, heldSource := trace.Mark(), p.Committed()
	logCorrelation(t, "cutoff-before-repair", map[string]any{"ended": cutoff, "trace_mark": cutoffMark, "term": p.Term(), "holder": cfg.Holder, "source": heldSource, "holds_ends": p.HoldsEnds()})
	w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+held, recordBytes)
	phase = "settlement"
	testwait.Until(t, "the real reconcile settlement to leave the complete predicate false", func() (bool, bool) { p.DrainMarks(ctx); holding := p.HoldsEnds(); return holding, !holding })
	settledMark := trace.Mark()
	logCorrelation(t, "settled-before-clear", map[string]any{"trace_mark": settledMark, "source": p.Committed(), "holds_ends": p.HoldsEnds(), "term": p.Term()})
	operation("clear", false, func() error { return p.CommitStep(ctx) })
	cleared, found := w.checkpointRecord(t, 0)
	if !found || cleared.SourceSeq != heldSource || !cleared.EndsFrontierAt.IsZero() || p.HoldsEnds() {
		t.Fatalf("real settlement checkpoint=%+v present=%t holds=%t; want same-source frontier removal at %d", cleared, found, p.HoldsEnds(), heldSource)
	}

	publications := trace.Publications()
	var accepted []fanouttest.Exchange
	acceptedPhases := map[string]int{}
	pinnedConnection := 0
	for _, connection := range trace.Connections() {
		if connection.Role == "pinned" {
			pinnedConnection = connection.Connection
		}
	}
	for _, publication := range publications {
		if publication.Subject != checkpointSubject || publication.Wrote <= evidence.Active.Wrote {
			continue
		}
		ack, err := fanouttest.AcceptedAck(publication)
		if err != nil {
			t.Fatalf("active-interval checkpoint has no paired acceptance: %v", err)
		}
		if ack.Stream != stateStream {
			t.Fatalf("checkpoint acknowledgement names %s", ack.Stream)
		}
		ownerRevisions, err := fanouttest.CheckpointOwnerRevision(publications, 0, evidence, publication)
		if err != nil {
			t.Fatalf("checkpoint %d has no exact same-acquisition owner condition: %v", ack.Sequence, err)
		}
		cp, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](publication.Data)
		if err != nil {
			t.Fatal(err)
		}
		var ownerStep *interval
		for i := range intervals {
			if publication.Wrote >= intervals[i].From && publication.Wrote < intervals[i].To {
				ownerStep = &intervals[i]
				break
			}
		}
		if ownerStep == nil {
			t.Fatalf("accepted checkpoint %d has no owning stepped predicate observation", ack.Sequence)
		}
		acceptedPhases[ownerStep.Phase]++
		header, err := fanouttest.WireHeaders(publication.Header)
		if err != nil {
			t.Fatal(err)
		}
		if header["envoy-checkpoint-stored-seq"] != "" {
			t.Fatalf("ordinary checkpoint %d unexpectedly carries witness headers", ack.Sequence)
		}
		if ownerStep.Before && (cp.EndsFrontierAt.IsZero() || !cp.EndsFrontierAt.Equal(owed.StoredAt)) {
			t.Errorf("active held checkpoint %d source=%d frontier=%s; want %s", ack.Sequence, cp.SourceSeq, cp.EndsFrontierAt, owed.StoredAt)
		}
		if !ownerStep.Before && (!cp.EndsFrontierAt.IsZero() || publication.Wrote < settledMark || cp.SourceSeq != heldSource) {
			t.Errorf("frontier cleared without prior complete settlement: ack=%+v checkpoint=%+v step=%+v", ack, cp, ownerStep)
		}
		accepted = append(accepted, publication)
		logCorrelation(t, "accepted-checkpoint", map[string]any{"term": evidence.Owner.Term, "holder": evidence.Owner.Holder, "active_revision": evidence.ActiveRevision, "conditioned_owner_revision": ownerRevisions[len(ownerRevisions)-1].Revision, "owner_revision_chain": ownerRevisions, "ack": ack, "owning_step": ownerStep, "checkpoint": cp, "request": publication})
	}
	if len(accepted) < 3 {
		t.Fatalf("captured %d active-interval checkpoint writes, want Start, ordinary progress and same-source clear", len(accepted))
	}
	for _, phase := range []string{"start", "ordinary", "clear"} {
		if acceptedPhases[phase] != 1 {
			t.Fatalf("accepted checkpoint census phase=%s count=%d, want exactly one real write", phase, acceptedPhases[phase])
		}
	}
	for _, publication := range append([]fanouttest.Exchange{witness.Witnesses[1]}, accepted...) {
		awaitRaw(publication)
	}
	requireCorrelationHoldBatches(t, publications, held, pinnedConnection, cutoffMark, settledMark)
	origins := []fanouttest.CheckpointOrigin{
		{Kind: "preactivation-witness", Stream: stateStream, StreamSequence: witness.WitnessSequence - 1, Request: witness.Witnesses[0]},
		{Kind: "preactivation-witness", Stream: stateStream, StreamSequence: witness.WitnessSequence, Request: witness.Witnesses[1]},
	}
	for _, publication := range accepted {
		ack, err := fanouttest.AcceptedAck(publication)
		if err != nil {
			t.Fatal(err)
		}
		origins = append(origins, fanouttest.CheckpointOrigin{Kind: "accepted-active", Stream: ack.Stream, StreamSequence: ack.Sequence, Request: publication})
	}
	rawSnapshot, rawErr := watch.Finish()
	finalWireMark := trace.Mark()
	logCorrelation(t, "final-observation-boundary", map[string]any{"raw_closed_at": rawSnapshot.ClosedAt, "wire_mark_after_raw_close": finalWireMark, "after_stopped_checkpoint_sequence": baseline.Checkpoint.StreamSequence, "raw_completeness": "not established; this is the closed set of observed callbacks, not a stream-retention or delivery-completeness claim"})
	if rawErr != nil {
		t.Fatalf("final raw checkpoint observation: %v", rawErr)
	}
	finalCheckpointPublications := 0
	for _, publication := range trace.Publications() {
		if publication.Subject == checkpointSubject && publication.Wrote >= acquisitionStart && publication.Wrote < finalWireMark {
			finalCheckpointPublications++
		}
	}
	if finalCheckpointPublications != len(origins) {
		t.Fatalf("final wire boundary has %d checkpoint publications, but %d exact witness/accepted origins were explained", finalCheckpointPublications, len(origins))
	}
	census, err := fanouttest.ReconcileRawCheckpoints(rawSnapshot.Writes, baseline, origins)
	logCorrelation(t, "observed-raw-checkpoint-census", census)
	if err != nil {
		t.Fatalf("reverse raw checkpoint census: %v", err)
	}
	for _, missing := range census.Missing {
		logCorrelation(t, "raw-delivery-gap", map[string]any{"origin": missing, "raw_closed_at": rawSnapshot.ClosedAt, "reason": "no matching raw delivery was observed; the exact two-member batch acknowledgement accounts for this witness sequence without synthesizing a delivery; history-one replacement or pending delivery remains unobserved", "raw_observation_complete": false})
		if missing.Kind != "preactivation-witness" || missing.StreamSequence != witness.WitnessSequence-1 {
			t.Fatalf("a forward-awaited checkpoint has no final raw observation: %+v", missing)
		}
	}
	connections := trace.Connections()
	for _, role := range []string{"storage", "pinned"} {
		if !slices.ContainsFunc(connections, func(connection fanouttest.TraceConnection) bool { return connection.Role == role }) {
			t.Fatalf("no actual %s connection was traced", role)
		}
	}
}

func logCorrelation(t *testing.T, origin string, value any) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"origin": origin, "value": value})
	if err != nil {
		t.Fatalf("encode correlation evidence: %v", err)
	}
	t.Logf("frontier-correlation %s", data)
}

func requireCorrelationHoldBatches(t *testing.T, publications []fanouttest.Exchange, sid string, pinnedConnection, cutoff, settled int) {
	t.Helper()
	markheldSubject := "$KV." + native.FanoutBucket + "." + native.MarkHeldKeyPrefix + sid
	heldSubject := "$KV." + native.MarksBucket + "." + native.HeldKeyPrefix + sid
	var created, purged, pinnedCreate, pinnedDelete bool
	seenBatches := map[string]bool{}
	var heldRevision uint64
	for _, publication := range publications {
		header, err := fanouttest.WireHeaders(publication.Header)
		if err != nil {
			t.Fatal(err)
		}
		if publication.Subject == heldSubject && publication.Wrote < cutoff {
			ack, err := fanouttest.AcceptedAck(publication)
			if err != nil || publication.Connection != pinnedConnection || ack.Stream != "KV_"+native.MarksBucket {
				t.Fatalf("held marker create lacks exact pinned acceptance: %+v, %v", publication, err)
			}
			heldRevision = ack.Sequence
			pinnedCreate = true
		}
		if publication.Subject == "$JS.API.STREAM.MSG.DELETE.KV_"+native.MarksBucket && publication.Wrote >= cutoff && publication.Wrote < settled {
			reply, err := fanouttest.PairedReply(publication)
			var answer struct {
				Success bool `json:"success"`
			}
			var request struct {
				Sequence uint64 `json:"seq"`
			}
			if err == nil && publication.Connection == pinnedConnection && json.Unmarshal(publication.Data, &request) == nil && request.Sequence == heldRevision && json.Unmarshal(reply.Data, &answer) == nil && answer.Success && reply.Read < settled {
				pinnedDelete = true
			}
		}
		if publication.Subject != markheldSubject {
			continue
		}
		batch := header["nats-batch-id"]
		if batch == "" {
			t.Fatal("real markheld member has no atomic batch id")
		}
		if seenBatches[batch] {
			continue
		}
		seenBatches[batch] = true
		var members []fanouttest.Exchange
		for _, member := range publications {
			fields, err := fanouttest.WireHeaders(member.Header)
			if err != nil {
				t.Fatal(err)
			}
			if fields["nats-batch-id"] == batch {
				members = append(members, member)
			}
		}
		if len(members) != 2 {
			t.Fatalf("real hold-marker batch %s has %d captured members, want both", batch, len(members))
		}
		firstReply, err := fanouttest.PairedReply(members[0])
		if err != nil || len(firstReply.Header) != 0 || len(firstReply.Data) != 0 {
			t.Fatalf("real hold-marker batch %s first member reply=%+v: %v", batch, firstReply, err)
		}
		ack, err := fanouttest.AcceptedAck(members[1])
		if err != nil || ack.Batch != batch || ack.Count != 2 {
			t.Fatalf("real hold-marker batch %s acknowledgement=%+v: %v", batch, ack, err)
		}
		if header["kv-operation"] == "PURGE" {
			if publication.Wrote < cutoff || members[1].Subject != "$KV."+native.FanoutBucket+"."+store.OwnerKey(0) || members[1].Replies[0].Read >= settled {
				t.Fatalf("markheld purge did not precede complete settlement: %+v", members)
			}
			purged = true
		} else if publication.Wrote < cutoff {
			created = true
		}
		logCorrelation(t, "real-hold-batch", map[string]any{"ack": ack, "members": members})
	}
	if !created || !purged || !pinnedCreate || !pinnedDelete {
		t.Fatalf("real hold trace: markheld create=%t purge=%t pinned held create=%t delete=%t", created, purged, pinnedCreate, pinnedDelete)
	}
}
