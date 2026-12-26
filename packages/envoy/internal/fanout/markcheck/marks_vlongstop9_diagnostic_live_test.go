//go:build natslive

package markcheck

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type longStopNinthReceipt struct {
	Origin          string                         `json:"origin"`
	Acquisition     *int                           `json:"acquisition"`
	StoppedBaseline string                         `json:"stopped_baseline"`
	Key             string                         `json:"key"`
	Subject         string                         `json:"subject"`
	StoredAt        time.Time                      `json:"stored_at"`
	Revision        *uint64                        `json:"revision"`
	Present         *bool                          `json:"present"`
	Header          natsgo.Header                  `json:"header"`
	BodyBase64      string                         `json:"body_base64"`
	Owner           *listenerwire.FanoutOwner      `json:"owner"`
	Checkpoint      *listenerwire.FanoutCheckpoint `json:"checkpoint"`
	ReadError       string                         `json:"read_error"`
	DecodeError     string                         `json:"decode_error"`
}

type longStopNinthReceipts struct {
	writes *KeyWatch
}

func newLongStopNinthReceipts(t *testing.T, r *Rig, writes *KeyWatch, restarts int) *longStopNinthReceipts {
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
	logLongStopNinthReceipt(t, map[string]any{
		"origin": "setup", "source_base": "51f188259fc3e56184e885af7cdae7041772ffad",
		"stream": stream, "stream_identity_at_setup": identity, "stream_identity_error": identityError,
		"restarts": restarts, "classification": "unresolved; raw receipts only",
		"watch_revision": "unknown; KeyWatch retains no stream sequence",
		"watch_order":    "KeyWatch.Seen sorts by stored timestamp; no global apply order is established",
	})
	return &longStopNinthReceipts{writes: writes}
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
			receipt = longStopNinthRawReceipt(KeyWrite{
				Key: native.FanoutBucket + "/" + key, At: msg.Time, Data: msg.Data, Header: natsgo.Header(msg.Header),
			})
			if msg.Subject != "" {
				receipt.Subject = msg.Subject
			}
			present := natsgo.Header(msg.Header).Get("KV-Operation") == ""
			receipt.Present = &present
			if msg.Sequence != 0 {
				receipt.Revision = &msg.Sequence
			}
		}
		receipt.Origin = "pre-acquisition-leader-read"
		receipt.Acquisition = &acquisition
		receipt.StoppedBaseline = stopped
		logLongStopNinthReceipt(t, receipt)
	}
}

func (d *longStopNinthReceipts) capture(t *testing.T) {
	t.Helper()
	seen := d.writes.Seen()
	logLongStopNinthReceipt(t, map[string]any{"origin": "deferred-watch-snapshot", "captured_at": time.Now(), "count": len(seen)})
	for _, write := range seen {
		logLongStopNinthReceipt(t, longStopNinthRawReceipt(write))
	}
}

func longStopNinthRawReceipt(write KeyWrite) longStopNinthReceipt {
	write.Data = slices.Clone(write.Data)
	receipt := longStopNinthReceipt{
		Origin: "watch", Key: write.Key, Subject: "$KV." + native.FanoutBucket + "." + write.Key[len(native.FanoutBucket)+1:],
		StoredAt: write.At, Header: maps.Clone(write.Header), BodyBase64: base64.StdEncoding.EncodeToString(write.Data),
	}
	for key, values := range receipt.Header {
		receipt.Header[key] = slices.Clone(values)
	}
	if receipt.Header.Get("KV-Operation") != "" {
		receipt.DecodeError = "key operation; no live value decoded"
		return receipt
	}
	var err error
	switch write.Key {
	case native.FanoutBucket + "/" + store.OwnerKey(0):
		var owner listenerwire.FanoutOwner
		owner, err = listenerwire.DecodeFanout[listenerwire.FanoutOwner](write.Data)
		if err == nil {
			receipt.Owner = &owner
		}
	case native.FanoutBucket + "/" + listenerwire.CheckpointKey(0):
		var checkpoint listenerwire.FanoutCheckpoint
		checkpoint, err = listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](write.Data)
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
