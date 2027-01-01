package githubapp

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// Main's conditional reads kept each trip's answer under the key of the URL that answered it
// (conditionalRoundTrip), so main's Dispatch, which outlived a listener's restart, sent each
// redirect's target with the validator it last read for that target, whatever other target or
// direct answer the page's URL gave since, and sent a target the redirects of two pages share with
// its one validator. A listener started later must send each the same: each trip's answer is kept
// in the store under its own URL's key (KeepDurably). Each row reads with a first listener, then
// with a listener started later, whose memory holds nothing, on the same store, and GitHub must be
// asked exactly as main's Dispatch was:
//   - alternating targets: the first page moved to A, then to B, then to A again, which the later
//     listener must send A with A's ETag, answered 304;
//   - a redirect alternating with a direct answer: the first page moved to A, then answered by its
//     own URL, then moved to A again, which the later listener must send the page's URL with its
//     own ETag, answered 307, and A with A's, answered 304;
//   - originals that share a target: the first and the second page both moved to A, which the later
//     listener must send A with A's ETag for each, answered 304 twice; at 1 Load per trip and 1
//     Save per trip answered in full, the store must see 8 Loads and 1 Save.
//
// Fails with the control that keys the store by the read's scope and Accept alone, so it keeps the
// latest target's answer only (controls/round6/conditional-one-key-per-scope.patch): in the first
// two rows the store holds the other answer when the later listener reads, which sends A with no
// ETag, answered 200. The third row passes under that control, as A is the only target.
func TestEachRedirectTargetKeepsItsOwnValidatorAcrossARestart(t *testing.T) {
	t.Parallel()
	const a, b = "/moved/a", "/moved/b"
	t.Run("alternating targets", func(t *testing.T) {
		t.Parallel()
		g := newMovingListing()
		server := g.serve(t)
		store := newMemoryDurable()
		g.set(a, listedAnswer{etag: `"a"`})
		g.set(b, listedAnswer{etag: `"b"`})
		first := durableListener(t, server.URL, store)
		g.move("page:", server.URL+a)
		readPage(t, first, "", "the first listener's read moved to A")
		g.move("page:", server.URL+b)
		readPage(t, first, "", "the first listener's read moved to B")
		g.move("page:", server.URL+a)
		readPage(t, durableListener(t, server.URL, store), "", "the later listener's read moved to A")
		requireAsks(t, g, []tripAsk{
			{trip: "page:", bearer: true, status: http.StatusTemporaryRedirect},
			{trip: a, bearer: true, status: http.StatusOK},
			{trip: "page:", bearer: true, status: http.StatusTemporaryRedirect},
			{trip: b, bearer: true, status: http.StatusOK},
			{trip: "page:", bearer: true, status: http.StatusTemporaryRedirect},
			{trip: a, sent: `"a"`, bearer: true, status: http.StatusNotModified},
		})
	})
	t.Run("a redirect alternating with a direct answer", func(t *testing.T) {
		t.Parallel()
		g := newMovingListing()
		server := g.serve(t)
		store := newMemoryDurable()
		g.set(a, listedAnswer{etag: `"a"`})
		g.set("page:", listedAnswer{etag: `"u"`})
		first := durableListener(t, server.URL, store)
		g.move("page:", server.URL+a)
		readPage(t, first, "", "the first listener's read moved to A")
		g.move("page:", "")
		readPage(t, first, "", "the first listener's read answered by the page's URL")
		g.move("page:", server.URL+a)
		readPage(t, durableListener(t, server.URL, store), "", "the later listener's read moved to A")
		requireAsks(t, g, []tripAsk{
			{trip: "page:", bearer: true, status: http.StatusTemporaryRedirect},
			{trip: a, bearer: true, status: http.StatusOK},
			{trip: "page:", bearer: true, status: http.StatusOK},
			{trip: "page:", sent: `"u"`, bearer: true, status: http.StatusTemporaryRedirect},
			{trip: a, sent: `"a"`, bearer: true, status: http.StatusNotModified},
		})
	})
	t.Run("originals that share a target", func(t *testing.T) {
		t.Parallel()
		g := newMovingListing()
		server := g.serve(t)
		store := newMemoryDurable()
		g.set(a, listedAnswer{etag: `"a"`})
		g.move("page:", server.URL+a)
		g.move("page:c2", server.URL+a)
		second := server.URL + deliveriesPath + "?cursor=c2"
		first := durableListener(t, server.URL, store)
		readPage(t, first, "", "the first listener's read of the first page")
		readPage(t, first, second, "the first listener's read of the second page")
		later := durableListener(t, server.URL, store)
		readPage(t, later, "", "the later listener's read of the first page")
		readPage(t, later, second, "the later listener's read of the second page")
		requireAsks(t, g, []tripAsk{
			{trip: "page:", bearer: true, status: http.StatusTemporaryRedirect},
			{trip: a, bearer: true, status: http.StatusOK},
			{trip: "page:c2", bearer: true, status: http.StatusTemporaryRedirect},
			{trip: a, sent: `"a"`, bearer: true, status: http.StatusNotModified},
			{trip: "page:", bearer: true, status: http.StatusTemporaryRedirect},
			{trip: a, sent: `"a"`, bearer: true, status: http.StatusNotModified},
			{trip: "page:c2", bearer: true, status: http.StatusTemporaryRedirect},
			{trip: a, sent: `"a"`, bearer: true, status: http.StatusNotModified},
		})
		if loads, saves := store.counts(); loads != 8 || saves != 1 {
			t.Errorf("the store saw %d Loads and %d Saves, want 8 and 1: 1 Load per trip and 1 Save per trip answered in full", loads, saves)
		}
	})
}

