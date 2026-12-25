//go:build storeaudit

package siterecord

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Dispatch's settings table rejects undeclared settings, so each event reads the file variable.
const sitesVariable = "ENVOY_STOREAUDIT_SITES"

// record is one line of the file, read by the audit (internal/storeaudit's siteRecord). A candidate
// line is one stream request as the hook saw it: its id, when (Unix nanoseconds, on the machine's
// wall clock), its callee where a wrapper scoped the call (a nats.go method by its package, the
// interface that declares it and its name), its exact subject with the verb and the store the
// subject names (KV_<bucket> for a bucket; none for the stream names or the stream list), the
// socket's local and remote endpoints, the frames of its callers, outward from the callee's own,
// and whether the request waited at the rig's gate (gated). A terminal line holds only the id and
// confirmed or dropped, once for each candidate.
type record struct {
	ID         uint64  `json:"id"`
	Event      string  `json:"event"`
	Time       int64   `json:"time_unix_nano,omitempty"`
	Package    string  `json:"package,omitempty"`
	Type       string  `json:"type,omitempty"`
	Method     string  `json:"method,omitempty"`
	Subject    string  `json:"subject,omitempty"`
	Verb       string  `json:"verb,omitempty"`
	Store      string  `json:"store,omitempty"`
	LocalAddr  string  `json:"local_addr,omitempty"`
	RemoteAddr string  `json:"remote_addr,omitempty"`
	Frames     []frame `json:"frames,omitempty"`
	Gated      bool    `json:"gated,omitempty"`
}

// frame is one caller: its function's full name, its file as the build names it and the line of
// the call. The frames a goroutine adopted (Adopt) follow its own, with the runtime's goroutine
// entry between them left out.
type frame struct {
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

// callee is the interface of nats.go that declares a wrapped method.
type callee struct{ pkg, declaring string }

var (
	legacyStreams   = callee{"github.com/nats-io/nats.go", "JetStreamManager"}
	legacyBuckets   = callee{"github.com/nats-io/nats.go", "KeyValueManager"}
	legacyBucket    = callee{"github.com/nats-io/nats.go", "KeyValue"}
	legacySubscribe = callee{"github.com/nats-io/nats.go", "JetStream"}
	streamManager   = callee{"github.com/nats-io/nats.go/jetstream", "StreamManager"}
	bucketManager   = callee{"github.com/nats-io/nats.go/jetstream", "KeyValueManager"}
	streamHandle    = callee{"github.com/nats-io/nats.go/jetstream", "Stream"}
	bucketHandle    = callee{"github.com/nats-io/nats.go/jetstream", "KeyValue"}
)

func callers(skip int) []uintptr {
	pcs := make([]uintptr, 64)
	for {
		if n := runtime.Callers(skip+2, pcs); n < len(pcs) {
			return pcs[:n]
		}
		pcs = make([]uintptr, 2*len(pcs))
	}
}

func framesOf(pcs []uintptr) []frame {
	var frames []frame
	all := runtime.CallersFrames(pcs)
	for {
		f, more := all.Next()
		if f.Function != "runtime.goexit" {
			frames = append(frames, frame{Function: f.Function, File: f.File, Line: f.Line})
		}
		if !more {
			return frames
		}
	}
}

var writes sync.Mutex

// write appends r to path as one line. A failed write is reported on standard error and changes
// no request: the audit then finds the request without a confirmed record and names its store.
func write(path string, r record) {
	line, err := json.Marshal(r)
	if err == nil {
		writes.Lock()
		defer writes.Unlock()
		var file *os.File
		if file, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600); err == nil {
			_, err = file.Write(append(line, '\n'))
			if closed := file.Close(); err == nil {
				err = closed
			}
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "siterecord: record a stream request in %s: %v\n", path, err)
	}
}

// Token carries a goroutine's callers, and those it adopted, to a goroutine it starts.
type Token struct{ callers []uintptr }

var adoptions = struct {
	sync.Mutex
	by map[uint64][]uintptr
}{by: map[uint64][]uintptr{}}

// Spawn takes the callers of its caller, and those its goroutine adopted, for the goroutine its
// caller starts.
func Spawn() Token {
	if os.Getenv(sitesVariable) == "" {
		return Token{}
	}
	return Token{callers: append(callers(1), adopted()...)}
}

// Adopt makes token's callers follow this goroutine's own in its records, until the func it
// returns is called.
func (token Token) Adopt() func() {
	if len(token.callers) == 0 {
		return func() {}
	}
	id := goroutine()
	adoptions.Lock()
	before, held := adoptions.by[id]
	adoptions.by[id] = token.callers
	adoptions.Unlock()
	return func() {
		adoptions.Lock()
		defer adoptions.Unlock()
		if held {
			adoptions.by[id] = before
		} else {
			delete(adoptions.by, id)
		}
	}
}

