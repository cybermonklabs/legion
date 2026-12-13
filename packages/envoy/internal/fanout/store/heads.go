package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The head-record adapter: it fills the protocol core's one context value (protocol.ContextRecord)
// from the heads of envoy_context_records that the bucket's source stores in ENVOY_NOTIFICATIONS,
// on notifications.envoy.context.<sid>.<ctx>, and from the context's records in the bucket.
//
// A message on a head subject is a record only when its Nats-Stream-Source header names the
// bucket's stream, which the server refuses on every publish that is not a source's, so no
// publisher can forge one: the header is
// "<stream>:C=<consumer hash> <revision> <filters> <transforms> <origin subject> <identity>"
// (nats-server v2.15.1, server/stream.go, genSourceHeader and composeIName), where the stream is
// the bucket's stream, the consumer is the epoch's durable envoy_context_heads_<epoch>, and the
// revision is the head key's. A head key's delete marker and a purge marker (KV-Operation DEL or
// PURGE) reach the head subject the same way, and neither is a record. A head is decoded with the
// catch-up wire's codec, a creation record being no head; the context's scope, read_only and
// projects come from its authority parts, whose concatenation hashes to ctx, and each topic's text
// from its digest's key, each read at the bucket stream's leader. A head that the context takes
// copies by, a registered one that carries no loss mark, waits for each of those reads: one the
// bucket cannot yet answer holds its source for a read, as every held read does.

// ContextHeadsConsumerPrefix is the name of each epoch's durable consumer of the bucket's stream,
// envoy_context_heads_<epoch>, through which ENVOY_NOTIFICATIONS sources the head keys: a sourced
// head's Nats-Stream-Source names the consumer by the server's hash of its name, the first epoch is
// 1, and each restore of either stream starts the next.
const ContextHeadsConsumerPrefix = "envoy_context_heads_"

// ContextRecordsStream is envoy_context_records' stream, which a sourced head's Nats-Stream-Source
// names.
const ContextRecordsStream = "KV_" + native.ContextRecordsBucket

// streamSourceHeader is the header a source puts on every message it stores, which the server
// refuses on any other publish (nats-server v2.15.1, server/stream.go, JSStreamSource).
const streamSourceHeader = "Nats-Stream-Source"

// ErrHeadRefused is wrapped by the error of a sourced head whose value the catch-up codec refuses:
// the core applies nothing of it, and a later read of the same bytes refuses it again.
var ErrHeadRefused = errors.New("store: a sourced head the head codec refuses")

// ContextBucket reads the values of envoy_context_records.
type ContextBucket interface {
	// Value is key's value and true, or false where the bucket holds none: no message, or a delete
	// or purge marker. An error decides nothing about the key.
	Value(ctx context.Context, key string) ([]byte, bool, error)
}

// LeaderBucket is the ContextBucket that reads each value at the bucket stream's leader, by a
// stream message get of the key's subject (bus.Client.LastBySubject).
type LeaderBucket struct {
	Client *bus.Client
}

// Value reads key's newest message at ContextRecordsStream's leader.
func (b LeaderBucket) Value(ctx context.Context, key string) ([]byte, bool, error) {
	msg, err := b.Client.LastBySubject(ctx, ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+key)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case nats.Header(msg.Header).Get(kvOperationHeader) != "":
		return nil, false, nil
	}
	return msg.Data, true, nil
}

// HeadRecords is the head-record adapter of an owner of the bucket's source epoch, and every epoch
// before it.
type HeadRecords struct {
	bucket ContextBucket
	// epoch is the current epoch, and epochs each epoch up to it, by the server's hash of its
	// consumer's name.
	epoch  uint64
	epochs map[string]uint64
}

// NewHeadRecords is the adapter reading from bucket, of the bucket's source in epoch epoch, 1 for a
// bucket never restored and 0 taken as 1.
func NewHeadRecords(bucket ContextBucket, epoch uint64) *HeadRecords {
	epoch = max(epoch, 1)
	h := &HeadRecords{bucket: bucket, epoch: epoch, epochs: make(map[string]uint64, epoch)}
	for n := uint64(1); n <= epoch; n++ {
		h.epochs[ConsumerHash(ContextHeadsConsumer(n))] = n
	}
	return h
}

// Epoch is the current epoch of the bucket's source the adapter knows.
func (h *HeadRecords) Epoch() uint64 { return h.epoch }

// ContextHeadsConsumer is the name of epoch's durable consumer of the bucket's stream.
func ContextHeadsConsumer(epoch uint64) string {
	return ContextHeadsConsumerPrefix + strconv.FormatUint(epoch, 10)
}

// consumerHashDigits are the digits of the server's name hash (nats-server v2.15.1,
// server/accounts.go, digits).
const consumerHashDigits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// ConsumerHash is the server's hash of a consumer's name, as a source's Nats-Stream-Source names
// the consumer it reads through: the first eight bytes of the name's SHA-256, each a digit of base
// 62 (nats-server v2.15.1, server/events.go, getHash).
func ConsumerHash(name string) string {
	sum := sha256.Sum256([]byte(name))
	out := make([]byte, 8)
	for i := range out {
		out[i] = consumerHashDigits[int(sum[i]%byte(len(consumerHashDigits)))]
	}
	return string(out)
}

