package marks

import (
	"strconv"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// KeyedCase is the case of an end that has a key: KeyedA or KeyedB.
type KeyedCase string

// UnkeyedCase is the case of an end that has no key: UnkeyedC or UnkeyedM.
type UnkeyedCase string

const (
	KeyedA   KeyedCase   = "a"
	KeyedB   KeyedCase   = "b"
	UnkeyedC UnkeyedCase = "c"
	UnkeyedM UnkeyedCase = "m"
)

// EndKeyPlace is where an end key's put stands: its subject, its sequence and envoy_session_ends'
// stream identity.
type EndKeyPlace struct {
	Subject  string
	Seq      uint64
	StreamID string
}

// AnswerEnd is the end an answer answers: KeyedEnd or UnkeyedEnd.
type AnswerEnd interface{ isAnswerEnd() }

// KeyedEnd is an end (a) or (b), with its key's place.
type KeyedEnd struct {
	Case  KeyedCase
	Place EndKeyPlace
}

// UnkeyedEnd is an end (c) or (m), with the ended mark's binding generation, since two bindings'
// keyless ends of one N would otherwise share an id that ENVOY_NOTIFICATIONS' duplicate window
// drops.
type UnkeyedEnd struct {
	Case              UnkeyedCase
	BindingGeneration uint64
}

func (KeyedEnd) isAnswerEnd()   {}
func (UnkeyedEnd) isAnswerEnd() {}

// WakeID is the Nats-Msg-Id of the copy wake of session sid on lane: over P and oldestSeq, the
// lowest unhandled record.
func WakeID(key []byte, sid, lane string, p, oldestSeq uint64) string {
	return native.LaneMsgID(key, native.LaneKindMarkedMail, sid, lane, decimal(p), decimal(oldestSeq))
}

// LapseWakeID is the Nats-Msg-Id of a presence-lapse wake: the copy wake's inputs and presenceRev,
// the revision of the presence key's last put before the lapse, so it is a new message beside a
// copy wake of the same lowest record.
func LapseWakeID(key []byte, sid, lane string, p, lowest, presenceRev uint64) string {
	return native.LaneMsgID(key, native.LaneKindMarkedMail, sid, lane, decimal(p), decimal(lowest), decimal(presenceRev))
}

// RewakeID is the Nats-Msg-Id of a wake stored again in re-wake interval number interval, over P
// and that interval, so a repeat within one interval collapses and each interval is fresh, under its
// own id word, so no copy wake whose lowest record equals the interval's index shares it.
func RewakeID(key []byte, sid, lane string, p uint64, interval int64) string {
	return native.LaneMsgID(key, native.LaneKindMarkedMailRewake, sid, lane, decimal(p), strconv.FormatInt(interval, 10))
}

// RestoreWakeID is the Nats-Msg-Id of the restore wake on owner's lane for bucket's new identity.
func RestoreWakeID(key []byte, owner, bucket, identity string) string {
	return native.LaneMsgID(key, native.LaneKindMarksRestored, native.OwnerWakePrefix+owner, bucket, identity)
}

// MarkAnswerID is the Nats-Msg-Id of the answer to the mark of N n with publicationID.
func MarkAnswerID(key []byte, sid, lane string, n uint64, publicationID string) string {
	return native.LaneMsgID(key, native.LaneKindMarkAnswer, sid, lane, decimal(n), publicationID)
}

// EndAnswerID is the Nats-Msg-Id of the answer to end of N n.
func EndAnswerID(key []byte, sid, lane string, n uint64, end AnswerEnd) string {
	if e, ok := end.(KeyedEnd); ok {
		return native.LaneMsgID(key, native.LaneKindEndAnswer, sid, lane, decimal(n), string(e.Case), e.Place.Subject, decimal(e.Place.Seq), e.Place.StreamID)
	}
	e := end.(UnkeyedEnd)
	return native.LaneMsgID(key, native.LaneKindEndAnswer, sid, lane, decimal(n), string(e.Case), decimal(e.BindingGeneration))
}

func decimal(n uint64) string {
	return strconv.FormatUint(n, 10)
}
