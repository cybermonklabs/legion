//go:build unix

package fanouttest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A context's records as the catch-up service writes them into envoy_context_records, and the
// bucket's source that stores each head in ENVOY_NOTIFICATIONS, so a test hands fan-out its
// contexts as production does: through heads the source stored, whose Nats-Stream-Source no
// publisher can forge.

// headsDeliverSubject is where epoch's consumer pushes the bucket's heads to the source, a subject
// of nativeaccounts.ContextSourceDeliveries, which crosses into ENVOY_NOTIFICATIONS' account where
// a case places the bucket in another.
func headsDeliverSubject(epoch uint64) string {
	return strings.TrimSuffix(nativeaccounts.ContextSourceDeliveries, ">") + strconv.FormatUint(epoch, 10)
}

// Heads writes contexts' records into envoy_context_records as the catch-up service writes them,
// each head conditional on the revision it read, and waits until the bucket's source has stored
// each head in ENVOY_NOTIFICATIONS.
type Heads struct {
	t  testing.TB
	kv jetstream.KeyValue
	// records and notifications make the reads at the leaders of envoy_context_records' stream and
	// of ENVOY_NOTIFICATIONS, each as its store account's operator.
	records, notifications *bus.Client
	// stream is the SHA-256 of ENVOY_NOTIFICATIONS' identity, a registration's registration_stream.
	stream string
	// origin is the bucket's stream identity, its logical generation, which each commit's identity
	// names (listenerwire.CatchupHeadIdentity), and mailboxes ENVOY_MAILBOXES' identity, which each
	// registration's watermark names.
	origin, mailboxes string
	// epoch is the epoch of the bucket's source attached last, and external whether the source
	// reads the bucket through nativeaccounts.ContextSourceAPIPrefix.
	epoch    uint64
	external bool
}

// ContextHeads is ContextHeadsOf the first epoch, with envoy_context_records in the store account
// ops' placement names.
func ContextHeads(t testing.TB, ops Operators) *Heads {
	t.Helper()
	return ContextHeadsOf(t, ops, 1, ops.placement.Of(store.ContextRecordsStream))
}

