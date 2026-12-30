package githubapp

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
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

	mu     sync.Mutex
	counts conditionalCounts
	logged time.Time
	last   conditionalCounts
}

type conditionalCounts struct {
	notModified, computedTaken, computedNotTaken, kept int64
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
	key := conditionalKey(call.scope, request.Header.Get("Accept"), cmp.Or(call.keptAs, request.URL.String()))
	sent := request
	held, conditional := reads.held(key)
	if !conditional && call.kept != nil {
		held, conditional = reads.bring(key, call.kept.Held(request.Context()))
	}
	computed := conditional && held.hashed
	if computed {
		held.etag = gitHubETag(request.Header, held.body)
	}
	conditional = computed || conditional && call.keptAs == ""
	if conditional {
		sent = request.Clone(request.Context())
		sent.Header.Set("If-None-Match", held.etag)
	}
	response, err := base.RoundTrip(sent)
	if err != nil {
		return response, err
	}
	if computed {
		reads.countComputed(response.StatusCode)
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
	return reads.keep(key, request, response), nil
}

func conditionalKey(scope, accept, name string) string {
	return scope + "\x00" + accept + "\x00" + name
}

func gitHubETag(sent http.Header, body []byte) string {
	digest := sha256.New()
	_, _ = io.WriteString(digest, sent.Get("Accept")+":"+sent.Get("Authorization")+":")
	_, _ = digest.Write(body)
	return `"` + hex.EncodeToString(digest.Sum(nil)) + `"`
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

func (r *ConditionalReads) bring(key string, body []byte) (keptAnswer, bool) {
	if len(body) == 0 {
		return keptAnswer{}, false
	}
	r.store(key, keptAnswer{header: http.Header{}, body: body, uncompressed: true, hashed: true})
	return r.held(key)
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

func (r *ConditionalReads) keep(key string, request *http.Request, response *http.Response) *http.Response {
	etag := response.Header.Get("ETag")
	if etag == "" || response.ContentLength > responseLimit {
		r.drop(key)
		return response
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
		return response
	}
	_ = response.Body.Close()
	kept := r.store(key, keptAnswer{
		etag: etag, header: response.Header, body: body, uncompressed: response.Uncompressed,
		hashed: strings.TrimPrefix(etag, "W/") == gitHubETag(request.Header, body),
	})
	r.note(false)
	response.Body = io.NopCloser(bytes.NewReader(kept))
	response.ContentLength = int64(len(kept))
	return response
}

func (r *ConditionalReads) store(key string, answer keptAnswer) []byte {
	value := encodeAnswer(answer)
	r.mu.Lock()
	r.kept.Replace(key, value, conditionalEntrySize(key, value))
	r.mu.Unlock()
	return value[len(value)-len(answer.body):]
}

func (r *ConditionalReads) drop(key string) {
	r.mu.Lock()
	r.kept.Delete(key)
	r.mu.Unlock()
	r.note(false)
}

func (r *ConditionalReads) countComputed(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch status {
	case http.StatusNotModified:
		r.counts.computedTaken++
	case http.StatusOK:
		r.counts.computedNotTaken++
	}
}

func (r *ConditionalReads) note(notModified bool) {
	r.mu.Lock()
	if notModified {
		r.counts.notModified++
	}
	counts := r.counts
	counts.kept = r.kept.Held()
	now := time.Now()
	if counts == r.last || !r.logged.IsZero() && now.Sub(r.logged) < conditionalReadsLogEvery {
		r.mu.Unlock()
		return
	}
	r.logged, r.last = now, counts
	r.mu.Unlock()
	slog.Info("github conditional reads", "not_modified", counts.notModified, "computed_etags_taken", counts.computedTaken,
		"computed_etags_not_taken", counts.computedNotTaken, "kept_bytes", counts.kept)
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
	hashed       bool
}

const (
	answerUncompressed byte = 1 << iota
	answerHashed
)

func encodeAnswer(answer keptAnswer) []byte {
	size := 1 + stringSize(answer.etag) + uvarintSize(len(answer.header)) + len(answer.body)
	for name, values := range answer.header {
		size += stringSize(name) + uvarintSize(len(values))
		for _, value := range values {
			size += stringSize(value)
		}
	}
	var flags byte
	if answer.uncompressed {
		flags |= answerUncompressed
	}
	if answer.hashed {
		flags |= answerHashed
	}
	value := append(slices.Grow([]byte(nil), size), flags)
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
	if len(value) == 0 || value[0] > answerUncompressed|answerHashed {
		return keptAnswer{}, false
	}
	uncompressed, hashed := value[0]&answerUncompressed != 0, value[0]&answerHashed != 0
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
	return keptAnswer{etag: etag, header: header, encoded: value, body: rest, uncompressed: uncompressed, hashed: hashed}, true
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
