package redeliver

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/nats-io/nats.go/jetstream"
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

// An eviction deletes a page's keys only where its first key is still at the revision the index it
// read names (ListingValidator), so a page another listener saved again since that read keeps its
// keys. Here the index names page E1's revision; another listener then saves E2 over it; an
// eviction of the entry that names E1 must leave E2 loading, and an eviction of the entry the
// index names now, E2's, must delete it. Fails with the control that deletes an evicted page
// whatever revision it is at (controls/round4/validator-evict-any-revision.patch): the eviction
// deletes E2, saved after the index was read.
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

// A Save whose write of a page's first key answers an error whose outcome is unknown, as a write
// whose reply is lost, leaves the page whole or leaves it no answer, never a first key that names
// later keys gone: it deletes none of the later keys it wrote, reads the first key back, and goes
// on where its write landed (ListingValidator). Here a page of 600 KiB, in 3 keys, is saved through
// a bucket whose write of the page's first key answers a lost reply. Where the write landed, the
// Save must answer the revision it landed at, and another listener must load the page whole at
// that revision, with the index and the 3 keys in the bucket. Where it did not land, the Save must
// answer an error, another listener must load no answer, a miss (githubapp.KeepDurably's named
// limit: the read is answered in full), and the bucket must keep the 2 later keys the Save wrote,
// to the TTL, since the write may yet land and name them. Fails with the control that deletes the
// later keys after any error of the first key's write
// (controls/round4/validator-delete-parts-after-an-unknown-write.patch): where the write landed,
// the page's first key names later keys gone, and the page loads no answer.
func TestAPageWhoseFirstKeysWriteLostItsReplyLoadsWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		lands bool
	}{
		{name: "the write landed", lands: true},
		{name: "the write did not land", lands: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			state, raw := validatorBucket(t)
			read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?per_page=100"
			value := make([]byte, 600<<10)
			if _, err := rand.Read(value); err != nil {
				t.Fatalf("random bytes: %v", err)
			}
			lost := 0
			writer := ListingValidator(faultyHeadBucket(state, read, func(write func() (uint64, error)) (uint64, error) {
				lost++
				if row.lands {
					if _, err := write(); err != nil {
						return 0, err
					}
				}
				return 0, errLostWriteReply
			}), "")
			saved, err := writer.Save(ctx, read, value, 0)
			if lost != 1 {
				t.Fatalf("UNKNOWN: the Save's writes of the page's first key lost %d replies, want 1: the test injected no lost reply", lost)
			}
			loaded, at, loadErr := ListingValidator(func(context.Context) (bus.KeyValue, error) { return state, nil }, "").Load(ctx, read)
			if loadErr != nil {
				t.Fatalf("another listener's Load: %v", loadErr)
			}
			keys := validatorKeys(t, raw)
			if row.lands {
				if err != nil || saved == 0 || at != saved || !bytes.Equal(loaded, value) {
					t.Errorf("the Save answered revision %d (%v) and another listener loads %d bytes at revision %d, want the revision the write landed at and the %d bytes saved",
						saved, err, len(loaded), at, len(value))
				}
				if len(keys) != 1+3 {
					t.Errorf("the bucket holds the validator keys %q, want 4: the index and the page's 3", keys)
				}
				return
			}
			if err == nil || loaded != nil || at != 0 {
				t.Errorf("the Save answered revision %d (%v) and another listener loads %d bytes at revision %d, want an error and no answer", saved, err, len(loaded), at)
			}
			if len(keys) != 2 {
				t.Errorf("the bucket holds the validator keys %q, want the 2 later keys the Save wrote, left to the TTL since the write may yet land and name them", keys)
			}
		})
	}
}