// ContextHeadsOf makes envoy_context_records in account where account holds none, with the copies
// ENVOY_NOTIFICATIONS keeps, one version of each key and no age limit, and the bucket's source into
// ENVOY_NOTIFICATIONS as provisioning configures it for epoch: the durable consumer
// store.ContextHeadsConsumer(epoch) of the bucket's stream, pushed to the source and acknowledged
// by flow control, from the sequence after the bucket's last, filtered to the head keys and the
// sync key, and the source's two subject transforms onto the head subjects and the sync subject.
// The source takes the place of every source ENVOY_NOTIFICATIONS held, and reads the bucket
// through nativeaccounts.ContextSourceAPIPrefix where account is not ENVOY_NOTIFICATIONS' (the
// case's crossing, nativeaccounts.Crossings). It returns a writer of heads as account's operator.
// nats.go declares no consumer of a source, so the consumer and the source are made by the API's
// own requests, each as the operator of the account that holds its stream.
func ContextHeadsOf(t testing.TB, ops Operators, epoch uint64, account string) *Heads {
	t.Helper()
	ctx := testnats.Context(t)
	recordsConn, notificationsConn := ops.AccountConn(account), ops.Conn(bus.Stream)
	notifications, err := jetstream.New(notificationsConn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream, err := notifications.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	info := stream.CachedInfo()
	records, err := jetstream.New(recordsConn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := records.KeyValue(ctx, native.ContextRecordsBucket)
	if errors.Is(err, jetstream.ErrBucketNotFound) {
		kv, err = records.CreateKeyValue(ctx, jetstream.KeyValueConfig{
			Bucket: native.ContextRecordsBucket, History: 1, Storage: jetstream.FileStorage, Replicas: info.Config.Replicas,
			Metadata: map[string]string{bus.StreamIDMetadataKey: id.New()},
		})
	}
	if err != nil {
		t.Fatalf("open %s in %s: %v", native.ContextRecordsBucket, account, err)
	}
	bucketStream, err := records.Stream(ctx, store.ContextRecordsStream)
	if err != nil {
		t.Fatalf("read %s: %v", store.ContextRecordsStream, err)
	}
	origin := bucketStream.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	if origin == "" {
		t.Fatalf("%s in %s names no stream identity", store.ContextRecordsStream, account)
	}
	sum := sha256.Sum256([]byte(info.Config.Metadata[bus.StreamIDMetadataKey]))
	mailboxes, err := ops.JetStream(native.MailboxStream).Stream(ctx, native.MailboxStream)
	if err != nil {
		t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	h := &Heads{t: t, kv: kv, records: &bus.Client{Conn: recordsConn}, notifications: &bus.Client{Conn: notificationsConn}, stream: hex.EncodeToString(sum[:]),
		origin: origin, mailboxes: mailboxes.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey],
		external: account != ops.placement.Of(bus.Stream)}
	h.attach(epoch, bucketStream.CachedInfo().State.LastSeq+1)
	return h
}

// attach makes the durable consumer store.ContextHeadsConsumer(epoch) of the bucket's stream from
// start, and gives ENVOY_NOTIFICATIONS the bucket's source through it in place of every source it
// held (ContextHeadsOf).
func (h *Heads) attach(epoch, start uint64) {
	h.t.Helper()
	consumer, deliver := store.ContextHeadsConsumer(epoch), headsDeliverSubject(epoch)
	keys := "$KV." + native.ContextRecordsBucket + "."
	apiRequest(h.t, h.records.Conn, "$JS.API.CONSUMER.DURABLE.CREATE."+store.ContextRecordsStream+"."+consumer, map[string]any{
		"stream_name": store.ContextRecordsStream,
		"config": map[string]any{
			"durable_name":    consumer,
			"deliver_subject": deliver,
			"deliver_policy":  "by_start_sequence",
			"opt_start_seq":   start,
			"ack_policy":      "flow_control",
			"flow_control":    true,
			"idle_heartbeat":  time.Second,
			"max_ack_pending": 1000,
			"filter_subjects": []string{keys + native.ContextHeadKeyToken + ".*.*", native.ContextSyncKeySubject},
		},
	})
	var current struct {
		Config map[string]any `json:"config"`
	}
	apiAnswer(h.t, h.notifications.Conn, "$JS.API.STREAM.INFO."+bus.Stream, nil, &current)
	source := map[string]any{
		"name":     store.ContextRecordsStream,
		"consumer": map[string]any{"name": consumer, "deliver_subject": deliver},
		"subject_transforms": []any{
			map[string]any{"src": keys + native.ContextHeadKeyToken + ".*.*", "dest": native.ContextPrefix + "{{wildcard(1)}}.{{wildcard(2)}}"},
			map[string]any{"src": native.ContextSyncKeySubject, "dest": native.ContextSyncSubject},
		},
	}
	if h.external {
		source["external"] = map[string]any{"api": nativeaccounts.ContextSourceAPIPrefix}
	}
	current.Config["sources"] = []any{source}
	apiRequest(h.t, h.notifications.Conn, "$JS.API.STREAM.UPDATE."+bus.Stream, current.Config)
	h.epoch = epoch
}

// DetachEpoch deletes the durable consumer of the epoch attached last, as a restore retires the
// source it replaces before writers resume: a restored ENVOY_NOTIFICATIONS, whose configuration
// still names that consumer, takes nothing more through it, so only the next epoch's source
// (AttachNextEpoch, AttachNextEpochAfterBucket) lands what the restore lost.
func (h *Heads) DetachEpoch() {
	h.t.Helper()
	apiRequest(h.t, h.records.Conn, "$JS.API.CONSUMER.DELETE."+store.ContextRecordsStream+"."+store.ContextHeadsConsumer(h.epoch), nil)
}

// AttachNextEpoch attaches the bucket's source of the epoch after the one attached last, from the
// revision after the newest ENVOY_NOTIFICATIONS holds a head or sync record of, as a restore of
// either stream attaches the next epoch's source: the source lands again the bucket's newest value
// of each head key written after that revision, which a restore of ENVOY_NOTIFICATIONS lost.
func (h *Heads) AttachNextEpoch() {
	h.t.Helper()
	start := uint64(1)
	newest, err := h.notifications.LastBySubject(testnats.Context(h.t), bus.Stream, native.ContextPrefix+">")
	switch {
	case errors.Is(err, bus.ErrNoMessage):
	case err != nil:
		h.t.Fatalf("read the newest head record of %s: %v", bus.Stream, err)
	default:
		start = SourcedRevision(h.t, newest.Header) + 1
	}
	h.attach(h.epoch+1, start)
}

// AttachNextEpochAfterBucket attaches the bucket's source of the epoch after the one attached last,
// from the revision after the bucket's last: the source lands only values written from now on.
func (h *Heads) AttachNextEpochAfterBucket() {
	h.t.Helper()
	status, err := h.records.StreamStatus(testnats.Context(h.t), store.ContextRecordsStream, "")
	if err != nil {
		h.t.Fatalf("read %s: %v", store.ContextRecordsStream, err)
	}
	h.attach(h.epoch+1, status.LastSequence+1)
}

// PauseSource pauses or resumes the bucket's source of the epoch attached last and waits until
// that consumer's own leader reports the requested state.
func (h *Heads) PauseSource(paused bool) {
	h.t.Helper()
	ctx := testnats.Context(h.t)
	if err := h.pauseRequest(ctx, paused); err != nil {
		h.t.Fatal(err)
	}
	// The meta leader answers CONSUMER.PAUSE as soon as it proposes the change, before the
	// consumer's own leader applies it, so wait for CONSUMER.INFO from that leader.
	testwait.Until(h.t, fmt.Sprintf("the bucket's source of epoch %d to report paused %t", h.epoch, paused), func() (bool, bool) {
		got, err := h.SourcePaused(ctx)
		switch {
		case leaderless(err):
			return false, false
		case err != nil:
			h.t.Fatal(err)
		}
		return got, got == paused
	})
}

// SetSourcePaused is PauseSource for a caller that cannot fail testing.TB directly.
func (h *Heads) SetSourcePaused(ctx context.Context, paused bool) error {
	if err := h.pauseRequest(ctx, paused); err != nil {
		return err
	}
	var lastErr error
	what := fmt.Sprintf("the bucket's source of epoch %d to report paused %t", h.epoch, paused)
	if err := testwait.InHelper("fanouttest.SetSourcePaused", what, func() bool {
		if ctx.Err() != nil {
			lastErr = ctx.Err()
			return true
		}
		got, err := h.SourcePaused(ctx)
		switch {
		case leaderless(err):
			return false
		case err != nil:
			lastErr = err
			return true
		}
		return got == paused
	}); err != nil {
		return err
	}
	return lastErr
}

// SourcePaused reports whether the consumer leader of the bucket's source of the epoch attached
// last currently holds the consumer paused.
func (h *Heads) SourcePaused(ctx context.Context) (bool, error) {
	consumer := store.ContextHeadsConsumer(h.epoch)
	var info struct {
		Paused bool `json:"paused"`
	}
	if err := apiCall(ctx, h.records.Conn, "$JS.API.CONSUMER.INFO."+store.ContextRecordsStream+"."+consumer, nil, &info); err != nil {
		return false, err
	}
	return info.Paused, nil
}

// clusterNotAvailable is nats-server's JSClusterNotAvailErr. A member of a consumer's group answers
// CONSUMER.INFO with it while the group has no leader, as during a leader change, so a read that
// meets it is made again.
const clusterNotAvailable jetstream.ErrorCode = 10008

func leaderless(err error) bool {
	var refused *jetstream.APIError
	return errors.As(err, &refused) && refused.ErrorCode == clusterNotAvailable
}

func (h *Heads) pauseRequest(ctx context.Context, paused bool) error {
	consumer := store.ContextHeadsConsumer(h.epoch)
	body := map[string]any{}
	if paused {
		body["pause_until"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	}
	var answer struct{}
	if err := apiCall(ctx, h.records.Conn, "$JS.API.CONSUMER.PAUSE."+store.ContextRecordsStream+"."+consumer, body, &answer); err != nil {
		return fmt.Errorf("pause the bucket's source of epoch %d (%t): %w", h.epoch, paused, err)
	}
	return nil
}

// apiRequest sends body to JetStream's API on subject as conn and fails the test on an error
// answer.
func apiRequest(t testing.TB, conn *natsgo.Conn, subject string, body any) {
	t.Helper()
	var answer struct{}
	apiAnswer(t, conn, subject, body, &answer)
}

// apiAnswer sends body, none where nil, to JetStream's API on subject as conn, and decodes its
// answer into out, failing the test on an error answer.
func apiAnswer(t testing.TB, conn *natsgo.Conn, subject string, body, out any) {
	t.Helper()
	if err := apiCall(testnats.Context(t), conn, subject, body, out); err != nil {
		t.Fatal(err)
	}
}

func apiCall(ctx context.Context, conn *natsgo.Conn, subject string, body, out any) error {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encode the request on %s: %w", subject, err)
		}
	}
	msg, err := conn.RequestWithContext(ctx, subject, data)
	if err != nil {
		return fmt.Errorf("request %s: %w", subject, err)
	}
	var refused struct {
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(msg.Data, &refused); err != nil {
		return fmt.Errorf("decode the answer of %s: %w: %s", subject, err, msg.Data)
	}
	if refused.Error != nil {
		return fmt.Errorf("%s refused: %w", subject, refused.Error)
	}
	if err := json.Unmarshal(msg.Data, out); err != nil {
		return fmt.Errorf("decode the answer of %s: %w", subject, err)
	}
	return nil
}

// HeadContext is one context of a session as the catch-up service keeps it: its scope, written once
// as its authority parts, and its head key's newest value and revision.
type HeadContext struct {
	h *Heads
	// SID and Ctx are the context's session and id, the hash of its scope.
	SID, Ctx string
	parts    uint64
	revision uint64
	head     *listenerwire.CatchupContextHead
}

// Context is session sid's context of the scope scope, readOnly and projects, whose authority parts
// it stores at once.
func (h *Heads) Context(sid, scope string, readOnly bool, projects ...string) *HeadContext {
	h.t.Helper()
	projects = slices.Sorted(slices.Values(projects))
	ctx, err := native.ContextID(sid, scope, readOnly, projects)
	if err != nil {
		h.t.Fatalf("the context id of %s: %v", sid, err)
	}
	parts, err := listenerwire.EncodeCatchupAuthorityParts(sid, scope, readOnly, projects)
	if err != nil {
		h.t.Fatalf("the authority parts of %s/%s: %v", sid, ctx, err)
	}
	for n, part := range parts {
		key, err := native.ContextAuthorityKey(sid, ctx, uint64(n))
		if err != nil {
			h.t.Fatalf("the authority key %d of %s/%s: %v", n, sid, ctx, err)
		}
		h.put(key, part)
	}
	return &HeadContext{h: h, SID: sid, Ctx: ctx, parts: uint64(len(parts))}
}

func (h *Heads) put(key string, value []byte) {
	h.t.Helper()
	if _, err := h.kv.Put(testnats.Context(h.t), key, value); err != nil {
		h.t.Fatalf("put %s of %s: %v", key, native.ContextRecordsBucket, err)
	}
}

// changeID is a change's id: 128 random bits as 32 lowercase hexadecimal characters.
func changeID(t testing.TB) string {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("draw a change id: %v", err)
	}
	return hex.EncodeToString(b[:])
}

// digest is topic's digest, after which its text's key is named, storing its text there.
func (c *HeadContext) digest(topic string) string {
	c.h.t.Helper()
	d, err := native.TopicDigest(topic)
	if err != nil {
		c.h.t.Fatalf("the digest of %s: %v", topic, err)
	}
	text, err := listenerwire.EncodeCatchupTopicText(topic)
	if err != nil {
		c.h.t.Fatalf("the text of %s: %v", topic, err)
	}
	key, err := native.ContextTopicKey(c.SID, c.Ctx, d)
	if err != nil {
		c.h.t.Fatalf("the topic key of %s: %v", topic, err)
	}
	c.h.put(key, text)
	return d
}

// followed is the set of digests the context's head follows.
func (c *HeadContext) followed() map[string]bool {
	out := map[string]bool{}
	if c.head != nil {
		for _, d := range c.head.Follows {
			out[d] = true
		}
	}
	return out
}

// Register commits a registration of the context accepting topics, as step 2 of the catch-up
// service commits one, a creation record first where the head key holds no value, then confirms
// it once its sourced head has landed, as step 2 does before it answers; it returns the sequence
// the commit's sourced head landed at, the registration's cut.
func (c *HeadContext) Register(topics ...string) uint64 {
	c.h.t.Helper()
	return c.register(nil, topics...)
}

// RegisterTransfer is Register of a registration that activates transfer.
func (c *HeadContext) RegisterTransfer(transfer listenerwire.CatchupHeadTransfer, topics ...string) uint64 {
	c.h.t.Helper()
	return c.register(&transfer, topics...)
}

// CommitRegistration commits a registration of the context accepting topics as Register does, and
// stops before Register's confirmation, so the registration's owner confirms it
// (store.Owner.ConfirmRegistration). It returns the sequence the commit's sourced head landed at,
// the registration's cut.
func (c *HeadContext) CommitRegistration(topics ...string) uint64 {
	c.h.t.Helper()
	cut, _ := c.commitRegistration(nil, topics...)
	return cut
}

func (c *HeadContext) register(transfer *listenerwire.CatchupHeadTransfer, topics ...string) uint64 {
	c.h.t.Helper()
	cut, head := c.commitRegistration(transfer, topics...)
	change := head.Registration.ID
	// The confirmation rewrites the commit's record, so its identity names the commit's revision.
	commit := c.revision
	confirmed := head
	confirmed.Registration.Identity.Revision, confirmed.Change.Identity.Revision = &commit, &commit
	confirmed.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: cut, Stream: c.h.stream}
	key, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		c.h.t.Fatalf("the head key of %s/%s: %v", c.SID, c.Ctx, err)
	}
	value, err := listenerwire.EncodeCatchup(confirmed)
	if err != nil {
		c.h.t.Fatalf("encode the confirmation of %s/%s: %v", c.SID, c.Ctx, err)
	}
	subject, err := native.ContextHeadKeySubject(c.SID, c.Ctx)
	if err != nil {
		c.h.t.Fatalf("the head-key subject of %s/%s: %v", c.SID, c.Ctx, err)
	}
	// The real owner can confirm while this writer waits for the commit to be sourced. A replicated
	// stream refuses this write while the owner's is in flight, before its leader stores it, so a
	// head key still at the commit's revision after a refusal is written again.
	revision := testwait.Until(c.h.t, fmt.Sprintf("the confirmation of registration %s of %s/%s", change, c.SID, c.Ctx), func() (uint64, bool) {
		revision, err := c.h.kv.Update(testnats.Context(c.h.t), key, value, commit)
		switch {
		case err == nil:
			return revision, true
		case !errors.Is(err, jetstream.ErrKeyRevisionMismatch):
			c.h.t.Fatalf("confirm the registration of %s/%s on revision %d: %v", c.SID, c.Ctx, commit, err)
		}
		msg, err := c.h.records.LastBySubject(testnats.Context(c.h.t), store.ContextRecordsStream, subject)
		if err != nil {
			c.h.t.Fatalf("read the refused confirmation of %s/%s at the leader: %v", c.SID, c.Ctx, err)
		}
		if msg.Sequence == commit {
			return msg.Sequence, false
		}
		stored, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
		if err != nil || stored.Registration.ID != change || stored.Change.ID != change ||
			stored.Registration.ContextRetirementPair == nil || stored.Registration.Seq != cut || stored.Registration.Stream != c.h.stream {
			c.h.t.Fatalf("the head of %s/%s after a refused confirmation does not confirm registration %s at %d in %s: %s, %v",
				c.SID, c.Ctx, change, cut, c.h.stream, msg.Data, err)
		}
		confirmed = stored
		return msg.Sequence, true
	})
	c.revision, c.head = revision, &confirmed
	c.landed(revision)
	return cut
}

