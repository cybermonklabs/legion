package comparison

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

// Published compares the envelopes each side published, lane by lane and in their order, and the documents
// whose settlement each side had to resume.
func (c *Context) Published(left, right sidebyside.Published) []Difference {
	into, differ := c.collect()
	for _, lane := range []struct {
		name        string
		left, right []json.RawMessage
	}{{"outbox", left.Outbox, right.Outbox}, {"agents", left.Agents, right.Agents}} {
		prefix := "published " + lane.name + " "
		l, lerr := decodeEnvelopes(lane.left)
		r, rerr := decodeEnvelopes(lane.right)
		if lerr != nil || rerr != nil {
			differ("published "+lane.name, fmt.Sprint(lerr), fmt.Sprint(rerr))
			continue
		}
		c.values(fields{prefix: prefix, leftOut: leftOutEnvelopeMembers, differ: differ}, "", l, r)
		for k := range min(len(l), len(r)) {
			writing(prefix+"/"+strconv.Itoa(k), lane.left[k], lane.right[k], into.named, differ)
		}
	}
	c.resumed(left.Resumed, right.Resumed, differ)
	return into.differences
}

func decodeEnvelopes(envelopes []json.RawMessage) ([]any, error) {
	decoded := make([]any, 0, len(envelopes))
	for _, envelope := range envelopes {
		value, err := DecodeJSON(envelope)
		if err != nil {
			return nil, fmt.Errorf("decode a published envelope: %w", err)
		}
		decoded = append(decoded, value)
	}
	return decoded, nil
}

func (c *Context) resumed(left, right []string, differ func(where, l, r string)) {
	const where, begun = "the settlement of a document", "begun by the server"
	right = slices.Clone(right)
	var alone []string
	for _, id := range left {
		if k := slices.Index(right, c.ids[id]); k >= 0 {
			right = slices.Delete(right, k, k+1)
			continue
		}
		alone = append(alone, id)
	}
	for _, id := range alone {
		if k := slices.IndexFunc(right, func(other string) bool {
			return c.judged("", where, func() bool { return c.sameString(id, other) })
		}); k >= 0 {
			right = slices.Delete(right, k, k+1)
			continue
		}
		differ(where, "resumed for "+id, begun)
	}
	for _, id := range right {
		differ(where, begun, "resumed for "+id)
	}
}
