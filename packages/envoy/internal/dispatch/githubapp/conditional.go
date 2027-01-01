package githubapp

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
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
	// client last loaded from durable or saved in it for the read (noteSynced), or, where the
	// client's last Load of the read found no answer, the revision the store holds of the read's
	// key in its place, none where it holds nothing (noteMissed): the revision the client's next
	// Save of the read is made over.
	synced map[string]uint64
}

// DurableRead keeps conditional reads' answers outside the process, each under its read's key, so
// that a process started later sends each such read with the validator an earlier process kept,
// where GitHub answers an unchanged resource with a 304, which does not count against the App's
// rate limit. Load answers the value kept for key and its revision, and a nil value where none is
// kept, with the revision of what the store holds under key in its place, 0 where it holds
// nothing. Save keeps value for key in place of the value of revision last, the revision a Load or
// Save of key last answered, 0 for none, and answers the revision written; where the store holds
// another revision of key, as after another process's Save, it keeps that one and answers an error
// that wraps ErrDurableSaveStale. A revision grows with each Save, of any key.
type DurableRead interface {
	Load(ctx context.Context, key string) (value []byte, revision uint64, err error)
	Save(ctx context.Context, key string, value []byte, last uint64) (revision uint64, err error)
}

// ErrDurableSaveStale is what a DurableRead's Save answers, wrapped, where the store no longer holds
// the revision of the key the Save was made over: another process saved an answer for the read
// since this one last loaded or saved it, and the store keeps that newer answer.
var ErrDurableSaveStale = errors.New("another process saved an answer for the read since this one last loaded or saved it")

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

// durableRedirected marks a value packDurable packed for a read GitHub redirected: the URL that
// answered the read, then the encoded answer compressed with DEFLATE.
const durableRedirected = 2

// KeepDurably keeps the answer of the reads that ask for it (each page of the App webhook's
// delivery listing, DeliveryPage) in store as well as in memory, under the read's key, compressed
// (packDurable) so that any answer memory keeps can be kept there too: before such a read the
// client loads the read's answer from store and takes it where memory holds none for the read or
// store holds one saved since the client last loaded or saved it; after GitHub answers the read in
// full with an ETag, the client saves that answer, over the revision it last loaded or saved. A
// 304 saves nothing where the Load found an answer: the store keeps an answer GitHub keeps
// confirming alive itself (redeliver.ListingValidator saves again an answer a Load finds past its
// refresh age). A 304 to a read whose Load found none, as after the store's TTL removed an answer
// memory still holds, saves the answer memory holds, so a process started later sends the read
// with its validator as this one does. Each such read therefore costs at most one Load and one
// Save.
//
// A Save made over a revision the store no longer holds, because another process saved the read
// since, keeps nothing (ErrDurableSaveStale): the store keeps the other process's answer, which
// that process's memory holds, and this client keeps its own answer in memory and logs the loss.
// So an answer saved from an older read never replaces a newer one.
//
// The Load runs before the read's call starts and the Save once the call has ended (durableStep,
// readListPage), each within its own DurableReadTimeout, and the call's round trip makes no store
// step: so the call's RequestTimeout starts where the call of a read memory alone keeps starts its
// own and all of it is GitHub's, as main's was, and no store step holds the call's App slot or
// fails an answer the call read (TestASlowValidatorLoadLeavesTheReadItsWholeRequestTimeout). The
// steps' time adds to the wall time of the sweep that reads the page, which sets no deadline on
// its page reads (redeliver's listing), so it shortens no request's time to be answered.
//
// A read GitHub redirects within the call keeps the answer of the URL that answered it, as memory
// keeps each trip's answer under the key of the trip's own URL, as main's did: the Save keeps it
// under the read's key, naming that URL (durableRedirected), and the Load, before the call starts,
// takes it in memory under that URL's key, so the redirected trip goes out with its validator, as
// main's went with the one its memory kept
// (TestARedirectedListingPageKeepsItsValidatorForALaterListener).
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
	accept := request.Header.Get("Accept")
	key := conditionalKey(call.scope, accept, request.URL.String())
	// The round trip makes no store step of its own, so none runs within the call's timeout: it
	// takes the Load readListPage made before the call started and leaves the answer to save to
	// readListPage once the call has ended (durableStep). Each trip of the call takes the step,
	// also a trip to the URL a redirect names, which the request's scope and Accept go with: memory
	// keeps that trip's answer under its own URL's key, as main's did, and the step saves it for
	// the read, naming the URL. missed: the store answered and keeps no answer for this trip's URL.
	step, _ := request.Context().Value(durableStepKey{}).(*durableStep)
	if step != nil && (step.scope != call.scope || step.accept != accept) {
		step = nil
	}
	missed := step != nil && step.answered && step.kept != key
	save := func(value []byte) {
		if step != nil {
			step.save, step.saveURL = value, request.URL.String()
		}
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
		replayed, value := reads.replay(key, request, response, held)
		if missed {
			save(value)
		}
		c.readRESTAnswer(request, replayed, call)
		return replayed, nil
	case response.StatusCode != http.StatusOK:
		return response, nil
	}
	kept, value := reads.keep(key, response)
	if value != nil {
		save(value)
	}
	return kept, nil
}

