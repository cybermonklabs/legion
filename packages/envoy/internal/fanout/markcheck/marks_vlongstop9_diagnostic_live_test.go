//go:build natslive

package markcheck

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Observation limit: Partition.HoldsEnds is an in-package scan test export unavailable to
// markcheck. Full predicate semantics are checked only by scan's short stepped correlation test.
// Relay positions and timestamps are not client socket events or server acceptance times.
type longStopNinthReceipt struct {
	Origin           string                         `json:"origin"`
	Acquisition      *int                           `json:"acquisition"`
	StoppedBaseline  string                         `json:"stopped_baseline"`
	Key              string                         `json:"key"`
	Subject          string                         `json:"subject"`
	StoredAt         time.Time                      `json:"stored_at"`
	StreamSequence   *uint64                        `json:"stream_sequence"`
	ConsumerSequence *uint64                        `json:"consumer_sequence,omitempty"`
	Revision         *uint64                        `json:"revision"`
	Present          *bool                          `json:"present"`
	Header           natsgo.Header                  `json:"header"`
	BodyBase64       string                         `json:"body_base64"`
	Owner            *listenerwire.FanoutOwner      `json:"owner"`
	Checkpoint       *listenerwire.FanoutCheckpoint `json:"checkpoint"`
	ReadError        string                         `json:"read_error"`
	DecodeError      string                         `json:"decode_error"`
}

type longStopNinthReceipts struct {
	raw              *fanouttest.RawWrites
	stopped          fanouttest.AcquisitionBaseline
	traces           []*fanouttest.SocketTrace
	first            *fanouttest.AcquisitionEvidence
	acquisitions     []*fanouttest.AcquisitionEvidence
	phases           []fanouttest.CheckpointPhaseBound
	ended            time.Time
	firstFrontier    time.Time
	retirementStored time.Time
	cutoffLogged     bool
}

func newLongStopNinthReceipts(t *testing.T, r *Rig, restarts int) *longStopNinthReceipts {
	t.Helper()
	stream := "KV_" + native.FanoutBucket
	identity := r.StreamIdentity(t, stream)
	raw, err := fanouttest.WatchRawWrites(testnats.Context(t), r.Ops.JetStream(stream), stream,
		"$KV."+native.FanoutBucket+"."+listenerwire.CheckpointKey(0),
		"$KV."+native.FanoutBucket+"."+store.OwnerKey(0),
		"$KV."+native.FanoutBucket+"."+native.MarkHeldKeyPrefix+heldSession)
	if err != nil {
		t.Fatalf("watch ninth raw state writes: %v", err)
	}
	t.Cleanup(raw.Stop)
	logLongStopNinthReceipt(t, map[string]any{
		"origin": "setup", "stream": stream, "stream_identity_at_setup": identity, "restarts": restarts,
		"classification":   "only the exact proved first-acquisition witness batch precedes the active frontier interval",
		"raw_sequence":     "JetStream ordered-consumer metadata stream_sequence; byte-identical successive deliveries retained",
		"raw_completeness": "not guaranteed; accepted origins and actual raw deliveries are reconciled separately",
		"predicate_limit":  "HoldsEnds is unavailable outside scan; complete predicate semantics use the existing short scan proof",
		"trace_route":      "ordinary DialStorage and KeepPinned -> original testnats.Proxy -> passive TCP byte relay -> original server",
		"position_limit":   "all wire positions and timestamps are relay observations, not client socket events or server acceptance times",
	})
	d := &longStopNinthReceipts{raw: raw, stopped: fanouttest.AcquisitionBaseline{StreamID: identity}}
	r.storageTarget = func(target string) string {
		endpoint, trace := fanouttest.RelaySocketTrace(t, target)
		d.traces = append(d.traces, trace)
		return endpoint
	}
	t.Cleanup(func() { r.storageTarget = nil })
	return d
}