// commitRegistration commits a registration of the context accepting topics and activating
// transfer, nil for none, a creation record first where the head key holds no value, and returns
// the sequence the commit's sourced head landed at and the head it committed.
func (c *HeadContext) commitRegistration(transfer *listenerwire.CatchupHeadTransfer, topics ...string) (uint64, listenerwire.CatchupContextHead) {
	c.h.t.Helper()
	before := c.followed()
	accepted := map[string]bool{}
	for _, topic := range topics {
		accepted[c.digest(topic)] = true
	}
	var touches []listenerwire.CatchupHeadTouch
	for _, d := range slices.Sorted(maps.Keys(accepted)) {
		touches = append(touches, listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: d, Follows: true}, B: before[d]})
	}
	for _, d := range slices.Sorted(maps.Keys(before)) {
		if !accepted[d] {
			touches = append(touches, listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: d}, B: true})
		}
	}
	statusBefore := listenerwire.CatchupStatusUnknown
	if c.head != nil && c.head.Lost == "" {
		statusBefore = c.head.Status
	}
	change := changeID(c.h.t)
	identity := listenerwire.CatchupHeadIdentity{Origin: c.h.origin}
	head := listenerwire.CatchupContextHead{
		Status: listenerwire.CatchupStatusRegistered, StatusBefore: statusBefore,
		Registration: listenerwire.CatchupHeadRegistration{
			ID: change, Identity: identity, Accepted: slices.Sorted(maps.Keys(accepted)),
			Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: c.h.mailboxes, ContextWatermark: native.ContextWatermark{At: time.Now().UTC()}}, Transfer: transfer,
		},
		Follows: slices.Sorted(maps.Keys(accepted)),
		Change:  listenerwire.CatchupHeadChange{ID: change, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: nonNil(touches)},
		Parts:   c.parts,
	}
	if c.head == nil {
		c.create()
	}
	return c.Write(head), head
}

