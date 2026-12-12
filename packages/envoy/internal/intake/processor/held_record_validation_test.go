//go:build unix

package processor_test

import (
	"bytes"
	"encoding/gob"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/stretchr/testify/require"
)

func TestCorruptHeldStructureCannotAuthorizeObjectReclaim(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*delivery.Delivery)
	}{
		{"missing attempt", func(d *delivery.Delivery) { d.Attempt = "" }},
		{"missing received time", func(d *delivery.Delivery) { d.Received = time.Time{} }},
		{"object size within inline limit", func(d *delivery.Delivery) { d.Size = delivery.InlineLimit }},
		{"object with inline bytes", func(d *delivery.Delivery) { d.Body = []byte("x") }},
		{"object names another attempt", func(d *delivery.Delivery) { d.Attempt = "another" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := stateRig(t)
			clk := clocktest.New(time.Now().UTC())
			d := putOrphan(t, rig, "held-structure", "attempt")
			body, object := d.Body, d.Object
			key := held.Key(intaketest.Identity(t, d.Route, d.SenderID, d.Digest))
			d.Body = nil
			row.edit(&d)
			var encoded bytes.Buffer
			require.NoError(t, gob.NewEncoder(&encoded).Encode(held.Record{Delivery: d, Reason: held.ReasonRefused}))
			kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
			require.NoError(t, err)
			revision, err := kv.Put(key, encoded.Bytes())
			require.NoError(t, err)
			p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
			reclaimPass(t, p, 0)
			clk.Advance(processor.ReclaimAge)
			deleted, err := p.Reclaim(t.Context())
			require.Error(t, err, "corrupt held metadata must not authorize reclaim")
			require.Zero(t, deleted)
			after, err := kv.Get(key)
			require.NoError(t, err)
			require.Equal(t, revision, after.Revision())
			require.Equal(t, encoded.Bytes(), after.Value())
			require.Equal(t, body, readObject(t, rig, object))
			lines := intaketest.LinesOf(t, rig.Logs, "intake held record invalid")
			require.NotEmpty(t, lines)
			require.Equal(t, "ERROR", lines[0]["level"])
		})
	}
}