func (d *longStopNinthReceipts) baseline(t *testing.T, r *Rig, acquisition int, stopped string) {
	t.Helper()
	stream := "KV_" + native.FanoutBucket
	for _, key := range []string{listenerwire.CheckpointKey(0), store.OwnerKey(0)} {
		subject := "$KV." + native.FanoutBucket + "." + key
		receipt := longStopNinthReceipt{Key: native.FanoutBucket + "/" + key, Subject: subject}
		msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, subject)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			present := false
			receipt.Present = &present
		case err != nil:
			receipt.ReadError = err.Error()
		default:
			raw := fanouttest.RawWrite{Stream: stream, Subject: subject, StreamSequence: msg.Sequence, StoredAt: msg.Time, Data: bytes.Clone(msg.Data), Header: natsgo.Header(msg.Header)}
			if msg.Subject != "" {
				raw.Subject = msg.Subject
			}
			receipt = longStopNinthRawReceipt(raw)
			present := natsgo.Header(msg.Header).Get("KV-Operation") == ""
			receipt.Present = &present
			if acquisition == 0 {
				if key == listenerwire.CheckpointKey(0) {
					d.stopped.Checkpoint = raw
				}
				if key == store.OwnerKey(0) {
					d.stopped.Owner = raw
				}
			}
		}
		receipt.Origin = "pre-acquisition-leader-read"
		receipt.Acquisition = &acquisition
		receipt.StoppedBaseline = stopped
		logLongStopNinthReceipt(t, receipt)
	}
}

func (d *longStopNinthReceipts) noteFirstAcquisition(t *testing.T, r *Rig, f *Fanout) {
	t.Helper()
	if len(d.traces) != 1 {
		t.Fatalf("first post-stop start has %d relay traces, want exactly one", len(d.traces))
	}
	d.noteAcquisition(t, r, f)
}

func (d *longStopNinthReceipts) noteAcquisition(t *testing.T, r *Rig, f *Fanout) {
	t.Helper()
	replica := len(d.traces) - 1
	if replica < 0 || len(d.acquisitions) != replica {
		t.Fatalf("acquisition evidence does not correspond to the actual next replica: traces=%d acquisitions=%d", len(d.traces), len(d.acquisitions))
	}
	trace := d.traces[replica]
	returned := trace.Mark()
	phase := fanouttest.CheckpointPhaseBound{Mark: returned, At: time.Now(), Phase: "awaited-reconcile-listing"}
	d.phases = append(d.phases, phase)
	var evidence fanouttest.AcquisitionEvidence
	var err error
	if replica == 0 {
		evidence, err = fanouttest.FirstAcquisition(trace.Publications(), 0, d.stopped, 0, returned)
	} else {
		evidence, err = fanouttest.LaterAcquisition(trace.Publications(), 0, d.stopped.StreamID, 0, returned)
	}
	logLongStopNinthReceipt(t, map[string]any{"origin": "replica-acquisition-correlation", "replica": replica, "evidence": evidence, "error": errText(err), "first_stopped_baseline": d.stopped, "awaited_phase": phase, "positions": "witness committing reply -> active owner write/reply -> awaited phase relay mark; not stored timestamps"})
	if err != nil {
		d.acquisitions = append(d.acquisitions, nil)
		t.Errorf("actual replica %d acquisition provenance is unproved; all accepted content remains checked: %v", replica, err)
		return
	}
	if evidence.Owner.Holder != f.Holder || r.StreamIdentity(t, "KV_"+native.FanoutBucket) != d.stopped.StreamID {
		d.acquisitions = append(d.acquisitions, nil)
		t.Errorf("replica %d holder or stream differs from its actual start: %+v, holder=%s", replica, evidence, f.Holder)
		return
	}
	d.acquisitions = append(d.acquisitions, &evidence)
	if replica == 0 {
		d.first = &evidence
	}
}

func (d *longStopNinthReceipts) cutoff(t *testing.T, ended time.Time) {
	t.Helper()
	d.cutoffLogged = true
	d.ended = ended
	logLongStopNinthReceipt(t, map[string]any{"origin": "assertion-cutoff", "ended": ended, "relay_marks": d.traceMarks(), "predicate_limit": "HoldsEnds unavailable outside scan; no hold inference from markers"})
}