// A redirect's Location may carry a signed token, and, to another origin, names a host outside
// GitHub's API; main kept such a URL in memory alone. The store must hold no text of it: each
// answer is kept under a digest of its memory key, and the value holds the key's length alone
// (durableKey, packDurable). Each row reads a page GitHub moves, with a 307, to a URL whose query
// carries a signature, within GitHub's API origin or to another, with a first listener, then with a
// listener started later on the same store. GitHub must be asked: the page, 307; the target with no
// ETag, 200; the page, 307; the target with its ETag, 304. No request to another origin carries a
// bearer. No key the store holds, no value, and no answer a value unpacks to may contain the
// Location's path or query, nor, for another origin, its host. Fails with the control that appends
// the memory key to the store's key (controls/round6/conditional-store-key-holds-the-url.patch):
// the store's key names the Location.
func TestTheStoreHoldsNoTextOfARedirectsURL(t *testing.T) {
	t.Parallel()
	const path, query = "/app/hook/deliveries/moved", "sig=ZQ9v-signed-token"
	for _, row := range []struct {
		name        string
		crossOrigin bool
	}{
		{name: "within GitHub's API origin"},
		{name: "to another origin", crossOrigin: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g := newMovingListing()
			api := g.serve(t)
			target := api
			if row.crossOrigin {
				target = g.serve(t)
			}
			g.set(path, listedAnswer{etag: `"moved"`})
			g.move("page:", target.URL+path+"?"+query)
			store := newMemoryDurable()
			readPage(t, durableListener(t, api.URL, store), "", "the first listener's read")
			readPage(t, durableListener(t, api.URL, store), "", "the later listener's read")
			requireAsks(t, g, []tripAsk{
				{trip: "page:", bearer: true, status: http.StatusTemporaryRedirect},
				{trip: path, bearer: !row.crossOrigin, status: http.StatusOK},
				{trip: "page:", bearer: true, status: http.StatusTemporaryRedirect},
				{trip: path, sent: `"moved"`, bearer: !row.crossOrigin, status: http.StatusNotModified},
			})
			texts := []string{path, query}
			if row.crossOrigin {
				texts = append(texts, strings.TrimPrefix(target.URL, "http://"))
			}
			stored := store.stored()
			if len(stored) != 1 {
				t.Fatalf("UNKNOWN: the store holds %d answers, want 1, the target's", len(stored))
			}
			for key, value := range stored {
				_, encoded, ok := unpackDurable(value)
				if !ok {
					t.Fatalf("UNKNOWN: the store's value under %q does not unpack", key)
				}
				for _, text := range texts {
					for what, held := range map[string]string{"key": key, "value": string(value), "unpacked answer": string(encoded)} {
						if strings.Contains(held, text) {
							t.Errorf("the store's %s %q holds %q, text of the redirect's Location", what, key, text)
						}
					}
				}
			}
		})
	}
}