func adopted() []uintptr {
	id := goroutine()
	adoptions.Lock()
	defer adoptions.Unlock()
	return adoptions.by[id]
}

// goroutine is this goroutine's id, which the first line of its stack names: "goroutine 7 [".
func goroutine() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	id, _, _ := bytes.Cut(bytes.TrimPrefix(buf[:n], []byte("goroutine ")), []byte(" "))
	parsed, _ := strconv.ParseUint(string(id), 10, 64)
	return parsed
}

// legacyCall is the context and the wait a legacy call's own opts give it, which nats.go turns into
// the call's deadline (getJSContextOpts).
func legacyCall(opts []nats.JSOpt) (ctx context.Context, wait time.Duration) {
	for _, opt := range opts {
		switch given := opt.(type) {
		case nats.ContextOpt:
			ctx = given.Context
		case nats.MaxWait:
			wait = time.Duration(given)
		}
	}
	return ctx, wait
}

// handleWait is the wait a legacy handle made with opts gives each call that brings neither a
// context nor a wait of its own: its MaxWait, else nats.go's default (js.go, defaultRequestWait).
func handleWait(opts []nats.JSOpt) time.Duration {
	wait := 5 * time.Second
	for _, opt := range opts {
		if given, ok := opt.(nats.MaxWait); ok {
			wait = time.Duration(given)
		}
	}
	return wait
}

// JetStream wraps js, the handle opts made, so each stream request of its methods is scoped to the
// call that sent it, but for the listings of KeyValueStoreNames and KeyValueStores, and each bucket
// handle it opens too.
func JetStream(js nats.JetStreamContext, conn *nats.Conn, opts []nats.JSOpt) nats.JetStreamContext {
	if js == nil {
		return nil
	}
	return recordedContext{JetStreamContext: js, conn: conn, wait: handleWait(opts)}
}

type recordedContext struct {
	nats.JetStreamContext
	conn *nats.Conn
	wait time.Duration
}

func (j recordedContext) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (info *nats.StreamInfo, err error) {
	_, end := legacyStreams.beginLegacy(opts)
	defer func() { end(err) }()
	return j.JetStreamContext.AddStream(cfg, opts...)
}

func (j recordedContext) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (info *nats.StreamInfo, err error) {
	_, end := legacyStreams.beginLegacy(opts)
	defer func() { end(err) }()
	return j.JetStreamContext.UpdateStream(cfg, opts...)
}

func (j recordedContext) DeleteStream(name string, opts ...nats.JSOpt) (err error) {
	_, end := legacyStreams.beginLegacy(opts)
	defer func() { end(err) }()
	return j.JetStreamContext.DeleteStream(name, opts...)
}

func (j recordedContext) StreamInfo(name string, opts ...nats.JSOpt) (info *nats.StreamInfo, err error) {
	_, end := legacyStreams.beginLegacy(opts)
	defer func() { end(err) }()
	return j.JetStreamContext.StreamInfo(name, opts...)
}

func (j recordedContext) PurgeStream(name string, opts ...nats.JSOpt) (err error) {
	_, end := legacyStreams.beginLegacy(opts)
	defer func() { end(err) }()
	return j.JetStreamContext.PurgeStream(name, opts...)
}

func (j recordedContext) StreamsInfo(opts ...nats.JSOpt) <-chan *nats.StreamInfo {
	s, _ := legacyStreams.beginLegacy(opts)
	detachedScope(s)
	opts = withLegacyTrace(connectionFor(j.conn), s, opts, j.wait)
	infos, _ := forwardList(s.ctx, j.JetStreamContext.StreamsInfo(opts...), nil, s)
	return infos
}

func (j recordedContext) Streams(opts ...nats.JSOpt) <-chan *nats.StreamInfo {
	s, _ := legacyStreams.beginLegacy(opts)
	detachedScope(s)
	opts = withLegacyTrace(connectionFor(j.conn), s, opts, j.wait)
	infos, _ := forwardList(s.ctx, j.JetStreamContext.Streams(opts...), nil, s)
	return infos
}

func (j recordedContext) StreamNames(opts ...nats.JSOpt) <-chan string {
	s, _ := legacyStreams.beginLegacy(opts)
	detachedScope(s)
	opts = withLegacyTrace(connectionFor(j.conn), s, opts, j.wait)
	names, _ := forwardList(s.ctx, j.JetStreamContext.StreamNames(opts...), nil, s)
	return names
}