func (d *longStopNinthReceipts) traceMarks() []int {
	marks := make([]int, len(d.traces))
	for i, trace := range d.traces {
		marks[i] = trace.Mark()
	}
	return marks
}

func (d *longStopNinthReceipts) origins(t *testing.T, marks []int) ([]fanouttest.CheckpointOrigin, map[uint64]*fanouttest.CheckpointPhaseBound) {
	t.Helper()
	if d.first == nil {
		t.Error("no proved first acquisition; no checkpoint receives a preactivation distinction")
	}
	var origins []fanouttest.CheckpointOrigin
	phases := map[uint64]*fanouttest.CheckpointPhaseBound{}
	for replica, mark := range marks {
		publications := d.traces[replica].Publications()
		census, err := fanouttest.CensusCheckpointPublications(publications, d.stopped.Checkpoint.Subject, 0, mark)
		logLongStopNinthReceipt(t, map[string]any{"origin": "checkpoint-publication-census", "replica": replica, "through_relay_mark": mark, "census": census, "error": errText(err)})
		if err != nil {
			t.Errorf("incomplete checkpoint census on replica %d; all publications remain in the artifact: %v", replica, err)
		}
		for _, incomplete := range census.Incomplete {
			interval := "potentially-protected"
			if !d.ended.IsZero() && !incomplete.Request.WroteAt.IsZero() && !incomplete.Request.WroteAt.Before(d.ended) {
				interval = "post-cutoff-request"
			}
			logLongStopNinthReceipt(t, map[string]any{"origin": "incomplete-checkpoint-evidence", "replica": replica, "interval": interval, "ended": d.ended, "evidence": incomplete, "limit": "only a request first observed at/after ended proves a post-cutoff lower bound; silence or a late reply does not"})
			if interval != "post-cutoff-request" {
				t.Errorf("incomplete potentially protected checkpoint evidence on replica %d at relay write %d: %s", replica, incomplete.Request.Wrote, incomplete.Error)
			}
		}
		current := census.Accepted
		var acquisition *fanouttest.AcquisitionEvidence
		if replica < len(d.acquisitions) {
			acquisition = d.acquisitions[replica]
		}
		if acquisition == nil {
			t.Errorf("replica %d has no proved owning acquisition; accepted checkpoint content remains checked", replica)
		} else {
			if replica == 0 {
				if err := fanouttest.DistinguishFirstWitnesses(current, *acquisition); err != nil {
					t.Errorf("complete exact first witness batch: %v", err)
				}
			} else if err := fanouttest.MatchAcquisitionWitnesses(current, *acquisition); err != nil {
				t.Errorf("replica %d exact witness census: %v", replica, err)
			}
			for _, origin := range current {
				if origin.Request.Wrote <= acquisition.Active.Wrote {
					continue
				}
				chain, err := fanouttest.CheckpointOwnerRevision(publications, 0, *acquisition, origin.Request)
				logLongStopNinthReceipt(t, map[string]any{"origin": "active-checkpoint-owner-correlation", "replica": replica, "checkpoint_origin": origin, "stream_identity": acquisition.StreamID, "term": acquisition.Owner.Term, "holder": acquisition.Owner.Holder, "owner_revision_chain": chain, "error": errText(err)})
				if err != nil {
					t.Errorf("incomplete replica %d active checkpoint owner provenance; checkpoint remains checked: %v", replica, err)
				}
			}
		}
		if replica < len(d.phases) {
			phase := &d.phases[replica]
			if !d.ended.IsZero() && !phase.At.Before(d.ended) {
				t.Errorf("replica %d awaited acquisition phase at %s does not precede ended %s", replica, phase.At, d.ended)
			}
			for _, origin := range current {
				phases[origin.StreamSequence] = phase
			}
		}
		origins = append(origins, current...)
	}
	return origins, phases
}

