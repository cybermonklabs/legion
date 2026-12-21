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
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// sitesVariable names the file each record is appended to, read at each record with os.Getenv:
// Dispatch's settings table refuses a setting it does not list. Unset, nothing is recorded.
const sitesVariable = "ENVOY_STOREAUDIT_SITES"

// record is one line of the file, one stream request: when the hook saw it (Unix nanoseconds, on
// the machine's wall clock), its callee, the store it names (KV_<bucket> for a bucket; none for a
// request of the stream names or the stream list) and the frames of its callers, outward from the
// callee's own. A call of a nats.go method names the method by its package, the interface that
// declares it and its name, as the audit's method table names it, which gives the verbs the call
// can send; a raw request names its subject and the verb the subject sends.
type record struct {
	Time    int64   `json:"time_unix_nano"`
	Package string  `json:"package,omitempty"`
	Type    string  `json:"type,omitempty"`
	Method  string  `json:"method,omitempty"`
	Subject string  `json:"subject,omitempty"`
	Verb    string  `json:"verb,omitempty"`
	Store   string  `json:"store,omitempty"`
	Frames  []frame `json:"frames"`
}

// frame is one caller: its function's full name, its file as the build names it and the line of
// the call. The frames of a goroutine a bus goroutine adopted its caller's frames into (Adopt)
// follow its own, with the runtime's goroutine entry between them left out.
type frame struct {
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

// callee is the interface of nats.go that declares a recorded method.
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

// call records a call of the wrapper method that calls it, on store. The method is the callee's
// frame's, the first of the record.
func (c callee) call(store string) {
	path := os.Getenv(sitesVariable)
	if path == "" {
		return
	}
	frames := framesOf(append(callers(1), adopted()...))
	method := ""
	if len(frames) > 0 {
		method = frames[0].Function[strings.LastIndexByte(frames[0].Function, '.')+1:]
	}
	write(path, record{Time: time.Now().UnixNano(), Package: c.pkg, Type: c.declaring, Method: method, Store: store, Frames: frames})
}

// Raw records a request on subject when it is a $JS.API.STREAM. request.
func Raw(subject string) {
	path := os.Getenv(sitesVariable)
	if path == "" {
		return
	}
	rest, found := strings.CutPrefix(subject, "$JS.API.STREAM.")
	if !found {
		return
	}
	verb, store, _ := strings.Cut(rest, ".")
	if verb == "MSG" || verb == "LEADER" || verb == "PEER" {
		second, stream, _ := strings.Cut(store, ".")
		verb, store = verb+"."+second, stream
	}
	write(path, record{Time: time.Now().UnixNano(), Subject: subject, Verb: verb, Store: store, Frames: framesOf(append(callers(0), adopted()...))})
}

// callers are the return addresses of the stack of callers' caller, skip frames above it left
// out.
func callers(skip int) []uintptr {
	pcs := make([]uintptr, 64)
	for {
		if n := runtime.Callers(skip+2, pcs); n < len(pcs) {
			return pcs[:n]
		}
		pcs = make([]uintptr, 2*len(pcs))
	}
}

// framesOf is pcs as frames, the runtime's goroutine entry left out.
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

// writes holds each record's write whole, so two goroutines' lines never interleave.
var writes sync.Mutex

// write appends r to path as one line. A failed write is reported on standard error and changes
// no request: the audit then finds the request without a record and names its store.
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

// adoptions are the callers each goroutine adopted (Adopt), by the goroutine's id.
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

// Adopt makes token's callers those of this goroutine's records, after its own frames, until
// release.
func (token Token) Adopt() (release func()) {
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

// adopted are the callers this goroutine adopted, none where it adopted none.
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

func bucketStream(bucket string) string { return "KV_" + bucket }

// JetStream wraps js so each stream request of its methods is recorded, and each bucket handle it
// opens too.
func JetStream(js nats.JetStreamContext) nats.JetStreamContext {
	if js == nil {
		return nil
	}
	return recordedContext{js}
}

// recordedContext is a legacy JetStream context whose stream requests are recorded.
type recordedContext struct{ nats.JetStreamContext }

func (j recordedContext) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	legacyStreams.call(legacyStreamName(cfg))
	return j.JetStreamContext.AddStream(cfg, opts...)
}

func (j recordedContext) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	legacyStreams.call(legacyStreamName(cfg))
	return j.JetStreamContext.UpdateStream(cfg, opts...)
}