// durableStepKey carries a durable read's durableStep on the context of its call (readListPage).
type durableStepKey struct{}

// durableStep is what a durable read does with the client's DurableRead outside its REST call:
// the load, made before the call starts, whose outcome the call's round trip takes in place of a
// load of its own, and the answer the round trip leaves to be saved once the call has ended. So
// neither store step shortens the call's timeout, which starts when the call does (rest.go), as
// main's started with no store step before it, nor holds the call's slot of the App holds.
type durableStep struct {
	// key is the read's key, under which the store keeps its answer: its scope, its accept and
	// url, the URL the read was made for.
	key, scope, accept, url string
	// answered reports whether the Load answered, and kept is the key memory keeps the answer the
	// store holds for the read under: the read's own, or that of the URL a redirect named, which
	// answered it; "" where the store holds none it can read.
	answered bool
	kept     string
	// save is the answer the call's last trip that kept one left to be saved, and saveURL the URL
	// that answered it.
	save    []byte
	saveURL string
}

// loadDurable loads, before the read of target starts, the answer the client's DurableRead keeps
// for it (adoptDurable), within its own DurableReadTimeout, and answers ctx carrying the read's
// step for its round trip. It answers ctx as it is, and no step, where the client keeps no store,
// the round trip reads target unconditionally or ctx has ended, so the call sends nothing. The
// step's key is the round trip's: the request newRESTRequest builds for target, with
// options.accept or mediaTypeJSON.
func (c *Client) loadDurable(ctx context.Context, target string, options restOptions) (context.Context, *durableStep) {
	if c.conditional == nil || c.conditional.durableStore() == nil || options.scope == "" || options.etag != "" || ctx.Err() != nil {
		return ctx, nil
	}
	if unconditional, _ := ctx.Value(unconditionalKey{}).(bool); unconditional {
		return ctx, nil
	}
	request, err := c.rest.NewRequest(ctx, http.MethodGet, target, nil)
	if err != nil {
		return ctx, nil
	}
	accept := options.accept
	if accept == "" {
		accept = mediaTypeJSON
	}
	url := request.URL.String()
	step := &durableStep{key: conditionalKey(options.scope, accept, url), scope: options.scope, accept: accept, url: url}
	step.kept, step.answered = c.conditional.adoptDurable(ctx, step.key)
	return context.WithValue(ctx, durableStepKey{}, step), step
}

// saveDurableStep saves the answer step's round trip left, once the read's call has ended: within
// its own DurableReadTimeout, with no deadline of the call's, and logged where it fails, so the
// answer the call read stands whatever the save does. An answer another URL than the read's gave,
// after a redirect, is saved naming that URL.
func (c *Client) saveDurableStep(ctx context.Context, step *durableStep) {
	if step == nil || step.save == nil {
		return
	}
	redirected := ""
	if step.saveURL != step.url {
		redirected = step.saveURL
	}
	c.conditional.saveDurable(ctx, step.key, redirected, step.save)
	step.save = nil
}

func (r *ConditionalReads) durableStore() DurableRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.durable
}