func (d *longStopNinthReceipts) checkpoints(t *testing.T) []fanouttest.CheckpointFrontierEvidence {
	t.Helper()
	marks := d.traceMarks()
	writes, err := d.raw.Seen()
	if err != nil {
		t.Fatalf("ninth raw delivery metadata: %v", err)
	}
	return d.checkpointEvidence(t, marks, writes, "assertion")
}

func (d *longStopNinthReceipts) checkpointEvidence(t *testing.T, marks []int, writes []fanouttest.RawWrite, stage string) []fanouttest.CheckpointFrontierEvidence {
	t.Helper()
	origins, phases := d.origins(t, marks)
	census, err := fanouttest.ReconcileRawCheckpoints(writes, d.stopped, origins)
	logLongStopNinthReceipt(t, map[string]any{"origin": stage + "-raw-checkpoint-census", "relay_upper_marks": marks, "ended": d.ended, "census": census, "error": errText(err)})
	if err != nil {
		t.Errorf("incomplete or unexplained ninth checkpoint evidence; all deliveries remain in the artifact: %v", err)
	}
	for _, gap := range census.Missing {
		logLongStopNinthReceipt(t, map[string]any{"origin": stage + "-raw-delivery-gap", "accepted_origin": gap, "raw_observation_complete": false, "limit": "no raw delivery or stored time is synthesized; later accepted content remains subject to the frontier assertion"})
		if gap.Kind == "first-acquisition-preactivation-witness" && (d.first == nil || gap.StreamSequence != d.first.WitnessSequence-1) {
			t.Errorf("incomplete first-acquisition raw evidence for %s/%d; only its first batch member may have a raw delivery gap", gap.Stream, gap.StreamSequence)
		}
	}
	var out []fanouttest.CheckpointFrontierEvidence
	for _, origin := range origins {
		var raw *fanouttest.RawWrite
		for i := range census.Observed {
			match := &census.Observed[i]
			if match.Origin.Stream == origin.Stream && match.Origin.StreamSequence == origin.StreamSequence {
				if raw != nil && !raw.StoredAt.Equal(match.Delivery.StoredAt) {
					t.Errorf("conflicting real stored timestamps for checkpoint %s/%d", origin.Stream, origin.StreamSequence)
				}
				raw = &match.Delivery
			}
		}
		if origin.Kind == "first-acquisition-preactivation-witness" {
			logLongStopNinthReceipt(t, map[string]any{"origin": "exact-first-witness-before-active-interval", "raw_delivery": raw, "proved_origin": origin, "acquisition": d.first})
			continue
		}
		evidence, err := fanouttest.ClassifyCheckpointEvidence(origin, raw, phases[origin.StreamSequence], d.ended)
		logLongStopNinthReceipt(t, map[string]any{"origin": stage + "-checkpoint-frontier-evidence", "ended": d.ended, "evidence": evidence, "error": errText(err)})
		if err != nil {
			t.Errorf("incomplete accepted checkpoint evidence for %s/%d: %v", origin.Stream, origin.StreamSequence, err)
			continue
		}
		out = append(out, evidence)
	}
	slices.SortStableFunc(out, func(a, b fanouttest.CheckpointFrontierEvidence) int {
		if a.Origin.StreamSequence < b.Origin.StreamSequence {
			return -1
		}
		if a.Origin.StreamSequence > b.Origin.StreamSequence {
			return 1
		}
		return 0
	})
	return out
}

func (d *longStopNinthReceipts) requireFrontiers(t *testing.T, evidence []fanouttest.CheckpointFrontierEvidence, retirementStored time.Time) {
	t.Helper()
	d.retirementStored = retirementStored
	for _, member := range evidence {
		if member.Interval == "post-cutoff" {
			continue
		}
		if d.firstFrontier.IsZero() && member.Interval != "protected" {
			t.Error("incomplete temporal evidence: the first active checkpoint is not proved before the exact ended cutoff")
			continue
		}
		err := fanouttest.CheckCheckpointFrontier(member, d.firstFrontier, retirementStored)
		logLongStopNinthReceipt(t, map[string]any{"origin": "checked-checkpoint-frontier", "evidence": member, "first_active_frontier": d.firstFrontier, "retirement_source_stored_at": retirementStored, "error": errText(err)})
		if err != nil {
			t.Error(err)
			continue
		}
		if d.firstFrontier.IsZero() {
			d.firstFrontier = member.Checkpoint.EndsFrontierAt
		}
	}
	if d.firstFrontier.IsZero() {
		t.Error("no proved checkpoint commit came while the hold stood")
	}
}

