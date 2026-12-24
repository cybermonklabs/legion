package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The end reader. An owner reads the end keys of envoy_session_ends through its partition's
// provisioned end durable, envoy-fanout-envoy_session_ends-p<partition>, which delivers every end
// key from the sequence the reader resets it to, takes no acknowledgement and is never removed for
// inactivity; fan-out never creates it. Unlike the presence and positions readers, the end reader
// has no take-once rule, since an end applied again changes nothing: it takes each delivery whose
// consumer sequence follows the last one it took since its reset, and on a skipped or repeated one,
// a former owner's pull still outstanding or a durable made again, it resets the durable to 1.
// Since nothing is acknowledged, a delivery lost on its way counts as delivered and nothing later
// shows it, so after a pull that ends with none the reader compares the last stream sequence it took
// with the stream's last sequence at the leader, read at least each CheckEvery, and while it stands
// below it resets the durable to the sequence after the last end it took, at most once each
// CheckEvery: a newest message that no end key holds, the held read's barrier key or a deleted end
// key, then costs one reset a check interval. ReadAgain resets the durable to 1 for the partition's
// named reset points.

// EndDelivery is one end key the end reader took: its value, the zero MarkEnd where the value does
// not decode; its key, end.<owner>.<sid> or its .op form; its stream sequence and stored time; and
// the identity of envoy_session_ends the reader read it under.
type EndDelivery struct {
	End      native.MarkEnd
	Key      string
	Seq      uint64
	StoredAt time.Time
	StreamID string
}

// EndReaderHooks are the end reader's test seams. BeforePull, nil in production, runs before each
// pull with the reader's partition; CheckEvery, zero in production for bucketCheckEvery, is the
// longest the reader goes without reading the stream's last sequence at its leader, and the least
// time between two forward resets.
type EndReaderHooks struct {
	BeforePull func(partition uint32)
	CheckEvery time.Duration
}

// EndPullExpiry is the longest an end reader's pull stays outstanding on its durable: a pull a
// deposed owner left can take an end until then.
const EndPullExpiry = readerWait

// endReaderDurable is partition's end durable on envoy_session_ends.
func endReaderDurable(partition uint32) string {
	return "envoy-fanout-" + native.EndsBucket + "-p" + strconv.FormatUint(uint64(partition), 10)
}

// EndReader is an owner's reader of envoy_session_ends' end keys. Its goroutine alone pulls, reads
// the stream's tail and resets the durable.
type EndReader struct {
	owner    *Owner
	durable  string
	consumer jetstream.Consumer
	take     func(EndDelivery)
	hooks    EndReaderHooks
	every    time.Duration

	// identity is the stream identity the reader reads under; at the last stream sequence it took
	// since its reset, and delivered the consumer sequence of that delivery; last the stream's last
	// sequence at the latest leader read, due again at checkAt; forwardAt the earliest time of the
	// next forward reset. Only run's goroutine touches them after the start.
	identity      string
	at, delivered uint64
	last          uint64
	checkAt       time.Time
	forwardAt     time.Time

	// current is identity, readable from any goroutine (Identity).
	current atomic.Pointer[string]
	again   atomic.Bool
	stop    chan struct{}
	once    sync.Once
	done    chan struct{}
}

// ReadEnds starts the owner's end reader on its partition's end durable: it reads
// envoy_session_ends' identity and last sequence at the leader, refusing a stream that carries no
// identity, opens the durable, resets it to 1 and pulls until Stop or the owner's stop, handing take
// each end key it takes, one at a time, in stream order. Once EndPullExpiry has passed since the
// start, it resets to 1 again, so an end a deposed owner's outstanding pull took is read again.
func (o *Owner) ReadEnds(ctx context.Context, take func(EndDelivery), hooks EndReaderHooks) (*EndReader, error) {
	if err := o.Err(); err != nil {
		return nil, err
	}
	durable := endReaderDurable(o.cfg.Partition)
	var status bus.StreamStatus
	var consumer jetstream.Consumer
	var statusErr, consumerErr error
	var reads sync.WaitGroup
	reads.Go(func() { status, statusErr = o.h.status(ctx, endsStream, "") })
	reads.Go(func() { consumer, consumerErr = o.h.js.Consumer(ctx, endsStream, durable) })
	reads.Wait()
	if statusErr != nil {
		return nil, fmt.Errorf("store: read %s's identity and last sequence: %w", native.EndsBucket, statusErr)
	}
	if !native.ValidStreamID(status.ID) {
		return nil, fmt.Errorf("store: %s carries no stream identity in %s, and an owner reads ends only under one", endsStream, bus.StreamIDMetadataKey)
	}
	if consumerErr != nil {
		return nil, fmt.Errorf("store: open the end durable %s: %w", durable, consumerErr)
	}
	r := &EndReader{
		owner: o, durable: durable, consumer: consumer, take: take, hooks: hooks, every: hooks.CheckEvery,
		identity: status.ID, last: tailOf(status), stop: make(chan struct{}), done: make(chan struct{}),
	}
	if r.every <= 0 {
		r.every = bucketCheckEvery
	}
	id := r.identity
	r.current.Store(&id)
	r.checkAt = o.clock.Now().Add(r.every)
	if err := r.reset(ctx, 1); err != nil {
		return nil, err
	}
	go r.run(time.Now().Add(EndPullExpiry))
	return r, nil
}