func (j recordedContext) GetMsg(name string, seq uint64, opts ...nats.JSOpt) (msg *nats.RawStreamMsg, err error) {
	_, end := legacyStreams.beginLegacy(opts)
	defer func() { end(err) }()
	return j.JetStreamContext.GetMsg(name, seq, opts...)
}

func (j recordedContext) GetLastMsg(name, subject string, opts ...nats.JSOpt) (msg *nats.RawStreamMsg, err error) {
	_, end := legacyStreams.beginLegacy(opts)
	defer func() { end(err) }()
	return j.JetStreamContext.GetLastMsg(name, subject, opts...)
}

func (j recordedContext) DeleteMsg(name string, seq uint64, opts ...nats.JSOpt) (err error) {
	_, end := legacyStreams.beginLegacy(opts)
	defer func() { end(err) }()
	return j.JetStreamContext.DeleteMsg(name, seq, opts...)
}

func (j recordedContext) SecureDeleteMsg(name string, seq uint64, opts ...nats.JSOpt) (err error) {
	_, end := legacyStreams.beginLegacy(opts)
	defer func() { end(err) }()
	return j.JetStreamContext.SecureDeleteMsg(name, seq, opts...)
}

func (j recordedContext) StreamNameBySubject(subject string, opts ...nats.JSOpt) (name string, err error) {
	_, end := legacyStreams.beginLegacy(opts)
	defer func() { end(err) }()
	return j.JetStreamContext.StreamNameBySubject(subject, opts...)
}

func (j recordedContext) KeyValue(bucket string) (kv nats.KeyValue, err error) {
	_, end := legacyBuckets.begin(nil)
	defer func() { end(err) }()
	kv, err = j.JetStreamContext.KeyValue(bucket)
	return recordedLegacyBucket(kv), err
}

func (j recordedContext) CreateKeyValue(cfg *nats.KeyValueConfig) (kv nats.KeyValue, err error) {
	_, end := legacyBuckets.begin(nil)
	defer func() { end(err) }()
	kv, err = j.JetStreamContext.CreateKeyValue(cfg)
	return recordedLegacyBucket(kv), err
}

func (j recordedContext) DeleteKeyValue(bucket string) (err error) {
	_, end := legacyBuckets.begin(nil)
	defer func() { end(err) }()
	return j.JetStreamContext.DeleteKeyValue(bucket)
}

// KeyValueStoreNames and KeyValueStores take no options, so the trace of their listing goroutine
// cannot carry this call's scope: their requests stay without one, and the audit fails them.
func (j recordedContext) KeyValueStoreNames() <-chan string {
	_, end := legacyBuckets.begin(nil)
	defer end(nil)
	return j.JetStreamContext.KeyValueStoreNames()
}

func (j recordedContext) KeyValueStores() <-chan nats.KeyValueStatus {
	_, end := legacyBuckets.begin(nil)
	defer end(nil)
	return j.JetStreamContext.KeyValueStores()
}

func (j recordedContext) Subscribe(subject string, cb nats.MsgHandler, opts ...nats.SubOpt) (sub *nats.Subscription, err error) {
	_, end := legacySubscribe.begin(nil)
	defer func() { end(err) }()
	return j.JetStreamContext.Subscribe(subject, cb, opts...)
}

func (j recordedContext) SubscribeSync(subject string, opts ...nats.SubOpt) (sub *nats.Subscription, err error) {
	_, end := legacySubscribe.begin(nil)
	defer func() { end(err) }()
	return j.JetStreamContext.SubscribeSync(subject, opts...)
}

func (j recordedContext) ChanSubscribe(subject string, ch chan *nats.Msg, opts ...nats.SubOpt) (sub *nats.Subscription, err error) {
	_, end := legacySubscribe.begin(nil)
	defer func() { end(err) }()
	return j.JetStreamContext.ChanSubscribe(subject, ch, opts...)
}

func (j recordedContext) ChanQueueSubscribe(subject, queue string, ch chan *nats.Msg, opts ...nats.SubOpt) (sub *nats.Subscription, err error) {
	_, end := legacySubscribe.begin(nil)
	defer func() { end(err) }()
	return j.JetStreamContext.ChanQueueSubscribe(subject, queue, ch, opts...)
}

func (j recordedContext) QueueSubscribe(subject, queue string, cb nats.MsgHandler, opts ...nats.SubOpt) (sub *nats.Subscription, err error) {
	_, end := legacySubscribe.begin(nil)
	defer func() { end(err) }()
	return j.JetStreamContext.QueueSubscribe(subject, queue, cb, opts...)
}