// The Load of the answer a listener keeps for a redirect's target runs between the call's trips,
// and must take none of the time GitHub has to answer the call, as main's call, which made no
// store step, had its whole request timeout for all of its trips (restCall.pause). Here a listener
// reads a page GitHub moves with a 307 and saves the target's answer; a listener started later,
// whose memory holds nothing and whose request timeout is 2.5 s, reads it again through a store
// whose Load of a key that holds an answer waits 1.5 s of its 2 s, and GitHub answers the target
// 304 after 1.75 s: 3.25 s after the call began, within the timeout moved by the Load. The later
// read must succeed, and GitHub must be asked the page, 307, the target, 200, the page, 307, and
// the target with its ETag, 304. Fails with the control that leaves the call's end where it was
// (controls/round6/conditional-redirect-load-inside-the-deadline.patch): the call ends at 2.5 s,
// before the target's 304.
//
//nolint:paralleltest // the read has wall-clock bounds, its Load's and its request's, that other tests' load must not spend.
func TestASlowLoadAtARedirectLeavesTheCallItsWholeRequestTimeout(t *testing.T) {
	const loadWait, answerWait, requestTimeout = 1500 * time.Millisecond, 1750 * time.Millisecond, 2500 * time.Millisecond
	const target = "/moved/a"
	g := newMovingListing()
	server := g.serve(t)
	g.set(target, listedAnswer{etag: `"a"`})
	g.move("page:", server.URL+target)
	store := newMemoryDurable()
	readPage(t, durableListener(t, server.URL, store, WithRequestTimeout(requestTimeout)), "", "the first listener's read")
	store.slowLoads(loadWait)
	g.slowNotModified(answerWait)
	began := time.Now()
	_, err := durableListener(t, server.URL, store, WithRequestTimeout(requestTimeout)).DeliveryPage(t.Context(), "")
	elapsed := time.Since(began)
	if err != nil {
		t.Errorf("the later listener's read, whose Load of the target took %s and whose 304 came %s after the target's request, failed after %s: %v",
			loadWait, answerWait, elapsed.Round(time.Millisecond), err)
	}
	if elapsed < loadWait+answerWait {
		t.Errorf("UNKNOWN: the later listener's read took %s, less than the Load's %s and the 304's %s: the slow steps did not run", elapsed, loadWait, answerWait)
	}
	requireAsks(t, g, []tripAsk{
		{trip: "page:", bearer: true, status: http.StatusTemporaryRedirect},
		{trip: target, bearer: true, status: http.StatusOK},
		{trip: "page:", bearer: true, status: http.StatusTemporaryRedirect},
		{trip: target, sent: `"a"`, bearer: true, status: http.StatusNotModified},
	})
}

