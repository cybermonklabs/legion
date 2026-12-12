package presence

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// StopConditions are what StopIf compares the presence of an ended client process against: the
// entry ReadSession answered for that process, and the moment the process ended.
type StopConditions struct {
	// ClientInstanceID is the process's client instance id, empty for a process that sent none,
	// which InstanceMissing then says: together they name the process's key (native.PresenceKey).
	ClientInstanceID string
	InstanceMissing  bool
	// Revision is the revision of the process's entry that the read answered, the one revision
	// the stop deletes.
	Revision uint64
	// EndedAt is the moment the process ended: an entry the server stored after it is a later
	// registration's, which the stop keeps.
	EndedAt time.Time
}

// key is the presence key of session sid that c names, or the reason c names none: an id and an
// InstanceMissing that disagree, no revision, whose delete would be a delete at any revision, or
// no moment, after which every entry would be stored.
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

// StopResult is what a stop did: Stopped, Absent or Kept.
type StopResult string

const (
	// Stopped is a stop that deleted the process's entry.
	Stopped StopResult = "stopped"
	// Absent is a stop that found no entry of the session, the outcome the stop wanted.
	Absent StopResult = "absent"
	// Kept is a stop that left the session's presence as it stood, for StopOutcome's Reason.
	Kept StopResult = "kept"
)

// KeptReason is why a stop kept the session's presence.
type KeptReason string

const (
	// NewerWrite is a process's entry at another revision than the conditions name: a write
	// after the read the conditions come from, such as the process's own last heartbeat.
	NewerWrite KeptReason = "newer_write"
	// RegisteredAfter is a process's entry the server stored after the moment the process ended:
	// the registration of a process that started since under the same instance.
	RegisteredAfter KeptReason = "registered_after"
	// OtherInstance is a session whose entries are all other instances': the process's own key
	// holds none, and another process's presence stands.
	OtherInstance KeptReason = "other_instance"
)

// StopOutcome is what StopIf did with the session's presence: Result, and for Kept the Reason.
type StopOutcome struct {
	Result StopResult
	Reason KeptReason
}

func kept(reason KeptReason) StopOutcome {
	return StopOutcome{Result: Kept, Reason: reason}
}

// StopIf is the clean stop of an ended process's presence in session sid, on js. It reads the
// session's presence from the bucket's stream leader as ReadSession does (readSession), and answers
// Absent when the session holds no entry, and Kept with OtherInstance when it holds entries but none
// under the process's own key. The process's entry is kept when the server stored it after
// conditions.EndedAt (RegisteredAfter). Otherwise the entry is deleted only at
// conditions.Revision, by a header-only publish to its key's subject with KV-Operation: DEL and
// Nats-Expected-Last-Subject-Sequence: <Revision>, so a write the key took after the read the
// conditions come from refuses the delete, which answers Kept with NewerWrite; a delete the bucket
// takes answers Stopped. A successor that writes a new instance id writes a key of its own, which
// the stop never reaches. Conditions that name no one process, no revision or no moment are
// refused before anything is sent.
func StopIf(ctx context.Context, js jetstream.JetStream, sid string, conditions StopConditions) (StopOutcome, error) {
	op := "stop the presence of " + sid
	key, err := conditions.key(sid)
	if err != nil {
		return StopOutcome{}, &Refused{Op: op, Err: err}
	}
	conn := js.Conn()
	before := conn.LastError()
	entries, err := readSession(ctx, js, sid, op)
	if err != nil {
		return StopOutcome{}, err
	}
	if len(entries) == 0 {
		return StopOutcome{Result: Absent}, nil
	}
	own := slices.IndexFunc(entries, func(e PresenceEntry) bool {
		return e.ClientInstanceID == conditions.ClientInstanceID && e.InstanceMissing == conditions.InstanceMissing
	})
	switch {
	case own < 0:
		return kept(OtherInstance), nil
	case entries[own].StoredAt.After(conditions.EndedAt):
		return kept(RegisteredAfter), nil
	}
	marker := &nats.Msg{Subject: keyPrefix + key, Header: nats.Header{kvOperationHeader: []string{kvDeleteMarker}}}
	_, err = js.PublishMsg(ctx, marker, jetstream.WithExpectLastSequencePerSubject(conditions.Revision))
	switch {
	case wrongLastSequence(err):
		return kept(NewerWrite), nil
	case err != nil:
		return StopOutcome{}, publishFailure(ctx, op+": delete "+key, err, conn, before, func(ctx context.Context) error {
			_, err := js.Stream(ctx, presenceStream)
			return err
		})
	}
	return StopOutcome{Result: Stopped}, nil
}

// wrongLastSequence reports whether err is the stream's refusal of a publish whose expected last
// subject sequence is not the subject's: code 10071, or 10164 from a replicated stream whose
// winning write is still being replicated (nats.go v1.55.0 jetstream/errors.go:59-65).
func wrongLastSequence(err error) bool {
	var apiErr *jetstream.APIError
	return errors.As(err, &apiErr) &&
		(apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant)
}
