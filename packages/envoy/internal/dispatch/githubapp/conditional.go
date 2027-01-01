package githubapp

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"math/bits"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
)

const conditionalReadsBytes = 64 << 20

const conditionalEntryBytes = 256

const conditionalReadsLogEvery = time.Minute

type ConditionalReads struct {
	kept *bytelru.Cache[string, []byte]

	mu                            sync.Mutex
	notModified                   int64
	logged                        time.Time
	loggedNotModified, loggedKept int64
	durable                       DurableRead
	// synced holds, for at most durableSynced durable reads, the revision of the answer the
	// client last loaded from durable or saved in it for the read (noteSynced).
	synced map[string]uint64
}

// DurableRead keeps conditional reads' answers outside the process, each under its read's key, so
// that a process started later sends each such read with the validator an earlier process kept,
// where GitHub answers an unchanged resource with a 304, which does not count against the App's
// rate limit. Load answers the value kept for key and its revision, a nil value where none is kept;
// Save keeps value for key in place of any earlier one and answers the revision written. A revision
// grows with each Save, of any key.
type DurableRead interface {
	Load(ctx context.Context, key string) (value []byte, revision uint64, err error)
	Save(ctx context.Context, key string, value []byte) (revision uint64, err error)
}

// DurableReadTimeout bounds each Load and Save of a DurableRead.
const DurableReadTimeout = 2 * time.Second

// durableSynced bounds the reads whose last loaded or saved revision the client remembers
// (ConditionalReads.synced). A read it forgot takes the kept answer of any revision.
const durableSynced = 64

// durableAnswerBytes bounds the answer a kept value unpacks to (unpackDurable): the answers keep
// keeps, a body of at most responseLimit and GitHub's headers, which hold a few KiB.
const durableAnswerBytes = 2 * responseLimit

// durableFlate marks a value packDurable packed: the encoded answer compressed with DEFLATE.
const durableFlate = 1

// KeepDurably keeps the answer of the reads that ask for it (each page of the App webhook's
// delivery listing, DeliveryPage) in store as well as in memory, under the read's key, compressed
// (packDurable) so that any answer memory keeps can be kept there too: before such a read the
// client loads the read's answer from store and takes it where memory holds none for the read or
// store holds one saved since the client last loaded or saved it; after GitHub answers the read in
// full with an ETag, the client saves that answer. A 304 saves nothing here: the store keeps an
// answer GitHub keeps confirming alive itself (redeliver.ListingValidator saves again an answer a
// Load finds past its refresh age). Each such read therefore costs at most one Load and one Save.
//
// Named limit: a Load or Save that fails, times out or finds a value it cannot read is logged and
// leaves the read to memory alone. So a read whose answer was not kept sends no validator and is
// answered in full, a 200 as a process started afresh gets, never a wrong answer.
func (r *ConditionalReads) KeepDurably(store DurableRead) {
	r.mu.Lock()
	r.durable, r.synced = store, nil
	r.mu.Unlock()
}

func NewConditionalReads() *ConditionalReads {
	return newConditionalReads(conditionalReadsBound())
}

var conditionalReadsBound = sync.OnceValue(func() int64 {
	return memorybudget.Share(memorybudget.Limit(), conditionalReadsBytes, memorybudget.Ceiling)
})

func newConditionalReads(limit int64) *ConditionalReads {
	return &ConditionalReads{kept: bytelru.New[string, []byte](limit)}
}

func WithConditionalReads(reads *ConditionalReads) Option {
	return func(c *Client) { c.conditional = reads }
}

type unconditionalKey struct{}

// Unconditional returns a context whose GET requests bypass the client's
// conditional read cache: they send no kept validator and keep no answer.
// Installation lookups made while resolving a token clear the marker so they
// still revalidate.
func Unconditional(ctx context.Context) context.Context {
	return context.WithValue(ctx, unconditionalKey{}, true)
}

