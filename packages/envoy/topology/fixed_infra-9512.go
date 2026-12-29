package topology

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// SessionMarksBucket holds the mark of each suspended session, mark.<owner>.<session>, and each
// owner's complete.<owner>.
const SessionMarksBucket = native.MarksBucket

const roleAnswersBucket = "envoy_role_succession"

// SessionMarksMaxKeys is the most mark keys at once: ten times today's live sessions with a mark that
// stands, and as many ends, which stay for native.MarkEndedTTL.
const SessionMarksMaxKeys = 2 * 21_700

const sessionMarksMaxBytes = 240 << 20

// FirstMarkNumberMax is the highest number at which a store of marks starts. All its numbers stay below 2^53, so that
// TypeScript reads each one exactly.
const FirstMarkNumberMax = 1 << 52

// FirstMarkNumber draws the first number of a new store of marks from random, crypto/rand's Reader for a store in use: one
// from 1 to FirstMarkNumberMax, each as likely as any other. A write that was decided in a store that is gone names one
// number there, and fits a key of the next store only by that draw.
func FirstMarkNumber(random io.Reader) (uint64, error) {
	var drawn [8]byte
	if _, err := io.ReadFull(random, drawn[:]); err != nil {
		return 0, fmt.Errorf("topology: draw the first number of the store of marks: %w", err)
	}
	return binary.BigEndian.Uint64(drawn[:])%FirstMarkNumberMax + 1, nil
}

// SessionMarks declares SessionMarksBucket under identity, a new random envoy_stream_id, and from firstNumber on
// (FirstMarkNumber), both drawn anew at each making of the store, with the fixed reader of each owner in owners. The
// caller gives them, so Declared does not hold it. It keeps one version of each key with no age limit, and refuses a write
// once it is full: a mark, whose agent then stays awake, or an end, which its writer tries again. Its
// limit is twice what SessionMarksMaxKeys marks take, each at its largest. A write may name a time to
// live, which an end does. Purges and roll-ups are refused, so a write to one key removes no other. It has
// no backup: after a loss it starts empty under a new identity, and the owners write their marks again.
func SessionMarks(identity string, firstNumber uint64, owners ...string) (Store, error) {
	if firstNumber == 0 || firstNumber > FirstMarkNumberMax {
		return Store{}, fmt.Errorf("topology: the store of marks from number %d on: it starts at one from 1 to %d", firstNumber, uint64(FirstMarkNumberMax))
	}
	if _, err := native.EncodeComplete(native.Complete{Store: identity}); err != nil {
		return Store{}, fmt.Errorf("topology: the store of marks under identity %q: %w", identity, err)
	}
	marks := bucketStream(&nats.KeyValueConfig{
		Bucket:   SessionMarksBucket,
		History:  1,
		MaxBytes: sessionMarksMaxBytes,
		Storage:  nats.FileStorage,
		Replicas: 3,
	})
	marks.DenyDelete = false
	marks.DenyPurge = true
	marks.AllowRollup = false
	marks.AllowMsgTTL = true
	marks.FirstSeq = firstNumber
	marks.Metadata = map[string]string{consumernames.StreamIdentityMetadataKey: identity}
	store := Store{
		Stream: &marks,
		Owner:  "dispatch://INFRA-9512",
		Source: "dispatch://INFRA-9512/spec#b-m-stores: no age limit, no backup, Nats-TTL for an end, no purge and no roll-up; dispatch://INFRA-9512/comment/2709b98f-f122-4f00-8800-0502d860c4c2 for the size; a delete is allowed for the barrier of a hold; dispatch://INFRA-9512/comment/f71e8f9a-78b6-430b-a872-e1063c3f0044 for the first number",
	}
	for _, owner := range owners {
		readers, err := OwnerReaders(identity, owner)
		if err != nil {
			return Store{}, err
		}
		store.Consumers = append(store.Consumers, readers[0].Consumer)
	}
	return store, nil
}

// OwnerReader is the fixed reader of one owner in one stream.
type OwnerReader struct {
	Stream   string
	Consumer Consumer
}

// OwnerReaderName is the durable name of each of owner's three readers.
func OwnerReaderName(owner string) string { return "marks-" + owner }

// OwnerReaders declares the three fixed readers of owner: its own keys in the store of marks, fan-out's
// answers and the role service's. Provisioning makes them, and the owner reads them by name. It resets the one in the
// store of marks alone.
// Each is filtered to this owner's keys, since another owner's name and titles can be private. The owner
// may not read the state of the store, so its reader there carries the store's identity: whoever makes
// the store under a new identity makes this reader with it.
func OwnerReaders(identity, owner string) ([]OwnerReader, error) {
	if _, err := native.CompleteKey(owner); err != nil {
		return nil, fmt.Errorf("topology: the readers of owner %q: %w", owner, err)
	}
	reader := func(bucket string, metadata map[string]string, keys ...string) OwnerReader {
		filters := make([]string, len(keys))
		for i, key := range keys {
			filters[i] = "$KV." + bucket + "." + key
		}
		return OwnerReader{Stream: "KV_" + bucket, Consumer: Consumer{
			Config: nats.ConsumerConfig{
				Durable:        OwnerReaderName(owner),
				DeliverPolicy:  nats.DeliverAllPolicy,
				AckPolicy:      nats.AckNonePolicy,
				ReplayPolicy:   nats.ReplayInstantPolicy,
				FilterSubjects: filters,
				Metadata:       metadata,
			},
			Owner:  "dispatch://INFRA-9512",
			Source: "dispatch://INFRA-9512/spec, \"The rules\", rules 6 and 11",
		}}
	}
	return []OwnerReader{
		reader(SessionMarksBucket, map[string]string{consumernames.StreamIdentityMetadataKey: identity},
			native.MarkKindMark+"."+owner+".*", native.MarkKindComplete+"."+owner),
		reader(native.FanoutBucket, nil, native.MarkKindMail+"."+owner+".*"),
		reader(roleAnswersBucket, nil, native.MarkKindRoles+"."+owner+".*"),
	}, nil
}