// A 304 carries the page's headers as GitHub now answers them, and the listing's reader pages by
// its Link (DeliveryPage). Main's memory took a 304's Link in place of the one it held, so main's
// Dispatch, which outlived a listener's restart, paged by GitHub's last Link. The store must keep
// that Link too (conditionalRoundTrip saves an answer whose Link a 304 changed). Here a first
// listener reads the first page, 200 with ETag E and a Link to a next page, then again, 304 with
// ETag E and a Link to a previous page alone; a listener started later then reads it, 304 with no
// Link. The later listener's page must name no next page; GitHub must be asked with no ETag, 200,
// then twice with E, 304; and the store must see 3 Loads and 2 Saves, as a 304 that changes no
// Link, though its Date changes, saves nothing. Fails with the control that saves on a 304 only
// where the Load found no answer (controls/round6/conditional-no-save-on-a-changed-link.patch):
// the later listener pages by the first Link, to the next page.
func TestAChangedLinkOnA304IsKeptForALaterListener(t *testing.T) {
	t.Parallel()
	g := newMovingListing()
	server := g.serve(t)
	link := func(cursor, relation string) string {
		return "<" + server.URL + deliveriesPath + "?cursor=" + cursor + "&per_page=100>; rel=\"" + relation + "\""
	}
	store := newMemoryDurable()
	first := durableListener(t, server.URL, store)
	g.set("page:", listedAnswer{etag: `"e"`, link: link("c2", "next")})
	if page := readPage(t, first, "", "the first listener's first read"); page.Next == "" {
		t.Fatalf("UNKNOWN: the first read's page names no next page: the listing's Link did not reach it")
	}
	g.set("page:", listedAnswer{etag: `"e"`, link: link("c0", "prev")})
	if page := readPage(t, first, "", "the first listener's second read"); page.Next != "" {
		t.Fatalf("UNKNOWN: after a 304 whose Link names no next page, the first listener's page names %q", page.Next)
	}
	g.set("page:", listedAnswer{etag: `"e"`})
	if page := readPage(t, durableListener(t, server.URL, store), "", "the later listener's read"); page.Next != "" {
		t.Errorf("the later listener's page names the next page %q, which GitHub's last Link for the page does not: the store kept the Link from before the 304 that changed it",
			page.Next)
	}
	requireAsks(t, g, []tripAsk{
		{trip: "page:", bearer: true, status: http.StatusOK},
		{trip: "page:", sent: `"e"`, bearer: true, status: http.StatusNotModified},
		{trip: "page:", sent: `"e"`, bearer: true, status: http.StatusNotModified},
	})
	if loads, saves := store.counts(); loads != 3 || saves != 2 {
		t.Errorf("the store saw %d Loads and %d Saves, want 3 and 2: the 200's Save and that of the 304 that changed the Link", loads, saves)
	}
}

// memoryDurable is a DurableRead in memory, shared by a test's listeners as the listener's bucket
// is: a Save keeps a value only over the revision of the key it names, else answers an error that
// wraps ErrDurableSaveStale, and a Load of a key that holds a value waits slowHeld first, or until
// its context ends, as a slow store does. It counts its Loads and Saves.
type memoryDurable struct {
	mu       sync.Mutex
	values   map[string][]byte
	revs     map[string]uint64
	revision uint64
	loads    int
	saves    int
	slowHeld time.Duration
}

func newMemoryDurable() *memoryDurable {
	return &memoryDurable{values: map[string][]byte{}, revs: map[string]uint64{}}
}

func (m *memoryDurable) Load(ctx context.Context, key string) ([]byte, uint64, error) {
	m.mu.Lock()
	m.loads++
	_, held := m.values[key]
	wait := m.slowHeld
	m.mu.Unlock()
	if held && wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.values[key]), m.revs[key], nil
}

func (m *memoryDurable) Save(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saves++
	if m.revs[key] != last {
		return 0, fmt.Errorf("%w: the key is at revision %d, not %d", ErrDurableSaveStale, m.revs[key], last)
	}
	m.revision++
	m.values[key], m.revs[key] = slices.Clone(value), m.revision
	return m.revision, nil
}

func (m *memoryDurable) slowLoads(wait time.Duration) {
	m.mu.Lock()
	m.slowHeld = wait
	m.mu.Unlock()
}

func (m *memoryDurable) counts() (loads, saves int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loads, m.saves
}

// stored answers each key the store holds with its value.
func (m *memoryDurable) stored() map[string][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.values)
}

// movingListing answers the App webhook's delivery listing as GitHub would with pages moved. It
// names each request by tripName. A request whose move is set is answered 307 to that Location; one
// whose answer is set is answered with the answer's ETag and Link, in full, 200 with a body of
// "[]", or, where its If-None-Match names the ETag, 304, after notModifiedWait; any other 404. It
// keeps, in order, each request's name, the If-None-Match it sent, whether it carried a bearer,
// and the status it answered. The servers serve starts share it.
type movingListing struct {
	mu              sync.Mutex
	moves           map[string]string
	answers         map[string]listedAnswer
	notModifiedWait time.Duration
	asks            []tripAsk
}