func (j recordedContext) DeleteStream(name string, opts ...nats.JSOpt) error {
	legacyStreams.call(name)
	return j.JetStreamContext.DeleteStream(name, opts...)
}

func (j recordedContext) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	legacyStreams.call(stream)
	return j.JetStreamContext.StreamInfo(stream, opts...)
}

func (j recordedContext) PurgeStream(name string, opts ...nats.JSOpt) error {
	legacyStreams.call(name)
	return j.JetStreamContext.PurgeStream(name, opts...)
}

func (j recordedContext) StreamsInfo(opts ...nats.JSOpt) <-chan *nats.StreamInfo {
	legacyStreams.call("")
	return j.JetStreamContext.StreamsInfo(opts...)
}

func (j recordedContext) Streams(opts ...nats.JSOpt) <-chan *nats.StreamInfo {
	legacyStreams.call("")
	return j.JetStreamContext.Streams(opts...)
}

func (j recordedContext) StreamNames(opts ...nats.JSOpt) <-chan string {
	legacyStreams.call("")
	return j.JetStreamContext.StreamNames(opts...)
}

func (j recordedContext) GetMsg(name string, seq uint64, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	legacyStreams.call(name)
	return j.JetStreamContext.GetMsg(name, seq, opts...)
}

func (j recordedContext) GetLastMsg(name, subject string, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	legacyStreams.call(name)
	return j.JetStreamContext.GetLastMsg(name, subject, opts...)
}

func (j recordedContext) DeleteMsg(name string, seq uint64, opts ...nats.JSOpt) error {
	legacyStreams.call(name)
	return j.JetStreamContext.DeleteMsg(name, seq, opts...)
}

func (j recordedContext) SecureDeleteMsg(name string, seq uint64, opts ...nats.JSOpt) error {
	legacyStreams.call(name)
	return j.JetStreamContext.SecureDeleteMsg(name, seq, opts...)
}

func (j recordedContext) StreamNameBySubject(subject string, opts ...nats.JSOpt) (string, error) {
	legacyStreams.call("")
	return j.JetStreamContext.StreamNameBySubject(subject, opts...)
}

func (j recordedContext) KeyValue(bucket string) (nats.KeyValue, error) {
	legacyBuckets.call(bucketStream(bucket))
	kv, err := j.JetStreamContext.KeyValue(bucket)
	return recordedLegacyBucket(kv), err
}

func (j recordedContext) CreateKeyValue(cfg *nats.KeyValueConfig) (nats.KeyValue, error) {
	store := ""
	if cfg != nil {
		store = bucketStream(cfg.Bucket)
	}
	legacyBuckets.call(store)
	kv, err := j.JetStreamContext.CreateKeyValue(cfg)
	return recordedLegacyBucket(kv), err
}

func (j recordedContext) DeleteKeyValue(bucket string) error {
	legacyBuckets.call(bucketStream(bucket))
	return j.JetStreamContext.DeleteKeyValue(bucket)
}

func (j recordedContext) KeyValueStoreNames() <-chan string {
	legacyBuckets.call("")
	return j.JetStreamContext.KeyValueStoreNames()
}

func (j recordedContext) KeyValueStores() <-chan nats.KeyValueStatus {
	legacyBuckets.call("")
	return j.JetStreamContext.KeyValueStores()
}

func (j recordedContext) Subscribe(subj string, cb nats.MsgHandler, opts ...nats.SubOpt) (*nats.Subscription, error) {
	legacySubscribe.call("")
	return j.JetStreamContext.Subscribe(subj, cb, opts...)
}

func (j recordedContext) SubscribeSync(subj string, opts ...nats.SubOpt) (*nats.Subscription, error) {
	legacySubscribe.call("")
	return j.JetStreamContext.SubscribeSync(subj, opts...)
}

func (j recordedContext) ChanSubscribe(subj string, ch chan *nats.Msg, opts ...nats.SubOpt) (*nats.Subscription, error) {
	legacySubscribe.call("")
	return j.JetStreamContext.ChanSubscribe(subj, ch, opts...)
}

func (j recordedContext) ChanQueueSubscribe(subj, queue string, ch chan *nats.Msg, opts ...nats.SubOpt) (*nats.Subscription, error) {
	legacySubscribe.call("")
	return j.JetStreamContext.ChanQueueSubscribe(subj, queue, ch, opts...)
}

