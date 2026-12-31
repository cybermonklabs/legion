package kvpublish

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
)

func TestAWriteTakesOnlyItsOwnAnswer(t *testing.T) {
	t.Parallel()
	const subject = "$KV.marks.mark.owner.one"
	for name, c := range map[string]struct {
		read    uint64
		answer  string
		stored  uint64
		outage  bool
		refusal error
	}{
		"its own acknowledgement":              {4, `{"stream":"KV_marks","seq":5}`, 5, false, nil},
		"a write that states no revision":      {0, `{"stream":"KV_marks","seq":1}`, 1, false, nil},
		"an acknowledgement of another stream": {4, `{"stream":"KV_leases","seq":5}`, 0, true, nil},
		"one at the revision that it states":   {4, `{"stream":"KV_marks","seq":4}`, 0, true, nil},
		"one below the revision that it states": {
			4, `{"stream":"KV_marks","seq":3}`, 0, true, nil,
		},
		"its own refusal": {
			4, `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 6"},"stream":"KV_marks","seq":0}`, 0, false, jetstream.ErrKeyRevisionMismatch,
		},
		"a refusal that names no stream": {
			4, `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 6"}}`, 0, false, jetstream.ErrKeyRevisionMismatch,
		},
		"a refusal of another stream": {
			4, `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 6"},"stream":"KV_leases","seq":0}`, 0, true, nil,
		},
		"an answer that is no acknowledgement": {4, `{"stream":"KV_marks"}`, 0, false, jetstream.ErrInvalidJSAck},
	} {
		t.Run(name, func(t *testing.T) {
			stored, err := acknowledged(subject, c.read, []byte(c.answer))
			if stored != c.stored || IsOutage(err) != c.outage || (err == nil) != (c.stored > 0) || c.refusal != nil && !errors.Is(err, c.refusal) {
				t.Errorf("%d, %v; want %d, an unknown result %t, the refusal %v", stored, err, c.stored, c.outage, c.refusal)
			}
			if c.outage && errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
				t.Errorf("the unknown result %v is a refusal too", err)
			}
		})
	}
}
