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
// markcheck, and no production API or observer is added to expose it. Full predicate semantics
// are checked only by scan's short stepped correlation test. Markcheck retains the cutoff and
// raw consumer evidence without inferring the complete predicate from marker absence.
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
	raw             *fanouttest.RawWrites
	stopped         fanouttest.AcquisitionBaseline
	firstCorrelated bool
	cutoffLogged    bool
}

func newLongStopNinthReceipts(t *testing.T, r *Rig, restarts int) *longStopNinthReceipts {
	t.Helper()
	stream := "KV_" + native.FanoutBucket
	status, err := r.Ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
	identity, identityError := "", ""
	if err != nil {
		identityError = err.Error()
	} else if status.ID == "" {
		identityError = "the setup read returned no stream identity"
	} else {
		identity = status.ID
	}
	raw, watchErr := fanouttest.WatchRawWrites(testnats.Context(t), r.Ops.JetStream(stream), stream, "$KV."+native.FanoutBucket+"."+listenerwire.CheckpointKey(0), "$KV."+native.FanoutBucket+"."+store.OwnerKey(0), "$KV."+native.FanoutBucket+"."+native.MarkHeldKeyPrefix+heldSession)
	if watchErr != nil {
		t.Fatalf("watch ninth raw state writes: %v", watchErr)
	}
	t.Cleanup(raw.Stop)
	logLongStopNinthReceipt(t, map[string]any{
		"origin": "setup", "stream": stream, "stream_identity_at_setup": identity, "stream_identity_error": identityError,
		"restarts": restarts, "classification": "observation-only; original assertion and projection unchanged",
		"raw_sequence":      "JetStream ordered-consumer metadata stream_sequence; byte-identical successive writes retained",
		"raw_completeness":  "not guaranteed under history-one replacement or pending delivery; without a wire trace, accepted-write gaps cannot be enumerated",
		"predicate_limit":   "HoldsEnds is an in-package scan test export unavailable to markcheck; checked only by the separate short scan test",
		"trace_route":       "untraced required fixture: ordinary DialStorage and KeepPinned; no alternate direct or InProcessServer route",
		"correlation_limit": "first-acquisition wire requests and paired replies are unavailable; the separate short scan diagnostic is intended to supply that proof on fresh evidence",
	})
	return &longStopNinthReceipts{raw: raw, stopped: fanouttest.AcquisitionBaseline{StreamID: identity}}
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

func (d *longStopNinthReceipts) noteFirstAcquisition(t *testing.T) {
	t.Helper()
	if d.firstCorrelated {
		return
	}
	d.firstCorrelated = true
	logLongStopNinthReceipt(t, map[string]any{"origin": "first-acquisition-correlation", "available": false, "reason": "required ninth runs retain ordinary deployment-style storage and pinned dials without a wire trace; raw consumer records and leader reads do not establish paired acquisition acceptance", "stopped_baseline": d.stopped})
}

func (d *longStopNinthReceipts) cutoff(t *testing.T, ended time.Time) {
	t.Helper()
	d.cutoffLogged = true
	logLongStopNinthReceipt(t, map[string]any{"origin": "assertion-cutoff", "ended": ended, "trace_mark": nil, "wire_correlation_available": false, "predicate_limit": "HoldsEnds unavailable outside scan"})
}

func (d *longStopNinthReceipts) capture(t *testing.T) {
	t.Helper()
	if !d.firstCorrelated {
		d.noteFirstAcquisition(t)
	}
	snapshot, rawErr := d.raw.Finish()
	logLongStopNinthReceipt(t, map[string]any{"origin": "deferred-raw-snapshot", "observation_closed_at": snapshot.ClosedAt, "cutoff_logged": d.cutoffLogged, "count": len(snapshot.Writes), "metadata_error": errText(rawErr), "raw_completeness": "not established by callback count; history-one replacement and pending delivery remain unobserved", "wire_correlation_available": false, "accepted_write_gap_census": "unavailable without paired wire acknowledgements on the ordinary deployment-style dials"})
	for _, write := range snapshot.Writes {
		logLongStopNinthReceipt(t, longStopNinthRawReceipt(write))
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