// adoptDurable loads the answer the client's DurableRead keeps for the read key and takes it in
// memory, under the key of the URL that answered the read: key itself, or, for a read GitHub
// redirected, key's scope and Accept with the URL the value names (redirectedKey), as memory keeps
// each trip's answer under its own URL's key. It takes it where memory holds none under that key or
// the store holds one saved since the client last loaded or saved the read. It answers that key
// and true where the store answered with an answer it can read; "" and true where the store
// answered with none it can read, and then it remembers the revision the store holds of key in
// its place (noteMissed), so that a Save of the read is made over that revision; and "" and false
// where the store did not answer.
func (r *ConditionalReads) adoptDurable(ctx context.Context, key string) (kept string, answered bool) {
	store := r.durableStore()
	if store == nil {
		return "", false
	}
	loadCtx, cancel := context.WithTimeout(ctx, DurableReadTimeout)
	value, revision, err := store.Load(loadCtx, key)
	cancel()
	if err != nil {
		slog.Warn("github conditional reads: the kept answer of a durable read was not loaded; the read uses the answer this process kept", "error", err)
		return "", false
	}
	url, encoded, ok := unpackDurable(value)
	if ok {
		_, ok = decodeAnswer(encoded)
	}
	held := key
	if ok && url != "" {
		held = redirectedKey(key, url)
		ok = held != ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.durable != store {
		return "", false
	}
	if !ok {
		r.noteMissed(key, revision)
		return "", true
	}
	synced := r.synced[key]
	if _, inMemory := r.kept.Get(held); inMemory && revision <= synced {
		return held, true
	}
	if revision < synced {
		return held, true
	}
	r.kept.Replace(held, encoded, conditionalEntrySize(held, encoded))
	r.noteSynced(key, revision)
	return held, true
}

// redirectedKey answers the key memory keeps the answer of a trip of the read of key under, where
// a redirect sent the trip to url: key's scope and Accept with url; "" where key names no URL or
// url cannot be one.
func redirectedKey(key, url string) string {
	at := strings.LastIndexByte(key, 0)
	if at < 0 || url == "" || strings.IndexByte(url, 0) >= 0 {
		return ""
	}
	return key[:at+1] + url
}

// saveDurable saves the answer value, encoded as memory keeps it, for key in the client's
// DurableRead, packed by packDurable with url, the URL that answered the read where a redirect
// named one, "" for the read's own, over the revision the client last loaded or saved for key
// (synced). A Save another process's Save of the read overtook keeps nothing and is logged; memory
// keeps value.
func (r *ConditionalReads) saveDurable(ctx context.Context, key, url string, value []byte) {
	store := r.durableStore()
	if store == nil {
		return
	}
	r.mu.Lock()
	last := r.synced[key]
	r.mu.Unlock()
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DurableReadTimeout)
	revision, err := store.Save(saveCtx, key, packDurable(url, value), last)
	cancel()
	if errors.Is(err, ErrDurableSaveStale) {
		slog.Info("github conditional reads: the answer of a durable read was not kept outside this process: another process kept a later answer for the read, which a process started later sends the read with", "error", err)
		return
	}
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

// noteMissed remembers revision, what the store holds of key where it holds no answer for key it
// can read, 0 where it holds nothing, as the revision the client's next Save of key is made over.
// The caller holds r.mu.
func (r *ConditionalReads) noteMissed(key string, revision uint64) {
	delete(r.synced, key)
	if revision > 0 {
		r.noteSynced(key, revision)
	}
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
// the store keeps. url, where not "", is the URL a redirect named that answered the read
// (durableRedirected); "" packs the read's own answer (durableFlate).
func packDurable(url string, value []byte) []byte {
	var packed bytes.Buffer
	if url == "" {
		packed.WriteByte(durableFlate)
	} else {
		packed.Write(appendString([]byte{durableRedirected}, url))
	}
	writer, err := flate.NewWriter(&packed, flate.BestSpeed)
	if err != nil {
		return nil
	}
	_, _ = writer.Write(value)
	_ = writer.Close()
	return packed.Bytes()
}

// unpackDurable answers the URL and the encoded answer packDurable packed into value, and false
// for a value it did not pack or one that unpacks past durableAnswerBytes.
func unpackDurable(value []byte) (url string, encoded []byte, ok bool) {
	if len(value) == 0 {
		return "", nil, false
	}
	rest := value[1:]
	switch value[0] {
	case durableFlate:
	case durableRedirected:
		if url, rest, ok = cutString(rest); !ok || url == "" {
			return "", nil, false
		}
	default:
		return "", nil, false
	}
	reader := flate.NewReader(bytes.NewReader(rest))
	defer reader.Close()
	encoded, err := io.ReadAll(io.LimitReader(reader, durableAnswerBytes+1))
	if err != nil || len(encoded) > durableAnswerBytes {
		return "", nil, false
	}
	return url, encoded, true
}

// DurableCharge answers what main's conditional reads charged the answer value holds, as the client
// saves it for the read key read (packDurable), and false for a value packDurable did not pack:
// the length of the encoded answer, of the key memory keeps it under, read or, for a read GitHub
// redirected, that of the URL that answered (redirectedKey), and conditionalEntryBytes
// (conditionalEntrySize, which charged the encoded answer's capacity, at least its length).
func DurableCharge(read string, value []byte) (int64, bool) {
	url, encoded, ok := unpackDurable(value)
	if !ok {
		return 0, false
	}
	key := read
	if url != "" {
		if key = redirectedKey(read, url); key == "" {
			return 0, false
		}
	}
	return int64(len(encoded)) + int64(len(key)) + conditionalEntryBytes, true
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

// replay answers the 304 notModified to the read of key with held, the answer memory keeps, and
// updates memory with the headers and validator the 304 carries where its ETag selects held. It
// also answers the encoded answer it kept: held's, or held's with the 304's headers.
func (r *ConditionalReads) replay(key string, request *http.Request, notModified *http.Response, held keptAnswer) (*http.Response, []byte) {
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
	kept := held.encoded
	if persist && changed {
		value := encodeAnswer(held)
		kept = value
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
	}, kept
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