// The index names each page at the revision the bucket keeps of it: a Save places its page in the
// index only once its write of the page won, at the revision the write answered, and keeps an
// entry of the page at a later revision, a later Save's, that the index it reads names already
// (ListingValidator). Here the first listener saves E1, and between its read of the index and its
// write, the second listener saves E2 over E1, index and all; the first listener's index write then
// loses, and it places E1 in the index it reads again. The index must name the page at E2's
// revision, which the bucket keeps, and the page must load E2. Fails with the control that places
// a Save's page over a later Save's entry (controls/round4/validator-index-over-a-later-save.patch):
// the index names E1's revision, gone, so an eviction of the page would leave E2's keys, which no
// entry then names.
func TestAnIndexWriteOvertakenByALaterSaveOfItsPageNamesTheLaterSave(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	first := ListingValidator(open, "").(*listingValidator)
	second := ListingValidator(open, "")
	read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?per_page=100"
	head := first.pageKeys(readID(read))(0, 0)
	raced := false
	saved, err := first.save(ctx, read, []byte("E1"), 0, nil, func() {
		raced = true
		entry, err := raw.Get(head)
		if err != nil {
			t.Errorf("read E1's first key: %v", err)
			return
		}
		if _, err := second.Save(ctx, read, []byte("E2"), entry.Revision()); err != nil {
			t.Errorf("the second listener's Save of E2 over E1: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("the first listener's Save of E1: %v", err)
	}
	if !raced {
		t.Fatalf("UNKNOWN: the second listener's Save did not run between the first's read of the index and its write")
	}
	live, err := raw.Get(head)
	if err != nil || live.Revision() <= saved {
		t.Fatalf("UNKNOWN: the page's first key is at %v (%v), want a revision past E1's, %d: E2 was not saved after E1", live, err, saved)
	}
	if named := indexEntry(t, first, read); named.revision != live.Revision() {
		t.Errorf("the index names the page at revision %d, want %d, E2's, which the bucket keeps", named.revision, live.Revision())
	}
	if value, _, err := second.Load(ctx, read); err != nil || string(value) != "E2" {
		t.Errorf("the page loads %q (%v), want E2", value, err)
	}
}

// A Save's write of a page's first key is a compare-and-set over the revision its caller last
// loaded or saved, whatever the Save's own read of the page found: here the writer reads the page
// at E0's revision, and another listener saves E2 over E0 between that read and the writer's write
// of E1. The writer's Save must answer an error that wraps githubapp.ErrDurableSaveStale, and the
// page must load E2. Fails with the control that writes a first key with a plain Put, the Save's
// read of the page left as it is (controls/round4/validator-swap-plain-put.patch): E1 replaces E2.
func TestAPageSaveOvertakenAfterItsOwnReadKeepsTheNewerAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, _ := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?per_page=100"
	base, err := ListingValidator(open, "").Save(ctx, read, []byte("E0"), 0)
	if err != nil {
		t.Fatalf("save E0: %v", err)
	}
	other := ListingValidator(open, "")
	overtaken := false
	writer := ListingValidator(faultyHeadBucket(state, read, func(write func() (uint64, error)) (uint64, error) {
		if !overtaken {
			overtaken = true
			if _, err := other.Save(ctx, read, []byte("E2"), base); err != nil {
				t.Errorf("the other listener's Save of E2 over E0: %v", err)
			}
		}
		return write()
	}), "")
	_, err = writer.Save(ctx, read, []byte("E1"), base)
	if !overtaken {
		t.Fatalf("UNKNOWN: the writer's Save wrote no first key, so no other Save ran before it")
	}
	if !errors.Is(err, githubapp.ErrDurableSaveStale) {
		t.Errorf("the writer's Save of E1, overtaken by E2 after its read, answered %v, want an error that wraps %q", err, githubapp.ErrDurableSaveStale)
	}
	if value, _, err := other.Load(ctx, read); err != nil || string(value) != "E2" {
		t.Errorf("the page loads %q (%v), want E2", value, err)
	}
}

// errLostWriteReply is what a write answers whose reply never reached the writer, as a NATS
// request that times out: the write may or may not have landed.
var errLostWriteReply = errors.New("nats: timeout")

// faultyHeadWrites is a bucket's jetstream handle whose writes of the key head, each Create,
// Update and Put, go through fault, which makes the write or not and answers for it; every other
// call goes to the handle.
type faultyHeadWrites struct {
	jetstream.KeyValue
	head  string
	fault func(write func() (uint64, error)) (uint64, error)
}

func (f faultyHeadWrites) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	write := func() (uint64, error) { return f.KeyValue.Create(ctx, key, value, opts...) }
	if key != f.head {
		return write()
	}
	return f.fault(write)
}

func (f faultyHeadWrites) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	write := func() (uint64, error) { return f.KeyValue.Update(ctx, key, value, last) }
	if key != f.head {
		return write()
	}
	return f.fault(write)
}

func (f faultyHeadWrites) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	write := func() (uint64, error) { return f.KeyValue.Put(ctx, key, value) }
	if key != f.head {
		return write()
	}
	return f.fault(write)
}

