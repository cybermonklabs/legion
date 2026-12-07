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
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

// ConditionalReadsLimit bounds the answers one process keeps for its conditional reads
// (ConditionalReads): 64 MiB, the bound the same process holds its display trees and its list
// answers to (pmdoc.DisplayCacheBytes, api's listAnswerCacheBytes), a bound a server carries beside
// its pools rather than a target to fill. An answer is kept only within responseLimit, so the
// cache holds at least 63 of the largest, since each is charged a little past 1 MiB: its array's
// size class rounds its body and its header's encoding up by as much as 8 KiB, and its key and
// conditionalEntryBytes are charged beside it.
const ConditionalReadsLimit = 64 << 20

// conditionalEntryBytes is what one kept answer costs beyond its array and its key's bytes:
// bytelru's entry (which holds the key's string header, the array's slice header and the charge),
// its list element, and its slot in the cache's map with that slot's share of the map's empty
// slots, and the size class the runtime rounds the key's bytes up to. bytelru's
// TestAnEntryCostsNoMoreHeapAfterTheCacheTurnsOverForLong measured 241 to 251 bytes of heap for
// the first three on go1.27.3 linux/amd64, under a key of 40 bytes held in place where this key is
// a 16-byte string header, so the round number above them covers all four. It is the figure that
// keeps the bound honest under a flood of small answers, which are all entry and little answer.
const conditionalEntryBytes = 256

// conditionalReadsLogEvery is the least time between two of ConditionalReads' log lines.
const conditionalReadsLogEvery = time.Minute

// ConditionalReads is the answers GitHub gave the GETs of a process's App clients, each kept so
// that the next GET of the same request asks GitHub whether it has changed rather than for the
// whole answer again. GitHub charges no rate-limit point for a conditional request it answers 304
// Not Modified
// (https://docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api#use-conditional-requests-if-appropriate),
// and Dispatch reads the same things again and again, often with nothing changed since the last
// read: a head's check runs and check suites, which the CI reconcile and the verify loop read
// each time an event or the listener names the head; the branch the architecture import reads;
// and the check runs of a head the results read reads. So a client keeps each answer GitHub gave
// 200 with an ETag, sends that ETag as If-None-Match on the next GET of the same request, and
// turns GitHub's 304 into the kept 200, so no caller changes (conditionalTransport). That 200
// carries the kept header with the 304's own fields over it, as an HTTP cache freshens a stored
// answer it has validated (RFC 9111 §4.3.4), so its rate-limit counters and its date are GitHub's
// of that moment. The kept answer itself stays as GitHub's 200 left it (replay).
//
// A 304 does not carry every field of the 200 it validates. Measured against api.github.com, a
// 304 to a GET of a repository's commits carried ETag, Cache-Control, Date, Last-Modified, Vary
// and every X-RateLimit-* field, and no Link, where the 200 carried a Link naming the next page.
// So the answer a 304 comes back as carries the kept answer's Link, and since the ETag covers the
// body alone, a page whose body has not changed can since have gained a next page that Link does
// not name. A reader that pages by GitHub's Link header reads conditionally all the same, and none
// takes a kept Link's silence for the end of its list: Deliveries lists newest first, so a new
// attempt changes the body of its first page, which GitHub then answers anew, Link and all;
// ListIssueCommentsSince and NewestIssueCloseEventSince list oldest first by page number.
// ListIssueCommentsSince reads every page in turn, and the page after each full one
// (numberedPerPage) whatever its Link says. NewestIssueCloseEventSince goes from the first page to
// the furthest page a Link names by last or next, and reads the page after a full one only where
// that page's Link names nothing further; it then walks back, reading a page it skipped only when
// it needs it. None of them reads a page again without its validator. No read of
// ReadConditionalWithin is made conditional on a kept answer (Unconditional), since its callers
// keep validators of their own and read the Link of each answer as GitHub gave it, nor is a GET
// whose URL never repeats, which its caller marks so (the delivery reconcile's listing of the runs
// created since its last pass). Every other GET is conditional, the reads that page by whether a
// page came back full among them (the commit listings, which the CI reconcile and the results read
// page by).
//
// It sits in the client's transport above the request observer and the rate counter, so each of
// them sees GitHub's own answer: the request observer counts a 304 as the 304 it was, and
// githubrate's counting transport counts no 304, since GitHub charged nothing for it. Below them,
// the rate reading would count every 304 turned into a 200 as a request GitHub charged.
//
// An answer is kept by the credential's scope as well as by the request (conditionalKey): the
// App's, or one installation's. Two installations' tokens read the same URL and are answered
// apart, so one installation's answer is never sent as another's validator, nor given to another
// as its answer. A kept body never goes stale, however long it is held: GitHub validates it at
// each use, and answers anew whatever has changed in it since.
//
// It is in the process alone, not in Postgres: what it keeps saves GitHub's points and decides
// nothing, since a read that finds nothing kept is a whole read, so after a restart the first read
// of each request is a whole read again, and each process of a deployment keeps its own. A
// process has one, which every App client it builds shares (WithConditionalReads), so the
// process's answers are held to one bound. The count of 304s it turned into kept answers and the
// bytes it keeps are logged as `github conditional reads`, at most once a minute and only when
// either has changed (note).
type ConditionalReads struct {
	// kept is each answer by its key (conditionalKey), as encodeAnswer makes it.
	kept *bytelru.Cache[string, []byte]

	mu sync.Mutex
	// notModified is how many 304s it has turned into kept answers since it was made.
	notModified int64
	// logged is when the last log line was written, the zero time before the first, and
	// loggedNotModified and loggedKept are the counts it carried.
	logged                        time.Time
	loggedNotModified, loggedKept int64
}