// ReadAgain asks the reader's goroutine to reset the durable to 1 and take every end key again.
func (r *EndReader) ReadAgain() { r.again.Store(true) }

// Identity is the identity of envoy_session_ends the reader reads under now: a delivery under
// another was read before a restore the reader has since read again from 1.
func (r *EndReader) Identity() string { return *r.current.Load() }

// Stop stops the reader and waits for its goroutine; the owner's stop stops it too.
func (r *EndReader) Stop() {
	r.once.Do(func() { close(r.stop) })
	<-r.done
}

// reset resets the durable to deliver from from on, its next delivery's consumer sequence 1, and
// takes from - 1 as the last stream sequence taken.
func (r *EndReader) reset(ctx context.Context, from uint64) error {
	ctx, cancel := bounded(ctx, r.owner.h.js)
	defer cancel()
	if _, err := r.owner.h.js.ResetConsumerToSequence(ctx, endsStream, r.durable, from); err != nil {
		return fmt.Errorf("store: reset the end durable %s to %d: %w", r.durable, from, err)
	}
	r.at, r.delivered = from-1, 0
	return nil
}

// readAgain reads the stream's identity again and resets the durable to 1 under it.
func (r *EndReader) readAgain() error {
	if err := r.checkTail(); err != nil {
		return err
	}
	return r.reset(r.owner.ctx, 1)
}

// checkTail reads the stream's identity and last sequence at its leader. A new identity, or a last
// sequence below the last one taken, is a restore: the reader resets to 1 under the identity read.
func (r *EndReader) checkTail() error {
	status, err := r.owner.h.status(r.owner.ctx, endsStream, "")
	if err == nil && !native.ValidStreamID(status.ID) {
		err = fmt.Errorf("store: %s carries no stream identity in %s", endsStream, bus.StreamIDMetadataKey)
	}
	if err != nil {
		return err
	}
	r.checkAt, r.last = r.owner.clock.Now().Add(r.every), tailOf(status)
	if status.ID != r.identity || r.last < r.at {
		r.owner.log.Info("envoy_session_ends no longer holds the end reader's place; it reads every end key again", "identity", status.ID, "was", r.identity, "at", r.at, "last", r.last)
		id := status.ID
		r.identity = id
		r.current.Store(&id)
		return r.reset(r.owner.ctx, 1)
	}
	return nil
}

func (r *EndReader) stopped() bool {
	select {
	case <-r.stop:
		return true
	case <-r.owner.ctx.Done():
		return true
	default:
		return false
	}
}

func (r *EndReader) pause() {
	select {
	case <-r.stop:
	case <-r.owner.ctx.Done():
	case <-r.owner.clock.After(readerWait):
	}
}

// run pulls until the reader stops. expiryAt is when a pull a deposed owner left on the durable
// has expired, real time, since a pull's expiry is the server's.
func (r *EndReader) run(expiryAt time.Time) {
	defer close(r.done)
	for !r.stopped() {
		if !expiryAt.IsZero() && !time.Now().Before(expiryAt) {
			expiryAt = time.Time{}
			r.again.Store(true)
		}
		if r.again.Swap(false) {
			if err := r.readAgain(); err != nil {
				r.again.Store(true)
				if !r.stopped() {
					r.owner.log.Warn("the end reader could not reset its durable to 1; it resets again", "durable", r.durable, "error", err)
					r.pause()
				}
				continue
			}
		}
		if !r.owner.clock.Now().Before(r.checkAt) {
			if err := r.checkTail(); err != nil {
				if !r.stopped() {
					r.owner.log.Warn("the end reader could not read envoy_session_ends' last sequence at its leader; it reads it again", "error", err)
					r.pause()
				}
				continue
			}
		}
		if hook := r.hooks.BeforePull; hook != nil {
			hook(r.owner.cfg.Partition)
		}
		msg, err := r.consumer.Next(jetstream.FetchMaxWait(readerWait))
		switch {
		case errors.Is(err, nats.ErrTimeout) || errors.Is(err, jetstream.ErrNoMessages):
			r.forward()
			continue
		case err != nil:
			if !r.stopped() {
				r.owner.log.Warn("the end reader's pull failed; it pulls again", "durable", r.durable, "error", err)
				r.pause()
			}
			continue
		}
		if r.stopped() {
			return
		}
		if !r.deliver(msg) {
			continue
		}
		rest, err := r.consumer.FetchNoWait(readerBatch)
		if err != nil {
			continue
		}
		for msg := range rest.Messages() {
			if !r.stopped() && !r.again.Load() && !r.deliver(msg) {
				break
			}
		}
	}
}

