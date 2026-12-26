package turnon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// BusStores is the StoreReader of c: STREAM.INFO and CONSUMER.INFO asked on c's connection and
// taken only from the stream's leader, the records listed by bus.Client.ListSubjects and the keys
// by bus.Client.StreamStatus' pages.
func BusStores(c *bus.Client) StoreReader { return busStores{c} }

type busStores struct{ c *bus.Client }

// leaderAnswer is the part of a JetStream API answer the reads check: its error, and the cluster
// that names its stream's leader.
type leaderAnswer struct {
	Error   *jetstream.APIError    `json:"error,omitempty"`
	Cluster *jetstream.ClusterInfo `json:"cluster,omitempty"`
}

// request asks subject on c's connection within bus.RequestTimeout and decodes the answer into
// answer, whose embedded leaderAnswer is head: a stream or durable the server does not hold, and a
// request no stream answers, are ErrMissing, and an answer a copy that is not the stream's leader
// gave is an error.
func (b busStores) request(ctx context.Context, subject string, answer any, head *leaderAnswer) error {
	conn := b.c.Connection()
	if conn == nil {
		return errors.New("the NATS connection is closed")
	}
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	reply, err := conn.RequestWithContext(ctx, subject, nil)
	if errors.Is(err, natsgo.ErrNoResponders) {
		return fmt.Errorf("%s: %w: %w", subject, ErrMissing, err)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", subject, err)
	}
	if err := json.Unmarshal(reply.Data, answer); err != nil {
		return fmt.Errorf("%s: decode the answer: %w", subject, err)
	}
	if head.Error != nil {
		if head.Error.ErrorCode == jetstream.JSErrCodeStreamNotFound || head.Error.ErrorCode == jetstream.JSErrCodeConsumerNotFound {
			return fmt.Errorf("%s: %w: %w", subject, ErrMissing, head.Error)
		}
		return fmt.Errorf("%s: %w", subject, head.Error)
	}
	if head.Cluster == nil || head.Cluster.Leader == "" {
		return fmt.Errorf("%s: the copy that answered names no leader", subject)
	}
	for _, peer := range head.Cluster.Replicas {
		if peer != nil && peer.Name == head.Cluster.Leader {
			return fmt.Errorf("%s: the copy that answered names %s, another peer, the leader", subject, peer.Name)
		}
	}
	return nil
}

func (b busStores) StreamInfo(ctx context.Context, stream string) (StreamInfo, error) {
	var answer struct {
		leaderAnswer
		Config *struct {
			natsgo.StreamConfig
			AllowAtomic bool `json:"allow_atomic"`
		} `json:"config"`
	}
	if err := b.request(ctx, "$JS.API.STREAM.INFO."+stream, &answer, &answer.leaderAnswer); err != nil {
		return StreamInfo{}, err
	}
	if answer.Config == nil {
		return StreamInfo{}, fmt.Errorf("STREAM.INFO %s: the answer holds no configuration", stream)
	}
	return StreamInfo{Config: answer.Config.StreamConfig, AllowAtomic: answer.Config.AllowAtomic}, nil
}

func (b busStores) ConsumerInfo(ctx context.Context, stream, durable string) (ConsumerInfo, error) {
	var answer struct {
		leaderAnswer
		Config *jetstream.ConsumerConfig `json:"config"`
	}
	if err := b.request(ctx, "$JS.API.CONSUMER.INFO."+stream+"."+durable, &answer, &answer.leaderAnswer); err != nil {
		return ConsumerInfo{}, err
	}
	if answer.Config == nil {
		return ConsumerInfo{}, fmt.Errorf("CONSUMER.INFO %s %s: the answer holds no configuration", stream, durable)
	}
	return ConsumerInfo{Config: *answer.Config}, nil
}

func (b busStores) ListRecords(ctx context.Context, stream, filter string) ([]string, error) {
	listing, err := b.c.ListSubjects(ctx, stream, filter)
	if err != nil {
		return nil, missing(err)
	}
	return slices.Sorted(maps.Keys(listing.Subjects)), nil
}

func (b busStores) ListKeys(ctx context.Context, stream, filter string) ([]string, error) {
	status, err := b.c.StreamStatus(ctx, stream, filter)
	if err != nil {
		return nil, missing(err)
	}
	return slices.Sorted(maps.Keys(status.Subjects)), nil
}

// missing is err with ErrMissing beside it where it names a stream the server does not hold.
func missing(err error) error {
	if errors.Is(err, bus.ErrNoStream) {
		return fmt.Errorf("%w: %w", ErrMissing, err)
	}
	return err
}
