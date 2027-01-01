package redeliver

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// D2's bounds: the listing's validators (ListingValidator) keep the pages used most recently
// within a count of pages and a charge in bytes, each page in at most validatorParts keys beside
// the index, and delete the keys of each page they evict. A page loaded since the last Save keeps
// its place before pages nobody used, an answer past validatorPartBytes is kept in parts and loads
// back whole, and a smaller answer saved over it leaves none of its later parts. Here the bounds
// are shrunk to 4 pages, then to the charge of 3 pages. Fails if a bound is passed, if a Save evicts
// a page loaded since the last Save before one nobody used, if a kept answer in parts loads back
// other bytes, or if an evicted page's keys stay.
func TestTheListingValidatorsKeepTheMostRecentPagesWithinTheirBounds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	keys := func() int {
		t.Helper()
		return len(validatorKeys(t, raw))
	}
	read := func(page int) string {
		return "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?cursor=v1_" + strconv.Itoa(page) + "&per_page=100"
	}
	store := ListingValidator(func(context.Context) (bus.KeyValue, error) { return state, nil }, "").(*listingValidator)
	// last holds the revision each page last loaded or saved with, as the client's conditional
	// reads hold it, over which the page's next Save is made.
	last := map[int]uint64{}
	save := func(page int, value []byte) {
		t.Helper()
		revision, err := store.Save(ctx, read(page), value, last[page])
		if err != nil {
			t.Fatalf("save page %d: %v", page, err)
		}
		last[page] = revision
	}
	load := func(page int) []byte {
		t.Helper()
		value, revision, err := store.Load(ctx, read(page))
		if err != nil {
			t.Fatalf("load page %d: %v", page, err)
		}
		if value != nil && revision == 0 {
			t.Fatalf("page %d loaded with revision 0", page)
		}
		last[page] = revision
		return value
	}
	small := func(page int) []byte { return []byte("page " + strconv.Itoa(page)) }

	large := make([]byte, 600<<10)
	if _, err := rand.Read(large); err != nil {
		t.Fatalf("random bytes: %v", err)
	}
	save(0, large)
	if got := load(0); !bytes.Equal(got, large) {
		t.Fatalf("page 0, kept in 3 keys, loaded back %d bytes, want the %d saved", len(got), len(large))
	}
	if got := keys(); got != 1+3 {
		t.Fatalf("the bucket holds %d validator keys after one answer in 3 keys, want 4 with the index", got)
	}
	save(0, small(0))
	if got := keys(); got != 1+1 {
		t.Errorf("the bucket holds %d validator keys after a one-key answer replaced the 3-key one, want 2: the later parts stayed", got)
	}

	store.maxPages = 4
	for page := 1; page < 4; page++ {
		save(page, small(page))
	}
	if got := load(0); string(got) != "page 0" {
		t.Fatalf("UNKNOWN: page 0 loads %q before the pages filled, want %q", got, "page 0")
	}
	save(4, small(4))
	if got := load(1); got != nil {
		t.Errorf("page 1, used least recently, still loads %q after page 4 took the fifth place of four", got)
	}
	if got := load(0); string(got) != "page 0" {
		t.Errorf("page 0, loaded since the last Save, lost its place to page 4: it loads %q", got)
	}
	if got := keys(); got != 1+4 {
		t.Errorf("the bucket holds %d validator keys with 4 pages kept, want 5: an evicted page's key stayed", got)
	}

	store.maxPages, store.maxBytes = validatorPages, 3*int64(len(read(10))+len(small(10))+validatorEntryBytes)
	for page := 10; page < 16; page++ {
		save(page, small(page))
	}
	for page := 10; page < 13; page++ {
		if got := load(page); got != nil {
			t.Errorf("page %d still loads %q past the charge of 3 pages", page, got)
		}
	}
	for page := 13; page < 16; page++ {
		if got := load(page); string(got) != string(small(page)) {
			t.Errorf("page %d, among the 3 saved last, loads %q", page, got)
		}
	}
	if got := keys(); got != 1+3 {
		t.Errorf("the bucket holds %d validator keys within the charge of 3 one-key pages, want 4", got)
	}
}

