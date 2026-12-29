package topology

import (
	"fmt"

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

// SessionMarks declares SessionMarksBucket under identity, a new random envoy_stream_id at each making of
// the store, with the fixed reader of each owner in owners. The caller gives the identity and the owners,
// so Declared does not hold it. It keeps one version of each key with no age limit, and refuses a write
// once it is full: a mark, whose agent then stays awake, or an end, which its writer tries again. Its
// limit is twice what SessionMarksMaxKeys marks take, each at its largest. A write may name a time to
// live, which an end does. Purges and roll-ups are refused, so a write to one key removes no other. It has
// no backup: after a loss it starts empty under a new identity, and the owners write their marks again.
func SessionMarks(identity string, owners ...string) (Store, error) {
	if _, err := native.EncodeComplete(native.Complete{Store: identity}); err != nil {
		return Store{}, fmt.Errorf("topology: the store of marks under identity %q: %w", identity, err)
	}
	marks := sessionMarksStream()
	marks.Metadata = map[string]string{consumernames.StreamIdentityMetadataKey: identity}
	store := Store{
		Stream: &marks,
		Owner:  "dispatch://INFRA-9512",
		Source: "dispatch://INFRA-9512/spec#b-m-stores: no age limit, no backup, Nats-TTL for an end, no purge and no roll-up; dispatch://INFRA-9512/comment/2709b98f-f122-4f00-8800-0502d860c4c2 for the size; a delete is allowed for the barrier of a hold",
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

func sessionMarksStream() nats.StreamConfig {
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
	return marks
}

// OwnerReader is the fixed reader of one owner in one stream.
type OwnerReader struct {
	Stream   string
	Consumer Consumer
}

// OwnerReaderName is the durable name of each of owner's three readers.
func OwnerReaderName(owner string) string { return "marks-" + owner }

// OwnerReaders declares the three fixed readers of owner: its own keys in the store of marks, fan-out's
// answers and the role service's. Provisioning makes them, and the owner resets and reads them by name.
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