// forward resets the durable past the last end taken after a pull that ended with none, where the
// reader stands below the stream's last sequence the leader answered and CheckEvery has passed
// since the last forward reset: a delivery lost on its way then comes again, and no end taken is.
func (r *EndReader) forward() {
	now := r.owner.clock.Now()
	if r.at >= r.last || now.Before(r.forwardAt) {
		return
	}
	r.forwardAt = now.Add(r.every)
	if err := r.reset(r.owner.ctx, r.at+1); err != nil && !r.stopped() {
		r.owner.log.Warn("the end reader could not reset its durable past its last end; it resets again at its next check", "durable", r.durable, "error", err)
	}
}

// deliver hands take msg where its consumer sequence follows the last one taken since the reset,
// and reports whether it did; a skipped or repeated consumer sequence asks for a reset to 1.
func (r *EndReader) deliver(msg jetstream.Msg) bool {
	meta, err := msg.Metadata()
	if err != nil {
		r.owner.log.Warn("an end reader's delivery carried no metadata", "subject", msg.Subject(), "error", err)
		return false
	}
	if meta.Sequence.Consumer != r.delivered+1 {
		r.again.Store(true)
		return false
	}
	r.delivered, r.at = meta.Sequence.Consumer, meta.Sequence.Stream
	h := msg.Headers()
	if h.Get(kvOperationHeader) != "" || h.Get(markerReasonHeader) != "" {
		return true
	}
	d := EndDelivery{Key: strings.TrimPrefix(msg.Subject(), "$KV."+native.EndsBucket+"."), Seq: meta.Sequence.Stream, StoredAt: meta.Timestamp, StreamID: r.identity}
	if end, err := native.DecodeMarkEnd(msg.Data()); err == nil {
		d.End = end
	}
	r.take(d)
	return true
}

// EndBlock is the header block envoy_session_ends stores at seq, read at the leader by a stream
// message get of that sequence (bus.Client.StoredHeaderBlock), never a direct get.
func (m *Marks) EndBlock(ctx context.Context, seq uint64) ([]byte, error) {
	client, err := m.connection(ctx)
	if err != nil {
		return nil, err
	}
	return client.StoredHeaderBlock(ctx, endsStream, seq)
}

// EndKeyAt is what a leader read of envoy_session_ends at a sequence found of an end key: Present
// where the message there is that key's value under the identity named, with its stored time.
type EndKeyAt struct {
	Present  bool
	StoredAt time.Time
}

// ReadEndKeyAt reads envoy_session_ends at seq at the leader: Present where the stream's identity
// is streamID and the message there is key's value, not a marker. A sequence that holds no message,
// or another key's, is not present; a read that fails is an error.
func (m *Marks) ReadEndKeyAt(ctx context.Context, key string, seq uint64, streamID string) (EndKeyAt, error) {
	client, err := m.connection(ctx)
	if err != nil {
		return EndKeyAt{}, err
	}
	status, err := client.StreamStatus(ctx, endsStream, "")
	if err != nil {
		return EndKeyAt{}, err
	}
	if status.ID != streamID {
		return EndKeyAt{}, nil
	}
	msg, err := client.MessageAt(ctx, endsStream, seq)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		return EndKeyAt{}, nil
	case err != nil:
		return EndKeyAt{}, err
	case msg.Subject != endsSubject(key) || marker(msg):
		return EndKeyAt{}, nil
	}
	return EndKeyAt{Present: true, StoredAt: msg.Time}, nil
}

// EndKeyDelete is a delete of an end key's message: the key, its sequence, the identity of
// envoy_session_ends it was read under and, where not zero, its stored time.
type EndKeyDelete struct {
	Key      string
	Seq      uint64
	StreamID string
	StoredAt time.Time
}