// SourcedHead is what a message on a head subject's Nats-Stream-Source says of it: the epoch of
// the source that stored it and the head key's revision it holds.
type SourcedHead struct {
	Epoch, Revision uint64
}

// errUnknownEpoch is wrapped by the error of a head whose source's consumer names no epoch the
// adapter knows: one a restore started after the owner's activation, which the owner learns at
// its next one, and until then holds the source.
var errUnknownEpoch = errors.New("store: a head stored by a source of an epoch the owner does not know")

// sourced is what header says of a message on the head subject of sid and ctx, and false where
// the message is no record: its Nats-Stream-Source does not name the bucket's stream through an
// epoch's consumer, or names another key's origin, or it is a delete or purge marker.
func (h *HeadRecords) sourced(header map[string][]string, sid, ctx string) (SourcedHead, bool, error) {
	hdr := nats.Header(header)
	if hdr.Get(kvOperationHeader) != "" {
		return SourcedHead{}, false, nil
	}
	// The header's fields are separated by one space each; a source of more than one filter joins
	// its filters, and its transforms, with a form feed (composeIName), inside one field.
	fields := strings.Split(hdr.Get(streamSourceHeader), " ")
	if len(fields) < 5 {
		return SourcedHead{}, false, nil
	}
	name, consumer, ok := strings.Cut(fields[0], ":C=")
	if !ok || name != ContextRecordsStream || strings.Contains(consumer, ":") {
		return SourcedHead{}, false, nil
	}
	origin, err := native.ContextHeadKeySubject(sid, ctx)
	if err != nil || fields[4] != origin {
		return SourcedHead{}, false, nil
	}
	revision, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil || revision == 0 {
		return SourcedHead{}, false, nil
	}
	epoch, ok := h.epochs[consumer]
	if !ok {
		return SourcedHead{}, false, fmt.Errorf("%w: consumer hash %s", errUnknownEpoch, consumer)
	}
	return SourcedHead{Epoch: epoch, Revision: revision}, true, nil
}

// Record is the record src, a message on a context's head subject, holds, for the core; nil where
// the message is no record. known is the core's state of the context, whose scope and topic texts
// need not be read again, nil for a context no head has spoken for. An error wrapping
// ErrHeadRefused is a head the codec refuses, which the core takes as no record; any other error
// is a read the bucket did not answer, for which the caller holds src and reads again.
func (h *HeadRecords) Record(ctx context.Context, src protocol.Source, known *protocol.ContextState) (*protocol.ContextRecord, error) {
	cls := protocol.Classify(src.Subject)
	if cls.Class != protocol.ClassContextRecord {
		return nil, fmt.Errorf("store: %s is no context's head subject", src.Subject)
	}
	sid, cid := cls.Session, cls.Context
	at, ok, err := h.sourced(src.Header, sid, cid)
	if err != nil || !ok {
		return nil, err
	}
	rec := &protocol.ContextRecord{Epoch: at.Epoch, Revision: at.Revision}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextCreation](src.Data); err == nil {
		return rec, nil
	}
	head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](src.Data)
	if err != nil {
		return nil, fmt.Errorf("%w: the head at %d of %s: %w", ErrHeadRefused, src.Seq, src.Subject, err)
	}
	rec.Head = &head
	// A head the context takes copies by needs every read; one that copies nothing reads what the
	// bucket holds, for the follow state at an earlier position.
	needed := head.Status == listenerwire.CatchupStatusRegistered && head.Lost == ""
	var texts map[string]string
	var scope *protocol.Scope
	if known != nil {
		texts = known.Texts()
		if known.Parts == head.Parts && known.Scope.Scope != "" {
			s := known.Scope
			scope = &s
		}
	}
	if scope == nil {
		if scope, err = h.scope(ctx, sid, cid, head.Parts, needed); err != nil {
			return nil, err
		}
	}
	rec.Scope = scope
	required := map[string]bool{}
	if needed {
		for _, digest := range head.Follows {
			required[digest] = true
		}
		if head.Registration.Transfer != nil {
			for _, digest := range head.Registration.Accepted {
				required[digest] = true
			}
		}
	}
	digests := slices.Concat(head.Follows, head.Registration.Accepted)
	for _, touch := range head.Change.Topics {
		digests = append(digests, touch.T)
	}
	rec.Texts = make(map[string]string, len(digests))
	for _, digest := range digests {
		if _, done := rec.Texts[digest]; done {
			continue
		}
		if text, ok := texts[digest]; ok {
			rec.Texts[digest] = text
			continue
		}
		text, ok, err := h.topic(ctx, sid, cid, digest)
		switch {
		case err != nil:
			return nil, err
		case ok:
			rec.Texts[digest] = text
		case required[digest]:
			return nil, fmt.Errorf("store: the bucket holds no text of the topic %s that the head at %d of %s follows", digest, src.Seq, src.Subject)
		}
	}
	return rec, nil
}