// NewConditionalReads is a store of conditional reads keeping at most limit bytes of answers, each
// charged its whole entry (conditionalEntrySize). A process builds one, at ConditionalReadsLimit,
// and hands it to every App client it builds (WithConditionalReads).
func NewConditionalReads(limit int64) *ConditionalReads {
	return &ConditionalReads{kept: bytelru.New[string, []byte](limit)}
}

// WithConditionalReads makes the client keep its answers in reads, which every client of the
// process shares, so the process's answers are held to one bound and an answer one client kept
// validates another's read of the same request under the same scope. A nil reads keeps the
// client's default, a store of its own at ConditionalReadsLimit.
func WithConditionalReads(reads *ConditionalReads) Option {
	return func(c *Client) { c.conditional = reads }
}

// conditionalScopeKey is the context key send puts the call's scope under on every request it
// builds (send's scope: AppScope for a call the App's JWT signs, the installation's for a call
// with a token the client minted), which conditionalTransport keys the answer by. A request whose
// scope is empty is sent as it is and its answer is not kept. ReadPastHold sends with an empty
// scope, which sends it past the shared limit (send), and so none of its reads is conditional
// either: the rate reading takes GitHub's counters off each of its answers, and reads them off
// GitHub's own answer of that moment, never off one put together from a kept 200 and a 304. A
// token the client did not mint has an empty scope too (TokenScope), since nothing says whose
// answer it would be.
type conditionalScopeKey struct{}

// unconditionalKey marks a context whose GETs the conditional reads leave alone: nothing is added
// to them, and their answers are neither kept nor take away one kept. ReadConditionalWithin reads
// under it, since its callers keep validators of their own and read the Link of each answer, which
// a 304 does not carry (ConditionalReads), and so does a GET whose URL never repeats
// (Unconditional).
type unconditionalKey struct{}

// Unconditional is ctx with its GETs left unconditional (unconditionalKey). A caller reads under
// it a GET whose URL never repeats, such as a listing whose window ends at the caller's own
// moment: no later GET sends that URL, so a kept answer to it could never be sent as a validator
// and would only push out answers that do repeat. It is not for a list paged by GitHub's Link
// header, which is read conditionally, its kept Link taken as a hint (ConditionalReads); within
// the package only ReadConditionalWithin reads under it, whose callers keep their own validators.
func Unconditional(ctx context.Context) context.Context {
	return context.WithValue(ctx, unconditionalKey{}, true)
}

// conditionalTransport is the client's transport with its conditional reads (ConditionalReads):
// each GET with a scope is sent with the ETag of the answer reads keeps for it, and GitHub's 304
// comes back as that answer, the kept Link among its header, since a 304 carries none. base is the
// request observer, over the rate counter, over the transport the client sends through (New).
type conditionalTransport struct {
	reads *ConditionalReads
	base  http.RoundTripper
}