func (c *Client) conditionalRoundTrip(call *restCall, base http.RoundTripper, request *http.Request) (*http.Response, error) {
	_, ownValidator := request.Header["If-None-Match"]
	unconditional, _ := request.Context().Value(unconditionalKey{}).(bool)
	if request.Method != http.MethodGet || call.scope == "" || ownValidator || unconditional {
		return base.RoundTrip(request)
	}
	reads := c.conditional
	key := conditionalKey(call.scope, request.Header.Get("Accept"), request.URL.String())
	if call.durable {
		reads.adoptDurable(request.Context(), key)
	}
	sent := request
	held, conditional := reads.held(key)
	if conditional {
		sent = request.Clone(request.Context())
		sent.Header.Set("If-None-Match", held.etag)
	}
	response, err := base.RoundTrip(sent)
	if err != nil {
		return response, err
	}
	switch {
	case response.StatusCode == http.StatusNotModified && conditional && call.readErr == nil:
		call.answer, call.replayed = nil, true
		replayed := reads.replay(key, request, response, held)
		c.readRESTAnswer(request, replayed, call)
		return replayed, nil
	case response.StatusCode != http.StatusOK:
		return response, nil
	}
	kept, value := reads.keep(key, response)
	if call.durable && value != nil {
		reads.saveDurable(request.Context(), key, value)
	}
	return kept, nil
}

func (r *ConditionalReads) durableStore() DurableRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.durable
}

