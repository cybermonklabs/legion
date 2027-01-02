package topology

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
)

// ApplyDenials sets deny_delete and deny_purge on stream, which another owner declares, so that no client
// can take a message out of it. nats-server turns neither off again. Where one of them is off, one update
// sets both and sends every other key back as the stream's leader holds it. Only a leader that has led for
// settledTerm is trusted with that, as in Apply: until then the error is momentary. changes names each of
// the two that was off. found is false where the hub lacks the stream, which ApplyDenials does not make.
func ApplyDenials(ctx context.Context, conn Requester, stream string) (changes []Change, found bool, err error) {
	held, config, found, err := readStream(ctx, conn, stream)
	if err != nil || !found {
		return nil, found, err
	}
	for _, off := range denialsOff(stream, config) {
		changes = append(changes, Change{Stream: stream, Field: off.Field, From: off.Deployed, To: off.Declared})
	}
	if len(changes) == 0 {
		return nil, true, nil
	}
	if held.moving() {
		return []Change{{Stream: stream, Moving: true}}, true, nil
	}
	if !held.fromSettledLeader() {
		return nil, true, fmt.Errorf("update %s: %w", named(stream, ""), errUnsettledLeader)
	}
	wanted := maps.Clone(held.Config)
	wanted["deny_delete"], wanted["deny_purge"] = json.RawMessage("true"), json.RawMessage("true")
	body, err := json.Marshal(wanted)
	if err == nil {
		err = write(ctx, conn, streamUpdateSubject(stream), body)
		eventline.APIErrorCode("ApplyDenials", "STREAM.UPDATE", answerCode(err))
	}
	if err != nil {
		return nil, true, unansweredWrite(fmt.Errorf("update %s: %w", named(stream, ""), err), changes...)
	}
	return changes, true, nil
}

// CheckDenials names each of deny_delete and deny_purge that is off on stream, and compares nothing else of
// it. Of a stream that the hub lacks it names neither.
func CheckDenials(ctx context.Context, conn Requester, stream string) ([]Difference, error) {
	held, config, found, err := readStream(ctx, conn, stream)
	if err != nil || !found || held.moving() {
		return nil, err
	}
	return denialsOff(stream, config), nil
}

func denialsOff(stream string, config nats.StreamConfig) []Difference {
	var off []Difference
	for _, setting := range []struct {
		field string
		on    bool
	}{{"deny_delete", config.DenyDelete}, {"deny_purge", config.DenyPurge}} {
		if !setting.on {
			off = append(off, Difference{Stream: stream, Field: setting.field, Declared: show(true), Deployed: show(false)})
		}
	}
	return off
}