// RoundTrip sends request through base, conditional on the answer kept for it where it is a GET
// with a scope (conditionalScopeKey), outside an unconditional read (unconditionalKey), and with
// no If-None-Match of its own. A caller that sends one keeps its own ETags and reads GitHub's 304
// itself, as the commit listings do when given an etag (CommitCheckRuns and the others). Presence,
// not a value, makes the validator the caller's own, as the broker's conditional transport reads
// it.
//
// Its answer is GitHub's, but for three: a 304 to an If-None-Match this sent is the kept answer
// as the 200 it was, with the 304's own fields over its header (replay); a 200 with an ETag, whose
// body fits responseLimit, is kept, and its body is read here, so the caller reads the bytes kept
// (keep); and a 200 without an ETag, or one whose body is past responseLimit or failed to read,
// drops the answer kept before it, since that is no longer GitHub's answer. Every other answer - a
// redirect, a refusal, a failure - says nothing of the answer kept, and the next read sends it
// again. It never changes request, as a RoundTripper must not: the conditional request is a clone.
func (t conditionalTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	scope, _ := request.Context().Value(conditionalScopeKey{}).(string)
	_, ownValidator := request.Header["If-None-Match"]
	if request.Method != http.MethodGet || scope == "" || ownValidator || request.Context().Value(unconditionalKey{}) != nil {
		return t.base.RoundTrip(request)
	}
	key := conditionalKey(scope, request.Header.Get("Accept"), request.URL.String())
	sent := request
	held, conditional := t.reads.held(key)
	if conditional {
		sent = request.Clone(request.Context())
		sent.Header.Set("If-None-Match", held.etag)
	}
	response, err := t.base.RoundTrip(sent)
	if err != nil {
		return response, err
	}
	switch {
	case response.StatusCode == http.StatusNotModified && conditional:
		return t.reads.replay(request, response, held), nil
	case response.StatusCode != http.StatusOK:
		return response, nil
	}
	return t.reads.keep(key, response), nil
}

// conditionalKey is the key an answer is kept under: the credential's scope, the Accept the
// request asks GitHub for, which decides the answer's shape (Ref asks for a SHA alone where every
// other call asks for JSON), and the URL, its query included. They are joined by a NUL, which none
// of them can hold: a scope is AppScope or InstallationScope's text, net/http refuses to send a
// header value that holds one, and url.Parse refuses a URL that holds a control character.
func conditionalKey(scope, accept, url string) string {
	return scope + "\x00" + accept + "\x00" + url
}

// conditionalEntrySize is what one kept answer is charged: its whole array, which slices.Grow made
// the size class the runtime allocates (encodeAnswer), its key's bytes, and the entry itself
// (conditionalEntryBytes).
func conditionalEntrySize(key string, value []byte) int64 {
	return int64(cap(value)) + int64(len(key)) + conditionalEntryBytes
}

// held is the answer kept under key, marked the most recently used, and whether there is one. A
// value that does not decode is dropped and answers none, so the read is a whole read and its
// answer is kept in its place; encodeAnswer writes every value, so none should.
func (r *ConditionalReads) held(key string) (keptAnswer, bool) {
	value, held := r.kept.Get(key)
	if !held {
		return keptAnswer{}, false
	}
	answer, decoded := decodeAnswer(value)
	if !decoded {
		r.drop(key)
	}
	return answer, decoded
}