// create stores the creation record in the context's head key, which holds no value, as step 2
// does before it commits a change there.
func (c *HeadContext) create() {
	c.h.t.Helper()
	key, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		c.h.t.Fatalf("the head key of %s/%s: %v", c.SID, c.Ctx, err)
	}
	value, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true})
	if err != nil {
		c.h.t.Fatalf("encode a creation record: %v", err)
	}
	revision, err := c.h.kv.Create(testnats.Context(c.h.t), key, value)
	if err != nil {
		c.h.t.Fatalf("create the head key of %s/%s: %v", c.SID, c.Ctx, err)
	}
	c.revision = revision
	c.landed(revision)
}

// Follow commits a follow of topics, and returns the sequence its sourced head landed at.
func (c *HeadContext) Follow(topics ...string) uint64 {
	c.h.t.Helper()
	return c.change(listenerwire.CatchupChangeFollow, true, topics)
}

// Unfollow commits an unfollow of topics, and returns the sequence its sourced head landed at.
func (c *HeadContext) Unfollow(topics ...string) uint64 {
	c.h.t.Helper()
	return c.change(listenerwire.CatchupChangeUnfollow, false, topics)
}

func (c *HeadContext) change(kind listenerwire.CatchupContextChangeKind, follow bool, topics []string) uint64 {
	c.h.t.Helper()
	before := c.followed()
	after := maps.Clone(before)
	var touches []listenerwire.CatchupHeadTouch
	for _, topic := range topics {
		d := c.digest(topic)
		touches = append(touches, listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: d, Follows: follow}, B: before[d]})
		if follow {
			after[d] = true
		} else {
			delete(after, d)
		}
	}
	head := *c.head
	head.StatusBefore = head.Status
	head.Follows = slices.Sorted(maps.Keys(after))
	head.Change = listenerwire.CatchupHeadChange{ID: changeID(c.h.t), Identity: listenerwire.CatchupHeadIdentity{Origin: c.h.origin}, Kind: kind, Topics: nonNil(touches)}
	head.Collect = nil
	return c.Write(head)
}

