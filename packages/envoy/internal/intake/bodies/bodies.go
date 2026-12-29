package bodies

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
)

const MaxAttemptID = 22

const attemptSegment = 3

var ErrName = errors.New("intake bodies: not an object name of a body store")

type Store struct {
	js      nats.JetStreamContext
	bucket  string
	objects nats.ObjectStore
}

func Open(js nats.JetStreamContext, bucket string) (*Store, error) {
	objects, err := js.ObjectStore(bucket)
	eventline.APIError("Open", "STREAM.INFO", err)
	if err != nil {
		return nil, fmt.Errorf("intake bodies: open the body store %s: %w", bucket, err)
	}
	return &Store{js: js, bucket: bucket, objects: objects}, nil
}

func (s *Store) Objects() nats.ObjectStore { return s.objects }

func (s *Store) Put(ctx context.Context, name string, body []byte) error {
	segments := strings.Split(name, ".")
	if len(segments) <= attemptSegment || segments[attemptSegment] == "" || len(segments[attemptSegment]) > MaxAttemptID {
		return fmt.Errorf("%w: %q holds no attempt id of 1 to %d characters", ErrName, name, MaxAttemptID)
	}
	_, err := s.objects.PutBytes(name, body, nats.Context(ctx))
	return err
}

func (s *Store) Delete(ctx context.Context, name string) error {
	stream := "OBJ_" + s.bucket
	meta := "$O." + s.bucket + ".M." + base64.URLEncoding.EncodeToString([]byte(name))
	record, err := s.js.GetLastMsg(stream, meta, nats.Context(ctx))
	eventline.APIError("Store.Delete", "STREAM.MSG.GET", err)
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

func (s *Store) purge(ctx context.Context, stream string, request *nats.StreamPurgeRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.js.PurgeStream(stream, request)
	eventline.APIError("Store.purge", "STREAM.PURGE", err)
	return err
}