// replay is the caller's answer to request when GitHub answered notModified, its 304, to the
// If-None-Match of held: held as the 200 it was, on the protocol GitHub answered on, with the
// 304's own fields over held's header, a map of its own (decodeAnswer), as an HTTP cache freshens
// a stored answer it has validated (RFC 9111 §4.3.4, as the broker's conditional transport does).
// The 304's Content-Length is not taken, since it is the length of no body, nor, where the
// transport decompressed the kept body, a Content-Encoding or Content-Range, which would describe
// bytes the kept body is not. The kept answer stays as it was kept: storing the merged header
// would copy the whole body into a new array at every 304, and nothing it would change is read
// from the kept answer, since every replay takes the 304's fields of its own moment and the kept
// ETag still validates (GitHub answered this one 304). The body is the kept array's, which
// nothing writes to. The 304's body, which HTTP gives none, is read to its end and closed, so its
// connection goes back to the pool.
func (r *ConditionalReads) replay(request *http.Request, notModified *http.Response, held keptAnswer) *http.Response {
	_, _ = io.Copy(io.Discard, notModified.Body)
	_ = notModified.Body.Close()
	for name, values := range notModified.Header {
		if name == "Content-Length" || held.uncompressed && (name == "Content-Encoding" || name == "Content-Range") {
			continue
		}
		held.header[name] = values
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

// keep keeps response, a 200 to the GET key names, where GitHub gave it an ETag and its body fits
// responseLimit, the most of a body the client keeps, in place of the answer kept under key. Its
// body is read here, so the response it answers reads the bytes kept, and GitHub's body is closed.
// Where it cannot be kept, the answer kept under key is dropped, since it is no longer GitHub's
// answer, and send sees exactly what it would have seen: GitHub's body as it came where the answer
// says its length is past responseLimit, and otherwise the bytes read here and then the rest of
// GitHub's body, or the error its read met.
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

// store keeps answer under key in place of the answer kept there, and answers its body as the kept
// array holds it, which nothing writes to.
func (r *ConditionalReads) store(key string, answer keptAnswer) []byte {
	value := encodeAnswer(answer)
	r.kept.Replace(key, value, conditionalEntrySize(key, value))
	return value[len(value)-len(answer.body):]
}

// drop takes away the answer kept under key, where there is one.
func (r *ConditionalReads) drop(key string) {
	r.kept.Delete(key)
	r.note(false)
}

// note counts a 304 turned into a kept answer, where notModified says one was, and logs the count
// and the bytes kept, as `github conditional reads`, when either has changed since the last line
// and a minute has passed since it, or at once where there has been no line yet. It is called
// after each 304 turned into a kept answer and each answer kept or dropped, so a change made
// within the minute after a line is logged by the first of them past that minute.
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

// failedRead answers every read with err, the error GitHub's body met.
type failedRead struct {
	err error
}

func (r failedRead) Read([]byte) (int, error) {
	return 0, r.err
}

// keptAnswer is one kept answer as decodeAnswer reads it: its ETag, its header, a map of its own
// that the caller may keep, its body, which shares the kept array and must not be written to, and
// whether the transport decompressed that body from GitHub's gzip (http.Response.Uncompressed),
// in which case the header holds no Content-Encoding, Content-Length or Content-Range of GitHub's.
type keptAnswer struct {
	etag         string
	header       http.Header
	body         []byte
	uncompressed bool
}

// encodeAnswer is the value answer is kept as, since bytelru keeps an array of bytes: a byte that
// is 1 where the body was decompressed and 0 where it was not, its ETag, then its header, a count
// of names and each name with a count of its values and each value, then its body, each string
// behind its length. Every byte GitHub put in a header comes back as it was, which an encoding
// such as JSON's, which replaces bytes that are not UTF-8, would not promise. The array is made
// once at its whole length, through slices.Grow, so its capacity is the size class the runtime
// allocates it in, which conditionalEntrySize charges.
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

// decodeAnswer reads the answer encodeAnswer made value of, and false where value is not one.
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
	return keptAnswer{etag: etag, header: header, body: rest, uncompressed: uncompressed}, true
}

// appendString appends s to b behind its length.
func appendString(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

// cutString is the string appendString put at the front of b, and what follows it.
func cutString(b []byte) (string, []byte, bool) {
	length, rest, ok := cutCount(b)
	if !ok {
		return "", nil, false
	}
	return string(rest[:length]), rest[length:], true
}

// cutCount is the count at the front of b, and what follows it. Each thing a count counts takes
// at least a byte, so a count past what follows it is no count encodeAnswer wrote.
func cutCount(b []byte) (int, []byte, bool) {
	count, read := binary.Uvarint(b)
	if read <= 0 || count > uint64(len(b)-read) {
		return 0, nil, false
	}
	return int(count), b[read:], true
}

// stringSize is the bytes appendString takes for s.
func stringSize(s string) int {
	return uvarintSize(len(s)) + len(s)
}

// uvarintSize is the bytes binary.AppendUvarint takes for n: one for each seven bits it needs.
func uvarintSize(n int) int {
	return (bits.Len64(uint64(n)|1) + 6) / 7
}
