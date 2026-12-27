package jsstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// BucketInfo identifies the stream history whose collection checkpoint describes its frontier.
type BucketInfo struct {
	StreamID      string
	Created       time.Time
	FirstSequence uint64
	LastSequence  uint64
}

// Info reads the bucket's identity and sequence bounds from its stream's leader.
func (b *Bucket) Info(ctx context.Context) (BucketInfo, error) {
	ctx, done, err := b.begin(ctx)
	if err != nil {
		return BucketInfo{}, err
	}
	defer done()
	page, err := b.connection.info(ctx, b.stream, "", 0)
	if err != nil {
		return BucketInfo{}, err
	}
	id := page.Config.Metadata[bus.StreamIDMetadataKey]
	if id == "" || page.Created.IsZero() {
		return BucketInfo{}, fmt.Errorf("jsstore: bucket %s has no stream identity or created time", b.bucket)
	}
	return BucketInfo{StreamID: id, Created: page.Created, FirstSequence: page.State.FirstSeq, LastSequence: page.State.LastSeq}, nil
}

// GetFromLeader reads the key by last_by_subj at the stream leader. A 404 still requires Absent
// before a caller uses absence, exactly as a 404 from Get does.
func (b *Bucket) GetFromLeader(ctx context.Context, key string) (rolelease.Entry, error) {
	if err := literal(key); err != nil {
		return rolelease.Entry{}, err
	}
	ctx, done, err := b.begin(ctx)
	if err != nil {
		return rolelease.Entry{}, err
	}
	defer done()
	msg, err := b.connection.get(ctx, b.stream, getRequest{Last: b.subject(key)})
	if err != nil {
		return rolelease.Entry{}, err
	}
	return b.entryOfMessage(key, msg, 0)
}

// ScanEntry is one header-only stored version encountered by an ordered collection scan.
type ScanEntry struct {
	Key      string
	Sequence uint64
	Headers  native.Headers
	Deleted  bool
}

// Scan visits [frontier,bound) through a named, ephemeral, unfiltered, headers-only pull consumer.
// A consumer that goes silent is replaced by a new one after the last entry visited, and the scan
// ends only where the stream's leader holds nothing more below bound. next is the exclusive end
// whose callbacks all succeeded, including on an error.
func (b *Bucket) Scan(ctx context.Context, frontier, bound uint64, visit func(ScanEntry) error) (next uint64, err error) {
	if visit == nil || frontier > bound || bound == 0 {
		return frontier, errors.New("jsstore: invalid scan range or nil visitor")
	}
	if frontier == bound {
		return bound, nil
	}
	ctx, done, err := b.begin(ctx)
	if err != nil {
		return frontier, err
	}
	defer done()
	page, err := b.connection.info(ctx, b.stream, "", 0)
	if err != nil {
		return frontier, err
	}
	if bound-1 > page.State.LastSeq {
		return frontier, fmt.Errorf("jsstore: scan bound %d exceeds stream tail %d", bound, page.State.LastSeq)
	}
	next = frontier
	for {
		var name string
		if name, err = b.createScan(ctx, next); err != nil {
			return next, err
		}
		next, err = b.scanConsumer(ctx, name, next, bound, visit)
		if errors.Is(err, errSilent) {
			continue
		}
		if deleteErr := b.deleteScan(ctx, name); err == nil {
			err = deleteErr
		}
		return next, err
	}
}

func (b *Bucket) createScan(ctx context.Context, start uint64) (string, error) {
	for {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return "", err
		}
		name := "role_markers_" + hex.EncodeToString(id[:])
		err := b.createScanAs(ctx, name, start)
		if !errors.Is(err, errSilent) {
			return name, err
		}
	}
}

func (b *Bucket) createScanAs(ctx context.Context, name string, start uint64) error {
	config := jetstream.ConsumerConfig{
		Name: name, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: max(start, 1),
		AckPolicy: jetstream.AckNonePolicy, ReplayPolicy: jetstream.ReplayInstantPolicy,
		HeadersOnly: true, InactiveThreshold: 30 * time.Second, MemoryStorage: true, Replicas: 1,
	}
	body, err := json.Marshal(struct {
		Stream string                   `json:"stream_name"`
		Config jetstream.ConsumerConfig `json:"config"`
	}{b.stream, config})
	if err != nil {
		return err
	}
	created, err := b.connection.try(ctx, &nats.Msg{Subject: "$JS.API.CONSUMER.CREATE." + b.stream + "." + name, Data: body})
	if err != nil {
		return err
	}
	_, err = consumerAnswer(created, b.stream, name)
	return err
}

func (b *Bucket) deleteScan(ctx context.Context, name string) error {
	if ctx.Err() != nil {
		return nil
	}
	answer, err := b.connection.try(ctx, &nats.Msg{Subject: "$JS.API.CONSUMER.DELETE." + b.stream + "." + name})
	if errors.Is(err, errSilent) {
		return nil
	}
	if err != nil {
		return err
	}
	return successAnswer(answer)
}