func (j recordedContext) QueueSubscribe(subj, queue string, cb nats.MsgHandler, opts ...nats.SubOpt) (*nats.Subscription, error) {
	legacySubscribe.call("")
	return j.JetStreamContext.QueueSubscribe(subj, queue, cb, opts...)
}

func (j recordedContext) QueueSubscribeSync(subj, queue string, opts ...nats.SubOpt) (*nats.Subscription, error) {
	legacySubscribe.call("")
	return j.JetStreamContext.QueueSubscribeSync(subj, queue, opts...)
}

func (j recordedContext) PullSubscribe(subj, durable string, opts ...nats.SubOpt) (*nats.Subscription, error) {
	legacySubscribe.call("")
	return j.JetStreamContext.PullSubscribe(subj, durable, opts...)
}

func legacyStreamName(cfg *nats.StreamConfig) string {
	if cfg == nil {
		return ""
	}
	return cfg.Name
}

func recordedLegacyBucket(kv nats.KeyValue) nats.KeyValue {
	if kv == nil {
		return nil
	}
	return recordedKeyValue{kv}
}

// recordedKeyValue is a legacy bucket handle whose stream requests are recorded.
type recordedKeyValue struct{ nats.KeyValue }

// Unwrap is the handle inside, which a reader of nats.go's own handle reads (internal/bus's
// readsDirect).
func (kv recordedKeyValue) Unwrap() nats.KeyValue { return kv.KeyValue }

func (kv recordedKeyValue) Status() (nats.KeyValueStatus, error) {
	legacyBucket.call(bucketStream(kv.Bucket()))
	return kv.KeyValue.Status()
}

func (kv recordedKeyValue) PurgeDeletes(opts ...nats.PurgeOpt) error {
	legacyBucket.call(bucketStream(kv.Bucket()))
	return kv.KeyValue.PurgeDeletes(opts...)
}

// JetStreamNew wraps js so each stream request of its methods is recorded, and each stream and
// bucket handle it opens too.
func JetStreamNew(js jetstream.JetStream) jetstream.JetStream {
	if js == nil {
		return nil
	}
	return recordedJetStream{js}
}

// recordedJetStream is a jetstream handle whose stream requests are recorded.
type recordedJetStream struct{ jetstream.JetStream }

func (j recordedJetStream) CreateStream(ctx context.Context, cfg jetstream.StreamConfig) (jetstream.Stream, error) {
	streamManager.call(cfg.Name)
	stream, err := j.JetStream.CreateStream(ctx, cfg)
	return recordedStreamHandle(stream), err
}

func (j recordedJetStream) UpdateStream(ctx context.Context, cfg jetstream.StreamConfig) (jetstream.Stream, error) {
	streamManager.call(cfg.Name)
	stream, err := j.JetStream.UpdateStream(ctx, cfg)
	return recordedStreamHandle(stream), err
}

func (j recordedJetStream) CreateOrUpdateStream(ctx context.Context, cfg jetstream.StreamConfig) (jetstream.Stream, error) {
	streamManager.call(cfg.Name)
	stream, err := j.JetStream.CreateOrUpdateStream(ctx, cfg)
	return recordedStreamHandle(stream), err
}

func (j recordedJetStream) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	streamManager.call(name)
	stream, err := j.JetStream.Stream(ctx, name)
	return recordedStreamHandle(stream), err
}

func (j recordedJetStream) StreamNameBySubject(ctx context.Context, subject string) (string, error) {
	streamManager.call("")
	return j.JetStream.StreamNameBySubject(ctx, subject)
}

func (j recordedJetStream) DeleteStream(ctx context.Context, name string) error {
	streamManager.call(name)
	return j.JetStream.DeleteStream(ctx, name)
}

func (j recordedJetStream) ListStreams(ctx context.Context, opts ...jetstream.StreamListOpt) jetstream.StreamInfoLister {
	streamManager.call("")
	return j.JetStream.ListStreams(ctx, opts...)
}

func (j recordedJetStream) StreamNames(ctx context.Context, opts ...jetstream.StreamListOpt) jetstream.StreamNameLister {
	streamManager.call("")
	return j.JetStream.StreamNames(ctx, opts...)
}

func (j recordedJetStream) KeyValue(ctx context.Context, bucket string) (jetstream.KeyValue, error) {
	bucketManager.call(bucketStream(bucket))
	kv, err := j.JetStream.KeyValue(ctx, bucket)
	return recordedBucketHandle(kv), err
}

