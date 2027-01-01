package presence

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type StopConditions struct {
	ClientInstanceID string
	InstanceMissing  bool
	Revision         uint64
	EndedAt          time.Time
}

func (c StopConditions) key(sid string) (string, error) {
	switch {
	case c.InstanceMissing != (c.ClientInstanceID == ""):
		return "", fmt.Errorf("instance_missing %t with client instance id %q: the conditions name no one process", c.InstanceMissing, c.ClientInstanceID)
	case c.Revision == 0:
		return "", errors.New("the conditions name no revision to delete at")
	case c.EndedAt.IsZero():
		return "", errors.New("the conditions name no moment the process ended")
	}
	return native.PresenceKey(sid, c.ClientInstanceID)
}

type StopResult string

const (
	Stopped StopResult = "stopped"
	Absent  StopResult = "absent"
	Kept    StopResult = "kept"
)

type KeptReason string

const (
	NewerWrite      KeptReason = "newer_write"
	RegisteredAfter KeptReason = "registered_after"
	OtherInstance   KeptReason = "other_instance"
)

type StopOutcome struct {
	Result StopResult
	Reason KeptReason
}

func kept(reason KeptReason) StopOutcome {
	return StopOutcome{Result: Kept, Reason: reason}
}

// StopIf deletes the record of the one process that conditions names. That process's own record alone
// decides: where it was read, a record of another process that cannot be read stops no delete.
func StopIf(ctx context.Context, js jetstream.JetStream, sid string, conditions StopConditions) (StopOutcome, error) {
	op := "stop the presence of " + sid
	key, err := conditions.key(sid)
	if err != nil {
		return StopOutcome{}, &Refused{Op: op, Err: err}
	}
	entries, _, readErr := readSession(ctx, js, sid, op)
	own := slices.IndexFunc(entries, func(e PresenceEntry) bool {
		return e.ClientInstanceID == conditions.ClientInstanceID && e.InstanceMissing == conditions.InstanceMissing
	})
	switch {
	case own < 0 && readErr != nil:
		return StopOutcome{}, readErr
	case len(entries) == 0:
		return StopOutcome{Result: Absent}, nil
	case own < 0:
		return kept(OtherInstance), nil
	case entries[own].StoredAt.After(conditions.EndedAt):
		return kept(RegisteredAfter), nil
	}
	ctx, cancel := withinDefault(ctx, js)
	defer cancel()
	err = kvpublish.Delete(ctx, js.Conn(), keyPrefix+key, conditions.Revision)
	switch {
	case errors.Is(err, jetstream.ErrKeyRevisionMismatch):
		return kept(NewerWrite), nil
	case err != nil:
		return StopOutcome{}, deleteFailure(ctx, op+": delete "+key, err, func(ctx context.Context) error {
			_, err := js.Stream(ctx, presenceStream)
			eventline.APIError("StopIf", "STREAM.INFO", err)
			return err
		})
	}
	return StopOutcome{Result: Stopped}, nil
}