func (d *longStopNinthReceipts) capture(t *testing.T) {
	t.Helper()
	marks := d.traceMarks()
	snapshot, rawErr := d.raw.Finish()
	logLongStopNinthReceipt(t, map[string]any{"origin": "deferred-raw-snapshot", "relay_upper_marks": marks, "observation_closed_at": snapshot.ClosedAt, "cutoff_logged": d.cutoffLogged, "count": len(snapshot.Writes), "metadata_error": errText(rawErr), "raw_completeness": "not established; missing accepted origins remain explicit gaps", "first_acquisition_proved": d.first != nil})
	for _, write := range snapshot.Writes {
		logLongStopNinthReceipt(t, longStopNinthRawReceipt(write))
	}
	for acquisition, trace := range d.traces {
		logLongStopNinthReceipt(t, map[string]any{"origin": "relay-connections", "replica": acquisition, "connections": trace.Connections()})
		for _, publication := range trace.Publications() {
			logLongStopNinthReceipt(t, map[string]any{"origin": "relay-publication", "replica": acquisition, "publication": publication})
		}
	}
	if rawErr != nil {
		t.Errorf("final ninth raw delivery metadata: %v", rawErr)
	}
	if d.ended.IsZero() {
		logLongStopNinthReceipt(t, map[string]any{"origin": "incomplete-assertion-cutoff", "limit": "no protected interval classification without the exact ended cutoff"})
		return
	}
	evidence := d.checkpointEvidence(t, marks, snapshot.Writes, "final")
	if !d.retirementStored.IsZero() {
		d.requireFrontiers(t, evidence, d.retirementStored)
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func longStopNinthRawReceipt(write fanouttest.RawWrite) longStopNinthReceipt {
	data := slices.Clone(write.Data)
	key := native.FanoutBucket + "/" + write.Subject[len("$KV."+native.FanoutBucket+"."):]
	receipt := longStopNinthReceipt{
		Origin: "ordered-raw-write", Key: key, Subject: write.Subject, StoredAt: write.StoredAt,
		Header: maps.Clone(write.Header), BodyBase64: base64.StdEncoding.EncodeToString(data),
	}
	if write.StreamSequence != 0 {
		seq := write.StreamSequence
		receipt.StreamSequence, receipt.Revision = &seq, &seq
	}
	if write.ConsumerSequence != 0 {
		seq := write.ConsumerSequence
		receipt.ConsumerSequence = &seq
	}
	for name, values := range receipt.Header {
		receipt.Header[name] = slices.Clone(values)
	}
	if receipt.Header.Get("KV-Operation") != "" {
		receipt.DecodeError = "key operation; no live value decoded"
		return receipt
	}
	var err error
	switch key {
	case native.FanoutBucket + "/" + store.OwnerKey(0):
		var owner listenerwire.FanoutOwner
		owner, err = listenerwire.DecodeFanout[listenerwire.FanoutOwner](data)
		if err == nil {
			receipt.Owner = &owner
		}
	case native.FanoutBucket + "/" + listenerwire.CheckpointKey(0):
		var checkpoint listenerwire.FanoutCheckpoint
		checkpoint, err = listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](data)
		if err == nil {
			receipt.Checkpoint = &checkpoint
		}
	}
	if err != nil {
		receipt.DecodeError = err.Error()
	}
	return receipt
}

func logLongStopNinthReceipt(t *testing.T, receipt any) {
	t.Helper()
	data, err := json.Marshal(receipt)
	if err != nil {
		t.Logf("longstop9-passive encode_error=%q receipt=%#v", err.Error(), receipt)
		return
	}
	t.Logf("longstop9-passive %s", data)
}