type listedAnswer struct {
	etag, link string
}

type tripAsk struct {
	trip, sent string
	bearer     bool
	status     int
}

func newMovingListing() *movingListing {
	return &movingListing{moves: map[string]string{}, answers: map[string]listedAnswer{}}
}

// tripName names a request: a page of the listing "page:" and its cursor, "" for the first page;
// any other request its path.
func tripName(r *http.Request) string {
	if r.URL.Path == deliveriesPath {
		return "page:" + r.URL.Query().Get("cursor")
	}
	return r.URL.Path
}

// serve starts a server that answers as g does.
func (g *movingListing) serve(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(g.answer))
	t.Cleanup(server.Close)
	return server
}

// move sets the Location the request named name is answered 307 to, or, for "", answers it as
// its answer is set.
func (g *movingListing) move(name, location string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if location == "" {
		delete(g.moves, name)
		return
	}
	g.moves[name] = location
}

func (g *movingListing) set(name string, answer listedAnswer) {
	g.mu.Lock()
	g.answers[name] = answer
	g.mu.Unlock()
}

func (g *movingListing) slowNotModified(wait time.Duration) {
	g.mu.Lock()
	g.notModifiedWait = wait
	g.mu.Unlock()
}

func (g *movingListing) asked() []tripAsk {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asks)
}

func (g *movingListing) answer(w http.ResponseWriter, r *http.Request) {
	name := tripName(r)
	ask := tripAsk{trip: name, sent: r.Header.Get("If-None-Match"), bearer: r.Header.Get("Authorization") != ""}
	g.mu.Lock()
	location, moved := g.moves[name]
	answer, answered := g.answers[name]
	wait := g.notModifiedWait
	switch {
	case r.Method != http.MethodGet:
		ask.status = http.StatusMethodNotAllowed
	case moved:
		ask.status = http.StatusTemporaryRedirect
	case answered && ask.sent == answer.etag:
		ask.status = http.StatusNotModified
	case answered:
		ask.status = http.StatusOK
	default:
		ask.status = http.StatusNotFound
	}
	g.asks = append(g.asks, ask)
	g.mu.Unlock()
	switch ask.status {
	case http.StatusTemporaryRedirect:
		w.Header().Set("Location", location)
	case http.StatusNotModified, http.StatusOK:
		w.Header().Set("ETag", answer.etag)
		if answer.link != "" {
			w.Header().Set("Link", answer.link)
		}
	}
	if ask.status == http.StatusNotModified && wait > 0 {
		select {
		case <-time.After(wait):
		case <-r.Context().Done():
			return
		}
	}
	if ask.status == http.StatusOK {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(ask.status)
	if ask.status == http.StatusOK {
		_, _ = w.Write([]byte("[]"))
	}
}

// durableListener is a listener's App client on apiBase whose conditional reads keep the
// listing's answers in store too, as the listener's sweep client does, built with options as well.
// Each is a listener started anew, whose memory holds nothing.
func durableListener(t *testing.T, apiBase string, store DurableRead, options ...Option) *Client {
	t.Helper()
	_, pemText := githubtest.Key(t)
	reads := NewConditionalReads()
	reads.KeepDurably(store)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.durable-redirect", PEM: pemText}, apiBase,
		append([]Option{WithConditionalReads(reads)}, options...)...)
	if err != nil {
		t.Fatalf("App client: %v", err)
	}
	return client
}

func readPage(t *testing.T, client *Client, link, who string) DeliveryPage {
	t.Helper()
	page, err := client.DeliveryPage(t.Context(), link)
	if err != nil {
		t.Fatalf("%s: %v", who, err)
	}
	return page
}

func requireAsks(t *testing.T, g *movingListing, want []tripAsk) {
	t.Helper()
	if got := g.asked(); !slices.Equal(got, want) {
		t.Errorf("GitHub was asked %+v, want %+v", got, want)
	}
}