// adoptDurable loads the answer the client's DurableRead keeps for key and takes it for key where
// memory holds none for key or the store holds one saved since the client last loaded or saved it.
func (r *ConditionalReads) adoptDurable(ctx context.Context, key string) {
	store := r.durableStore()
	if store == nil {
		return
	}
	loadCtx, cancel := context.WithTimeout(ctx, DurableReadTimeout)
	value, revision, err := store.Load(loadCtx, key)
	cancel()
	if err != nil {
		slog.Warn("github conditional reads: the kept answer of a durable read was not loaded; the read uses the answer this process kept", "error", err)
		return
	}
	encoded, ok := unpackDurable(value)
	if !ok {
		return
	}
	if _, decoded := decodeAnswer(encoded); !decoded {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	synced := r.synced[key]
	if _, held := r.kept.Get(key); held && revision <= synced {
		return
	}
	if r.durable != store || revision < synced {
		return
	}
	r.kept.Replace(key, encoded, conditionalEntrySize(key, encoded))
	r.noteSynced(key, revision)
}

// saveDurable saves the answer value, encoded as memory keeps it, for key in the client's
// DurableRead, packed by packDurable.
func (r *ConditionalReads) saveDurable(ctx context.Context, key string, value []byte) {
	store := r.durableStore()
	if store == nil {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DurableReadTimeout)
	revision, err := store.Save(saveCtx, key, packDurable(value))
	cancel()
	if err != nil {
		slog.Warn("github conditional reads: the answer of a durable read was not kept outside this process; a process started later sends the read unconditional", "error", err)
		return
	}
	r.mu.Lock()
	if r.durable == store {
		r.noteSynced(key, revision)
	}
	r.mu.Unlock()
}

// noteSynced remembers revision as the one the client last loaded or saved for key, forgetting the
// read of the lowest revision where it already remembers durableSynced others. The caller holds
// r.mu.
func (r *ConditionalReads) noteSynced(key string, revision uint64) {
	if r.synced == nil {
		r.synced = make(map[string]uint64)
	}
	if _, known := r.synced[key]; !known && len(r.synced) >= durableSynced {
		oldest, lowest := "", ^uint64(0)
		for read, kept := range r.synced {
			if kept < lowest {
				oldest, lowest = read, kept
			}
		}
		delete(r.synced, oldest)
	}
	if revision > r.synced[key] {
		r.synced[key] = revision
	}
}

// packDurable compresses an encoded answer for a DurableRead: a delivery page's JSON shrinks to a
// small part of its size, and an answer as large as memory keeps, responseLimit, stays within what
// the store keeps.
func packDurable(value []byte) []byte {
	var packed bytes.Buffer
	packed.WriteByte(durableFlate)
	writer, err := flate.NewWriter(&packed, flate.BestSpeed)
	if err != nil {
		return nil
	}
	_, _ = writer.Write(value)
	_ = writer.Close()
	return packed.Bytes()
}

// unpackDurable answers the encoded answer packDurable packed into value, and false for a value it
// did not pack or one that unpacks past durableAnswerBytes.
func unpackDurable(value []byte) ([]byte, bool) {
	if len(value) == 0 || value[0] != durableFlate {
		return nil, false
	}
	reader := flate.NewReader(bytes.NewReader(value[1:]))
	defer reader.Close()
	encoded, err := io.ReadAll(io.LimitReader(reader, durableAnswerBytes+1))
	if err != nil || len(encoded) > durableAnswerBytes {
		return nil, false
	}
	return encoded, true
}

func conditionalKey(scope, accept, url string) string {
	return scope + "\x00" + accept + "\x00" + url
}

func conditionalEntrySize(key string, value []byte) int64 {
	return int64(cap(value)) + int64(len(key)) + conditionalEntryBytes
}

func (r *ConditionalReads) held(key string) (keptAnswer, bool) {
	r.mu.Lock()
	value, held := r.kept.Get(key)
	if !held {
		r.mu.Unlock()
		return keptAnswer{}, false
	}
	answer, decoded := decodeAnswer(value)
	if !decoded {
		r.kept.Delete(key)
	}
	r.mu.Unlock()
	if !decoded {
		r.note(false)
	}
	return answer, decoded
}

func (r *ConditionalReads) replay(key string, request *http.Request, notModified *http.Response, held keptAnswer) *http.Response {
	_, _ = io.Copy(io.Discard, notModified.Body)
	_ = notModified.Body.Close()
	etag := notModified.Header.Get("ETag")
	persist := etagMatchesHeld(held.etag, etag)
	changed := false
	for name, values := range notModified.Header {
		if name == "Content-Length" || held.uncompressed && (name == "Content-Encoding" || name == "Content-Range") {
			continue
		}
		if previous, exists := held.header[name]; !exists || !slices.Equal(previous, values) {
			held.header[name] = values
			changed = true
		}
	}
	if persist {
		changed = changed || held.etag != etag
		held.etag = etag
	}
	if persist && changed {
		value := encodeAnswer(held)
		size := conditionalEntrySize(key, value)
		r.mu.Lock()
		if current, exists := r.kept.Get(key); exists && len(current) > 0 && &current[0] == &held.encoded[0] {
			r.kept.Replace(key, value, size)
		}
		r.mu.Unlock()
		held.body = value[len(value)-len(held.body):]
	}
	body := held.body
	r.note(true)
	return &http.Response{
		Status:        "200 OK",
		StatusCode:    http.StatusOK,
		Proto:         notModified.Proto,
		ProtoMajor:    notModified.ProtoMajor,
		ProtoMinor:    notModified.ProtoMinor,
		Header:        held.header,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       request,
		Uncompressed:  held.uncompressed,
	}
}

func etagMatchesHeld(held, incoming string) bool {
	if held == "" || incoming == "" {
		return false
	}
	if opaque, weak := strings.CutPrefix(incoming, "W/"); weak {
		heldOpaque, _ := strings.CutPrefix(held, "W/")
		return opaque != "" && opaque == heldOpaque
	}
	return incoming == held
}

// keep keeps response's answer for key where it carries an ETag and fits responseLimit, and answers
// the response the caller reads and the encoded answer it kept, nil where it kept none.
func (r *ConditionalReads) keep(key string, response *http.Response) (*http.Response, []byte) {
	etag := response.Header.Get("ETag")
	if etag == "" || response.ContentLength > responseLimit {
		r.drop(key)
		return response, nil
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, responseLimit+1))
	if err != nil || int64(len(body)) > responseLimit {
		r.drop(key)
		rest := io.Reader(response.Body)
		if err != nil {
			rest = failedRead{err: err}
		}
		response.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), rest), response.Body}
		return response, nil
	}
	_ = response.Body.Close()
	kept, value := r.store(key, keptAnswer{etag: etag, header: response.Header, body: body, uncompressed: response.Uncompressed})
	r.note(false)
	response.Body = io.NopCloser(bytes.NewReader(kept))
	response.ContentLength = int64(len(kept))
	return response, value
}