func (b *Bucket) scanConsumer(ctx context.Context, name string, frontier, bound uint64, visit func(ScanEntry) error) (uint64, error) {
	conn := b.connection.conn
	inbox := conn.NewInbox()
	replies, err := conn.SubscribeSync(inbox)
	if err != nil {
		return frontier, err
	}
	defer func() { _ = replies.Unsubscribe() }()
	next, delivered := frontier, uint64(0)
	for {
		if err := b.connection.send(ctx, &nats.Msg{
			Subject: "$JS.API.CONSUMER.MSG.NEXT." + b.stream + "." + name, Reply: inbox,
			Data: []byte(`{"batch":256,"no_wait":true}`),
		}); err != nil {
			return next, err
		}
		for range 256 {
			msg, err := b.connection.next(ctx, replies)
			if err != nil {
				return next, err
			}
			if status := msg.Header.Get("Status"); status != "" {
				if status != "404" && status != "408" {
					return next, fmt.Errorf("jsstore: marker scan answered %s %s", status, msg.Header.Get("Description"))
				}
				answer, err := b.connection.try(ctx, &nats.Msg{Subject: "$JS.API.CONSUMER.INFO." + b.stream + "." + name})
				if err != nil {
					return next, err
				}
				info, err := consumerAnswer(answer, b.stream, name)
				if err != nil {
					return next, err
				}
				if info.Delivered.Consumer != delivered || info.NumPending != 0 {
					return next, errors.New("jsstore: marker scan ended with missing deliveries or pending messages")
				}
				later, err := b.connection.nextStored(ctx, b.stream, b.subject(">"), max(next, 1))
				if err != nil && !errors.Is(err, rolelease.ErrNotFound) {
					return next, err
				}
				if err == nil && later.Sequence < bound {
					return next, fmt.Errorf("jsstore: marker scan ended before the stored message at %d", later.Sequence)
				}
				return bound, nil
			}
			meta, err := msg.Metadata()
			if err != nil {
				return next, err
			}
			if meta.Stream != b.stream || meta.Consumer != name || meta.Sequence.Consumer != delivered+1 || meta.Sequence.Stream < max(next, 1) || len(msg.Data) != 0 {
				return next, errors.New("jsstore: marker scan delivery is not an ordered header-only entry")
			}
			delivered++
			if meta.Sequence.Stream >= bound {
				return bound, nil
			}
			key, ok := strings.CutPrefix(msg.Subject, b.prefix)
			if !ok {
				return next, fmt.Errorf("jsstore: scan subject %s is outside bucket %s", msg.Subject, b.bucket)
			}
			deleted, err := markerOf(msg.Header.Get("KV-Operation"))
			if err != nil {
				return next, err
			}
			var headers native.Headers
			for _, name := range slices.Sorted(maps.Keys(msg.Header)) {
				for _, value := range msg.Header[name] {
					headers = append(headers, native.HeaderField{Name: name, Value: value})
				}
			}
			if err := visit(ScanEntry{Key: key, Sequence: meta.Sequence.Stream, Headers: headers, Deleted: deleted}); err != nil {
				return next, err
			}
			next = meta.Sequence.Stream + 1
		}
	}
}

func consumerAnswer(msg *nats.Msg, stream, name string) (jetstream.ConsumerInfo, error) {
	var answer struct {
		Error *jetstream.APIError `json:"error"`
		jetstream.ConsumerInfo
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return jetstream.ConsumerInfo{}, err
	}
	if answer.Error != nil {
		return jetstream.ConsumerInfo{}, answer.Error
	}
	if answer.Stream != stream || answer.Name != name {
		return jetstream.ConsumerInfo{}, errors.New("jsstore: consumer answer names another stream or consumer")
	}
	return answer.ConsumerInfo, nil
}

// PurgeMarker removes only key's stored messages below sequence+1. It never sends an empty or
// wildcard filter, an unbounded purge, or a purge of protected authority keys.
func (b *Bucket) PurgeMarker(ctx context.Context, key string, sequence uint64) error {
	if err := literal(key); err != nil {
		return err
	}
	if sequence == 0 || sequence == math.MaxUint64 {
		return errors.New("jsstore: marker purge requires a nonzero, nonoverflowing sequence")
	}
	info, err := rolelease.ParseKey(key)
	if err != nil {
		return err
	}
	if info.Bucket != b.bucket {
		return fmt.Errorf("jsstore: key %s belongs to another bucket", key)
	}
	switch info.Kind {
	case rolelease.KindLease, rolelease.KindAdmission, rolelease.KindIndex, rolelease.KindControlOperation:
		if info.Generation == 0 {
			return errors.New("jsstore: lease marker purge requires a generation-qualified key")
		}
	case rolelease.KindSuccessionLink:
	default:
		return fmt.Errorf("jsstore: key %s is protected from marker purge", key)
	}
	ctx, done, err := b.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	body, err := json.Marshal(struct {
		Filter string `json:"filter"`
		Seq    uint64 `json:"seq"`
	}{b.subject(key), sequence + 1})
	if err != nil {
		return err
	}
	answer, err := b.connection.request(ctx, &nats.Msg{Subject: "$JS.API.STREAM.PURGE." + b.stream, Data: body})
	if err != nil {
		return err
	}
	return successAnswer(answer)
}

func successAnswer(msg *nats.Msg) error {
	var answer struct {
		Error   *jetstream.APIError `json:"error"`
		Success bool                `json:"success"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return err
	}
	if answer.Error != nil {
		return answer.Error
	}
	if !answer.Success {
		return errors.New("jsstore: operation was not acknowledged successful")
	}
	return nil
}