// faultyHeadBucket opens state with the writes of the first key of read's page, as a listing
// validator of no hook names it, going through fault (faultyHeadWrites).
func faultyHeadBucket(state bus.KeyValue, read string, fault func(write func() (uint64, error)) (uint64, error)) func(context.Context) (bus.KeyValue, error) {
	head := ListingValidator(nil, "").(*listingValidator).pageKeys(readID(read))(0, 0)
	handle := bus.NewKeyValue(state.Legacy(), faultyHeadWrites{KeyValue: state.WatchHandle(), head: head, fault: fault}, state.Streams())
	return func(context.Context) (bus.KeyValue, error) { return handle, nil }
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

// A listing page's read keeps its whole request timeout however much of DurableReadTimeout its
// validator's Load takes, as main's read, which loaded nothing, kept its own: the Load runs before
// the read's call starts, and the call's round trip makes no store step (githubapp.KeepDurably).
// Here a listener reads the page in full and saves it; a listener started later, whose memory
// holds nothing and whose request timeout is 2.5 s, reads the page through a store whose Load
// waits 1.5 s of its 2 s before it loads, and GitHub answers that request 304 after 1.75 s, inside
// the 2.5 s. The later read must answer the page with no error, and GitHub must be asked twice: in
// full, then with the ETag the store kept, answered 304. Fails with the control that makes the Load
// within the call's round trip, once the call's timeout has started
// (controls/round4/durable-load-inside-the-deadline.patch): the request goes out 1.5 s into its
// 2.5 s and GitHub's 304 is due 1.75 s later, past the timeout, so the read ends in an error.
//
//nolint:paralleltest // the read has wall-clock bounds, its Load's and its request's, that other tests' load must not spend.
func TestASlowValidatorLoadLeavesTheReadItsWholeRequestTimeout(t *testing.T) {
	const loadWait, answerWait, requestTimeout = 1500 * time.Millisecond, 1750 * time.Millisecond, 2500 * time.Millisecond
	ctx := t.Context()
	state, _ := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	_, pemText := githubtest.Key(t)
	github := newChangingListing(t, `"listing-0"`)
	if _, err := listingReader(t, pemText, github.server.URL, ListingValidator(open, "")).DeliveryPage(ctx, ""); err != nil {
		t.Fatalf("the first listener's listing: %v", err)
	}
	slow := &slowLoads{DurableRead: ListingValidator(open, ""), wait: loadWait}
	later := listingReader(t, pemText, github.server.URL, slow, githubapp.WithRequestTimeout(requestTimeout))
	github.delay.Store(int64(answerWait))
	started := time.Now()
	_, err := later.DeliveryPage(ctx, "")
	took := time.Since(started)
	if err != nil {
		t.Fatalf("the later listener's listing, whose Load took %v and whose 304 came %v after its request went out, answered %v; want the page, as main's read, which loaded nothing, got within its request timeout of %v",
			loadWait, answerWait, err, requestTimeout)
	}
	want := []listingAsk{
		{sent: "", status: http.StatusOK},
		{sent: `"listing-0"`, status: http.StatusNotModified},
	}
	if got := github.asked(); !slices.Equal(got, want) {
		t.Fatalf("GitHub was asked %+v, want %+v", got, want)
	}
	if loads := slow.loads.Load(); loads != 1 || took < loadWait+answerWait {
		t.Fatalf("UNKNOWN: the later listener's store was loaded %d times and its listing took %v, want 1 Load and at least %v: the Load's wait and GitHub's did not both run, so the check shows nothing",
			loads, took, loadWait+answerWait)
	}
}

// D2 at the page ceiling, validatorPages's named limit: past validatorPages kept pages the count
// evicts the partly filled page used least recently even where main's byte LRU, which charged each
// page its answer, its key and conditionalEntryBytes, 256, would still have held it, so that page's
// next read, on the listing's App JWT, is a full GET, 1 request and 1 charged, where main's was a
// 304, 1 request and 0 charged. Here the ceiling is lowered to 4 pages through the validator's
// maxPages, which ListingValidator sets to validatorPages, so that the store fills in 4 Saves, not
// 65,536; the bytes stay validatorBytes, so each of these pages is within the share of a page,
// validatorBytes/4, that the count may evict. A listener reads an earlier sweep's last page,
// partly filled (37 attempts), then 3 full pages (100 attempts each), which fills the store to the
// ceiling, then one more full page, whose Save evicts the last page, used least recently. Main's
// charge of the 5 pages must be within 64 MiB, the least main's conditional reads kept (main's
// githubapp.conditionalReadsBound), so main's cache would still have held the last page and
// answered its next read with a 304. A listener started later, whose memory holds nothing, must
// then read the last page with 1 request that sends no If-None-Match and is answered 200, and the
// newest full page with 1 request answered 304. Fails with the control that raises the ceiling past
// the 4 pages the store is filled with
// (controls/round4/validator-page-ceiling-past-the-filled-count.patch): nothing is evicted, so the
// later listener sends the last page's ETag and is answered 304.
func TestAPartlyFilledLastPageEvictedAtThePageCeilingIsReadInFull(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const ceiling = 4
	const mainReadsFloor = 64 << 20
	state, _ := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	_, pemText := githubtest.Key(t)
	github := newPagedListing(t, servedPage{"last", 37}, servedPage{"full-1", 100}, servedPage{"full-2", 100},
		servedPage{"full-3", 100}, servedPage{"full-4", 100})
	store := ListingValidator(open, "").(*listingValidator)
	store.maxPages = ceiling
	saves := &savedAnswers{DurableRead: store}
	read := func(client *githubapp.Client, cursor string) {
		t.Helper()
		if _, err := client.DeliveryPage(ctx, github.server.URL+"/app/hook/deliveries?cursor="+cursor); err != nil {
			t.Fatalf("the listing's page %s: %v", cursor, err)
		}
	}
	first := listingReader(t, pemText, github.server.URL, saves)
	filled := []string{"last", "full-1", "full-2", "full-3"}
	for _, cursor := range filled {
		read(first, cursor)
	}
	if got := len(indexEntries(t, store)); got != ceiling {
		t.Fatalf("UNKNOWN: after %d pages the index names %d, want the ceiling, %d", len(filled), got, ceiling)
	}
	read(first, "full-4")
	saved := saves.all()
	if len(saved) != len(filled)+1 {
		t.Fatalf("UNKNOWN: the listener kept %d answers of the %d pages it read in full", len(saved), len(filled)+1)
	}

	// The cause is the count, not the listener's byte bound: the index names the ceiling's count of
	// pages, the last page not among them, while the 5 pages charge the listener, as main charged
	// them, within maxBytes.
	entries := indexEntries(t, store)
	lastPage := readID(saved[0].key)
	evicted := !slices.ContainsFunc(entries, func(entry validatorEntry) bool { return entry.page == lastPage })
	if len(entries) != ceiling || !evicted {
		t.Errorf("after the fifth page the index names %d pages (the last page evicted: %t), want the ceiling, %d, without the last page",
			len(entries), evicted, ceiling)
	}
	var listenerCharged int64
	for _, answer := range saved {
		listenerCharged += mainCharge(t, answer.key, answer.value)
	}
	if listenerCharged > store.maxBytes {
		t.Fatalf("UNKNOWN: the 5 pages charge the listener %d bytes, past its maxBytes, %d: its byte bound, not its count, could evict the last page",
			listenerCharged, store.maxBytes)
	}

	// Main's rule: what main's byte LRU charged each page, and the pages' total.
	var mainCharged int64
	charges := make([]int64, len(saved))
	for i, answer := range saved {
		charges[i] = mainCharge(t, answer.key, answer.value)
		mainCharged += charges[i]
	}
	for i, charge := range charges[1:] {
		if charge <= charges[0] || int64(validatorPages)*charge <= validatorBytes {
			t.Fatalf("UNKNOWN: full page %d charges main %d bytes, want more than the last page's %d and more than validatorBytes/validatorPages, %d: the test's pages are not full",
				i+1, charge, charges[0], validatorBytes/validatorPages)
		}
	}
	if mainCharged > mainReadsFloor {
		t.Fatalf("main charged the %d pages %d bytes in all (the last page %d), past the %d its conditional reads kept at least: main's cache too could have evicted the last page",
			len(saved), mainCharged, charges[0], mainReadsFloor)
	}

	before := len(github.asked())
	later := listingReader(t, pemText, github.server.URL, ListingValidator(open, ""))
	read(later, "last")
	read(later, "full-4")
	asked := github.asked()[before:]
	var requests, charged int
	var validators []string
	for _, ask := range asked {
		if ask.cursor != "last" {
			continue
		}
		requests++
		if ask.status == http.StatusOK {
			charged++
		}
		if ask.sent != "" {
			validators = append(validators, ask.sent)
		}
	}
	if requests != 1 || charged != 1 || len(validators) != 0 {
		t.Errorf("after the count evicted the last page, the later listener's read of it sent %d requests, %d charged, with If-None-Match %q, want 1 request, 1 charged, with none: a full GET, where main's cache, holding the 5 pages' %d bytes within its %d, answered it 304 (1 request, 0 charged)",
			requests, charged, validators, mainCharged, mainReadsFloor)
	}
	if want := (pageAsk{cursor: "full-4", sent: `"full-4"`, status: http.StatusNotModified}); len(asked) != 2 || asked[1] != want {
		t.Errorf("UNKNOWN: the later listener's requests were %+v, want the last page's, then %+v: a page the store kept is revalidated for free", asked, want)
	}
}

// The count of pages evicts a partly filled last page before a full page used less recently, so
// it never evicts a full page main's cache would still have held (validatorPages's named limit).
// Here the ceiling is lowered to 4 pages and the bytes to 4 times validatorBytes/validatorPages,
// 16 KiB, the share of a page the count may evict at validatorPages and validatorBytes. A listener
// reads a full page (100 attempts), then partly filled last pages of 3 other listings (10 attempts
// each), which fills the store to the ceiling, then a fourth partly filled page, whose Save takes
// the fifth place of four, with the full page used least recently. Each partly filled page must
// charge main at most 16 KiB and the full page more, and the 5 pages within the 64 KiB, so the
// bytes evict none and main's cache held them all. The index must then name 4 pages, the full page
// among them and the first partly filled page not; a listener started later, whose memory holds
// nothing, must read the full page with 1 request that sends its ETag and is answered 304, and the
// first partly filled page with 1 request that sends none and is answered 200 (the named limit).
// Fails with the control that evicts by recency alone
// (controls/round5/validator-count-evicts-by-recency.patch): the count evicts the full page, whose
// next read is a full GET, 1 request charged, where main's cache answered it 304.
func TestTheCountEvictsAPartlyFilledPageBeforeAFullOneUsedLessRecently(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const ceiling = 4
	const mainReadsFloor = 64 << 20
	state, _ := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	_, pemText := githubtest.Key(t)
	github := newPagedListing(t, servedPage{"full", 100}, servedPage{"part-1", 10}, servedPage{"part-2", 10},
		servedPage{"part-3", 10}, servedPage{"part-4", 10})
	store := ListingValidator(open, "").(*listingValidator)
	store.maxPages, store.maxBytes = ceiling, ceiling*int64(validatorBytes/validatorPages)
	saves := &savedAnswers{DurableRead: store}
	read := func(client *githubapp.Client, cursor string) {
		t.Helper()
		if _, err := client.DeliveryPage(ctx, github.server.URL+"/app/hook/deliveries?cursor="+cursor); err != nil {
			t.Fatalf("the listing's page %s: %v", cursor, err)
		}
	}
	first := listingReader(t, pemText, github.server.URL, saves)
	for _, cursor := range []string{"full", "part-1", "part-2", "part-3", "part-4"} {
		read(first, cursor)
	}
	saved := saves.all()
	if len(saved) != 5 {
		t.Fatalf("UNKNOWN: the listener kept %d answers of the 5 pages it read in full", len(saved))
	}
	share := store.maxBytes / ceiling
	var total int64
	for i, answer := range saved {
		charge := mainCharge(t, answer.key, answer.value)
		total += charge
		if full := i == 0; full != (charge > share) {
			t.Fatalf("UNKNOWN: page %d (full: %t) charges main %d bytes against the share of a page, %d: the test's pages are not full and partly filled as it needs",
				i, full, charge, share)
		}
	}
	if total > store.maxBytes || total > mainReadsFloor {
		t.Fatalf("UNKNOWN: the 5 pages charge main %d bytes, past the store's %d or main's %d: the bytes, not the count, could evict",
			total, store.maxBytes, mainReadsFloor)
	}

	entries := indexEntries(t, store)
	names := func(key string) bool {
		return slices.ContainsFunc(entries, func(entry validatorEntry) bool { return entry.page == readID(key) })
	}
	if len(entries) != ceiling || !names(saved[0].key) || names(saved[1].key) {
		t.Errorf("after the fifth page the index names %d pages (the full page: %t, the first partly filled page: %t), want %d, the full page among them and the first partly filled page not",
			len(entries), names(saved[0].key), names(saved[1].key), ceiling)
	}
	before := len(github.asked())
	later := listingReader(t, pemText, github.server.URL, ListingValidator(open, ""))
	read(later, "full")
	read(later, "part-1")
	want := []pageAsk{
		{cursor: "full", sent: `"full"`, status: http.StatusNotModified},
		{cursor: "part-1", sent: "", status: http.StatusOK},
	}
	if got := github.asked()[before:]; !slices.Equal(got, want) {
		t.Errorf("the later listener's requests were %+v, want %+v: the full page, which main's cache held within %d bytes, revalidated for free, and the partly filled page the count evicted read in full",
			got, want, total)
	}
}

// A Save whose index write fails takes its page out of the bucket (withdraw) and then out of the
// index, so the index names no page whose keys are gone. Here page X is saved, E1, and the index
// names it at E1's revision; a second Save of X, E2, over that revision writes X's key, and its
// index write fails once, a write that does not land, so the Save deletes X's key at E2's revision.
// The Save must answer an error; the index must then name no page; the bucket must hold only the
// index's key; and a Load of X must find no answer. Fails with the control that withdraws the page
// and leaves the index as it is (controls/round5/validator-withdraw-leaves-the-index.patch): the
// index still names X at E1's revision, which E2's Save replaced and its withdraw deleted.
func TestAPageWithdrawnAfterItsIndexWriteFailedLeavesTheIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?per_page=100"
	var fail atomic.Bool
	var failed atomic.Int64
	index := ListingValidator(nil, "").(*listingValidator).indexKeys(0, 0)
	handle := bus.NewKeyValue(state.Legacy(), faultyHeadWrites{KeyValue: state.WatchHandle(), head: index,
		fault: func(write func() (uint64, error)) (uint64, error) {
			if fail.CompareAndSwap(true, false) {
				failed.Add(1)
				return 0, errLostWriteReply
			}
			return write()
		}}, state.Streams())
	store := ListingValidator(func(context.Context) (bus.KeyValue, error) { return handle, nil }, "").(*listingValidator)
	first, err := store.Save(ctx, read, []byte("E1"), 0)
	if err != nil {
		t.Fatalf("save E1: %v", err)
	}
	if entry := indexEntry(t, store, read); entry.revision != first {
		t.Fatalf("UNKNOWN: the index names X at revision %d, want E1's, %d", entry.revision, first)
	}
	fail.Store(true)
	if _, err := store.Save(ctx, read, []byte("E2"), first); err == nil {
		t.Fatalf("the Save of E2 whose index write failed answered no error")
	}
	if got := failed.Load(); got != 1 {
		t.Fatalf("UNKNOWN: %d index writes failed, want 1: the test injected no failure", got)
	}
	if entries := indexEntries(t, store); len(entries) != 0 {
		t.Errorf("after the withdraw the index names %+v, want no page: X's keys are gone", entries)
	}
	if keys := validatorKeys(t, raw); len(keys) != 1 || keys[0] != validatorKey {
		t.Errorf("the bucket holds the validator keys %q, want the index's alone, %q", keys, validatorKey)
	}
	if value, _, err := store.Load(ctx, read); err != nil || value != nil {
		t.Errorf("a Load of X answered %q (%v), want no answer", value, err)
	}
}