// D2 past the bucket's TTL: main's Dispatch kept a listing page's answer in memory for the life of
// its process, and answered each read of an unchanged page with a 304, which saved nothing and
// counted nothing. The bucket removes a value 72 hours after its write, so a Load that finds a kept
// answer past its refresh age saves it again under fresh keys. Here the bucket's TTL is 3 seconds
// and the refresh age 1 second, on the real clock the bucket's TTL runs on, and the page is only
// loaded, as a page GitHub answers 304 is, for three TTLs: it must load every time, each refresh a
// new revision, at most one per refresh age. Fails with the control that drops the refresh
// (controls/round3/validator-no-refresh.patch): the TTL removes the answer, and the next read of
// the page would go out unconditional, a 200 that counts.
func TestAListingPageReadUnchangedPastTheBucketsTTLKeepsItsAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const ttl, refreshAge = 3 * time.Second, time.Second
	kv := ttlBucket(t, "validator_ttl", ttl)
	store := &listingValidator{open: func(context.Context) (bus.KeyValue, error) { return kv, nil }, key: validatorKey,
		maxPages: validatorPages, maxBytes: validatorBytes, refreshAge: refreshAge, now: time.Now}
	read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?per_page=100"
	if _, err := store.Save(ctx, read, []byte("page"), 0); err != nil {
		t.Fatalf("save the page: %v", err)
	}
	start := time.Now()
	revisions, loads := map[uint64]bool{}, 0
	for time.Since(start) < 3*ttl {
		time.Sleep(700 * time.Millisecond)
		value, revision, err := store.Load(ctx, read)
		if err != nil || string(value) != "page" || revision == 0 {
			t.Fatalf("%s after the page's full answer, with only loads since, it loads %q at revision %d (%v), want the kept answer: the bucket's TTL removed it",
				time.Since(start).Round(time.Millisecond), value, revision, err)
		}
		revisions[revision] = true
		loads++
	}
	refreshes, most := len(revisions)-1, int(time.Since(start)/refreshAge)+1
	if refreshes < 2 || refreshes > most || refreshes > loads {
		t.Errorf("%d loads over %s made %d refreshes, want at least 2 and at most one per refresh age, %d",
			loads, time.Since(start).Round(time.Millisecond), refreshes, most)
	}
}

// D2 at the refresh age the listener runs, validatorRefreshAge, an hour: a page the sweep reads
// at 23 hours after its last Save, as a page GitHub keeps answering 304 is, must still load at 73
// hours, past the bucket's 72-hour TTL of that Save, so its next read goes out with its ETag as
// main's memory sent it. Here time runs 36,000 times faster: the bucket's TTL is 7.2 s for 72
// hours and the refresh age validatorRefreshAge scaled the same way, 0.1 s for an hour. The page
// is saved, then read at 2.3 s (23 hours) and at 7.3 s (73 hours) of the real clock the bucket's
// TTL runs on; the validator's own clock, from which it reads the age of an answer, reads exactly
// those times. The read at 23 hours must save the page again, at a new revision, and the read at
// 73 hours must load it. Fails with the control that sets the refresh age back to a day
// (controls/round4/validator-refresh-a-day.patch): 2.4 s scaled, so the read at 23 hours saves
// nothing, and the TTL removes the page at 72 hours.
func TestAListingPageReadAt23HoursIsKeptPastTheBucketsTTL(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const ttl = 7200 * time.Millisecond
	scale := retention / ttl
	at := func(hours time.Duration) time.Duration { return hours * time.Hour / scale }
	kv := ttlBucket(t, "validator_scaled", ttl)
	start := time.Now()
	clock := clocktest.New(start)
	store := &listingValidator{open: func(context.Context) (bus.KeyValue, error) { return kv, nil }, key: validatorKey,
		maxPages: validatorPages, maxBytes: validatorBytes, refreshAge: validatorRefreshAge / scale, now: clock.Now}
	read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?per_page=100"
	saved, err := store.Save(ctx, read, []byte("page"), 0)
	if err != nil {
		t.Fatalf("save the page: %v", err)
	}
	load := func(hours time.Duration) ([]byte, uint64) {
		t.Helper()
		time.Sleep(time.Until(start.Add(at(hours))))
		clock.Advance(start.Add(at(hours)).Sub(clock.Now()))
		value, revision, err := store.Load(ctx, read)
		if err != nil {
			t.Fatalf("the read at %d hours: %v", hours, err)
		}
		return value, revision
	}
	if value, revision := load(23); string(value) != "page" || revision == saved {
		t.Fatalf("the read at 23 hours (%s, refresh age %s) loads %q at revision %d, the Save's %d: want the page saved again at a new revision",
			at(23), validatorRefreshAge/scale, value, revision, saved)
	}
	if value, revision := load(73); string(value) != "page" || revision == 0 {
		t.Fatalf("the read at 73 hours (%s, %s after the Save, TTL %s) loads %q at revision %d, want the page, which the read at 23 hours saved again: the TTL removed it, so its next read goes out unconditional, a 200 that counts",
			at(73), time.Since(start).Round(time.Millisecond), ttl, value, revision)
	}
}

