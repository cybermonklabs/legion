package rolelease

import (
	"strings"
	"time"
)

// ForwardSwitchWait is how long after its barrier a generation's forward record can switch to the
// prefixed forward id form.
const ForwardSwitchWait = 72 * time.Hour

// ForwardRecord is the value of fwd.<generation>, one for each serving generation: the generation
// its key names, the barrier time, the deploy-record evidence, the time of the switch to the
// prefixed forward id form (zero while unswitched) and the count of outstanding legacy-form
// actions. A switched record holds its evidence, no outstanding action and a switch time at least
// ForwardSwitchWait after its barrier.
type ForwardRecord struct {
	Generation  uint64
	Barrier     time.Time
	Evidence    string
	SwitchedAt  time.Time
	Outstanding uint64
}

// Switched reports whether the generation's forwards take the prefixed id form.
func (r ForwardRecord) Switched() bool { return !r.SwitchedAt.IsZero() }

type forwardWire struct {
	Generation  *uint64 `json:"generation,omitzero"`
	Barrier     *string `json:"barrier,omitzero"`
	Evidence    *string `json:"evidence,omitzero"`
	SwitchedAt  *string `json:"switched_at,omitzero"`
	Outstanding *uint64 `json:"outstanding,omitzero"`
}

func forwardKey(generation uint64) string { return "fwd." + generationToken(generation) }

func parseForwardKey(key string) (uint64, error) {
	token, found := strings.CutPrefix(key, "fwd.")
	if !found || strings.Contains(token, ".") {
		return 0, malformed(KindForward, key, "the key is not fwd.<generation>")
	}
	return parseGenerationToken(KindForward, key, token)
}

// EncodeForwardRecord encodes the record stored at key. It refuses a record that
// DecodeForwardRecord would refuse.
func EncodeForwardRecord(key string, record ForwardRecord) ([]byte, error) {
	wire := forwardWire{Generation: new(record.Generation), Barrier: new(formatFixedTime(record.Barrier)), Outstanding: new(record.Outstanding)}
	if record.Evidence != "" {
		wire.Evidence = new(record.Evidence)
	}
	if record.Switched() {
		wire.SwitchedAt = new(formatFixedTime(record.SwitchedAt))
	}
	data, err := encodeCanonical(wire)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeForwardRecord(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeForwardRecord strictly decodes the record stored at key. An undecodable record grants no
// switch and no id form.
func DecodeForwardRecord(key string, data []byte) (ForwardRecord, error) {
	generation, err := parseForwardKey(key)
	if err != nil {
		return ForwardRecord{}, err
	}
	var wire forwardWire
	if err := decodeStrict(KindForward, key, data, &wire); err != nil {
		return ForwardRecord{}, err
	}
	c := recordCheck{kind: KindForward, key: key}
	record := ForwardRecord{
		Generation:  c.counter("generation", wire.Generation, 1),
		Barrier:     c.time("barrier", wire.Barrier),
		Outstanding: c.counter("outstanding", wire.Outstanding, 0),
	}
	if wire.Evidence != nil {
		record.Evidence = c.text("evidence", wire.Evidence)
	}
	if wire.SwitchedAt != nil {
		record.SwitchedAt = c.time("switched_at", wire.SwitchedAt)
	}
	switch {
	case c.err != nil:
	case record.Generation != generation:
		c.fail("member \"generation\" is %d, and the key's generation %d", record.Generation, generation)
	case record.Switched() && (record.Evidence == "" || record.Outstanding != 0):
		c.fail("a switched record holds its deploy-record evidence and no outstanding legacy-form action")
	case record.Switched() && record.SwitchedAt.Before(record.Barrier.Add(ForwardSwitchWait)):
		c.fail("the switch at %s comes before 72 hours after the barrier at %s", formatFixedTime(record.SwitchedAt), formatFixedTime(record.Barrier))
	}
	if c.err != nil {
		return ForwardRecord{}, c.err
	}
	return record, nil
}