// A listing page GitHub redirects, a 307 within GitHub's origin to another URL that answers the
// page with an ETag, keeps that URL's answer for a listener started later, as main's memory kept
// it under the key of the URL that answered (main's conditionalRoundTrip keys each trip of a call
// by the trip's own URL), so that main's Dispatch, which outlived a restart of the listener alone,
// answered the page's next read 307, then 304: 1 request charged of 2. Here a listener reads the
// page, and a listener started later, whose memory holds nothing, reads it again. GitHub must be
// asked, in order: the page's URL with no If-None-Match, answered 307; the redirect's URL with
// none, 200; the page's URL with none, 307; the redirect's URL with its ETag, 304. Fails with the
// control that drops the durable step on a trip to another URL than the read's
// (controls/round5/conditional-redirect-memory-only.patch): the first listener keeps the
// redirect's answer in memory alone, so the later listener sends the redirect's URL unconditional,
// a 200 that counts: 2 charged of 2.
func TestARedirectedListingPageKeepsItsValidatorForALaterListener(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	_, pemText := githubtest.Key(t)
	github := newRedirectedListing(t, `"moved-0"`)
	if _, err := listingReader(t, pemText, github.server.URL, ListingValidator(open, "")).DeliveryPage(ctx, ""); err != nil {
		t.Fatalf("the first listener's listing: %v", err)
	}
	if _, err := listingReader(t, pemText, github.server.URL, ListingValidator(open, "")).DeliveryPage(ctx, ""); err != nil {
		t.Fatalf("the later listener's listing: %v", err)
	}
	want := []redirectAsk{
		{path: redirectedFrom, sent: "", status: http.StatusTemporaryRedirect},
		{path: redirectedTo, sent: "", status: http.StatusOK},
		{path: redirectedFrom, sent: "", status: http.StatusTemporaryRedirect},
		{path: redirectedTo, sent: `"moved-0"`, status: http.StatusNotModified},
	}
	if got := github.asked(); !slices.Equal(got, want) {
		t.Fatalf("GitHub was asked %+v, want %+v: the later listener sent the redirect's URL without the validator the first listener read",
			got, want)
	}
	if keys := validatorKeys(t, raw); len(keys) != 2 {
		t.Errorf("UNKNOWN: the bucket holds the validator keys %q, want 2, the index and the page's", keys)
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
// to a request whose If-None-Match names it, each after delay, where the test sets one. It keeps,
// in order, the If-None-Match each request sent and the status it answered.
type changingListing struct {
	server *httptest.Server
	delay  atomic.Int64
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
		if wait := time.Duration(g.delay.Load()); wait > 0 {
			select {
			case <-time.After(wait):
			case <-r.Context().Done():
				return
			}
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

// redirectedFrom is the listing's path, which redirectedListing redirects to redirectedTo.
const (
	redirectedFrom = "/app/hook/deliveries"
	redirectedTo   = "/app/hook/deliveries/moved"
)

// redirectedListing answers the App webhook's listing as GitHub would with the listing moved within
// its origin: each request for redirectedFrom a 307 to redirectedTo, with the request's query, and
// redirectedTo in full, a 200 with its ETag, or 304 to a request whose If-None-Match names that
// ETag. It keeps, in order, the path each request named, the If-None-Match it sent and the status
// it answered.
type redirectedListing struct {
	server *httptest.Server
	etag   string
	mu     sync.Mutex
	asks   []redirectAsk
}

type redirectAsk struct {
	path, sent string
	status     int
}

func newRedirectedListing(t *testing.T, etag string) *redirectedListing {
	t.Helper()
	g := &redirectedListing{etag: etag}
	g.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ask := redirectAsk{path: r.URL.Path, sent: r.Header.Get("If-None-Match")}
		switch {
		case r.Method != http.MethodGet:
			http.NotFound(w, r)
			return
		case r.URL.Path == redirectedFrom:
			ask.status = http.StatusTemporaryRedirect
			moved := *r.URL
			moved.Path = redirectedTo
			w.Header().Set("Location", moved.RequestURI())
		case r.URL.Path == redirectedTo && ask.sent == g.etag:
			ask.status = http.StatusNotModified
			w.Header().Set("ETag", g.etag)
		case r.URL.Path == redirectedTo:
			ask.status = http.StatusOK
			w.Header().Set("ETag", g.etag)
			w.Header().Set("Content-Type", "application/json")
		default:
			http.NotFound(w, r)
			return
		}
		g.mu.Lock()
		g.asks = append(g.asks, ask)
		g.mu.Unlock()
		w.WriteHeader(ask.status)
		if ask.status == http.StatusOK {
			_, _ = w.Write([]byte("[]"))
		}
	}))
	t.Cleanup(g.server.Close)
	return g
}

func (g *redirectedListing) asked() []redirectAsk {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asks)
}