// A listener that read a listing page's answer before another listener saved a newer one must not
// put its older answer back (the stale writer). Here GitHub answers the page with ETag listing-0,
// which the first listener reads and keeps; GitHub then answers listing-1, which the first
// listener reads in full, and its Save is held between its read and its write; GitHub then answers
// listing-2, which the second listener, whose memory holds nothing, reads in full and keeps. The
// first listener's Save then goes on: it must keep nothing and answer an error that wraps
// githubapp.ErrDurableSaveStale. The second listener must then send listing-2 and be answered 304,
// as must a third listener started later, whose memory holds nothing. Fails with the control that
// writes a page's first key with a plain Put (controls/round4/validator-page-plain-put.patch): the
// first listener's listing-1 replaces listing-2 at a later revision, which both listeners then
// take and send, and GitHub answers each in full, a 200 that counts.
func TestAListingAnswerSavedFromAnOlderReadLeavesTheNewerOneKept(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, _ := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	_, pemText := githubtest.Key(t)
	github := newChangingListing(t, `"listing-0"`)
	held := &heldSaves{DurableRead: ListingValidator(open, ""), started: make(chan struct{}), release: make(chan struct{})}
	first := listingReader(t, pemText, github.server.URL, held)
	second := listingReader(t, pemText, github.server.URL, ListingValidator(open, ""))
	list := func(client *githubapp.Client, who string) {
		t.Helper()
		if _, err := client.DeliveryPage(ctx, ""); err != nil {
			t.Fatalf("%s's listing: %v", who, err)
		}
	}
	list(first, "the first listener")
	github.answer(`"listing-1"`)
	held.hold.Store(true)
	done := make(chan error, 1)
	go func() {
		_, err := first.DeliveryPage(ctx, "")
		done <- err
	}()
	testwait.Receive(t, "the first listener's Save of listing-1 to start", held.started)
	held.hold.Store(false)
	github.answer(`"listing-2"`)
	list(second, "the second listener")
	close(held.release)
	if err := testwait.Receive(t, "the first listener's listing of listing-1", done); err != nil {
		t.Fatalf("the first listener's listing of listing-1: %v", err)
	}
	list(second, "the second listener, again")
	list(listingReader(t, pemText, github.server.URL, ListingValidator(open, "")), "a third listener")
	if errs := held.saved(); len(errs) != 2 || errs[0] != nil || !errors.Is(errs[1], githubapp.ErrDurableSaveStale) {
		t.Errorf("the first listener's Saves answered %v, want none, then one that wraps %q", errs, githubapp.ErrDurableSaveStale)
	}
	want := []listingAsk{
		{sent: "", status: http.StatusOK},
		{sent: `"listing-0"`, status: http.StatusOK},
		{sent: `"listing-0"`, status: http.StatusOK},
		{sent: `"listing-2"`, status: http.StatusNotModified},
		{sent: `"listing-2"`, status: http.StatusNotModified},
	}
	if got := github.asked(); !slices.Equal(got, want) {
		t.Fatalf("GitHub was asked %+v, want %+v: after the first listener's Save of the older listing-1, a listener sent the page without listing-2's ETag, a full answer that counts against the App's rate limit", got, want)
	}
}

