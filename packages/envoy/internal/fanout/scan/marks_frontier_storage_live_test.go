//go:build natslive

package scan_test

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// An empty start of envoy_fanout, which keeps no checkpoint, while the gate after its new identity
// holds: the frontier is the stored time of the first source ENVOY_NOTIFICATIONS holds.
func TestAnEmptyStartTakesTheFirstSourceTheStreamHolds(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_empty_start", 0)
	w.owned(t, sid, ctxN(1), 1)
	w.directMail(t, sid)
	status, err := w.ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	identity := id.New()
	fanouttest.RecreateBucket(t, w.ops, native.FanoutBucket, 1, identity, "recreate-fanout-"+identity)
	p := w.stepped(t, w.marksConfig("fanout-a", marksOn()))
	ctx := testnats.Context(t)
	want := w.storedAt(t, status.FirstSequence)
	if at, set := p.EndsFrontier(); !set || !at.Equal(want) {
		t.Fatalf("after an empty start the frontier is %s (set %t), want the stored time %s of the stream's first source %d", at, set, want, status.FirstSequence)
	}
	stepThrough(t, p, w.lastSeq(t))
	drainUntil(t, p, "the gate after envoy_fanout's new identity to hold the ends", true)
	if err := p.CommitStep(ctx); err != nil {
		t.Fatalf("the commit step: %v", err)
	}
	if got := w.committedFrontier(t, 0); !got.Equal(want) {
		t.Fatalf("the commit under the gate carries %s, want %s", got, want)
	}
}

// checkpointStoredBytes is the stored size of partition 0's checkpoint message in envoy_fanout, as
// the server counts it against the stream's byte limit.
func (w *world) checkpointStoredBytes(t *testing.T) int64 {
	t.Helper()
	stream, subject := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+listenerwire.CheckpointKey(0)
	request, err := json.Marshal(map[string]string{"last_by_subj": subject})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := w.ops.Conn(stream).Request("$JS.API.STREAM.MSG.GET."+stream, request, 5e9)
	if err != nil {
		t.Fatalf("read partition 0's checkpoint message: %v", err)
	}
	var answer struct {
		Message struct {
			Hdrs, Data string
		} `json:"message"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		t.Fatalf("decode partition 0's checkpoint message: %v", err)
	}
	hdrs, err := base64.StdEncoding.DecodeString(answer.Message.Hdrs)
	if err != nil {
		t.Fatal(err)
	}
	data, err := base64.StdEncoding.DecodeString(answer.Message.Data)
	if err != nil {
		t.Fatal(err)
	}
	return int64(topology.StoredRecordBytes(len(subject), len(hdrs), len(data)))
}

// commitRoom searches from commitRoomStart bytes in steps of commitRoomStep.
const commitRoomStart, commitRoomStep = 24, 8

// commitRoom is the room past the stored bytes of p's committed checkpoint that p's next commit,
// of one more source of sid and no frontier, needs, at most commitRoomStep bytes over, or
// commitRoomStart where that fits: the server counts a batch's message past the record it stores.
// Each commit the search makes lands.
func commitRoom(t *testing.T, w *marksWorld, p *scan.Partition, sid string) int64 {
	t.Helper()
	ctx := testnats.Context(t)
	for slack := int64(commitRoomStart); slack <= 1024; slack += commitRoomStep {
		raise := fanouttest.FillFanoutTo(t, w.ops, w.checkpointStoredBytes(t)+slack)
		w.directMail(t, sid)
		last := w.lastSeq(t)
		for p.DecidedThrough() < last || p.Settled() < last {
			if err := p.CopyStep(ctx); err != nil {
				t.Fatalf("a copy step: %v", err)
			}
		}
		err := p.CommitStep(ctx)
		raise()
		if err == nil {
			return slack
		}
		if err := p.CommitStep(ctx); err != nil {
			t.Fatalf("the commit step once room was freed: %v", err)
		}
	}
	t.Fatal("no commit landed with up to 1024 bytes of room past its checkpoint's stored bytes")
	return 0
}

// envoy_fanout filled until a commit that carries ends_frontier_at is refused for room while the
// same commit without it would fit, a hold standing and sources that no context follows arriving: no
// commit lands, the checkpoint stays below those sources, and once room is freed the next commit
// carries the same frontier. The room a commit of that session's sources with no frontier needs is
// found first, so the fill leaves that room, less than the commit with the frontier needs.
func TestARefusedCommitKeepsTheFrontier(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	p := w.stepped(t, w.marksConfig("fanout-a", marksOn()))
	ctx := testnats.Context(t)
	nobody := w.sessionIn(t, "ses_followed_by_none", 0)
	w.directMail(t, nobody)
	stepThrough(t, p, w.lastSeq(t))
	drainUntil(t, p, "the activation's hold to end", false)
	if err := p.CommitStep(ctx); err != nil {
		t.Fatalf("the commit step: %v", err)
	}
	needs := commitRoom(t, w, p, nobody)
	before, _ := w.checkpointRecord(t, 0)
	if !before.EndsFrontierAt.IsZero() {
		t.Fatalf("the checkpoint before the hold carries the frontier %s", before.EndsFrontierAt)
	}

	p.ShutGate(true)
	p.DrainMarks(ctx)
	frontier, set := p.EndsFrontier()
	if !set {
		t.Fatal("no frontier once the gate shut")
	}
	at, err := json.Marshal(frontier)
	if err != nil {
		t.Fatal(err)
	}
	if field := int64(len(`,"ends_frontier_at":`) + len(at)); field <= commitRoomStart+2 {
		t.Fatalf("the frontier's field is %d bytes, too few to tell a commit with it from one without", field)
	}
	raise := fanouttest.FillFanoutTo(t, w.ops, w.checkpointStoredBytes(t)+needs+2)
	for range 3 {
		w.directMail(t, nobody)
	}
	last := w.lastSeq(t)
	for p.DecidedThrough() < last || p.Settled() < last {
		if err := p.CopyStep(ctx); err != nil {
			t.Fatalf("a copy step: %v", err)
		}
	}
	if err := p.CommitStep(ctx); err == nil {
		t.Fatal("a commit carrying the frontier landed with no room for it")
	}
	if held, _ := w.checkpointRecord(t, 0); held.SourceSeq != before.SourceSeq || !held.EndsFrontierAt.IsZero() {
		t.Fatalf("with no room the checkpoint is %+v, want it kept at %d below the sources, as before the hold", held, before.SourceSeq)
	}
	raise()
	if err := p.CommitStep(ctx); err != nil {
		t.Fatalf("the commit step once room was freed: %v", err)
	}
	if landed, _ := w.checkpointRecord(t, 0); landed.SourceSeq != last || !landed.EndsFrontierAt.Equal(frontier) {
		t.Fatalf("once room was freed the checkpoint is %+v, want it at %d carrying the frontier %s", landed, last, frontier)
	}
}