func (j recordedContext) QueueSubscribeSync(subject, queue string, opts ...nats.SubOpt) (sub *nats.Subscription, err error) {
	_, end := legacySubscribe.begin(nil)
	defer func() { end(err) }()
	return j.JetStreamContext.QueueSubscribeSync(subject, queue, opts...)
}

func (j recordedContext) PullSubscribe(subject, durable string, opts ...nats.SubOpt) (sub *nats.Subscription, err error) {
	_, end := legacySubscribe.begin(nil)
	defer func() { end(err) }()
	return j.JetStreamContext.PullSubscribe(subject, durable, opts...)
}

func recordedLegacyBucket(kv nats.KeyValue) nats.KeyValue {
	if kv == nil {
		return nil
	}
	return recordedKeyValue{kv}
}

type recordedKeyValue struct{ nats.KeyValue }

// Unwrap is the handle inside, which internal/bus reads to reach nats.go's own handle
// (kv_refusals.go).
func (kv recordedKeyValue) Unwrap() nats.KeyValue { return kv.KeyValue }

func (kv recordedKeyValue) Status() (status nats.KeyValueStatus, err error) {
	_, end := legacyBucket.begin(nil)
	defer func() { end(err) }()
	return kv.KeyValue.Status()
}

func (kv recordedKeyValue) PurgeDeletes(opts ...nats.PurgeOpt) (err error) {
	_, end := legacyBucket.begin(nil)
	defer func() { end(err) }()
	return kv.KeyValue.PurgeDeletes(opts...)
}

// JetStreamNew wraps js so each stream request of its methods is scoped to the call that sent it,
// and each stream and bucket handle it opens too.
func JetStreamNew(js jetstream.JetStream) jetstream.JetStream {
	if js == nil {
		return nil
	}
	return recordedJetStream{js}
}

type recordedJetStream struct{ jetstream.JetStream }

func (j recordedJetStream) CreateStream(ctx context.Context, cfg jetstream.StreamConfig) (stream jetstream.Stream, err error) {
	_, end := streamManager.begin(ctx)
	defer func() { end(err) }()
	stream, err = j.JetStream.CreateStream(ctx, cfg)
	return recordedStreamHandle(stream), err
}

func (j recordedJetStream) UpdateStream(ctx context.Context, cfg jetstream.StreamConfig) (stream jetstream.Stream, err error) {
	_, end := streamManager.begin(ctx)
	defer func() { end(err) }()
	stream, err = j.JetStream.UpdateStream(ctx, cfg)
	return recordedStreamHandle(stream), err
}

func (j recordedJetStream) CreateOrUpdateStream(ctx context.Context, cfg jetstream.StreamConfig) (stream jetstream.Stream, err error) {
	_, end := streamManager.begin(ctx)
	defer func() { end(err) }()
	stream, err = j.JetStream.CreateOrUpdateStream(ctx, cfg)
	return recordedStreamHandle(stream), err
}

func (j recordedJetStream) Stream(ctx context.Context, name string) (stream jetstream.Stream, err error) {
	_, end := streamManager.begin(ctx)
	defer func() { end(err) }()
	stream, err = j.JetStream.Stream(ctx, name)
	return recordedStreamHandle(stream), err
}

func (j recordedJetStream) StreamNameBySubject(ctx context.Context, subject string) (name string, err error) {
	_, end := streamManager.begin(ctx)
	defer func() { end(err) }()
	return j.JetStream.StreamNameBySubject(ctx, subject)
}

func (j recordedJetStream) DeleteStream(ctx context.Context, name string) (err error) {
	_, end := streamManager.begin(ctx)
	defer func() { end(err) }()
	return j.JetStream.DeleteStream(ctx, name)
}

func (j recordedJetStream) ListStreams(ctx context.Context, opts ...jetstream.StreamListOpt) jetstream.StreamInfoLister {
	s, _ := streamManager.begin(ctx)
	detachedScope(s)
	return j.listStreams(ctx, s, opts...)
}

func (j recordedJetStream) StreamNames(ctx context.Context, opts ...jetstream.StreamListOpt) jetstream.StreamNameLister {
	s, _ := streamManager.begin(ctx)
	detachedScope(s)
	return j.streamNames(ctx, s, opts...)
}

func (j recordedJetStream) KeyValue(ctx context.Context, bucket string) (kv jetstream.KeyValue, err error) {
	_, end := bucketManager.begin(ctx)
	defer func() { end(err) }()
	kv, err = j.JetStream.KeyValue(ctx, bucket)
	return recordedBucketHandle(kv), err
}