// A refresh (ListingValidator's Load) saves the answer it read over the revision it read, so a
// newer answer another listener saved between that read and the refresh's write stays kept. Here
// the refreshing validator's clock runs the other listener's Save of E2 once the Load has read E0
// and before it decides to refresh: the Load must answer E0 at the revision it read, not saved
// again, and the bucket must keep E2. Fails with the control whose refresh saves over the revision
// the bucket holds when it writes (controls/round4/validator-refresh-over-the-newest.patch): the
// refresh puts E0 back over E2.
func TestARefreshOvertakenByANewerSaveKeepsTheNewerAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, _ := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	var racer atomic.Pointer[func()]
	refreshing := &listingValidator{open: open, key: validatorKey, maxPages: validatorPages, maxBytes: validatorBytes, refreshAge: time.Nanosecond,
		now: func() time.Time {
			if race := racer.Swap(nil); race != nil {
				(*race)()
			}
			return time.Now()
		}}
	other := ListingValidator(open, "")
	read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?per_page=100"
	first, err := refreshing.Save(ctx, read, []byte("E0"), 0)
	if err != nil {
		t.Fatalf("save E0: %v", err)
	}
	race := func() {
		if _, err := other.Save(ctx, read, []byte("E2"), first); err != nil {
			t.Errorf("the other listener's Save of E2: %v", err)
		}
	}
	racer.Store(&race)
	value, revision, err := refreshing.Load(ctx, read)
	if err != nil || string(value) != "E0" || revision != first {
		t.Errorf("the Load whose refresh the other listener's Save overtook answers %q at revision %d (%v), want E0 at the revision it read, %d, not saved again",
			value, revision, err, first)
	}
	if racer.Load() != nil {
		t.Fatalf("UNKNOWN: the other listener's Save did not run within the Load")
	}
	if kept, _, err := other.Load(ctx, read); err != nil || string(kept) != "E2" {
		t.Fatalf("after the overtaken refresh the bucket keeps %q (%v), want the newer E2", kept, err)
	}
}

// Two listeners that save pages at once each write the index, by compare-and-set over the revision
// each read (ListingValidator): the one whose write loses reads the index again and places its page
// in that one. Here the first listener reads the index, then the second saves its page, index and
// all, before the first writes: the index must name both pages, the first's before the second's,
// and both must load. Fails with the control that writes the index with a plain Put
// (controls/round4/validator-index-plain-put.patch): the first listener's index, placed in the
// empty index it read, drops the second's page, which no Save then evicts and whose charge no Save
// counts.
func TestTwoListingValidatorsSavingAtOnceKeepBothPagesInTheIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, _ := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	first := ListingValidator(open, "").(*listingValidator)
	second := ListingValidator(open, "")
	read := func(page int) string {
		return "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?cursor=v1_" + strconv.Itoa(page) + "&per_page=100"
	}
	raced := false
	if _, err := first.save(ctx, read(1), []byte("page 1"), 0, nil, func() {
		raced = true
		if _, err := second.Save(ctx, read(2), []byte("page 2"), 0); err != nil {
			t.Errorf("the second listener's Save of page 2: %v", err)
		}
	}); err != nil {
		t.Fatalf("the first listener's Save of page 1: %v", err)
	}
	if !raced {
		t.Fatalf("UNKNOWN: the second listener's Save did not run between the first's read of the index and its write")
	}
	var named []uint64
	for _, entry := range indexEntries(t, first) {
		named = append(named, entry.page)
	}
	if want := []uint64{readID(read(1)), readID(read(2))}; !slices.Equal(named, want) {
		t.Errorf("the index names pages %x, want %x: the first listener's write dropped the page the second saved between its read and its write", named, want)
	}
	for page := 1; page <= 2; page++ {
		if value, _, err := second.Load(ctx, read(page)); err != nil || string(value) != "page "+strconv.Itoa(page) {
			t.Errorf("page %d loads %q (%v)", page, value, err)
		}
	}
}