// Retire commits the context's retirement, and returns the sequence its sourced head landed at.
func (c *HeadContext) Retire() uint64 {
	c.h.t.Helper()
	head := *c.head
	head.StatusBefore = head.Status
	head.Status = listenerwire.CatchupStatusRetired
	head.Change = listenerwire.CatchupHeadChange{ID: changeID(c.h.t), Identity: listenerwire.CatchupHeadIdentity{Origin: c.h.origin}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	head.Collect = nil
	return c.Write(head)
}

// Head is the context's head key's newest value as this writer wrote it.
func (c *HeadContext) Head() listenerwire.CatchupContextHead {
	return *c.head
}

// Write writes head into the context's head key, conditional on the revision it wrote last, and
// returns the sequence at which the bucket's source stored it in ENVOY_NOTIFICATIONS.
func (c *HeadContext) Write(head listenerwire.CatchupContextHead) uint64 {
	c.h.t.Helper()
	key, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		c.h.t.Fatalf("the head key of %s/%s: %v", c.SID, c.Ctx, err)
	}
	value, err := listenerwire.EncodeCatchup(head)
	if err != nil {
		c.h.t.Fatalf("encode the head of %s/%s: %v", c.SID, c.Ctx, err)
	}
	revision, err := c.h.kv.Update(testnats.Context(c.h.t), key, value, c.revision)
	if err != nil {
		c.h.t.Fatalf("write the head of %s/%s on revision %d: %v", c.SID, c.Ctx, c.revision, err)
	}
	c.revision, c.head = revision, &head
	return c.landed(revision)
}