// ErrEndKeyMoved is the refusal of an end key's delete whose sequence no longer holds that key's
// message under the identity named, at its stored time: nothing was deleted.
var ErrEndKeyMoved = errors.New("store: the end key's sequence no longer holds it")

// DeleteEndKeyAt deletes d's message of envoy_session_ends by STREAM.MSG.DELETE of its sequence,
// after a leader read of the stream's identity, which must be d's, and of the message at that
// sequence, which must be d's key's value at its stored time; otherwise it deletes nothing and
// answers ErrEndKeyMoved, so a sequence that names another key after a restore deletes nothing.
func (m *Marks) DeleteEndKeyAt(ctx context.Context, d EndKeyDelete) error {
	if _, err := native.ParseEndKey(d.Key); err != nil {
		return err
	}
	_, js, err := m.writeConnection(ctx)
	if err != nil {
		return err
	}
	read, err := m.ReadEndKeyAt(ctx, d.Key, d.Seq, d.StreamID)
	switch {
	case err != nil:
		return err
	case !read.Present || !d.StoredAt.IsZero() && !read.StoredAt.Equal(d.StoredAt):
		return fmt.Errorf("%w: %s at %d under %s", ErrEndKeyMoved, d.Key, d.Seq, d.StreamID)
	}
	if err := deleteBySequence(ctx, js, endsStream, d.Seq); err != nil {
		return fmt.Errorf("store: delete %s at %d of %s: %w", d.Key, d.Seq, endsStream, err)
	}
	return nil
}

// ListOwnAnswered lists the partition's own sessions' answered.<owner>.<sid> keys of envoy_fanout,
// and their .op form, as ListOwn lists its keys: each page at or past minSeq, a key of another
// partition's session left out.
func (m *Marks) ListOwnAnswered(ctx context.Context, minSeq uint64) (bus.SubjectListing, error) {
	client, err := m.connection(ctx)
	if err != nil {
		return bus.SubjectListing{}, err
	}
	listing, err := client.ListOwnKeys(ctx, stateStream, stateSubject(native.AnsweredKeyPrefix+">"), minSeq)
	if err != nil {
		return bus.SubjectListing{}, err
	}
	maps.DeleteFunc(listing.Subjects, func(subject string, _ uint64) bool {
		k, err := native.ParseEndKey(native.EndKeyPrefix + strings.TrimPrefix(subject, stateSubject(native.AnsweredKeyPrefix)))
		return err != nil || native.FanoutPartition(k.Session, m.cfg.Partitions) != m.cfg.Partition
	})
	return listing, nil
}

// ReadMarksKey reads key of envoy_session_marks at its stream's leader (ReadLast): a marker is the
// key holding no value.
func (m *Marks) ReadMarksKey(ctx context.Context, key string) (FanoutKey, error) {
	client, err := m.connection(ctx)
	if err != nil {
		return FanoutKey{}, err
	}
	msg, found, err := ReadLast(ctx, client, m.log, m.cfg.Unreadable, marksStream, marksSubject(key), key)
	if err != nil {
		return FanoutKey{}, err
	}
	if !found || marker(msg) {
		return FanoutKey{}, nil
	}
	return FanoutKey{Found: true, Value: msg.Data, Revision: msg.Sequence}, nil
}

// RecordStoredAt is the stored time of envoy_session_marks' message at seq, read at the leader.
func (m *Marks) RecordStoredAt(ctx context.Context, seq uint64) (time.Time, error) {
	client, err := m.connection(ctx)
	if err != nil {
		return time.Time{}, err
	}
	msg, err := client.MessageAt(ctx, marksStream, seq)
	if err != nil {
		return time.Time{}, err
	}
	return msg.Time, nil
}

// ReadEndKey reads key of envoy_session_ends at the stream's leader, with no header rule: EndKey
// with its sequence and value where it holds one, the zero MarkEnd where that value does not
// decode, NoEndKey where it holds none, and EndKeyUnknown where the read decides nothing.
func (m *Marks) ReadEndKey(ctx context.Context, key string) EndKeyRead {
	client, err := m.connection(ctx)
	if err != nil {
		return EndKeyUnknown{Err: err}
	}
	msg, found, err := ReadLast(ctx, client, m.log, m.cfg.Unreadable, endsStream, endsSubject(key), key)
	switch {
	case err != nil:
		return EndKeyUnknown{Err: err}
	case !found || marker(msg):
		return NoEndKey{}
	}
	end, _ := native.DecodeMarkEnd(msg.Data)
	return EndKey{Seq: msg.Sequence, End: end}
}