// An eviction deletes a page's keys only where its first key still holds the generation the index
// it read names (ListingValidator), so a page another listener saved again since that read keeps
// its keys. Here the index names page E1's generation; another listener then saves E2 over it; an
// eviction of the entry that names E1 must leave E2 loading, and an eviction of the entry the
// index names now, E2's, must delete it. Fails with the control that deletes an evicted page
// whatever generation it holds (controls/round4/validator-evict-any-generation.patch): the
// eviction deletes E2, saved after the index was read.
func TestAnEvictionLeavesAPageSavedAgainSinceTheIndexWasRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, _ := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	first := ListingValidator(open, "").(*listingValidator)
	second := ListingValidator(open, "")
	read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?per_page=100"
	saved, err := first.Save(ctx, read, []byte("E1"), 0)
	if err != nil {
		t.Fatalf("save E1: %v", err)
	}
	named := indexEntry(t, first, read)
	if _, err := second.Save(ctx, read, []byte("E2"), saved); err != nil {
		t.Fatalf("save E2 over E1: %v", err)
	}
	if err := first.evict(ctx, state, named); err != nil {
		t.Fatalf("evict the entry that names E1: %v", err)
	}
	if value, _, err := second.Load(ctx, read); err != nil || string(value) != "E2" {
		t.Errorf("after an eviction of the entry read before E2 was saved the page loads %q (%v), want E2", value, err)
	}
	if err := first.evict(ctx, state, indexEntry(t, first, read)); err != nil {
		t.Fatalf("evict the entry that names E2: %v", err)
	}
	if value, revision, err := second.Load(ctx, read); err != nil || value != nil {
		t.Errorf("UNKNOWN: after an eviction of the entry the index names now the page loads %q at revision %d (%v), want none: the eviction deletes nothing, so the check above shows nothing",
			value, revision, err)
	}
}

// A listener whose memory holds a listing page's answer, where the bucket keeps none, as after
// the bucket's TTL removed it, saves the answer a 304 confirms (githubapp.KeepDurably), so a
// listener started later sends the page with its ETag as this one does. Here a listener reads the
// page in full, the bucket's validator keys are deleted, and the listener reads the page again,
// answered 304; a listener started later, whose memory holds nothing, must then send the page with
// its ETag and be answered 304. Fails with the control that saves nothing on such a 304
// (controls/round4/conditional-no-save-on-a-304-miss.patch): the later listener sends the page
// unconditional, a 200 that counts.
func TestAListingPageAnswered304WhileTheBucketKeepsNoAnswerIsKeptAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	_, pemText := githubtest.Key(t)
	github := newChangingListing(t, `"listing-0"`)
	warm := listingReader(t, pemText, github.server.URL, ListingValidator(open, ""))
	if _, err := warm.DeliveryPage(ctx, ""); err != nil {
		t.Fatalf("the listener's first listing: %v", err)
	}
	removed := validatorKeys(t, raw)
	if len(removed) == 0 {
		t.Fatalf("UNKNOWN: the bucket holds no validator key after the listing's full answer")
	}
	for _, key := range removed {
		if err := raw.Delete(key); err != nil {
			t.Fatalf("delete %s: %v", key, err)
		}
	}
	if _, err := warm.DeliveryPage(ctx, ""); err != nil {
		t.Fatalf("the listener's listing with the bucket empty: %v", err)
	}
	if _, err := listingReader(t, pemText, github.server.URL, ListingValidator(open, "")).DeliveryPage(ctx, ""); err != nil {
		t.Fatalf("the later listener's listing: %v", err)
	}
	want := []listingAsk{
		{sent: "", status: http.StatusOK},
		{sent: `"listing-0"`, status: http.StatusNotModified},
		{sent: `"listing-0"`, status: http.StatusNotModified},
	}
	if got := github.asked(); !slices.Equal(got, want) {
		t.Fatalf("GitHub was asked %+v, want %+v: the 304 to the listener whose memory held the answer kept nothing in the bucket, so the later listener sent the page unconditional, a full answer that counts",
			got, want)
	}
}

// validatorBucket opens the webhook redelivery bucket, as the listener opens it, on a NATS server
// of the test's own, and a handle on its keys.
func validatorBucket(t *testing.T) (bus.KeyValue, nats.KeyValue) {
	t.Helper()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	state, err := OpenState(t.Context(), conn, js, 1)
	if err != nil {
		t.Fatalf("open the redelivery bucket: %v", err)
	}
	raw, err := js.KeyValue(bus.WebhookRedeliveryBucket)
	if err != nil {
		t.Fatalf("open the bucket's keys: %v", err)
	}
	return state, raw
}