// Landed waits until ENVOY_NOTIFICATIONS holds the sourced head of the context's head key at the
// revision this writer wrote last, and returns its sequence: after a restore of the stream that
// lost it, the sequence the next epoch's source landed it at again (Heads.AttachNextEpoch).
func (c *HeadContext) Landed() uint64 {
	c.h.t.Helper()
	return c.landed(c.revision)
}

// landed waits until ENVOY_NOTIFICATIONS holds the sourced head of the context's head key at
// revision, read at the stream's leader, and returns its sequence.
func (c *HeadContext) landed(revision uint64) uint64 {
	c.h.t.Helper()
	subject, err := native.ContextSubject(c.SID, c.Ctx)
	if err != nil {
		c.h.t.Fatalf("the head subject of %s/%s: %v", c.SID, c.Ctx, err)
	}
	want := strconv.FormatUint(revision, 10)
	next := uint64(0)
	return testwait.Until(c.h.t, fmt.Sprintf("the sourced head of %s at revision %d", subject, revision), func() (uint64, bool) {
		for {
			msg, err := c.h.notifications.NextBySubject(testnats.Context(c.h.t), bus.Stream, subject, next)
			if errors.Is(err, bus.ErrNoMessage) {
				return 0, false
			}
			if err != nil {
				c.h.t.Fatalf("read %s at the leader: %v", subject, err)
			}
			fields := strings.Fields(natsgo.Header(msg.Header).Get("Nats-Stream-Source"))
			if len(fields) > 1 && fields[1] == want {
				return msg.Sequence, true
			}
			next = msg.Sequence + 1
		}
	})
}