func (j recordedJetStream) CreateKeyValue(ctx context.Context, cfg jetstream.KeyValueConfig) (kv jetstream.KeyValue, err error) {
	_, end := bucketManager.begin(ctx)
	defer func() { end(err) }()
	kv, err = j.JetStream.CreateKeyValue(ctx, cfg)
	return recordedBucketHandle(kv), err
}

func (j recordedJetStream) UpdateKeyValue(ctx context.Context, cfg jetstream.KeyValueConfig) (kv jetstream.KeyValue, err error) {
	_, end := bucketManager.begin(ctx)
	defer func() { end(err) }()
	kv, err = j.JetStream.UpdateKeyValue(ctx, cfg)
	return recordedBucketHandle(kv), err
}

func (j recordedJetStream) CreateOrUpdateKeyValue(ctx context.Context, cfg jetstream.KeyValueConfig) (kv jetstream.KeyValue, err error) {
	_, end := bucketManager.begin(ctx)
	defer func() { end(err) }()
	kv, err = j.JetStream.CreateOrUpdateKeyValue(ctx, cfg)
	return recordedBucketHandle(kv), err
}

func (j recordedJetStream) DeleteKeyValue(ctx context.Context, bucket string) (err error) {
	_, end := bucketManager.begin(ctx)
	defer func() { end(err) }()
	return j.JetStream.DeleteKeyValue(ctx, bucket)
}

func (j recordedJetStream) KeyValueStoreNames(ctx context.Context) jetstream.KeyValueNamesLister {
	s, _ := bucketManager.begin(ctx)
	detachedScope(s)
	return j.bucketNames(ctx, s)
}

func (j recordedJetStream) KeyValueStores(ctx context.Context) jetstream.KeyValueLister {
	s, _ := bucketManager.begin(ctx)
	detachedScope(s)
	return j.bucketStatuses(ctx, s)
}

func recordedStreamHandle(stream jetstream.Stream) jetstream.Stream {
	if stream == nil {
		return nil
	}
	return recordedStream{stream}
}

type recordedStream struct{ jetstream.Stream }

func (s recordedStream) Info(ctx context.Context, opts ...jetstream.StreamInfoOpt) (info *jetstream.StreamInfo, err error) {
	_, end := streamHandle.begin(ctx)
	defer func() { end(err) }()
	return s.Stream.Info(ctx, opts...)
}

func (s recordedStream) Purge(ctx context.Context, opts ...jetstream.StreamPurgeOpt) (err error) {
	_, end := streamHandle.begin(ctx)
	defer func() { end(err) }()
	return s.Stream.Purge(ctx, opts...)
}

func (s recordedStream) GetMsg(ctx context.Context, seq uint64, opts ...jetstream.GetMsgOpt) (msg *jetstream.RawStreamMsg, err error) {
	_, end := streamHandle.begin(ctx)
	defer func() { end(err) }()
	return s.Stream.GetMsg(ctx, seq, opts...)
}

func (s recordedStream) GetLastMsgForSubject(ctx context.Context, subject string) (msg *jetstream.RawStreamMsg, err error) {
	_, end := streamHandle.begin(ctx)
	defer func() { end(err) }()
	return s.Stream.GetLastMsgForSubject(ctx, subject)
}

func (s recordedStream) DeleteMsg(ctx context.Context, seq uint64) (err error) {
	_, end := streamHandle.begin(ctx)
	defer func() { end(err) }()
	return s.Stream.DeleteMsg(ctx, seq)
}

func (s recordedStream) SecureDeleteMsg(ctx context.Context, seq uint64) (err error) {
	_, end := streamHandle.begin(ctx)
	defer func() { end(err) }()
	return s.Stream.SecureDeleteMsg(ctx, seq)
}

func recordedBucketHandle(kv jetstream.KeyValue) jetstream.KeyValue {
	if kv == nil {
		return nil
	}
	return recordedBucket{kv}
}

type recordedBucket struct{ jetstream.KeyValue }

func (kv recordedBucket) Status(ctx context.Context) (status jetstream.KeyValueStatus, err error) {
	_, end := bucketHandle.begin(ctx)
	defer func() { end(err) }()
	return kv.KeyValue.Status(ctx)
}

func (kv recordedBucket) PurgeDeletes(ctx context.Context, opts ...jetstream.KVPurgeOpt) (err error) {
	_, end := bucketHandle.begin(ctx)
	defer func() { end(err) }()
	return kv.KeyValue.PurgeDeletes(ctx, opts...)
}