// ttlBucket creates bucket, whose TTL is ttl, on a NATS server of the test's own.
func ttlBucket(t *testing.T, bucket string, ttl time.Duration) bus.KeyValue {
	t.Helper()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, History: 1, TTL: ttl}); err != nil {
		t.Fatalf("create a bucket with a %s TTL: %v", ttl, err)
	}
	kv, err := bus.OpenKeyValue(t.Context(), conn, js, bucket)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	return kv
}

// validatorKeys lists the validator keys raw holds.
func validatorKeys(t *testing.T, raw nats.KeyValue) []string {
	t.Helper()
	listed, err := raw.Keys()
	if errors.Is(err, nats.ErrNoKeysFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("list the bucket's keys: %v", err)
	}
	var keys []string
	for _, key := range listed {
		if key == validatorKey || strings.HasPrefix(key, validatorKey+".") {
			keys = append(keys, key)
		}
	}
	return keys
}

// indexEntries reads the pages v's index names.
func indexEntries(t *testing.T, v *listingValidator) []validatorEntry {
	t.Helper()
	kv, err := v.bucket(t.Context())
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	index, err := v.readParts(t.Context(), kv, v.indexKeys, "", validatorIndexParts, true)
	if err != nil {
		t.Fatalf("read the index: %v", err)
	}
	return decodeIndex(index.value)
}

// indexEntry reads the entry v's index names for read's page.
func indexEntry(t *testing.T, v *listingValidator, read string) validatorEntry {
	t.Helper()
	for _, entry := range indexEntries(t, v) {
		if entry.page == readID(read) {
			return entry
		}
	}
	t.Fatalf("the index names no entry for the page")
	return validatorEntry{}
}

// changingListing answers the App webhook's listing as GitHub answers a conditional read of a
// listing whose answer changes when the test says: in full, a 200 with the current ETag, and 304
// to a request whose If-None-Match names it. It keeps, in order, the If-None-Match each request
// sent and the status it answered.
type changingListing struct {
	server *httptest.Server
	mu     sync.Mutex
	etag   string
	asks   []listingAsk
}

type listingAsk struct {
	sent   string
	status int
}

func newChangingListing(t *testing.T, etag string) *changingListing {
	t.Helper()
	g := &changingListing{etag: etag}
	g.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/app/hook/deliveries" {
			http.NotFound(w, r)
			return
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		ask := listingAsk{sent: r.Header.Get("If-None-Match"), status: http.StatusOK}
		if ask.sent == g.etag {
			ask.status = http.StatusNotModified
		}
		g.asks = append(g.asks, ask)
		w.Header().Set("ETag", g.etag)
		if ask.status == http.StatusNotModified {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(g.server.Close)
	return g
}

func (g *changingListing) answer(etag string) {
	g.mu.Lock()
	g.etag = etag
	g.mu.Unlock()
}

func (g *changingListing) asked() []listingAsk {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asks)
}

// listingReader is a listener's App client whose conditional reads keep the listing's answers in
// store too, as the listener's sweep client does (cmd/listener's keepListingDurably).
func listingReader(t *testing.T, pemText, apiBase string, store githubapp.DurableRead) *githubapp.Client {
	t.Helper()
	reads := githubapp.NewConditionalReads()
	reads.KeepDurably(store)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.listing-validator", PEM: pemText}, apiBase, githubapp.WithConditionalReads(reads))
	if err != nil {
		t.Fatalf("App client: %v", err)
	}
	return client
}

// heldSaves is a DurableRead whose Save, while hold is set, says on started that it began and
// waits for release before it saves, as a listener held between its read of a page and its write
// is, then saves with no deadline, since the hold spent the client's. It keeps what each Save
// answered.
type heldSaves struct {
	githubapp.DurableRead
	hold    atomic.Bool
	started chan struct{}
	release chan struct{}
	mu      sync.Mutex
	errs    []error
}

func (h *heldSaves) Save(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if h.hold.Load() {
		h.started <- struct{}{}
		<-h.release
		ctx = context.WithoutCancel(ctx)
	}
	revision, err := h.DurableRead.Save(ctx, key, value, last)
	h.mu.Lock()
	h.errs = append(h.errs, err)
	h.mu.Unlock()
	return revision, err
}

func (h *heldSaves) saved() []error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.errs)
}
