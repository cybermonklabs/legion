// Package bodies is the one put and delete of an object of either body store of webhook intake,
// envoy_intake_bodies and envoy_intake_ci_pending_bodies, for both programs (R7 of the intake
// spec). A put is the whole body, with nats.go's PutBytes, so each chunk but the last holds
// nats.go's default 128 KiB, and with no description, headers or metadata, under a name whose
// attempt id is at most MaxAttemptID characters: so each meta record stays under 1,024 bytes,
// which the stores' sizes count. A delete is two purges and writes nothing: first the object's
// chunks, under the NUID its meta record names, then its meta subject below the sequence after
// the meta record it read, so a meta record a later put wrote under the same name stays. Neither
// program calls nats.go's Delete, which writes a delete marker first: a store with no age limit
// keeps each marker for good, a full store refuses the marker, and a crash between its two steps
// leaves the marker with the chunks gone.
package bodies

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"
)

// MaxAttemptID is the longest attempt id an object's name holds: the receiver's attempt id, the
// segment after the route, the sender's token and the digest (delivery.ObjectName), before a
// pending body's copy id where the name has one.
const MaxAttemptID = 64

// attemptSegment is the place of the attempt id among a name's dot-separated segments:
// <route>.<token>.<digest>.<attempt>, and a pending body's <copy> after it.
const attemptSegment = 3

// ErrName is wrapped by Put's refusal of a name that holds no attempt id, or one longer than
// MaxAttemptID.
var ErrName = errors.New("intake bodies: not an object name of a body store")

// Store is one body store, opened, never made.
type Store struct {
	js      nats.JetStreamContext
	bucket  string
	objects nats.ObjectStore
}

// Open binds the body store bucket that js reaches; it makes nothing.
func Open(js nats.JetStreamContext, bucket string) (*Store, error) {
	objects, err := js.ObjectStore(bucket)
	if err != nil {
		return nil, fmt.Errorf("intake bodies: open the body store %s: %w", bucket, err)
	}
	return &Store{js: js, bucket: bucket, objects: objects}, nil
}

// Objects is the store as nats.go reads and lists it, as a stored delivery's read takes it
// (delivery.Read).
func (s *Store) Objects() nats.ObjectStore { return s.objects }

// Put puts body whole as the object name, with no description, headers or metadata, and returns
// once the store has acknowledged it. It refuses a name whose attempt id is absent or longer than
// MaxAttemptID (ErrName). A store's refusal is returned as nats.go answers it, a full store's
// among them.
func (s *Store) Put(ctx context.Context, name string, body []byte) error {
	segments := strings.Split(name, ".")
	if len(segments) <= attemptSegment || segments[attemptSegment] == "" || len(segments[attemptSegment]) > MaxAttemptID {
		return fmt.Errorf("%w: %q holds no attempt id of 1 to %d characters", ErrName, name, MaxAttemptID)
	}
	_, err := s.objects.PutBytes(name, body, nats.Context(ctx))
	return err
}

// Delete deletes the object name with two purges and no write: first its chunks
// ($O.<bucket>.C.<nuid>, the NUID of the meta record it reads), then its meta subject below the
// sequence after that meta record (a purge with a sequence), so a meta record a later put wrote
// under the same name stays, with its chunks. A delete stopped between its two purges leaves a
// meta record whose chunks are gone, which a later Delete of the name removes. An object already
// gone is deleted. A purge writes nothing, so a full store takes it.
func (s *Store) Delete(ctx context.Context, name string) error {
	stream := "OBJ_" + s.bucket
	meta := "$O." + s.bucket + ".M." + base64.URLEncoding.EncodeToString([]byte(name))
	record, err := s.js.GetLastMsg(stream, meta, nats.Context(ctx))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("intake bodies: read the meta record of %s: %w", name, err)
	}
	var info nats.ObjectInfo
	if err := json.Unmarshal(record.Data, &info); err != nil {
		return fmt.Errorf("intake bodies: decode the meta record of %s: %w", name, err)
	}
	if info.NUID != "" {
		if err := s.purge(ctx, stream, &nats.StreamPurgeRequest{Subject: "$O." + s.bucket + ".C." + info.NUID}); err != nil {
			return fmt.Errorf("intake bodies: purge the chunks of %s: %w", name, err)
		}
	}
	if err := s.purge(ctx, stream, &nats.StreamPurgeRequest{Subject: meta, Sequence: record.Sequence + 1}); err != nil {
		return fmt.Errorf("intake bodies: purge the meta record of %s: %w", name, err)
	}
	return nil
}

// purge sends request, a purge of stream, unless ctx has ended. nats.go v1.55.0's PurgeStream
// reads no context among its options (only the request), so the purge is bounded by the JetStream
// context's own wait, and ctx is read before it is sent.
func (s *Store) purge(ctx context.Context, stream string, request *nats.StreamPurgeRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.js.PurgeStream(stream, request)
}
