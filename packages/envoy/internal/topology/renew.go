package topology

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

const (
	renewalReads = 10
	renewalPause = time.Second
)

// ErrSettingsChanged means that a stream's settings are no longer those that were read before.
var ErrSettingsChanged = errors.New("its settings changed since they were read")

var errNotShown = errors.New("its leader does not show the settings that were sent")

// Identity is the identity of a stream as its leader holds it, with what the stream says of the one before it, its
// first and last number and the servers that hold it. Before is empty where no recovery has replaced an identity yet.
type Identity struct {
	Stream, ID string
	Recovery
	First, Last uint64
	Servers     []string

	held rawConfig
}

// Recovery is what a stream says of its identity from before a loss: Before is that identity, Through the last
// number that means the same message under both, and At when the stream took the newest message up to Through,
// the zero time where none stands.
type Recovery struct {
	Before  string
	Through uint64
	At      time.Time
}

// ReadIdentity reads the identity of stream at its leader. As in Apply, only a leader that has led for a minute is
// trusted: until then the error is momentary.
func ReadIdentity(ctx context.Context, conn Requester, stream string) (Identity, error) {
	held, declared, found, err := readStream(ctx, conn, stream)
	switch {
	case err != nil:
		return Identity{}, err
	case !found:
		err = nats.ErrStreamNotFound
	case !held.fromSettledLeader():
		err = errUnsettledLeader
	case declared.Metadata[bus.StreamIDMetadataKey] == "":
		err = bus.ErrNoStreamID
	}
	if err != nil {
		return Identity{}, fmt.Errorf("read %s: %w", named(stream, ""), err)
	}
	identity := Identity{
		Stream: stream, ID: declared.Metadata[bus.StreamIDMetadataKey], Recovery: Recovery{Before: declared.Metadata[topology.RecoveryMetadataPrefix+"before"]},
		First: held.State.FirstSeq, Last: held.State.LastSeq, Servers: []string{held.Cluster.Leader}, held: held.Config,
	}
	for _, replica := range held.Cluster.Replicas {
		identity.Servers = append(identity.Servers, replica.Name)
	}
	if identity.Before == "" {
		return identity, nil
	}
	if identity.Through, err = strconv.ParseUint(declared.Metadata[topology.RecoveryMetadataPrefix+"through"], 10, 64); err != nil {
		return Identity{}, fmt.Errorf("read %s: its number of the last recovery: %w", named(stream, ""), err)
	}
	if identity.At, err = time.Parse(time.RFC3339Nano, declared.Metadata[topology.RecoveryMetadataPrefix+"at"]); err != nil {
		return Identity{}, fmt.Errorf("read %s: its time of the last recovery: %w", named(stream, ""), err)
	}
	return identity, nil
}

// Renew gives the stream of i the identity next in place, writes recovery beside it and changes nothing else.
// JetStream takes no condition with an update, so Renew reads the settings again right before it, and ends with
// ErrSettingsChanged where they are not those of i. It returns nil only once the stream's leader shows the result.
func (i Identity) Renew(ctx context.Context, conn Requester, next string, recovery Recovery) error {
	now, err := ReadIdentity(ctx, conn, i.Stream)
	if err != nil {
		return err
	}
	if !maps.EqualFunc(now.held, i.held, sameJSON) {
		return fmt.Errorf("%s: %w", named(i.Stream, ""), ErrSettingsChanged)
	}
	wanted, err := i.renewed(next, recovery)
	if err != nil {
		return fmt.Errorf("update %s: %w", named(i.Stream, ""), err)
	}
	body, err := json.Marshal(wanted)
	if err != nil {
		return err
	}
	sent := write(ctx, conn, streamUpdateSubject(i.Stream), body)
	eventline.APIErrorCode("Renew", "STREAM.UPDATE", answerCode(sent))
	if sent != nil {
		sent = fmt.Errorf("update %s: %w", named(i.Stream, ""), sent)
	}
	var refused *APIError
	if errors.As(sent, &refused) && !refused.momentary() {
		return sent
	}
	if err := i.awaitShown(ctx, conn, wanted); err != nil {
		return errors.Join(sent, err)
	}
	return nil
}

func (i Identity) awaitShown(ctx context.Context, conn Requester, wanted rawConfig) error {
	for read := 1; ; read++ {
		shown, _, _, err := readStream(ctx, conn, i.Stream)
		if err == nil && maps.EqualFunc(shown.Config, wanted, sameJSON) {
			return nil
		}
		if read == renewalReads {
			return cmp.Or(err, fmt.Errorf("read %s: %w", named(i.Stream, ""), errNotShown))
		}
		select {
		case <-time.After(renewalPause):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (i Identity) renewed(next string, recovery Recovery) (rawConfig, error) {
	var metadata map[string]string
	if err := json.Unmarshal(i.held["metadata"], &metadata); err != nil {
		return nil, fmt.Errorf("decode its metadata: %w", err)
	}
	metadata[bus.StreamIDMetadataKey] = next
	metadata[topology.RecoveryMetadataPrefix+"before"] = recovery.Before
	metadata[topology.RecoveryMetadataPrefix+"through"] = strconv.FormatUint(recovery.Through, 10)
	metadata[topology.RecoveryMetadataPrefix+"at"] = recovery.At.UTC().Format(time.RFC3339Nano)
	wanted := maps.Clone(i.held)
	var err error
	wanted["metadata"], err = json.Marshal(metadata)
	return wanted, err
}
