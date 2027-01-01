package githubapp

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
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

// DurableRead keeps conditional reads' answers outside the process, each under the key the client
// names for the key memory keeps it under (durableKey: a digest, so the store holds no text of any
// URL), so that a process started later sends each such read with the validator an earlier process
// kept, where GitHub answers an unchanged resource with a 304, which does not count against the
// App's rate limit. Load answers the value kept for key and its revision, and a nil value where
// none is kept, with the revision of what the store holds under key in its place, 0 where it holds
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

// durableFlate marks a value packDurable packed: the length of the key memory keeps the answer
// under, then the encoded answer compressed with DEFLATE.
const durableFlate = 1

// KeepDurably keeps the answer of the reads that ask for it (each page of the App webhook's
// delivery listing, DeliveryPage) in store as well as in memory, compressed (packDurable) so that
// any answer memory keeps can be kept there too. It keeps each answer as memory keeps it, under the
// key of the trip that GitHub answered: the read's own URL's, or, for a trip a redirect sent to
// another URL, that URL's, whatever read the redirect came from, as main's memory kept each trip's
// answer (conditionalRoundTrip; TestEachRedirectTargetKeepsItsOwnValidatorAcrossARestart). Before
// each trip the client loads that trip's answer from store and takes it where memory holds none
// for the trip or store holds one saved since the client last loaded or saved it; after GitHub
// answers the trip in full with an ETag, the client saves that answer, over the revision it last
// loaded or saved. A 304 that changes the headers a reader pages by (Link) saves the answer memory
// then holds, so a process started later pages as this one does
// (TestAChangedLinkOnA304IsKeptForALaterListener); any other 304 saves nothing where the Load
// found an answer: the store keeps an answer GitHub keeps confirming alive itself
// (redeliver.ListingValidator saves again an answer a Load finds past its refresh age). A 304 to a
// trip whose Load found none, as after the store's TTL removed an answer memory still holds, saves
// the answer memory holds, so a process started later sends the trip with its validator as this
// one does. Each trip of such a read therefore costs at most one Load and one Save, and GitHub no
// request main's read did not send.
//
// A Save made over a revision the store no longer holds, because another process saved the trip's
// answer since, keeps nothing (ErrDurableSaveStale): the store keeps the other process's answer,
// which that process's memory holds, and this client keeps its own answer in memory and logs the
// loss. So an answer saved from an older read never replaces a newer one.
//
// The store keeps each answer under durableKey of its memory key, a digest, and the answer's value
// holds the key's length alone, so the store holds no text of any URL, which for a redirect to
// another origin may carry a signed token: main kept such a URL in memory alone
// (TestTheStoreHoldsNoTextOfARedirectsURL).
//
// No store step takes any of the time GitHub has to answer the read's call, as main's call, which
// made none, gave it all: the Load of the read's own URL runs before the call starts, and the
// Saves once the call has ended (durableStep, readListPage), each within its own
// DurableReadTimeout; the Load of a URL a redirect names runs between the call's trips, with the
// call's deadline, which main's call kept for all of its trips, and the bound of its slot of the
// App holds moved as late as the Load took (restCall.pause), so it neither shortens the trip's
// time nor ends the call's hold of its slot early
// (TestASlowValidatorLoadLeavesTheReadItsWholeRequestTimeout,
// TestASlowLoadAtARedirectLeavesTheCallItsWholeRequestTimeout). The steps' time adds to the wall
// time of the sweep that reads the page, which sets no deadline on its page reads (redeliver's
// listing), so it shortens no request's time to be answered.
//
// Named limit: a failed validator load or save gives at most 1 charged full GET per page per
// failed load, and per failed save at most 1 at a later load of that page plus, when its index
// clean-up also fails, at most 1 for one page the stale entry displaces; on the listing's App JWT.
// A Load or Save that fails or times out, and a Load that finds a value it cannot read, is logged
// (here and in the store, redeliver.ListingValidator) and leaves the trip to memory alone, so such
// a trip sends no validator and is answered in full, never wrongly.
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
	// A durable read's trips each load and save their own key's answer, as memory keeps each trip's
	// answer under its own URL's key, as main's did, a trip to the URL a redirect names included,
	// which the request's scope and Accept go with (durableStep). No store step takes the call's
	// time: readListPage loads the read's own key before the call starts and saves the answers the
	// trips kept once it has ended; a trip to a key the step has not loaded, a redirect's, loads it
	// here, with the call's end moved as late as the Load took (restCall.pause). missed: the store
	// answered this trip's Load and keeps no answer it can read for the trip's key.
	step, _ := request.Context().Value(durableStepKey{}).(*durableStep)
	if step != nil && (step.scope != call.scope || step.accept != accept) {
		step = nil
	}
	if step != nil && !step.loaded(key) {
		began := time.Now()
		step.loads[key] = reads.adoptDurable(call.caller, key)
		request = call.pause(request, time.Since(began))
	}
	missed := step != nil && step.missed(key)
	save := func(value []byte) {
		if step != nil {
			step.keep(key, value)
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
		replayed, value, repaged := reads.replay(key, request, response, held)
		if missed || repaged {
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

// durableStep is what a durable read does with the client's DurableRead outside the time GitHub
// has to answer its call: the Load of each key a trip of the call names, the read's own before the
// call starts (loadDurable) and that of a URL a redirect names between the trips, with the call's
// end moved as late as the Load took (conditionalRoundTrip, restCall.pause); and the answers the
// trips keep, saved once the call has ended (saveDurableStep). A retry of the read, another call,
// takes the same step. So no store step shortens the call's timeout, which starts when the call
// does (rest.go) and covers all of its trips, as main's did with no store step in it, nor the hold
// of the call's slot of the App holds. The round trips of a call, and the calls of a read, run one
// at a time, so the step needs no lock.
type durableStep struct {
	// scope and accept are the read's: a trip of the call with other ones takes no step.
	scope, accept string
	// loads holds, for each trip key the step loaded, what its Load found (adoptDurable).
	loads map[string]durableLoad
	// saves holds the answers the trips kept, at most one for each trip key, the last it kept, in
	// the order first kept, to be saved once the call has ended.
	saves []durableSave
}

// durableLoad is what a Load of a trip key found: answered where the store answered, and held
// where it held an answer the client could read.
type durableLoad struct {
	answered, held bool
}

type durableSave struct {
	key   string
	value []byte
}

func (s *durableStep) loaded(key string) bool {
	_, loaded := s.loads[key]
	return loaded
}

// missed reports whether the store answered key's Load and holds no answer for key it can read.
func (s *durableStep) missed(key string) bool {
	load := s.loads[key]
	return load.answered && !load.held
}

// keep leaves value, the answer a trip of key kept, to be saved once the call has ended, in place
// of any answer an earlier trip of key left.
func (s *durableStep) keep(key string, value []byte) {
	if at := slices.IndexFunc(s.saves, func(save durableSave) bool { return save.key == key }); at >= 0 {
		s.saves[at].value = value
		return
	}
	s.saves = append(s.saves, durableSave{key: key, value: value})
}

// loadDurable loads, before the read of target starts, the answer the client's DurableRead keeps
// for it (adoptDurable), within its own DurableReadTimeout, and answers ctx carrying the read's
// step for its round trips. It answers ctx as it is, and no step, where the client keeps no
// store, the round trip reads target unconditionally or ctx has ended, so the call sends nothing.
// The key it loads is the round trip's: that of the request newRESTRequest builds for target, with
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
	key := conditionalKey(options.scope, accept, request.URL.String())
	step := &durableStep{scope: options.scope, accept: accept, loads: map[string]durableLoad{}}
	step.loads[key] = c.conditional.adoptDurable(ctx, key)
	return context.WithValue(ctx, durableStepKey{}, step), step
}

// saveDurableStep saves the answers step's trips kept, once the read's call has ended: each within
// its own DurableReadTimeout, with no deadline of the call's, and logged where it fails, so the
// answer the call read stands whatever the saves do.
func (c *Client) saveDurableStep(ctx context.Context, step *durableStep) {
	if step == nil {
		return
	}
	for _, save := range step.saves {
		c.conditional.saveDurable(ctx, save.key, save.value)
	}
	step.saves = nil
}

func (r *ConditionalReads) durableStore() DurableRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.durable
}

// adoptDurable loads the answer the client's DurableRead keeps for the trip key key, under
// durableKey(key), and takes it in memory under key where memory holds none for key or the store
// holds one saved since the client last loaded or saved key, with the capacity main's encodeAnswer
// gave it, so memory charges it as main's did. It answers what the Load found. A Load that fails,
// and a value the store holds that the client cannot read, is logged; for the latter it remembers
// the revision the store holds of the key in its place (noteMissed), so that a Save of key is made
// over that revision.
func (r *ConditionalReads) adoptDurable(ctx context.Context, key string) durableLoad {
	store := r.durableStore()
	if store == nil {
		return durableLoad{}
	}
	stored := durableKey(key)
	loadCtx, cancel := context.WithTimeout(ctx, DurableReadTimeout)
	value, revision, err := store.Load(loadCtx, stored)
	cancel()
	if err != nil {
		slog.Warn("github conditional reads: the kept answer of a durable read was not loaded; the read uses the answer this process kept",
			"key", stored, "error", err)
		return durableLoad{}
	}
	keyBytes, encoded, ok := unpackDurable(value)
	if ok {
		_, ok = decodeAnswer(encoded)
	}
	if ok && keyBytes != len(key) {
		ok = false
	}
	if !ok && value != nil {
		slog.Warn("github conditional reads: the kept answer of a durable read could not be read; the read uses the answer this process kept",
			"key", stored, "bytes", len(value))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.durable != store {
		return durableLoad{}
	}
	if !ok {
		r.noteMissed(key, revision)
		return durableLoad{answered: true}
	}
	synced := r.synced[key]
	if _, inMemory := r.kept.Get(key); inMemory && revision <= synced || revision < synced {
		return durableLoad{answered: true, held: true}
	}
	encoded = append(slices.Grow([]byte(nil), len(encoded)), encoded...)
	r.kept.Replace(key, encoded, conditionalEntrySize(key, encoded))
	r.noteSynced(key, revision)
	return durableLoad{answered: true, held: true}
}

// saveDurable saves the answer value, encoded as memory keeps it under the trip key key, in the
// client's DurableRead under durableKey(key), packed by packDurable, over the revision the client
// last loaded or saved for key (synced). A Save another process's Save of key overtook keeps
// nothing and is logged; memory keeps value.
func (r *ConditionalReads) saveDurable(ctx context.Context, key string, value []byte) {
	store := r.durableStore()
	if store == nil {
		return
	}
	r.mu.Lock()
	last := r.synced[key]
	r.mu.Unlock()
	stored := durableKey(key)
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DurableReadTimeout)
	revision, err := store.Save(saveCtx, stored, packDurable(key, value), last)
	cancel()
	if errors.Is(err, ErrDurableSaveStale) {
		slog.Info("github conditional reads: the answer of a durable read was not kept outside this process: another process kept a later answer for the read, which a process started later sends the read with",
			"key", stored, "error", err)
		return
	}
	if err != nil {
		slog.Warn("github conditional reads: the answer of a durable read was not kept outside this process; a process started later sends the read unconditional",
			"key", stored, "error", err)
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

// packDurable compresses an encoded answer for a DurableRead, after the length of key, the key
// memory keeps the answer under, which the answer's charge needs (DurableCharge) and of which the
// store keeps no text: a delivery page's JSON shrinks to a small part of its size, and an answer
// as large as memory keeps, responseLimit, stays within what the store keeps.
func packDurable(key string, value []byte) []byte {
	var packed bytes.Buffer
	packed.Write(binary.AppendUvarint([]byte{durableFlate}, uint64(len(key))))
	writer, err := flate.NewWriter(&packed, flate.BestSpeed)
	if err != nil {
		return nil
	}
	_, _ = writer.Write(value)
	_ = writer.Close()
	return packed.Bytes()
}

// unpackDurable answers the length of the memory key and the encoded answer packDurable packed into
// value, and false for a value it did not pack, one whose key length is 0 or past
// durableAnswerBytes, which no key reaches, or one that unpacks past durableAnswerBytes.
func unpackDurable(value []byte) (keyBytes int, encoded []byte, ok bool) {
	if len(value) == 0 || value[0] != durableFlate {
		return 0, nil, false
	}
	length, read := binary.Uvarint(value[1:])
	if read <= 0 || length == 0 || length > durableAnswerBytes {
		return 0, nil, false
	}
	reader := flate.NewReader(bytes.NewReader(value[1+read:]))
	defer reader.Close()
	encoded, err := io.ReadAll(io.LimitReader(reader, durableAnswerBytes+1))
	if err != nil || len(encoded) > durableAnswerBytes {
		return 0, nil, false
	}
	return int(length), encoded, true
}

// durableKey is the key the store keeps the answer memory keeps under key: "sha256:" and the hex
// SHA-256 digest of key. So the store holds no text of key's URL, which, for a redirect to another
// origin, may carry a signed token; main kept such a URL in memory alone.
func durableKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// DurableCharge answers exactly what main's conditional reads charged the answer value holds, as
// the client saves it (packDurable): conditionalEntrySize of the answer under the key memory keeps
// it under, which is the capacity main's encodeAnswer gave the encoded answer (slices.Grow of its
// length, which an encoded answer's appends fill exactly), the key's length and
// conditionalEntryBytes; false for a value packDurable did not pack. The store's key, the first
// argument, does not change it.
func DurableCharge(_ string, value []byte) (int64, bool) {
	keyBytes, encoded, ok := unpackDurable(value)
	if !ok {
		return 0, false
	}
	return int64(cap(slices.Grow([]byte(nil), len(encoded)))) + int64(keyBytes) + conditionalEntryBytes, true
}

// DurableAnswer answers the headers and the body of the answer value holds, as the client saves it
// (packDurable), and false where it holds none the client can read.
func DurableAnswer(value []byte) (http.Header, []byte, bool) {
	_, encoded, ok := unpackDurable(value)
	if !ok {
		return nil, nil, false
	}
	answer, ok := decodeAnswer(encoded)
	if !ok {
		return nil, nil, false
	}
	return answer.header, answer.body, true
}

// pause moves the call's end spent later: its deadline, which covers all of its trips, and the
// bound of its slot of the App holds (appSlot.pause). spent is the time a store step between two
// of its trips took (a durable read's Load of the key a redirect names, conditionalRoundTrip),
// which so takes none of the time GitHub has to answer the call, as main's call, which made no
// store step, gave it. It answers request, the trip's, on the moved deadline, with the trip's
// values, and keeps the moved deadline for the call's later trips (call.bounded). Each moved
// context is a deadline of its own over the values of the one it moves (context.WithoutCancel), so
// the earlier deadline no longer ends it; the caller still does (call.caller), and the call's
// close (call.cancel). A call with no deadline yet, or none at all, moves nothing.
func (call *restCall) pause(request *http.Request, spent time.Duration) *http.Request {
	if spent <= 0 || call.bounded == nil {
		return request
	}
	end, bounded := call.bounded.Deadline()
	if !bounded {
		return request
	}
	end = end.Add(spent)
	later, endLater := context.WithDeadline(context.WithoutCancel(call.bounded), end)
	trip, endTrip := context.WithDeadline(context.WithoutCancel(request.Context()), end)
	stop := context.AfterFunc(call.caller, func() {
		endTrip()
		endLater()
	})
	previous := call.cancel
	call.bounded = later
	call.cancel = func() {
		stop()
		endTrip()
		endLater()
		if previous != nil {
			previous()
		}
	}
	call.slot.pause(spent)
	return request.WithContext(trip)
}

// pause moves the slot's bound spent later, as its call's end moves (restCall.pause), so the call
// keeps its slot until its moved deadline and the record of GitHub's answer; a slot its bound or
// its call's close freed stays freed.
func (s *appSlot) pause(spent time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.freed || s.timer == nil {
		return
	}
	s.expiry = s.expiry.Add(spent)
	s.timer.Reset(time.Until(s.expiry))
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
// also answers the encoded answer it kept, held's, or held's with the 304's headers, and repaged:
// whether it updated memory with a Link header other than held's, the header the listing's reader
// pages by (DeliveryPage), which a durable read saves (conditionalRoundTrip).
func (r *ConditionalReads) replay(key string, request *http.Request, notModified *http.Response, held keptAnswer) (*http.Response, []byte, bool) {
	_, _ = io.Copy(io.Discard, notModified.Body)
	_ = notModified.Body.Close()
	etag := notModified.Header.Get("ETag")
	persist := etagMatchesHeld(held.etag, etag)
	changed, repaged := false, false
	for name, values := range notModified.Header {
		if name == "Content-Length" || held.uncompressed && (name == "Content-Encoding" || name == "Content-Range") {
			continue
		}
		if previous, exists := held.header[name]; !exists || !slices.Equal(previous, values) {
			held.header[name] = values
			changed = true
			repaged = repaged || name == "Link"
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
	}, kept, persist && repaged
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