func (r *ConditionalReads) store(key string, answer keptAnswer) (body, value []byte) {
	value = encodeAnswer(answer)
	r.mu.Lock()
	r.kept.Replace(key, value, conditionalEntrySize(key, value))
	r.mu.Unlock()
	return value[len(value)-len(answer.body):], value
}

func (r *ConditionalReads) drop(key string) {
	r.mu.Lock()
	r.kept.Delete(key)
	r.mu.Unlock()
	r.note(false)
}

func (r *ConditionalReads) note(notModified bool) {
	r.mu.Lock()
	if notModified {
		r.notModified++
	}
	count, kept := r.notModified, r.kept.Held()
	now := time.Now()
	if count == r.loggedNotModified && kept == r.loggedKept ||
		!r.logged.IsZero() && now.Sub(r.logged) < conditionalReadsLogEvery {
		r.mu.Unlock()
		return
	}
	r.logged, r.loggedNotModified, r.loggedKept = now, count, kept
	r.mu.Unlock()
	slog.Info("github conditional reads", "not_modified", count, "kept_bytes", kept)
}

type failedRead struct {
	err error
}

func (r failedRead) Read([]byte) (int, error) {
	return 0, r.err
}

type keptAnswer struct {
	etag         string
	header       http.Header
	encoded      []byte
	body         []byte
	uncompressed bool
}

func encodeAnswer(answer keptAnswer) []byte {
	size := 1 + stringSize(answer.etag) + uvarintSize(len(answer.header)) + len(answer.body)
	for name, values := range answer.header {
		size += stringSize(name) + uvarintSize(len(values))
		for _, value := range values {
			size += stringSize(value)
		}
	}
	var uncompressed byte
	if answer.uncompressed {
		uncompressed = 1
	}
	value := append(slices.Grow([]byte(nil), size), uncompressed)
	value = appendString(value, answer.etag)
	value = binary.AppendUvarint(value, uint64(len(answer.header)))
	for name, values := range answer.header {
		value = appendString(value, name)
		value = binary.AppendUvarint(value, uint64(len(values)))
		for _, each := range values {
			value = appendString(value, each)
		}
	}
	return append(value, answer.body...)
}

func decodeAnswer(value []byte) (keptAnswer, bool) {
	if len(value) == 0 || value[0] > 1 {
		return keptAnswer{}, false
	}
	uncompressed := value[0] == 1
	etag, rest, ok := cutString(value[1:])
	if !ok {
		return keptAnswer{}, false
	}
	names, rest, ok := cutCount(rest)
	if !ok {
		return keptAnswer{}, false
	}
	header := make(http.Header, names)
	for range names {
		var name string
		var count int
		if name, rest, ok = cutString(rest); !ok {
			return keptAnswer{}, false
		}
		if count, rest, ok = cutCount(rest); !ok {
			return keptAnswer{}, false
		}
		values := make([]string, count)
		for i := range values {
			if values[i], rest, ok = cutString(rest); !ok {
				return keptAnswer{}, false
			}
		}
		header[name] = values
	}
	return keptAnswer{etag: etag, header: header, encoded: value, body: rest, uncompressed: uncompressed}, true
}

func appendString(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

func cutString(b []byte) (string, []byte, bool) {
	length, rest, ok := cutCount(b)
	if !ok {
		return "", nil, false
	}
	return string(rest[:length]), rest[length:], true
}

func cutCount(b []byte) (int, []byte, bool) {
	count, read := binary.Uvarint(b)
	if read <= 0 || count > uint64(len(b)-read) {
		return 0, nil, false
	}
	return int(count), b[read:], true
}

func stringSize(s string) int {
	return uvarintSize(len(s)) + len(s)
}

func uvarintSize(n int) int {
	return (bits.Len64(uint64(n)|1) + 6) / 7
}