// listingReader is a listener's App client whose conditional reads keep the listing's answers in
// store too, as the listener's sweep client does (cmd/listener's keepListingDurably), built with
// options as well.
func listingReader(t *testing.T, pemText, apiBase string, store githubapp.DurableRead, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	reads := githubapp.NewConditionalReads()
	reads.KeepDurably(store)
	options = append([]githubapp.Option{githubapp.WithConditionalReads(reads)}, options...)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.listing-validator", PEM: pemText}, apiBase, options...)
	if err != nil {
		t.Fatalf("App client: %v", err)
	}
	return client
}

// slowLoads is a DurableRead whose Load waits wait, or until its context ends, before it loads, as
// a store slow to answer does. It counts its Loads.
type slowLoads struct {
	githubapp.DurableRead
	wait  time.Duration
	loads atomic.Int64
}

func (s *slowLoads) Load(ctx context.Context, key string) ([]byte, uint64, error) {
	s.loads.Add(1)
	select {
	case <-time.After(s.wait):
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	}
	return s.DurableRead.Load(ctx, key)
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

// servedPage is a page pagedListing serves: its cursor and its count of attempts.
type servedPage struct {
	cursor   string
	attempts int
}

// pagedListing answers the App webhook's listing as GitHub answers a conditional read of it: each
// page under its cursor, with an ETag of its own, the cursor quoted, in full, a 200, and 304 to a
// request whose If-None-Match names that ETag. It keeps, in order, the cursor each request named,
// the If-None-Match it sent and the status it answered.
type pagedListing struct {
	server *httptest.Server
	pages  map[string][]byte
	mu     sync.Mutex
	asks   []pageAsk
}

type pageAsk struct {
	cursor, sent string
	status       int
}

func newPagedListing(t *testing.T, pages ...servedPage) *pagedListing {
	t.Helper()
	g := &pagedListing{pages: map[string][]byte{}}
	for i, page := range pages {
		g.pages[page.cursor] = attemptsJSON(t, 90_000_000_000+int64(i)*1000, page.attempts)
	}
	g.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("cursor")
		body, found := g.pages[cursor]
		if r.Method != http.MethodGet || r.URL.Path != "/app/hook/deliveries" || !found {
			http.NotFound(w, r)
			return
		}
		etag := strconv.Quote(cursor)
		ask := pageAsk{cursor: cursor, sent: r.Header.Get("If-None-Match"), status: http.StatusOK}
		if ask.sent == etag {
			ask.status = http.StatusNotModified
		}
		g.mu.Lock()
		g.asks = append(g.asks, ask)
		g.mu.Unlock()
		w.Header().Set("ETag", etag)
		if ask.status == http.StatusNotModified {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(g.server.Close)
	return g
}

func (g *pagedListing) asked() []pageAsk {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asks)
}

// attemptsJSON is a listing page of count attempts, IDs from first, with the fields GitHub lists
// for each, about 270 bytes of JSON an attempt, so a full page of 100 is over 25 KiB.
func attemptsJSON(t *testing.T, first int64, count int) []byte {
	t.Helper()
	type attempt struct {
		ID             int64   `json:"id"`
		GUID           string  `json:"guid"`
		DeliveredAt    string  `json:"delivered_at"`
		Redelivery     bool    `json:"redelivery"`
		Duration       float64 `json:"duration"`
		Status         string  `json:"status"`
		StatusCode     int     `json:"status_code"`
		Event          string  `json:"event"`
		Action         string  `json:"action"`
		InstallationID int64   `json:"installation_id"`
		RepositoryID   int64   `json:"repository_id"`
		ThrottledAt    *string `json:"throttled_at"`
	}
	at := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	attempts := make([]attempt, count)
	for i := range attempts {
		id := first + int64(i)
		attempts[i] = attempt{ID: id, GUID: fmt.Sprintf("%08x-a1e0-11ec-9d2f-%012x", id%(1<<32), id),
			DeliveredAt: at.Add(-time.Duration(i) * time.Second).Format(time.RFC3339), Duration: 0.27, Status: "OK",
			StatusCode: http.StatusOK, Event: "check_run", Action: "completed", InstallationID: 41_000_000, RepositoryID: 512_000_000}
	}
	data, err := json.Marshal(attempts)
	if err != nil {
		t.Fatalf("encode the listing page: %v", err)
	}
	return data
}

// savedAnswers is a DurableRead that keeps, in order, the key and the value of each Save that kept
// its answer.
type savedAnswers struct {
	githubapp.DurableRead
	mu    sync.Mutex
	saved []savedAnswer
}

type savedAnswer struct {
	key   string
	value []byte
}

func (s *savedAnswers) Save(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	revision, err := s.DurableRead.Save(ctx, key, value, last)
	if err == nil {
		s.mu.Lock()
		s.saved = append(s.saved, savedAnswer{key: key, value: slices.Clone(value)})
		s.mu.Unlock()
	}
	return revision, err
}

func (s *savedAnswers) all() []savedAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.saved)
}

// mainCharge is what main's conditional reads charged an answer kept under key (main's
// conditionalEntrySize): the encoded answer, the key and conditionalEntryBytes, 256, which
// validatorEntryBytes copies. value is the answer as the client saves it, packed by githubapp's
// packDurable: a format byte, 1, then the encoded answer, DEFLATE-compressed.
func mainCharge(t *testing.T, key string, value []byte) int64 {
	t.Helper()
	if len(value) == 0 || value[0] != 1 {
		t.Fatalf("UNKNOWN: the saved answer of %q is not packed as githubapp's packDurable packs it", key)
	}
	answer, err := io.ReadAll(flate.NewReader(bytes.NewReader(value[1:])))
	if err != nil {
		t.Fatalf("UNKNOWN: unpack the saved answer of %q: %v", key, err)
	}
	return int64(len(answer) + len(key) + validatorEntryBytes)
}