func (j recordedJetStream) CreateKeyValue(ctx context.Context, cfg jetstream.KeyValueConfig) (jetstream.KeyValue, error) {
	bucketManager.call(bucketStream(cfg.Bucket))
	kv, err := j.JetStream.CreateKeyValue(ctx, cfg)
	return recordedBucketHandle(kv), err
}

func (j recordedJetStream) UpdateKeyValue(ctx context.Context, cfg jetstream.KeyValueConfig) (jetstream.KeyValue, error) {
	bucketManager.call(bucketStream(cfg.Bucket))
	kv, err := j.JetStream.UpdateKeyValue(ctx, cfg)
	return recordedBucketHandle(kv), err
}

func (j recordedJetStream) CreateOrUpdateKeyValue(ctx context.Context, cfg jetstream.KeyValueConfig) (jetstream.KeyValue, error) {
	bucketManager.call(bucketStream(cfg.Bucket))
	kv, err := j.JetStream.CreateOrUpdateKeyValue(ctx, cfg)
	return recordedBucketHandle(kv), err
}

func (j recordedJetStream) DeleteKeyValue(ctx context.Context, bucket string) error {
	bucketManager.call(bucketStream(bucket))
	return j.JetStream.DeleteKeyValue(ctx, bucket)
}

func (j recordedJetStream) KeyValueStoreNames(ctx context.Context) jetstream.KeyValueNamesLister {
	bucketManager.call("")
	return j.JetStream.KeyValueStoreNames(ctx)
}

func (j recordedJetStream) KeyValueStores(ctx context.Context) jetstream.KeyValueLister {
	bucketManager.call("")
	return j.JetStream.KeyValueStores(ctx)
}

func recordedStreamHandle(stream jetstream.Stream) jetstream.Stream {
	if stream == nil {
		return nil
	}
	return recordedStream{stream}
}

// recordedStream is a jetstream stream handle whose stream requests are recorded.
type recordedStream struct{ jetstream.Stream }

func (s recordedStream) name() string {
	if info := s.CachedInfo(); info != nil {
		return info.Config.Name
	}
	return ""
}

func (s recordedStream) Info(ctx context.Context, opts ...jetstream.StreamInfoOpt) (*jetstream.StreamInfo, error) {
	streamHandle.call(s.name())
	return s.Stream.Info(ctx, opts...)
}

func (s recordedStream) Purge(ctx context.Context, opts ...jetstream.StreamPurgeOpt) error {
	streamHandle.call(s.name())
	return s.Stream.Purge(ctx, opts...)
}

func (s recordedStream) GetMsg(ctx context.Context, seq uint64, opts ...jetstream.GetMsgOpt) (*jetstream.RawStreamMsg, error) {
	streamHandle.call(s.name())
	return s.Stream.GetMsg(ctx, seq, opts...)
}

func (s recordedStream) GetLastMsgForSubject(ctx context.Context, subject string) (*jetstream.RawStreamMsg, error) {
	streamHandle.call(s.name())
	return s.Stream.GetLastMsgForSubject(ctx, subject)
}

func (s recordedStream) DeleteMsg(ctx context.Context, seq uint64) error {
	streamHandle.call(s.name())
	return s.Stream.DeleteMsg(ctx, seq)
}

func (s recordedStream) SecureDeleteMsg(ctx context.Context, seq uint64) error {
	streamHandle.call(s.name())
	return s.Stream.SecureDeleteMsg(ctx, seq)
}

func recordedBucketHandle(kv jetstream.KeyValue) jetstream.KeyValue {
	if kv == nil {
		return nil
	}
	return recordedBucket{kv}
}

// recordedBucket is a jetstream bucket handle whose stream requests are recorded.
type recordedBucket struct{ jetstream.KeyValue }

func (kv recordedBucket) Status(ctx context.Context) (jetstream.KeyValueStatus, error) {
	bucketHandle.call(bucketStream(kv.Bucket()))
	return kv.KeyValue.Status(ctx)
}

func (kv recordedBucket) PurgeDeletes(ctx context.Context, opts ...jetstream.KVPurgeOpt) error {
	bucketHandle.call(bucketStream(kv.Bucket()))
	return kv.KeyValue.PurgeDeletes(ctx, opts...)
}