// scope is the scope sid's context cid's parts authority parts hold, read in order; nil where the
// bucket does not hold every part, which is an error where the head needs it.
func (h *HeadRecords) scope(ctx context.Context, sid, cid string, parts uint64, needed bool) (*protocol.Scope, error) {
	values := make([][]byte, 0, parts)
	for n := range parts {
		key, err := native.ContextAuthorityKey(sid, cid, n)
		if err != nil {
			return nil, err
		}
		value, ok, err := h.bucket.Value(ctx, key)
		if err != nil {
			return nil, fmt.Errorf("store: read the authority part %s: %w", key, err)
		}
		if !ok {
			if needed {
				return nil, fmt.Errorf("store: the bucket holds no authority part %s of a head the context takes copies by", key)
			}
			return nil, nil
		}
		values = append(values, value)
	}
	scope, readOnly, projects, err := listenerwire.DecodeCatchupAuthorityParts(sid, cid, values)
	if err != nil {
		if needed {
			return nil, fmt.Errorf("store: the authority parts of %s/%s: %w", sid, cid, err)
		}
		return nil, nil
	}
	// The stored authority parts carry read_only but no approve-only flag, since the context id
	// hashes none, and no Envoy verifier admits an approve-only token as a session's: a context's
	// scope is never approve-only, as catch-up reads every record's scope too (internal/catchup's
	// scopeOfRecord).
	return &protocol.Scope{Scope: scope, ReadOnly: readOnly, ApproveOnly: false, Projects: projects}, nil
}

// topic is the text of sid's context cid's topic of digest, and false where the bucket holds none,
// or holds text that is not the digest's.
func (h *HeadRecords) topic(ctx context.Context, sid, cid, digest string) (string, bool, error) {
	key, err := native.ContextTopicKey(sid, cid, digest)
	if err != nil {
		return "", false, err
	}
	value, ok, err := h.bucket.Value(ctx, key)
	if err != nil {
		return "", false, fmt.Errorf("store: read the topic text %s: %w", key, err)
	}
	if !ok {
		return "", false, nil
	}
	text, err := listenerwire.DecodeCatchupTopicText(value)
	if err != nil {
		return "", false, nil
	}
	if got, err := native.TopicDigest(text); err != nil || got != digest {
		return "", false, nil
	}
	return text, true, nil
}

// Resume is the core's state of sid's context cid from its stored value in envoy_fanout: what the
// value holds, the scope its authority parts hold and the text of each topic it follows, each read
// from the bucket. A registered context waits for each read; a retired or unknown one reads what
// the bucket holds.
func (h *HeadRecords) Resume(ctx context.Context, sid, cid string, value listenerwire.FanoutContextState) (protocol.ContextState, error) {
	st := protocol.ContextState{
		Status:   value.Status,
		Change:   value.Change,
		Cut:      value.Cut,
		Revision: value.Revision,
		Epoch:    value.Epoch,
		Parts:    value.Parts,
		Accepted: slices.Clone(value.Accepted),
		Follows:  slices.Clone(value.Follows),
		Absence:  time.Duration(value.AbsenceMs) * time.Millisecond,
	}
	if value.RetiredSeq != nil {
		st.RetiredSeq = *value.RetiredSeq
	}
	needed := value.Status == listenerwire.FanoutContextStatusRegistered
	scope, err := h.scope(ctx, sid, cid, value.Parts, needed)
	if err != nil {
		return protocol.ContextState{}, err
	}
	if scope != nil {
		st.Scope = *scope
	}
	for _, digest := range st.Follows {
		text, ok, err := h.topic(ctx, sid, cid, digest)
		switch {
		case err != nil:
			return protocol.ContextState{}, err
		case ok:
			st.Topics = append(st.Topics, text)
		case needed:
			return protocol.ContextState{}, fmt.Errorf("store: the bucket holds no text of the topic %s that %s/%s follows", digest, sid, cid)
		}
	}
	return st, nil
}

// ContextStateValue is st as envoy_fanout stores it, with presenceAt, the stored time of its
// session's last presence record the owner read: its topics by digest and its scope by the count of
// its authority parts. A state no head has put in force, with no change, has no value.
func ContextStateValue(st protocol.ContextState, presenceAt time.Time) (listenerwire.FanoutContextState, bool) {
	if st.Change == "" {
		return listenerwire.FanoutContextState{}, false
	}
	value := listenerwire.FanoutContextState{
		Status:     st.Status,
		Change:     st.Change,
		Cut:        st.Cut,
		Revision:   st.Revision,
		Epoch:      st.Epoch,
		Parts:      st.Parts,
		Accepted:   slices.Clone(st.Accepted),
		Follows:    slices.Clone(st.Follows),
		PresenceAt: presenceAt,
		AbsenceMs:  uint64(st.Absence / time.Millisecond),
	}
	if st.RetiredSeq != 0 {
		seq := st.RetiredSeq
		value.RetiredSeq = &seq
	}
	if value.Accepted == nil {
		value.Accepted = []string{}
	}
	if value.Follows == nil {
		value.Follows = []string{}
	}
	return value, true
}
