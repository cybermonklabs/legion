package githubapp

import (
	"bytes"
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

// ConditionalReads is the cache of GitHub's answers that a process's clients share: the
// validator each GET sends and the body a 304 replays. kept holds them in least-recently-used order
// under the process's bound. repositories, where set (NewResultsConditionalReads), also keeps each
// installation-scoped answer of a repository read (repositoryKey), for the process's life: kept
// takes every answer and every operation as main's cache does, so its order and its evictions are
// main's, and repositories holds the same bytes beside it and answers for a repository key once
// kept has evicted it. Where repositories is nil, kept alone is main's cache.
type ConditionalReads struct {
	kept         *bytelru.Cache[string, []byte]
	repositories *repositoryStore
	// logTo is where note writes its line; nil writes to slog's default logger. A test sets it.
	logTo *slog.Logger

	mu                                        sync.Mutex
	notModified                               int64
	logged                                    time.Time
	loggedNotModified, loggedKept             int64
	loggedRepositories, loggedRepositoryBytes int64
}

func NewConditionalReads() *ConditionalReads {
	return newConditionalReads(conditionalReadsBound())
}

// NewResultsConditionalReads is NewConditionalReads for a process that serves the API, whose
// results reads read repositories: it also keeps every installation-scoped answer of
// `GET /repos/{owner}/{repo}` and of its redirect target `GET /repositories/{id}` (repositoryKey)
// for the process's life, so the other answers never evict one. Its least-recently-used cache
// takes every answer as NewConditionalReads' does.
func NewResultsConditionalReads() *ConditionalReads {
	reads := newConditionalReads(conditionalReadsBound())
	reads.repositories = newRepositoryStore()
	return reads
}

// KeepsRepositories reports whether reads keeps repository answers for the process's life
// (NewResultsConditionalReads).
func (r *ConditionalReads) KeepsRepositories() bool {
	return r.repositories != nil
}

var conditionalReadsBound = sync.OnceValue(func() int64 {
	return memorybudget.Share(memorybudget.Limit(), conditionalReadsBytes, memorybudget.Ceiling)
})

func newConditionalReads(limit int64) *ConditionalReads {
	return &ConditionalReads{kept: bytelru.New[string, []byte](limit)}
}

// repositoryMapOf is the repository map that also keeps key's answer, or nil: kept alone holds
// it. It decides by key alone, so a key is in the map or not whichever client of the process
// reads it.
func (r *ConditionalReads) repositoryMapOf(key string) *repositoryStore {
	if r.repositories != nil && repositoryKey(key) {
		return r.repositories
	}
	return nil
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
	return reads.keep(key, response), nil
}

func conditionalKey(scope, accept, url string) string {
	return scope + "\x00" + accept + "\x00" + url
}

func conditionalEntrySize(key string, value []byte) int64 {
	return int64(cap(value)) + int64(len(key)) + conditionalEntryBytes
}

func (r *ConditionalReads) held(key string) (keptAnswer, bool) {
	repositories := r.repositoryMapOf(key)
	r.mu.Lock()
	value, held := r.kept.Get(key)
	var mapValue []byte
	mapped := false
	if repositories != nil {
		// kept answers while it holds the key, as main's cache does; the map answers only once
		// kept evicted it. Each store's entry is remembered for its own identity check (replay).
		var inMap bool
		mapValue, inMap = repositories.Get(key)
		if !held && inMap {
			value, held, mapped = mapValue, true, true
		}
	}
	if !held {
		r.mu.Unlock()
		return keptAnswer{}, false
	}
	answer, decoded := decodeAnswer(value)
	answer.mapped, answer.mapEncoded = mapped, mapValue
	if !decoded {
		r.kept.Delete(key)
		if repositories != nil {
			repositories.Delete(key)
		}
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
	repositories := r.repositoryMapOf(key)
	if persist && changed || held.mapped {
		value := encodeAnswer(held)
		size := conditionalEntrySize(key, value)
		r.mu.Lock()
		switch {
		case held.mapped:
			// kept had evicted the key when the request was sent, so main sent no validator and
			// stored GitHub's 200 as a new entry: kept stores this answer as a new entry too,
			// whatever the map holds now.
			r.kept.Replace(key, value, size)
		case persist && changed:
			// Main's identity check, against kept's own entry.
			if current, exists := r.kept.Get(key); exists && len(current) > 0 && &current[0] == &held.encoded[0] {
				r.kept.Replace(key, value, size)
			}
		}
		if persist && changed && repositories != nil && len(held.mapEncoded) > 0 {
			// The map's own identity check: a 304 replaces only the map entry it was sent against
			// and never restores one a drop removed.
			if current, exists := repositories.Get(key); exists && len(current) > 0 && &current[0] == &held.mapEncoded[0] {
				repositories.Replace(key, append([]byte(nil), value...), size)
			}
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

func (r *ConditionalReads) keep(key string, response *http.Response) *http.Response {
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
	kept := r.store(key, keptAnswer{etag: etag, header: response.Header, body: body, uncompressed: response.Uncompressed})
	r.note(false)
	response.Body = io.NopCloser(bytes.NewReader(kept))
	response.ContentLength = int64(len(kept))
	return response
}

func (r *ConditionalReads) store(key string, answer keptAnswer) []byte {
	value := encodeAnswer(answer)
	size := conditionalEntrySize(key, value)
	repositories := r.repositoryMapOf(key)
	r.mu.Lock()
	r.kept.Replace(key, value, size)
	if repositories != nil {
		repositories.Replace(key, value, size)
	}
	r.mu.Unlock()
	return value[len(value)-len(answer.body):]
}

func (r *ConditionalReads) drop(key string) {
	repositories := r.repositoryMapOf(key)
	r.mu.Lock()
	r.kept.Delete(key)
	if repositories != nil {
		repositories.Delete(key)
	}
	r.mu.Unlock()
	r.note(false)
}

func (r *ConditionalReads) note(notModified bool) {
	r.mu.Lock()
	if notModified {
		r.notModified++
	}
	count, kept := r.notModified, r.kept.Held()
	var entries, repositoryBytes int64
	if r.repositories != nil {
		entries, repositoryBytes = int64(r.repositories.Len()), r.repositories.Held()
	}
	now := time.Now()
	if count == r.loggedNotModified && kept == r.loggedKept &&
		entries == r.loggedRepositories && repositoryBytes == r.loggedRepositoryBytes ||
		!r.logged.IsZero() && now.Sub(r.logged) < conditionalReadsLogEvery {
		r.mu.Unlock()
		return
	}
	r.logged, r.loggedNotModified, r.loggedKept = now, count, kept
	r.loggedRepositories, r.loggedRepositoryBytes = entries, repositoryBytes
	logTo := r.logTo
	if logTo == nil {
		logTo = slog.Default()
	}
	keepsRepositories := r.repositories != nil
	r.mu.Unlock()
	if !keepsRepositories {
		logTo.Info("github conditional reads", "not_modified", count, "kept_bytes", kept)
		return
	}
	logTo.Info("github conditional reads", "not_modified", count, "kept_bytes", kept,
		"repository_entries", entries, "repository_bytes", repositoryBytes)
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
	// mapped is an answer the repository map gave after kept had evicted the key (held);
	// mapEncoded is the map's entry when the request was sent, for the map's identity check.
	mapped     bool
	mapEncoded []byte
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