// nonNil is touches, or an empty list where it holds none, as the codec writes a list.
func nonNil(touches []listenerwire.CatchupHeadTouch) []listenerwire.CatchupHeadTouch {
	if touches == nil {
		return []listenerwire.CatchupHeadTouch{}
	}
	return touches
}

// TopicKey is the key of session sid's context ctx's text of topic in envoy_context_records.
func TopicKey(t testing.TB, sid, ctx, topic string) string {
	t.Helper()
	digest, err := native.TopicDigest(topic)
	if err != nil {
		t.Fatalf("the digest of %s: %v", topic, err)
	}
	key, err := native.ContextTopicKey(sid, ctx, digest)
	if err != nil {
		t.Fatalf("the text key of %s of %s/%s: %v", topic, sid, ctx, err)
	}
	return key
}

// NoMessageForKey has proxy answer the next n reads of key's newest message in envoy_context_records'
// stream, or every one until its Release where n is testnats.UntilReleased, with no message, as a
// deposed leader or a failed load answers them (testnats.Proxy.NoMessageAnswers).
func NoMessageForKey(t testing.TB, proxy *testnats.Proxy, key string, n int) *testnats.ReplacedAnswers {
	t.Helper()
	return proxy.NoMessageAnswers(t, "$JS.API.STREAM.MSG.GET."+store.ContextRecordsStream,
		`"last_by_subj":"$KV.`+native.ContextRecordsBucket+`.`+key+`"`, n)
}

// SourcedRevision is the revision of the head key that a head the bucket's source stored names in
// header, its Nats-Stream-Source's second field.
func SourcedRevision(t testing.TB, header map[string][]string) uint64 {
	t.Helper()
	value := natsgo.Header(header).Get("Nats-Stream-Source")
	fields := strings.Fields(value)
	if len(fields) < 2 {
		t.Fatalf("the Nats-Stream-Source %q names no revision", value)
	}
	revision, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		t.Fatalf("the Nats-Stream-Source %q names the revision %q: %v", value, fields[1], err)
	}
	return revision
}

// KeyUnavailable is the attributes, by name, of each error record of records that reports key of
// envoy_context_records unavailable (store.ErrKeyUnavailable), in the order logged.
func KeyUnavailable(records []slog.Record, key string) []map[string]slog.Value {
	var out []map[string]slog.Value
	for _, record := range records {
		if record.Level != slog.LevelError {
			continue
		}
		attrs := map[string]slog.Value{}
		record.Attrs(func(attr slog.Attr) bool {
			attrs[attr.Key] = attr.Value
			return true
		})
		if err, ok := attrs["error"].Any().(error); ok && errors.Is(err, store.ErrKeyUnavailable) && attrs["key"].String() == key {
			out = append(out, attrs)
		}
	}
	return out
}
