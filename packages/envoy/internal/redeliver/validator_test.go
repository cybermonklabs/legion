package redeliver

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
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
// index only once its write of the page won, at the revision the write answered, and only while
// the page's first key is still at that revision, which it reads after each read of the index and
// before each write of it (ListingValidator). Here the first listener saves E1, and between its
// read of the index and its write, the second listener saves E2 over E1, index and all; the first
// listener's index write then loses, and it reads the index and the page again. Its Save must
// answer an error that wraps githubapp.ErrDurableSaveStale, the index must name the page at E2's
// revision, which the bucket keeps, and the page must load E2. Fails with the control that places a
// Save's page without reading its first key again
// (controls/round4/validator-index-over-a-later-save.patch): the index names E1's revision, gone,
// so an eviction of the page would leave E2's keys, which no entry then names.
func TestAnIndexWriteOvertakenByALaterSaveOfItsPageNamesTheLaterSave(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	first := ListingValidator(open, "").(*listingValidator)
	second := ListingValidator(open, "")
	read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?per_page=100"
	head := first.pageKeys(readID(read))(0, 0)
	var e1 uint64
	_, err := first.save(ctx, read, []byte("E1"), 0, nil, func() {
		entry, err := raw.Get(head)
		if err != nil {
			t.Errorf("read E1's first key: %v", err)
			return
		}
		e1 = entry.Revision()
		if _, err := second.Save(ctx, read, []byte("E2"), e1); err != nil {
			t.Errorf("the second listener's Save of E2 over E1: %v", err)
		}
	})
	if e1 == 0 {
		t.Fatalf("UNKNOWN: the second listener's Save did not run between the first's read of the index and its write")
	}
	if !errors.Is(err, githubapp.ErrDurableSaveStale) {
		t.Errorf("the first listener's Save of E1, replaced by E2 before its index write, answered %v, want an error that wraps %q", err, githubapp.ErrDurableSaveStale)
	}
	live, err := raw.Get(head)
	if err != nil || live.Revision() <= e1 {
		t.Fatalf("UNKNOWN: the page's first key is at %v (%v), want a revision past E1's, %d: E2 was not saved after E1", live, err, e1)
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
// evicts the evictable page used least recently, here the listing's last page, partly filled,
// even where main's byte LRU, which charged each page its answer, its key and
// conditionalEntryBytes, 256, would still have held it, so that page's next read, on the listing's
// App JWT, is a full GET, 1 request and 1 charged, where main's was a 304, 1 request and 0
// charged. Here the ceiling is lowered to 4 pages through the validator's maxPages, which
// ListingValidator sets to validatorPages, so that the store fills in 4 Saves, not 65,536; the
// bytes stay validatorBytes. A listener reads an earlier sweep's last page, partly filled (37
// attempts, no next page), then 3 full pages (100 attempts each, each naming a next page), which
// fills the store to the ceiling, then one more full page, whose Save evicts the last page, used
// least recently. The index must mark the last page evictable and each full page not. Main's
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
	github := newPagedListing(t, servedPage{cursor: "last", attempts: 37}, servedPage{cursor: "full-1", attempts: 100, next: "full-2"},
		servedPage{cursor: "full-2", attempts: 100, next: "full-3"}, servedPage{cursor: "full-3", attempts: 100, next: "full-4"},
		servedPage{cursor: "full-4", attempts: 100, next: "full-5"})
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
	filledEntries := indexEntries(t, store)
	if len(filledEntries) != ceiling || len(saves.all()) != len(filled) {
		t.Fatalf("UNKNOWN: after %d pages the index names %d and the listener kept %d answers, want the ceiling, %d, of each",
			len(filled), len(filledEntries), len(saves.all()), ceiling)
	}
	lastRead := readID(saves.all()[0].key)
	for _, entry := range filledEntries {
		if last := entry.page == lastRead; entry.evictable != last {
			t.Errorf("the index marks a page (the last page: %t) evictable: %t, want the last page alone evictable, which names no next page and holds 37 of 100 attempts",
				last, entry.evictable)
		}
	}
	read(first, "full-4")
	saved := saves.all()
	if len(saved) != len(filled)+1 {
		t.Fatalf("UNKNOWN: the listener kept %d answers of the %d pages it read in full", len(saved), len(filled)+1)
	}

	// The cause is the count, not the listener's byte bound: the index names the ceiling's count of
	// pages, the last page not among them, each full page marked not evictable, while the 5 pages
	// charge the listener, as main charged them, within maxBytes.
	entries := indexEntries(t, store)
	lastPage := readID(saved[0].key)
	evicted := !slices.ContainsFunc(entries, func(entry validatorEntry) bool { return entry.page == lastPage })
	if len(entries) != ceiling || !evicted {
		t.Errorf("after the fifth page the index names %d pages (the last page evicted: %t), want the ceiling, %d, without the last page",
			len(entries), evicted, ceiling)
	}
	for _, entry := range entries {
		if entry.evictable {
			t.Errorf("the index marks a full page that names a next page evictable: %+v", entry)
		}
	}
	var listenerCharged int64
	for _, answer := range saved {
		listenerCharged += mainCharge(t, answer.value)
	}
	if listenerCharged > store.maxBytes {
		t.Fatalf("UNKNOWN: the 5 pages charge the listener %d bytes, past its maxBytes, %d: its byte bound, not its count, could evict the last page",
			listenerCharged, store.maxBytes)
	}

	// Main's rule: what main's byte LRU charged each page, and the pages' total.
	var mainCharged int64
	charges := make([]int64, len(saved))
	for i, answer := range saved {
		charges[i] = mainCharge(t, answer.value)
		mainCharged += charges[i]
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

// ceilingRun is what readAFullPageThenFourPartlyFilled saw: the answers the first listener kept,
// in the order it read them; the pages the index named before its fifth Save and after it; and the
// requests of the listener started later.
type ceilingRun struct {
	saved         []savedAnswer
	filled, after []validatorEntry
	later         []pageAsk
}

// readAFullPageThenFourPartlyFilled runs the count at a ceiling of 4 pages with maxBytes charged: a
// listener reads full, then 4 partly filled pages of other listings (10 attempts each, each naming
// a next page), which fills the store to the ceiling with the fourth, so that the fifth Save takes
// the fifth place of four with the full page used least recently; then a listener started later,
// whose memory holds nothing, reads the full page and the first partly filled page.
func readAFullPageThenFourPartlyFilled(t *testing.T, full servedPage, maxBytes int64) ceilingRun {
	t.Helper()
	ctx := t.Context()
	state, _ := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	_, pemText := githubtest.Key(t)
	github := newPagedListing(t, full, servedPage{cursor: "part-1", attempts: 10, next: "part-1-next"},
		servedPage{cursor: "part-2", attempts: 10, next: "part-2-next"}, servedPage{cursor: "part-3", attempts: 10, next: "part-3-next"},
		servedPage{cursor: "part-4", attempts: 10, next: "part-4-next"})
	store := ListingValidator(open, "").(*listingValidator)
	store.maxPages, store.maxBytes = 4, maxBytes
	saves := &savedAnswers{DurableRead: store}
	read := func(client *githubapp.Client, cursor string) {
		t.Helper()
		if _, err := client.DeliveryPage(ctx, github.server.URL+"/app/hook/deliveries?cursor="+cursor); err != nil {
			t.Fatalf("the listing's page %s: %v", cursor, err)
		}
	}
	first := listingReader(t, pemText, github.server.URL, saves)
	var run ceilingRun
	for _, cursor := range []string{full.cursor, "part-1", "part-2", "part-3", "part-4"} {
		if cursor == "part-4" {
			run.filled = indexEntries(t, store)
		}
		read(first, cursor)
	}
	run.saved, run.after = saves.all(), indexEntries(t, store)
	before := len(github.asked())
	later := listingReader(t, pemText, github.server.URL, ListingValidator(open, ""))
	read(later, full.cursor)
	read(later, "part-1")
	run.later = github.asked()[before:]
	return run
}

// requireTheFullPageKept checks a ceilingRun of full: the listener kept 5 answers, and the 5 pages
// charge main, by main's rule (mainCharge), within maxBytes and within 64 MiB, the least main's
// conditional reads kept (main's githubapp.conditionalReadsBound), so neither the bytes nor main's
// cache evict any of them; the index names 4 pages before the fifth Save, the full page marked not
// evictable and each partly filled page evictable, and 4 after it, the full page among them and
// the first partly filled page not; and the later listener's requests are exactly the full page
// with its ETag, answered 304, then the first partly filled page with none, answered 200 (the
// count's named limit, validatorPages). It answers what main charged each page.
func requireTheFullPageKept(t *testing.T, run ceilingRun, full servedPage, maxBytes int64) []int64 {
	t.Helper()
	const mainReadsFloor = 64 << 20
	if len(run.saved) != 5 {
		t.Fatalf("UNKNOWN: the listener kept %d answers of the 5 pages it read in full", len(run.saved))
	}
	charges := make([]int64, len(run.saved))
	var total int64
	for i, answer := range run.saved {
		charges[i] = mainCharge(t, answer.value)
		total += charges[i]
	}
	if total > maxBytes || total > mainReadsFloor {
		t.Fatalf("UNKNOWN: the 5 pages charge main %d bytes, past the store's %d or main's %d: the bytes, not the count, could evict",
			total, maxBytes, mainReadsFloor)
	}
	fullPage := readID(run.saved[0].key)
	if len(run.filled) != 4 {
		t.Fatalf("UNKNOWN: before the fifth Save the index names %d pages, want the ceiling, 4", len(run.filled))
	}
	for _, entry := range run.filled {
		if isFull := entry.page == fullPage; entry.evictable == isFull {
			t.Errorf("the index marks a page (the full page: %t) evictable: %t, want the full page, %d attempts with a next page, not evictable and each page of 10 attempts evictable",
				isFull, entry.evictable, full.attempts)
		}
	}
	names := func(answer savedAnswer) bool {
		return slices.ContainsFunc(run.after, func(entry validatorEntry) bool { return entry.page == readID(answer.key) })
	}
	if len(run.after) != 4 || !names(run.saved[0]) || names(run.saved[1]) {
		t.Errorf("after the fifth page the index names %d pages (the full page: %t, the first partly filled page: %t), want 4, the full page among them and the first partly filled page not",
			len(run.after), names(run.saved[0]), names(run.saved[1]))
	}
	want := []pageAsk{
		{cursor: full.cursor, sent: strconv.Quote(full.cursor), status: http.StatusNotModified},
		{cursor: "part-1", sent: "", status: http.StatusOK},
	}
	if !slices.Equal(run.later, want) {
		t.Errorf("the later listener's requests were %+v, want %+v: the full page, which main's cache held within %d bytes, revalidated for free, and the partly filled page the count evicted read in full",
			run.later, want, total)
	}
	return charges
}

// The count of pages evicts the evictable page used least recently, a partly filled page, before
// a full page used less recently, so it never evicts a full page that names a next page while an
// evictable page is kept (validatorPages's named limit). Here the ceiling is lowered to 4 pages;
// the bytes stay validatorBytes, so each page is within any share of them (validatorBytes/4). A
// listener reads a full page (100 attempts, naming a next page), then 4 partly filled pages (10
// attempts each), the fifth of whose Saves takes the fifth place of four with the full page used
// least recently (readAFullPageThenFourPartlyFilled). The index must mark the full page not
// evictable and each partly filled page evictable, then name 4 pages, the full page among them and
// the first partly filled page not; a listener started later must read the full page with 1
// request that sends its ETag and is answered 304, and the first partly filled page with 1 request
// that sends none and is answered 200 (requireTheFullPageKept). Fails with the control that evicts
// by recency alone (controls/round5/validator-count-evicts-by-recency.patch) and with the control
// that judges a page by its charge against the share of a page
// (controls/round6/validator-count-judges-by-size.patch): each evicts the full page, whose next
// read is a full GET, 1 request charged, where main's cache answered it 304.
func TestTheCountEvictsAPartlyFilledPageBeforeAFullOneUsedLessRecently(t *testing.T) {
	t.Parallel()
	full := servedPage{cursor: "full", attempts: 100, next: "full-next"}
	requireTheFullPageKept(t, readAFullPageThenFourPartlyFilled(t, full, validatorBytes), full, validatorBytes)
}

// The count judges a page by whether it is full, not by its size: a full page of 100 attempts
// that names a next page is not evictable however little it charges. Here the full page holds 100
// short attempts (attemptsJSON's short form), so main charged it less than validatorBytes/
// validatorPages, 16 KiB, the share of a page at validatorPages and validatorBytes, at or under
// which a count that judges by size takes a page for a partly filled one; the ceiling is lowered
// to 4 pages and the bytes to 4 times 16 KiB, so the share is the same 16 KiB. The full page must
// charge main less than 16 KiB; then, as in
// TestTheCountEvictsAPartlyFilledPageBeforeAFullOneUsedLessRecently, the index
// must mark it not evictable and keep it, and evict the first partly filled page, and a listener
// started later must read the full page with 1 request that sends its ETag, answered 304, and the
// first partly filled page with 1 request that sends none, answered 200 (requireTheFullPageKept).
// Fails with the control that judges a page by its charge against the share of a page
// (controls/round6/validator-count-judges-by-size.patch): the count evicts the full page, whose
// next read is a full GET, 1 request charged, where main's cache answered it 304.
func TestTheCountKeepsAFullPageThatChargesUnderTheShareOfAPage(t *testing.T) {
	t.Parallel()
	const share = validatorBytes / validatorPages
	full := servedPage{cursor: "full-short", attempts: 100, next: "full-short-next", short: true}
	charges := requireTheFullPageKept(t, readAFullPageThenFourPartlyFilled(t, full, 4*share), full, 4*share)
	if charges[0] >= share {
		t.Fatalf("UNKNOWN: the full page of 100 short attempts charges main %d bytes, want less than the share of a page, %d: the test shows nothing a size rule would get wrong",
			charges[0], share)
	}
}

// Where the count is full of full pages, none of them evictable, the Save of a page it may evict,
// the listing's last page, evicts that page, the one evictable page kept, and no full page
// (validatorPages's named limit): the last page costs at most 1 charged full GET at its next read,
// and the full pages none. Here, as in TestTheCountKeepsAFullPageThatChargesUnderTheShareOfAPage,
// the ceiling is lowered to 4 pages and the bytes to 4 times validatorBytes/validatorPages, 16 KiB,
// the share of a page, and a listener reads 4 compact full pages, f1 to f4, each of 100 short
// attempts naming a next page, then last, of 37 short attempts naming none. Each full page must
// charge main less than the share of a page, so that validatorPages such pages fit within
// validatorBytes and the count, not the bytes, binds; the 5 pages must charge main within the
// bytes; and last's answer must be evictable. The index must then name exactly f4, f3, f2 and f1,
// the last page evicted. A listener started later, with the same bounds, reads f1 to f4, then
// last: it must send f1 to f4 each with its ETag, answered 304, and last with none, answered 200,
// so its full GETs are exactly 1, last's. Fails with the control whose count never evicts the page
// saved (controls/round8/validator-count-saved-never-a-candidate.patch): the last page's Save
// evicts f1, the full page used least recently, so the index names last, f4, f3 and f2, and the
// later listener reads f1 in full too.
func TestTheCountEvictsThePageSavedWhereNoOtherPageIsEvictable(t *testing.T) {
	t.Parallel()
	const share = validatorBytes / validatorPages
	state, _ := validatorBucket(t)
	_, pemText := githubtest.Key(t)
	cursors := []string{"f1", "f2", "f3", "f4", "last"}
	var served []servedPage
	for _, cursor := range cursors[:4] {
		served = append(served, servedPage{cursor: cursor, attempts: 100, next: cursor + "-next", short: true})
	}
	github := newPagedListing(t, append(served, servedPage{cursor: "last", attempts: 37, short: true})...)
	validator := func() *listingValidator {
		v := ListingValidator(func(context.Context) (bus.KeyValue, error) { return state, nil }, "").(*listingValidator)
		v.maxPages, v.maxBytes, v.usedEvery = 4, 4*share, 0
		return v
	}
	first := validator()
	saves := &savedAnswers{DurableRead: first}
	readPages(t, github, listingReader(t, pemText, github.server.URL, saves), cursors...)
	named := savedCursors(t, saves, cursors...)
	var total int64
	for _, answer := range saves.all() {
		charge, cursor := mainCharge(t, answer.value), named[readID(answer.key)]
		total += charge
		if cursor != "last" && charge >= share {
			t.Fatalf("UNKNOWN: %s charges main %d bytes, want less than the share of a page, %d: validatorPages such pages pass validatorBytes, so the bytes, not the count, bind",
				cursor, charge, share)
		}
		if evict := evictable(answer.value); evict != (cursor == "last") {
			t.Fatalf("UNKNOWN: %s's answer reads as evictable: %t, want the last page alone evictable", cursor, evict)
		}
	}
	if total > 4*share {
		t.Fatalf("UNKNOWN: the 5 pages charge main %d bytes, past the store's %d: the bytes, not the count, could evict", total, 4*share)
	}
	if got, want := indexCursors(t, first, named), []string{"f4", "f3", "f2", "f1"}; !slices.Equal(got, want) {
		t.Errorf("after the last page's Save the index names %q, want %q: the last page, the one evictable page, evicted, and every full page kept", got, want)
	}

	later := readPages(t, github, listingReader(t, pemText, github.server.URL, validator()), cursors...)
	if want := []pageAsk{
		{cursor: "f1", sent: `"f1"`, status: http.StatusNotModified},
		{cursor: "f2", sent: `"f2"`, status: http.StatusNotModified},
		{cursor: "f3", sent: `"f3"`, status: http.StatusNotModified},
		{cursor: "f4", sent: `"f4"`, status: http.StatusNotModified},
		{cursor: "last", status: http.StatusOK},
	}; !slices.Equal(later, want) {
		t.Errorf("the later listener's requests were %+v, want %+v: each full page revalidated for free, and the last page, which the count evicted, read in full", later, want)
	}
	if got, want := fullGets(later), map[string]int{"last": 1}; !maps.Equal(got, want) {
		t.Errorf("the later listener's full GETs per page were %v, want %v: 1 for the last page the count evicted, none for a full page", got, want)
	}
}

// Where the count must evict and none of the pages it may evict is evictable, it evicts the page
// used least recently of them all, never the page saved (validatorPages's named limit).
// Here place runs with a ceiling of 2 pages and validatorBytes over an index of 2 pages, neither
// evictable, the one used more recently first, and a Save of a third, not evictable either: it
// must keep exactly the saved page then the page used more recently, and evict exactly the page
// used least recently. Fails with the control that evicts the page used most recently of those the
// count may evict (controls/round6/validator-count-fallback-most-recent.patch): it evicts the page
// used more recently.
func TestTheCountEvictsThePageUsedLeastRecentlyWhereNoneIsEvictable(t *testing.T) {
	t.Parallel()
	v := &listingValidator{maxPages: 2, maxBytes: validatorBytes}
	recent := validatorEntry{page: 2, charge: 1000, revision: 20, savedAt: 100}
	least := validatorEntry{page: 1, charge: 1000, revision: 10, savedAt: 100}
	saved := validatorEntry{page: 3, charge: 1000, revision: 30, savedAt: 100}
	kept, evicted := v.place([]validatorEntry{recent, least}, saved, nil, 0)
	if want := []validatorEntry{saved, recent}; !slices.Equal(kept, want) {
		t.Errorf("the count keeps %+v, want %+v: the saved page, then the page used more recently", kept, want)
	}
	if want := []validatorEntry{least}; !slices.Equal(evicted, want) {
		t.Errorf("the count evicts %+v, want %+v, the page used least recently", evicted, want)
	}
}

// A page the count evicts where none of the pages kept is evictable (validatorPages's named limit)
// costs at most 1 charged full GET, at its next read, once, and no other page costs one. Here the
// count is 3 pages, and 4 full pages that each name a next page, none of them evictable, are read
// through the client. The first listener reads p1, p2, p3 and p4 in full: its Save of p4 must
// leave the index naming exactly p4, p3 and p2, in that order, p1 evicted, the page used least
// recently. A listener started later, with the same count, reads p2, p3 and p4, then p1: it must
// send exactly p2, p3 and p4 with their ETags, each answered 304, then p1 with none, answered 200,
// the 1 charged full GET the eviction costs; its Save of p1 evicts p2, the page then used least
// recently. A third listener then reads p1, p3 and p4: it must send each with its ETag, answered
// 304. Over both later listeners exactly p1 is answered in full, once. Fails with the control that
// evicts the page used most recently of those the count may evict
// (controls/round6/validator-count-fallback-most-recent.patch): p3 is evicted, and the later
// listener reads it in full; and with the control whose count evicts one page more than it must
// (controls/round7/validator-count-evicts-one-more.patch): p1 and p2 are evicted, and the later
// listener reads p2 in full too.
func TestAPageTheCountEvictsWhereNoneIsEvictableIsReadInFullOnce(t *testing.T) {
	t.Parallel()
	state, _ := validatorBucket(t)
	_, pemText := githubtest.Key(t)
	github := newPagedListing(t, servedPage{cursor: "p1", attempts: 100, next: "p1-next"}, servedPage{cursor: "p2", attempts: 100, next: "p2-next"},
		servedPage{cursor: "p3", attempts: 100, next: "p3-next"}, servedPage{cursor: "p4", attempts: 100, next: "p4-next"})
	validator := func() *listingValidator {
		v := ListingValidator(func(context.Context) (bus.KeyValue, error) { return state, nil }, "").(*listingValidator)
		v.maxPages, v.usedEvery = 3, 0
		return v
	}
	first := validator()
	saves := &savedAnswers{DurableRead: first}
	readPages(t, github, listingReader(t, pemText, github.server.URL, saves), "p1", "p2", "p3", "p4")
	cursors := savedCursors(t, saves, "p1", "p2", "p3", "p4")
	for _, entry := range indexEntries(t, first) {
		if entry.evictable {
			t.Fatalf("UNKNOWN: the index marks %s evictable, so the count evicts it, not by its fallback", cursors[entry.page])
		}
	}
	if got, want := indexCursors(t, first, cursors), []string{"p4", "p3", "p2"}; !slices.Equal(got, want) {
		t.Errorf("after p4's Save the index names %q, want %q: p1, the page used least recently, evicted", got, want)
	}

	later := readPages(t, github, listingReader(t, pemText, github.server.URL, validator()), "p2", "p3", "p4", "p1")
	if want := []pageAsk{
		{cursor: "p2", sent: `"p2"`, status: http.StatusNotModified},
		{cursor: "p3", sent: `"p3"`, status: http.StatusNotModified},
		{cursor: "p4", sent: `"p4"`, status: http.StatusNotModified},
		{cursor: "p1", status: http.StatusOK},
	}; !slices.Equal(later, want) {
		t.Errorf("the later listener's requests were %+v, want %+v: p1, which the count evicted, alone read in full", later, want)
	}
	third := readPages(t, github, listingReader(t, pemText, github.server.URL, validator()), "p1", "p3", "p4")
	if want := []pageAsk{
		{cursor: "p1", sent: `"p1"`, status: http.StatusNotModified},
		{cursor: "p3", sent: `"p3"`, status: http.StatusNotModified},
		{cursor: "p4", sent: `"p4"`, status: http.StatusNotModified},
	}; !slices.Equal(third, want) {
		t.Errorf("the third listener's requests were %+v, want %+v: p1 kept after its one full GET", third, want)
	}
	if got, want := fullGets(append(later, third...)), map[string]int{"p1": 1}; !maps.Equal(got, want) {
		t.Errorf("the later listeners' full GETs per page were %v, want %v: 1 for the page the count evicted, none for the others", got, want)
	}
}

// A Save marks its page evictable (evictable) where its answer names no next page, the listing's
// last page; where its body holds fewer than validatorFullPage, 100, deliveries, a partly filled
// page; and where the value holds no answer the client packed. Here a listener reads 4 pages: a
// full page of 100 attempts that names a next page; a full page of 100 attempts that names none;
// a page of 10 attempts that names a next page; and a full page of 100 short attempts that names a
// next page; and a value the client did not pack is saved directly. The index must mark them, in
// that order, exactly not evictable, evictable, evictable, not evictable and evictable. Fails with
// the control that takes a last page as not evictable
// (controls/round6/validator-last-page-not-evictable.patch): the full page that names no next page
// is marked not evictable; with the control that takes a partly filled page as not evictable
// (controls/round6/validator-partly-filled-not-evictable.patch): the page of 10 attempts is marked
// not evictable; and with the control that takes a value it cannot read as not evictable
// (controls/round6/validator-unreadable-not-evictable.patch): the unpacked value is marked not
// evictable.
func TestAPageIsEvictableWhereItIsTheLastOrPartlyFilled(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, _ := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	_, pemText := githubtest.Key(t)
	pages := []servedPage{
		{cursor: "full", attempts: 100, next: "full-next"},
		{cursor: "full-last", attempts: 100},
		{cursor: "part", attempts: 10, next: "part-next"},
		{cursor: "short", attempts: 100, next: "short-next", short: true},
	}
	github := newPagedListing(t, pages...)
	store := ListingValidator(open, "").(*listingValidator)
	saves := &savedAnswers{DurableRead: store}
	client := listingReader(t, pemText, github.server.URL, saves)
	for _, page := range pages {
		if _, err := client.DeliveryPage(ctx, github.server.URL+"/app/hook/deliveries?cursor="+page.cursor); err != nil {
			t.Fatalf("the listing's page %s: %v", page.cursor, err)
		}
	}
	const unpacked = "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?cursor=unpacked&per_page=100"
	if _, err := store.Save(ctx, unpacked, []byte("page"), 0); err != nil {
		t.Fatalf("save the unpacked value: %v", err)
	}
	saved := saves.all()
	if len(saved) != len(pages) {
		t.Fatalf("UNKNOWN: the listener kept %d answers of the %d pages it read in full", len(saved), len(pages))
	}
	reads := []string{saved[0].key, saved[1].key, saved[2].key, saved[3].key, unpacked}
	entries := indexEntries(t, store)
	var got []bool
	for _, read := range reads {
		at := slices.IndexFunc(entries, func(entry validatorEntry) bool { return entry.page == readID(read) })
		if at < 0 {
			t.Fatalf("UNKNOWN: the index names %d pages, not the one saved under %q", len(entries), read)
		}
		got = append(got, entries[at].evictable)
	}
	if want := []bool{false, true, true, false, true}; !slices.Equal(got, want) {
		t.Errorf("the index marks the pages evictable %v, want %v: a full page with a next page, a full last page, a partly filled page, a full page of short attempts, an unpacked value",
			got, want)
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

// Astra's race on the index (ListingValidator): a Save names its page in the index only while the
// page's first key is at the revision its own write answered, and the clean-up after a failed
// index write writes the index even where the index names no entry of the page, so a Save that read
// the index before that write loses its compare-and-set and reads the page again. Here the first
// listener saves X, E1, and reads the index, which names no page, and X's first key, at E1; before
// its index write, the second listener saves E2 over E1, and its index write fails once, a write
// that does not land, so it withdraws E2, deleting X's first key, and writes the index once, naming
// no page. The first listener's index write then loses, and it reads the index and X's first key
// again. Exactly 1 index write must fail; the second listener's Save must answer an error, and the
// first's an error that wraps githubapp.ErrDurableSaveStale; the index must name no page; the
// bucket must hold the index's key alone; and a Load of X must find no answer. Fails with the
// control whose clean-up writes the index only where it drops an entry
// (controls/round6/validator-drop-writes-only-a-drop.patch): the first listener's write over the
// index it read wins; and with the control that places a Save's page without reading its first key
// again (controls/round4/validator-index-over-a-later-save.patch): its second write names X; in
// both, the index names X at E1, whose keys are gone.
func TestASaveCannotNameAPageWithdrawnBeforeItsIndexWrite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?per_page=100"
	first := ListingValidator(func(context.Context) (bus.KeyValue, error) { return state, nil }, "").(*listingValidator)
	var fail atomic.Bool
	var failed atomic.Int64
	second := ListingValidator(faultyIndexBucket(state, func(write func() (uint64, error)) (uint64, error) {
		if fail.CompareAndSwap(true, false) {
			failed.Add(1)
			return 0, errLostWriteReply
		}
		return write()
	}), "")
	head := first.pageKeys(readID(read))(0, 0)
	var e1 uint64
	var secondErr error
	_, firstErr := first.save(ctx, read, []byte("E1"), 0, nil, func() {
		entry, err := raw.Get(head)
		if err != nil {
			t.Errorf("read E1's first key: %v", err)
			return
		}
		e1 = entry.Revision()
		fail.Store(true)
		_, secondErr = second.Save(ctx, read, []byte("E2"), e1)
	})
	if e1 == 0 || failed.Load() != 1 {
		t.Fatalf("UNKNOWN: the second listener's Save ran between the first's read of the index and its write: %t; %d of its index writes failed, want 1",
			e1 != 0, failed.Load())
	}
	if secondErr == nil {
		t.Errorf("the second listener's Save of E2, whose index write failed, answered no error")
	}
	if !errors.Is(firstErr, githubapp.ErrDurableSaveStale) {
		t.Errorf("the first listener's Save of E1, whose page was replaced and withdrawn before its index write, answered %v, want an error that wraps %q",
			firstErr, githubapp.ErrDurableSaveStale)
	}
	if entries := indexEntries(t, first); len(entries) != 0 {
		t.Errorf("the index names %+v, want no page: X's keys are gone", entries)
	}
	if keys := validatorKeys(t, raw); len(keys) != 1 || keys[0] != validatorKey {
		t.Errorf("the bucket holds the validator keys %q, want the index's alone, %q", keys, validatorKey)
	}
	if value, _, err := first.Load(ctx, read); err != nil || value != nil {
		t.Errorf("a Load of X answered %q (%v), want no answer", value, err)
	}
}

// A stale entry, which the index keeps where a Save's index write fails and then the clean-up's one
// index write fails too (limit C, ListingValidator's named limits), displaces at the byte bound,
// at a Save, pages that, but the first of them, charge less in all than it does: its bound in
// bytes, a named limit. Here the byte bound is 64 KiB, and values the client did not
// pack charge their read key, their bytes and validatorEntryBytes. Pages d, c, b and a are saved at
// 8 KiB each, then X at 32 KiB, so the index names X, a, b, c and d, 64 KiB; then a Save of X at
// 8 KiB, over X's revision, whose index write fails, a write that does not land, withdraws X; then
// Y is saved at 24 KiB. Where the clean-up's write fails too, exactly 2 index writes fail, the
// index still names X after the failed Save, whose Load finds no answer, and Y's Save evicts exactly
// b, c and d, 24 KiB, past the 64 KiB with X's 32 KiB named: a, b, c and d then load, in that order,
// the answer, none, none, none. Where the clean-up's write lands, exactly 1 index write fails, the
// index no longer names X, and Y's Save evicts none: a, b, c and d all load. Fails with the control
// whose clean-up tries its index write a second time
// (controls/round6/validator-drop-tries-twice.patch): where the first clean-up write fails the
// second lands, so no stale entry stays and none is evicted; and, where the clean-up's write
// lands, with the control that withdraws the page and leaves the index as it is
// (controls/round5/validator-withdraw-leaves-the-index.patch): X's entry stays and Y evicts b, c
// and d.
func TestAStaleIndexEntryDisplacesPagesWithinItsCharge(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		faults  int64
		stale   bool
		evicted []string
	}{
		{name: "the clean-up's index write fails too", faults: 2, stale: true, evicted: []string{"b", "c", "d"}},
		{name: "the clean-up's index write lands", faults: 1, stale: false, evicted: nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			state, _ := validatorBucket(t)
			var faults, failed atomic.Int64
			store := ListingValidator(faultyIndexBucket(state, func(write func() (uint64, error)) (uint64, error) {
				if faults.Load() > 0 {
					faults.Add(-1)
					failed.Add(1)
					return 0, errLostWriteReply
				}
				return write()
			}), "").(*listingValidator)
			store.maxBytes = 64 << 10
			read := func(page string) string {
				return "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?cursor=" + page + "&per_page=100"
			}
			last := map[string]uint64{}
			save := func(page string, kib int) error {
				t.Helper()
				revision, err := store.Save(ctx, read(page), make([]byte, kib<<10-len(read(page))-validatorEntryBytes), last[page])
				if err == nil {
					last[page] = revision
				}
				return err
			}
			for _, page := range []string{"d", "c", "b", "a"} {
				if err := save(page, 8); err != nil {
					t.Fatalf("save page %s: %v", page, err)
				}
			}
			if err := save("X", 32); err != nil {
				t.Fatalf("save page X: %v", err)
			}
			faults.Store(row.faults)
			if err := save("X", 8); err == nil {
				t.Fatalf("the Save of X whose index write failed answered no error")
			}
			if got := failed.Load(); got != row.faults {
				t.Fatalf("UNKNOWN: %d index writes failed, want %d: the test injected other failures than it meant", got, row.faults)
			}
			named := slices.ContainsFunc(indexEntries(t, store), func(entry validatorEntry) bool { return entry.page == readID(read("X")) })
			if named != row.stale {
				t.Errorf("after the failed Save of X the index names X: %t, want %t", named, row.stale)
			}
			if value, _, err := store.Load(ctx, read("X")); err != nil || value != nil {
				t.Errorf("after the failed Save of X a Load of X answered %d bytes (%v), want no answer: its keys are withdrawn", len(value), err)
			}
			if err := save("Y", 24); err != nil {
				t.Fatalf("save page Y: %v", err)
			}
			var evicted []string
			for _, page := range []string{"a", "b", "c", "d"} {
				value, _, err := store.Load(ctx, read(page))
				if err != nil {
					t.Fatalf("load page %s: %v", page, err)
				}
				if value == nil {
					evicted = append(evicted, page)
				}
			}
			if !slices.Equal(evicted, row.evicted) {
				t.Errorf("Y's Save of 24 KiB evicted %q, want %q", evicted, row.evicted)
			}
		})
	}
}

// A stale entry (limit C, ListingValidator's named limits) costs, by its bound in bytes
// (ListingValidator's named limit, the stale entry's bound in bytes), at most 1 charged full GET
// per page it displaces, at that page's next read, each page at most once, and no other page costs
// one. Here pages d, c, b and a, of 30 attempts each, then X, of 100, are read in full through the
// client, past the byte bound, so the index names X, a, b, c and d; the bound is then set to what
// those 5 pages charge. A Save of X over its revision, whose index write fails, a write that does
// not land, withdraws X; then Y, of 85 attempts, which must charge more than c and d and no more
// than b, c and d, or than X, is read in full. Where the clean-up's index write fails too, exactly
// 2 index writes fail, the index still names X after the failed Save, and Y's Save must leave it
// naming exactly Y, X and a, b, c and d displaced; where it lands, exactly 1 fails, the index no
// longer names X, and Y's Save must leave it naming Y, a, b, c and d. A listener started later,
// with the same bound, then reads a, b, c and d: where X's entry stayed it must send a with its
// ETag, answered 304, then b, c and d with none, each answered 200; where it did not, each with its
// ETag, answered 304. A third listener then reads a, b, c, d and Y, each with its ETag, answered
// 304. Over both later listeners exactly b, c and d are answered in full, once each, where X's
// entry stayed, and no page where it did not. Fails with the control whose clean-up tries its index
// write a second time (controls/round6/validator-drop-tries-twice.patch): where the first clean-up
// write fails the second lands, so no stale entry stays and no page is read in full; with the
// control that withdraws the page and leaves the index as it is
// (controls/round5/validator-withdraw-leaves-the-index.patch): where the clean-up's write lands X's
// entry stays, and b, c and d are read in full; and with the control whose byte bound evicts one
// page more than it must (controls/round7/validator-byte-cut-one-more.patch): where X's entry
// stayed, Y's Save evicts a too, which the later listener reads in full.
func TestAPageAStaleEntryDisplacesIsReadInFullOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		faults int64
		stale  bool
		index  []string
		later  []pageAsk
		full   map[string]int
	}{
		{name: "the clean-up's index write fails too", faults: 2, stale: true, index: []string{"Y", "X", "a"}, later: []pageAsk{
			{cursor: "a", sent: `"a"`, status: http.StatusNotModified},
			{cursor: "b", status: http.StatusOK},
			{cursor: "c", status: http.StatusOK},
			{cursor: "d", status: http.StatusOK},
		}, full: map[string]int{"b": 1, "c": 1, "d": 1}},
		{name: "the clean-up's index write lands", faults: 1, stale: false, index: []string{"Y", "a", "b", "c", "d"}, later: []pageAsk{
			{cursor: "a", sent: `"a"`, status: http.StatusNotModified},
			{cursor: "b", sent: `"b"`, status: http.StatusNotModified},
			{cursor: "c", sent: `"c"`, status: http.StatusNotModified},
			{cursor: "d", sent: `"d"`, status: http.StatusNotModified},
		}, full: map[string]int{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			state, _ := validatorBucket(t)
			_, pemText := githubtest.Key(t)
			github := newPagedListing(t, servedPage{cursor: "a", attempts: 30, next: "a-next"}, servedPage{cursor: "b", attempts: 30, next: "b-next"},
				servedPage{cursor: "c", attempts: 30, next: "c-next"}, servedPage{cursor: "d", attempts: 30, next: "d-next"},
				servedPage{cursor: "X", attempts: 100, next: "X-next"}, servedPage{cursor: "Y", attempts: 85, next: "Y-next"})
			var faults, failed atomic.Int64
			store := ListingValidator(faultyIndexBucket(state, func(write func() (uint64, error)) (uint64, error) {
				if faults.Load() > 0 {
					faults.Add(-1)
					failed.Add(1)
					return 0, errLostWriteReply
				}
				return write()
			}), "").(*listingValidator)
			store.usedEvery = 0
			saves := &savedAnswers{DurableRead: store}
			first := listingReader(t, pemText, github.server.URL, saves)
			readPages(t, github, first, "d", "c", "b", "a", "X")
			cursors := savedCursors(t, saves, "d", "c", "b", "a", "X")
			if got, want := indexCursors(t, store, cursors), []string{"X", "a", "b", "c", "d"}; !slices.Equal(got, want) {
				t.Fatalf("UNKNOWN: after the first reads the index names %q, want %q", got, want)
			}
			charge := map[string]int64{}
			var bound int64
			for _, entry := range indexEntries(t, store) {
				charge[cursors[entry.page]] = int64(entry.charge)
				bound += int64(entry.charge)
			}
			store.maxBytes = bound
			x := saves.all()[4].key
			faults.Store(row.faults)
			if _, err := store.Save(t.Context(), x, []byte("X again"), indexEntry(t, store, x).revision); err == nil {
				t.Fatalf("the Save of X whose index write failed answered no error")
			}
			if got := failed.Load(); got != row.faults {
				t.Fatalf("UNKNOWN: %d index writes failed, want %d: the test injected other failures than it meant", got, row.faults)
			}
			stale := slices.ContainsFunc(indexEntries(t, store), func(entry validatorEntry) bool { return entry.page == readID(x) })
			if stale != row.stale {
				t.Errorf("after the failed Save of X the index names X: %t, want %t", stale, row.stale)
			}
			readPages(t, github, first, "Y")
			cursors = savedCursors(t, saves, "d", "c", "b", "a", "X", "Y")
			if y := int64(indexEntry(t, store, saves.all()[5].key).charge); y <= charge["c"]+charge["d"] || y > charge["b"]+charge["c"]+charge["d"] || y > charge["X"] {
				t.Fatalf("UNKNOWN: Y charges %d, where b, c, d and X charge %d, %d, %d and %d: want more than c and d and no more than b, c and d, or than X, or the byte bound evicts other pages than the test means",
					y, charge["b"], charge["c"], charge["d"], charge["X"])
			}
			if got := indexCursors(t, store, cursors); !slices.Equal(got, row.index) {
				t.Errorf("after Y's Save the index names %q, want %q", got, row.index)
			}

			listener := func() *githubapp.Client {
				v := ListingValidator(func(context.Context) (bus.KeyValue, error) { return state, nil }, "").(*listingValidator)
				v.maxBytes, v.usedEvery = bound, 0
				return listingReader(t, pemText, github.server.URL, v)
			}
			later := readPages(t, github, listener(), "a", "b", "c", "d")
			if !slices.Equal(later, row.later) {
				t.Errorf("the later listener's requests were %+v, want %+v", later, row.later)
			}
			third := readPages(t, github, listener(), "a", "b", "c", "d", "Y")
			if want := []pageAsk{
				{cursor: "a", sent: `"a"`, status: http.StatusNotModified},
				{cursor: "b", sent: `"b"`, status: http.StatusNotModified},
				{cursor: "c", sent: `"c"`, status: http.StatusNotModified},
				{cursor: "d", sent: `"d"`, status: http.StatusNotModified},
				{cursor: "Y", sent: `"Y"`, status: http.StatusNotModified},
			}; !slices.Equal(third, want) {
				t.Errorf("the third listener's requests were %+v, want %+v: each page kept after at most one full GET", third, want)
			}
			if got := fullGets(append(later, third...)); !maps.Equal(got, row.full) {
				t.Errorf("the later listeners' full GETs per page were %v, want %v: 1 for each page the stale entry displaced, none for the others", got, row.full)
			}
		})
	}
}

// A refresh that fails is logged, at WARN, and the Load still answers the answer it read, at the
// revision it read (ListingValidator's Load): a failed refresh counts as a failed save (limit C),
// so the TTL removes the answer 72 hours after its last Save unless a later Load saves it again.
// Here E0 is saved, then a validator whose refresh age is 1 ns loads it through a bucket whose
// write of the page's first key answers a lost reply and does not land. Exactly 1 write must be
// lost; the Load must answer E0 at E0's revision with no error; and the validator's log must hold
// exactly 1 line at WARN, naming the page's first key. Fails with the control that logs no failed
// refresh (controls/round6/validator-refresh-not-logged.patch): the log holds no line.
func TestAFailedRefreshIsLoggedAndItsAnswerLoaded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, _ := validatorBucket(t)
	read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?per_page=100"
	saved, err := ListingValidator(func(context.Context) (bus.KeyValue, error) { return state, nil }, "").Save(ctx, read, []byte("E0"), 0)
	if err != nil {
		t.Fatalf("save E0: %v", err)
	}
	lost := 0
	logged := &validatorLog{}
	refreshing := &listingValidator{open: faultyHeadBucket(state, read, func(func() (uint64, error)) (uint64, error) {
		lost++
		return 0, errLostWriteReply
	}), key: validatorKey, maxPages: validatorPages, maxBytes: validatorBytes, refreshAge: time.Nanosecond, now: time.Now, log: logged.logger()}
	value, revision, err := refreshing.Load(ctx, read)
	if lost != 1 {
		t.Fatalf("UNKNOWN: the refresh's writes of the page's first key lost %d replies, want 1: the test injected no failed refresh", lost)
	}
	if err != nil || string(value) != "E0" || revision != saved {
		t.Errorf("the Load whose refresh failed answered %q at revision %d (%v), want E0 at its revision, %d", value, revision, err, saved)
	}
	head := refreshing.pageKeys(readID(read))(0, 0)
	if warnings := logged.warnings(); len(warnings) != 1 || !strings.Contains(warnings[0], " key="+head+" ") {
		t.Errorf("the validator logged %q at WARN, want exactly 1 line naming key=%s", warnings, head)
	}
}

// A kept answer a Load cannot read whole is logged, at WARN, one line a miss, naming the page's
// first key and the reason (ListingValidator, readParts), so that githubapp.KeepDurably's named
// limit, which says such a miss is logged, holds. Here a page of 600 KiB, in 3 keys, is saved,
// then spoilt: its last key deleted; its second key replaced by other bytes of the same length;
// or its first key replaced by a byte that holds no head. A Load must then answer no answer and no
// error, and the validator's log must hold exactly 1 line at WARN, naming the page's first key
// and, in turn, "is missing", "SHA-256" and "no head". Fails with the control that logs no miss
// (controls/round6/validator-misses-not-logged.patch): the log holds no line.
func TestAnUnreadableKeptPageIsLogged(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, reason string
		spoil        func(raw nats.KeyValue, head string, later []string) error
	}{
		{name: "a later key missing", reason: "is missing", spoil: func(raw nats.KeyValue, _ string, later []string) error {
			return raw.Delete(later[len(later)-1])
		}},
		{name: "a later key replaced", reason: "SHA-256", spoil: func(raw nats.KeyValue, _ string, later []string) error {
			other := make([]byte, validatorPartBytes)
			if _, err := rand.Read(other); err != nil {
				return err
			}
			_, err := raw.Put(later[0], other)
			return err
		}},
		{name: "a first key with no head", reason: "no head", spoil: func(raw nats.KeyValue, head string, _ []string) error {
			_, err := raw.Put(head, []byte{0xff})
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			state, raw := validatorBucket(t)
			open := func(context.Context) (bus.KeyValue, error) { return state, nil }
			read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?per_page=100"
			value := make([]byte, 600<<10)
			if _, err := rand.Read(value); err != nil {
				t.Fatalf("random bytes: %v", err)
			}
			if _, err := ListingValidator(open, "").Save(ctx, read, value, 0); err != nil {
				t.Fatalf("save the page: %v", err)
			}
			logged := &validatorLog{}
			loader := &listingValidator{open: open, key: validatorKey, maxPages: validatorPages, maxBytes: validatorBytes,
				refreshAge: validatorRefreshAge, now: time.Now, log: logged.logger()}
			head := loader.pageKeys(readID(read))(0, 0)
			var later []string
			for _, key := range validatorKeys(t, raw) {
				if strings.HasPrefix(key, head+".") {
					later = append(later, key)
				}
			}
			slices.Sort(later)
			if len(later) != 2 {
				t.Fatalf("UNKNOWN: the page's later keys are %q, want 2", later)
			}
			if err := row.spoil(raw, head, later); err != nil {
				t.Fatalf("spoil the page: %v", err)
			}
			loaded, _, err := loader.Load(ctx, read)
			if err != nil || loaded != nil {
				t.Errorf("a Load of the spoilt page answered %d bytes (%v), want no answer and no error", len(loaded), err)
			}
			warnings := logged.warnings()
			if len(warnings) != 1 || !strings.Contains(warnings[0], " key="+head+" ") || !strings.Contains(warnings[0], row.reason) {
				t.Errorf("the validator logged %q at WARN, want exactly 1 line naming key=%s and %q", warnings, head, row.reason)
			}
		})
	}
}

// A kept answer's age runs from the time the NATS server stored its first key, not from the clock
// of the process that saved it (validatorRefreshAge). Here a process whose clock runs 48 hours
// ahead saves a page; a validator on the real clock, whose refresh age is 1 s, loads it at once,
// and again 1.5 s after the server stored it. The first Load, made within the refresh age of the
// server's time, must answer the page at the Save's revision; the second must answer it at a later
// revision, a refresh. Fails with the control that reads the age from a time 48 hours past the
// server's, as a saver's stamp 48 hours ahead would give it
// (controls/round6/validator-age-from-the-savers-clock.patch): the second Load refreshes nothing, so
// the page would be refreshed 48 hours late, past the bucket's TTL.
func TestARefreshAgeRunsFromTheBucketsTime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const refreshAge = time.Second
	state, raw := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	ahead := &listingValidator{open: open, key: validatorKey, maxPages: validatorPages, maxBytes: validatorBytes, refreshAge: refreshAge,
		now: func() time.Time { return time.Now().Add(48 * time.Hour) }}
	loader := &listingValidator{open: open, key: validatorKey, maxPages: validatorPages, maxBytes: validatorBytes, refreshAge: refreshAge, now: time.Now}
	read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?per_page=100"
	saved, err := ahead.Save(ctx, read, []byte("page"), 0)
	if err != nil {
		t.Fatalf("save the page: %v", err)
	}
	entry, err := raw.Get(loader.pageKeys(readID(read))(0, 0))
	if err != nil {
		t.Fatalf("read the page's first key: %v", err)
	}
	stored := entry.Created()
	value, revision, err := loader.Load(ctx, read)
	if early := time.Since(stored) < refreshAge; err != nil || string(value) != "page" || (early && revision != saved) {
		t.Errorf("the Load within the refresh age answered %q at revision %d (%v), want the page at the Save's revision, %d", value, revision, err, saved)
	}
	time.Sleep(time.Until(stored.Add(refreshAge + refreshAge/2)))
	if value, revision, err := loader.Load(ctx, read); err != nil || string(value) != "page" || revision <= saved {
		t.Errorf("the Load %s after the server stored the page answered %q at revision %d (%v), want the page at a revision past the Save's, %d: a refresh",
			time.Since(stored).Round(time.Millisecond), value, revision, err, saved)
	}
}

// A page a listener reads, answered 304, keeps the place that read gave it across a restart of
// the listener before its next Save, as main's LRU, which outlived the listener, kept it: the
// listener writes the pages it loaded since its last Save to validator.used (flushUsed), and the
// next Save of any process puts them first. Here the first listener, whose validator starts its
// write of validator.used 10 ms after a Load (quickUsedEvery), reads p1, p2 and p3, in full, then
// p1 again, answered 304. It must keep exactly 3 answers, and, once its writes end
// (awaitUsedWrites), validator.used must name p1 alone. A listener started later, whose byte bound
// is what the 3 pages charge, then reads p4, of 50 attempts, which charges no more than p2: its
// Save must leave the index naming exactly p4, p1 and p3, in that order, p2 evicted, and
// validator.used deleted. A third listener must then read p1 with 1 request that sends its ETag,
// answered 304, and p2 with 1 request that sends none, answered 200. Fails
// with the control whose Save ignores the pages validator.used names
// (controls/round6/validator-save-ignores-the-noted-pages.patch): p1 keeps the place of its first
// read, the least recent, and is evicted, so its next read is a full GET, 1 charged, where main's
// LRU answered 304; and with the control that leaves validator.used after a Save
// (controls/round6/validator-used-never-deleted.patch).
func TestAPageReadBeforeARestartKeepsItsPlaceAtTheByteBound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	_, pemText := githubtest.Key(t)
	github := newPagedListing(t, servedPage{cursor: "p1", attempts: 100, next: "p1-next"}, servedPage{cursor: "p2", attempts: 100, next: "p2-next"},
		servedPage{cursor: "p3", attempts: 100, next: "p3-next"}, servedPage{cursor: "p4", attempts: 50, next: "p4-next"})
	read := func(client *githubapp.Client, cursor string) {
		t.Helper()
		if _, err := client.DeliveryPage(ctx, github.server.URL+"/app/hook/deliveries?cursor="+cursor); err != nil {
			t.Fatalf("the listing's page %s: %v", cursor, err)
		}
	}
	first := ListingValidator(open, "").(*listingValidator)
	first.usedEvery = quickUsedEvery
	firstSaves := &savedAnswers{DurableRead: first}
	firstClient := listingReader(t, pemText, github.server.URL, firstSaves)
	for _, cursor := range []string{"p1", "p2", "p3", "p1"} {
		read(firstClient, cursor)
	}
	kept := firstSaves.all()
	if len(kept) != 3 {
		t.Fatalf("UNKNOWN: the first listener kept %d answers, want 3: its 304 to p1 saved, so its own Save placed p1 and validator.used shows nothing", len(kept))
	}
	p1, p2, p3 := readID(kept[0].key), readID(kept[1].key), readID(kept[2].key)
	awaitUsedWrites(t, first)
	entry, err := raw.Get(first.usedKey())
	if err != nil {
		t.Fatalf("once the first listener's writes ended validator.used reads %v, want the key its write made", err)
	}
	if got, want := decodeUsed(entry.Value()), []uint64{p1}; !slices.Equal(got, want) {
		t.Fatalf("once the first listener's writes ended validator.used names %x, want %x, p1 alone", got, want)
	}
	charges := map[uint64]int64{}
	var bound int64
	for _, entry := range indexEntries(t, first) {
		charges[entry.page] = int64(entry.charge)
		bound += int64(entry.charge)
	}
	if len(charges) != 3 {
		t.Fatalf("UNKNOWN: the index names %d pages after the first listener, want 3", len(charges))
	}

	later := ListingValidator(open, "").(*listingValidator)
	later.maxBytes = bound
	read(listingReader(t, pemText, github.server.URL, later), "p4")
	after := indexEntries(t, later)
	if len(after) == 0 || int64(after[0].charge) > charges[p2] {
		t.Fatalf("UNKNOWN: after p4's Save the index names %+v, want p4 first, charging no more than p2's %d: the bytes could evict more than p2", after, charges[p2])
	}
	var named []uint64
	for _, entry := range after {
		named = append(named, entry.page)
	}
	if want := []uint64{after[0].page, p1, p3}; !slices.Equal(named, want) {
		t.Errorf("after p4's Save the index names %x, want %x: p4, then p1, read since the last Save, then p3, p2 evicted", named, want)
	}
	if _, err := raw.Get(first.usedKey()); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Errorf("after p4's Save validator.used reads %v, want no key: the Save placed its pages", err)
	}

	before := len(github.asked())
	third := listingReader(t, pemText, github.server.URL, ListingValidator(open, ""))
	read(third, "p1")
	read(third, "p2")
	want := []pageAsk{
		{cursor: "p1", sent: `"p1"`, status: http.StatusNotModified},
		{cursor: "p2", sent: "", status: http.StatusOK},
	}
	if got := github.asked()[before:]; !slices.Equal(got, want) {
		t.Errorf("the third listener's requests were %+v, want %+v: p1, read before the restart, kept its place, and p2, read least recently, was evicted", got, want)
	}
}

// A page whose place a stop of its listener loses (ListingValidator's named limit, recency) costs
// at most 1 charged full GET, at its next read, once, and no other page costs one. Here a first
// listener reads 3 full pages, p1, p2 and p3, in full, then reads again, each answered 304, the
// pages the row names, and stops with no stop write (FlushListingValidator), as a listener killed
// stops. Where it reads p1 again less than validatorUsedEvery before the stop, here an hour, its
// write of validator.used has not run: it must have noted p1 alone, and validator.used must hold
// nothing. Where it reads p1 and then p2 again with validatorUsedPages lowered to 1 and its write
// starting 10 ms after a Load (quickUsedEvery), then, once its writes end (awaitUsedWrites),
// validator.used must hold a key, and that key must name p2 alone, the newest. A listener started
// later, whose byte bound is what the 3 pages charge, then reads p4, of 50 attempts, which charges
// no more than p2: its Save must leave the index naming exactly p4 and then the 2 pages other than
// p1 in the row's order, p1 evicted, since it keeps the place its first read gave it, and
// validator.used deleted. A third listener, with the same bound, then reads p2 and p3, each with
// its ETag, answered 304, and p1 with none, answered 200, the 1 charged full GET the stop costs;
// and a fourth reads p1, p2 and p3, each with its ETag, answered 304. Over the third and fourth
// listeners exactly p1 is answered in full, once. Fails with the control whose byte bound evicts
// one page more than it must (controls/round7/validator-byte-cut-one-more.patch): p4's Save
// evicts the page before p1 too, which the third listener reads in full; and, where
// validatorUsedPages is lowered, with the control that writes the oldest pages noted to
// validator.used, not the newest (controls/round7/validator-used-keeps-the-oldest.patch): once the
// writes end, the key names p1, not p2, which the check of the key's IDs reports.
func TestAPageWhoseRecencyAStopLosesIsReadInFullOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		usedEvery time.Duration
		usedPages int
		again     []string
		used      []string
		index     []string
	}{
		{name: "p1 read again less than usedEvery before the stop", usedEvery: time.Hour, again: []string{"p1"},
			index: []string{"p4", "p3", "p2"}},
		{name: "p1 then p2 read again past usedPages", usedEvery: quickUsedEvery, usedPages: 1, again: []string{"p1", "p2"},
			used: []string{"p2"}, index: []string{"p4", "p2", "p3"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			state, raw := validatorBucket(t)
			open := func(context.Context) (bus.KeyValue, error) { return state, nil }
			_, pemText := githubtest.Key(t)
			github := newPagedListing(t, servedPage{cursor: "p1", attempts: 100, next: "p1-next"}, servedPage{cursor: "p2", attempts: 100, next: "p2-next"},
				servedPage{cursor: "p3", attempts: 100, next: "p3-next"}, servedPage{cursor: "p4", attempts: 50, next: "p4-next"})
			first := ListingValidator(open, "").(*listingValidator)
			first.usedEvery, first.usedPages = row.usedEvery, row.usedPages
			t.Cleanup(func() {
				first.mu.Lock()
				defer first.mu.Unlock()
				if first.flush != nil {
					first.flush.Stop()
				}
			})
			saves := &savedAnswers{DurableRead: first}
			readPages(t, github, listingReader(t, pemText, github.server.URL, saves), append([]string{"p1", "p2", "p3"}, row.again...)...)
			cursors := savedCursors(t, saves, "p1", "p2", "p3")
			ids := map[string]uint64{}
			for id, cursor := range cursors {
				ids[cursor] = id
			}
			if row.used == nil {
				first.mu.Lock()
				noted := slices.Clone(first.used)
				first.mu.Unlock()
				if want := []uint64{ids["p1"]}; !slices.Equal(noted, want) {
					t.Fatalf("UNKNOWN: the first listener noted %x as used, want %x, p1 read again", noted, want)
				}
				if _, err := raw.Get(first.usedKey()); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Fatalf("UNKNOWN: validator.used reads %v, want no key: the first listener's write has run, so its stop loses no place", err)
				}
			} else {
				var want []uint64
				for _, cursor := range row.used {
					want = append(want, ids[cursor])
				}
				awaitUsedWrites(t, first)
				entry, err := raw.Get(first.usedKey())
				if err != nil {
					t.Fatalf("once the first listener's writes ended validator.used reads %v, want the key its writes made", err)
				}
				if got := decodeUsed(entry.Value()); !slices.Equal(got, want) {
					t.Errorf("once the first listener's writes ended validator.used names %x, want %x: the newest usedPages pages noted, %q", got, want, row.used)
				}
			}
			charge := map[string]int64{}
			var bound int64
			for _, entry := range indexEntries(t, first) {
				charge[cursors[entry.page]] = int64(entry.charge)
				bound += int64(entry.charge)
			}
			if len(charge) != 3 {
				t.Fatalf("UNKNOWN: the index names %d pages after the first listener, want 3", len(charge))
			}

			later := ListingValidator(open, "").(*listingValidator)
			later.maxBytes, later.usedEvery = bound, 0
			laterSaves := &savedAnswers{DurableRead: later}
			readPages(t, github, listingReader(t, pemText, github.server.URL, laterSaves), "p4")
			maps.Copy(cursors, savedCursors(t, laterSaves, "p4"))
			if p4 := int64(indexEntry(t, later, laterSaves.all()[0].key).charge); p4 > charge["p2"] {
				t.Fatalf("UNKNOWN: p4 charges %d, past p2's %d: the byte bound could evict more than p1", p4, charge["p2"])
			}
			if got := indexCursors(t, later, cursors); !slices.Equal(got, row.index) {
				t.Errorf("after p4's Save the index names %q, want %q: p1 evicted at the place its first read gave it", got, row.index)
			}
			if _, err := raw.Get(first.usedKey()); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Errorf("after p4's Save validator.used reads %v, want no key", err)
			}

			listener := func() *githubapp.Client {
				v := ListingValidator(open, "").(*listingValidator)
				v.maxBytes, v.usedEvery = bound, 0
				return listingReader(t, pemText, github.server.URL, v)
			}
			third := readPages(t, github, listener(), "p2", "p3", "p1")
			if want := []pageAsk{
				{cursor: "p2", sent: `"p2"`, status: http.StatusNotModified},
				{cursor: "p3", sent: `"p3"`, status: http.StatusNotModified},
				{cursor: "p1", status: http.StatusOK},
			}; !slices.Equal(third, want) {
				t.Errorf("the third listener's requests were %+v, want %+v: p1, whose place the stop lost, alone read in full", third, want)
			}
			fourth := readPages(t, github, listener(), "p1", "p2", "p3")
			if want := []pageAsk{
				{cursor: "p1", sent: `"p1"`, status: http.StatusNotModified},
				{cursor: "p2", sent: `"p2"`, status: http.StatusNotModified},
				{cursor: "p3", sent: `"p3"`, status: http.StatusNotModified},
			}; !slices.Equal(fourth, want) {
				t.Errorf("the fourth listener's requests were %+v, want %+v: p1 kept after its one full GET", fourth, want)
			}
			if got, want := fullGets(append(third, fourth...)), map[string]int{"p1": 1}; !maps.Equal(got, want) {
				t.Errorf("the later listeners' full GETs per page were %v, want %v: 1 for the page whose place the stop lost, none for the others", got, want)
			}
		})
	}
}

// A timed write of validator.used is sent only before validatorUsedEvery, 10 seconds, after the
// Load that set it (validatorUsedEvery): it starts validatorUsedEvery less
// githubapp.DurableReadTimeout, 8 seconds, after that Load, and its end is validatorUsedEvery after
// it (flushBy), however long it waited to start; the NATS client sends it only while that end has
// not passed. Here a listener's validator must start its write 8 seconds after a Load. A validator
// whose usedEvery is an hour, so that its timer does not run in the test, saves a page and loads
// it: a write must then be pending, set to end an hour after the Load. Run with its end a second
// past, the write must leave validator.used holding nothing, log exactly 1 line at WARN naming
// validator.used, and set itself to run again; run with its end ahead, it must leave
// validator.used naming the page. Fails with the control that starts the write validatorUsedEvery
// after the Load (controls/round8/validator-used-starts-at-usedEvery.patch): it starts 10 seconds
// after, so a write is sent up to 12 seconds after the Load; with the control that gives the write
// DurableReadTimeout from its start, not its end
// (controls/round8/validator-used-write-past-its-end.patch): the write run past its end is sent and
// stored; and with the control that sets the end DurableReadTimeout later
// (controls/round8/validator-used-ends-past-usedEvery.patch).
func TestAWriteOfThePagesUsedEndsWithinUsedEveryOfTheLoad(t *testing.T) {
	t.Parallel()
	if got := ListingValidator(nil, "").(*listingValidator).flushDelay(); got != 8*time.Second || got+githubapp.DurableReadTimeout != validatorUsedEvery {
		t.Errorf("a listener's validator starts its write of validator.used %v after a Load, want 8s: validatorUsedEvery, %v, less DurableReadTimeout, %v",
			got, validatorUsedEvery, githubapp.DurableReadTimeout)
	}
	ctx := t.Context()
	state, raw := validatorBucket(t)
	logged := &validatorLog{}
	v := ListingValidator(func(context.Context) (bus.KeyValue, error) { return state, nil }, "").(*listingValidator)
	v.usedEvery, v.log = time.Hour, logged.logger()
	t.Cleanup(func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.flush != nil {
			v.flush.Stop()
		}
	})
	read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?cursor=used&per_page=100"
	if _, err := v.Save(ctx, read, []byte("page"), 0); err != nil {
		t.Fatalf("save the page: %v", err)
	}
	before := time.Now()
	if value, _, err := v.Load(ctx, read); err != nil || string(value) != "page" {
		t.Fatalf("UNKNOWN: the Load answered %q (%v), want the page, which a Load that finds it notes", value, err)
	}
	after := time.Now()
	v.mu.Lock()
	pending, by := v.flush != nil, v.flushBy
	v.mu.Unlock()
	if earliest, latest := before.Add(time.Hour), after.Add(time.Hour); !pending || by.Before(earliest) || by.After(latest) {
		t.Errorf("after the Load a write is pending: %t, to end at %s, want one to end usedEvery, an hour, after the Load, from %s to %s",
			pending, by.Format(time.RFC3339Nano), earliest.Format(time.RFC3339Nano), latest.Format(time.RFC3339Nano))
	}

	v.mu.Lock()
	v.flushBy = time.Now().Add(-time.Second)
	v.mu.Unlock()
	v.flushUsed()
	if _, err := raw.Get(v.usedKey()); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Errorf("a write run past its end left validator.used reading %v, want no key: a write is sent only before usedEvery after the Load", err)
	}
	if warnings := logged.warnings(); len(warnings) != 1 || !strings.Contains(warnings[0], " key="+v.usedKey()+" ") {
		t.Errorf("a write run past its end logged %q at WARN, want exactly 1 line naming key=%s", warnings, v.usedKey())
	}
	v.mu.Lock()
	again := v.flush != nil
	v.flushBy = time.Now().Add(githubapp.DurableReadTimeout)
	v.mu.Unlock()
	if !again {
		t.Errorf("a write run past its end set itself to run again: %t, want true while its page stays noted", again)
	}
	v.flushUsed()
	entry, err := raw.Get(v.usedKey())
	if err != nil {
		t.Fatalf("UNKNOWN: a write run with its end ahead left validator.used reading %v, want the key: the check of a write past its end cannot tell it from a write that never lands", err)
	}
	if got, want := decodeUsed(entry.Value()), []uint64{readID(read)}; !slices.Equal(got, want) {
		t.Errorf("a write run with its end ahead left validator.used naming %x, want %x, the page loaded", got, want)
	}
}

// The listener's sweep writes the pages its validator noted since its last Save to validator.used
// once more before it lets another process take the hook's lease (FlushListingValidator,
// Sweeper.BeforeLeaseYield), so a page read less than validatorUsedEvery before keeps its place for
// the sweeper that takes the lease next, and it drops the write pending; a write that succeeds
// drops the pages it named from those noted (dropWritten), so a write where no page was noted since
// the last write that succeeded writes nothing. Here a validator whose write would start an hour
// after a Load saves 2 pages and loads the first again: a write must be pending and validator.used
// must hold nothing. FlushListingValidator must then leave validator.used naming exactly the page
// loaded, and no write pending. With validator.used deleted, a second FlushListingValidator, with
// no page loaded since the first, must leave it deleted; after a Load of page 2, a third must leave
// it naming page 2 alone. Fails with the control whose stop writes nothing
// (controls/round8/validator-stop-writes-nothing.patch): validator.used holds no key; and with the
// control that keeps the pages a write named as noted
// (controls/round10/validator-used-keeps-written-pages.patch): the second write makes the key
// again, 1 read and 1 write more at each yield of the lease, and the third names pages 1 and 2.
func TestAGracefulStopWritesThePagesUsedSinceTheLastSave(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	v := ListingValidator(func(context.Context) (bus.KeyValue, error) { return state, nil }, "").(*listingValidator)
	v.usedEvery = time.Hour
	t.Cleanup(func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.flush != nil {
			v.flush.Stop()
		}
	})
	read := func(page int) string {
		return "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?cursor=v1_" + strconv.Itoa(page) + "&per_page=100"
	}
	for page := 1; page <= 2; page++ {
		if _, err := v.Save(ctx, read(page), []byte("page"), 0); err != nil {
			t.Fatalf("save page %d: %v", page, err)
		}
	}
	if value, _, err := v.Load(ctx, read(1)); err != nil || string(value) != "page" {
		t.Fatalf("UNKNOWN: the Load of page 1 answered %q (%v), want the page, which a Load that finds it notes", value, err)
	}
	v.mu.Lock()
	pending := v.flush != nil
	v.mu.Unlock()
	if _, err := raw.Get(v.usedKey()); !pending || !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("UNKNOWN: before the stop a write is pending: %t, and validator.used reads %v, want a write pending and no key", pending, err)
	}

	FlushListingValidator(ctx, v)
	entry, err := raw.Get(v.usedKey())
	if err != nil {
		t.Fatalf("after the stop's write validator.used reads %v, want the key naming the page loaded", err)
	}
	if got, want := decodeUsed(entry.Value()), []uint64{readID(read(1))}; !slices.Equal(got, want) {
		t.Errorf("after the stop's write validator.used names %x, want %x, page 1 alone", got, want)
	}
	v.mu.Lock()
	pending = v.flush != nil
	v.mu.Unlock()
	if pending {
		t.Errorf("after the stop's write a write is still pending, want none: the stop's write drops it")
	}

	if err := raw.Delete(v.usedKey()); err != nil {
		t.Fatalf("delete validator.used: %v", err)
	}
	FlushListingValidator(ctx, v)
	if _, err := raw.Get(v.usedKey()); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Errorf("a second write with no page loaded since the first left validator.used reading %v, want no key: it writes nothing", err)
	}
	if value, _, err := v.Load(ctx, read(2)); err != nil || string(value) != "page" {
		t.Fatalf("UNKNOWN: the Load of page 2 answered %q (%v), want the page, which a Load that finds it notes", value, err)
	}
	FlushListingValidator(ctx, v)
	entry, err = raw.Get(v.usedKey())
	if err != nil {
		t.Fatalf("UNKNOWN: after a Load of page 2 the next write left validator.used reading %v, want the key: the check of a write with no page loaded since cannot tell it from a write that never lands", err)
	}
	if got, want := decodeUsed(entry.Value()), []uint64{readID(read(2))}; !slices.Equal(got, want) {
		t.Errorf("after a Load of page 2 the next write left validator.used naming %x, want %x, page 2 alone: page 1, written before, is no longer noted", got, want)
	}
}

// The listener's sweep writes the pages its validator loaded since its last Save to
// validator.used before it lets another process take the hook's lease (Sweeper.BeforeLeaseYield,
// FlushListingValidator): at a stop, before it releases the lease (stopHolding), and at the end of
// each pass, before it marks the lease idle (pauseHolding), which an operator's run may take and
// release. So a sweeper that takes the lease at the earliest moment it can finds those pages
// written, and its first Save places them, as main's LRU, which noted each read as it was made,
// placed them. Here a validator whose timed write would start an hour after a Load saves p1, p2
// and p3, of one charge each, and loads p1 again, noted in memory alone; sweeper a, whose
// BeforeLeaseYield writes that validator's pages, holds the lease. Then a yields the lease, at a
// stop in one row and at a pass's end in the other. Inside a's write of the lease, right after it
// lands and before a does anything more, the earliest moment another process can find the lease
// free: in the pass's row an operator takes the idle lease and releases it; then sweeper b must
// take the lease, and b's validator, whose byte bound is what the 3 pages charge, saves p4, of the
// same charge. At that moment validator.used must name p1 (checkpoint written-before-yield); b's
// Save must leave the index naming exactly p4, p1 and p3, in that order, p2 evicted (checkpoint
// placed); and a validator started after it must load p1's answer, so that the read of p1 sends
// its ETag and GitHub answers 304, as main's did (checkpoint kept). Fails, in the stop row, with
// the control that releases the lease before the write
// (controls/round9/sweeper-flush-after-release.patch), and, in the pass's row, with the control
// that marks the lease idle before the write (controls/round9/sweeper-flush-after-idle.patch):
// validator.used holds nothing when b takes the lease, b's Save evicts p1, the page saved least
// recently, and the later validator loads no answer for p1, so its read is a full GET, 1 charged,
// where main's was a 304.
func TestThePagesUsedAreWrittenBeforeTheLeasePasses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		yield func(*Sweeper, context.Context)
		idle  bool
	}{
		{name: "a stop releases the lease", yield: (*Sweeper).stopHolding},
		{name: "a pass's end marks the lease idle", yield: (*Sweeper).pauseHolding, idle: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			state, raw := validatorBucket(t)
			open := func(context.Context) (bus.KeyValue, error) { return state, nil }
			logs := &validatorLog{}
			v := ListingValidator(open, "").(*listingValidator)
			v.usedEvery, v.log = time.Hour, logs.logger()
			t.Cleanup(func() {
				v.mu.Lock()
				defer v.mu.Unlock()
				if v.flush != nil {
					v.flush.Stop()
				}
			})
			read := func(page int) string {
				return "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?cursor=v1_" + strconv.Itoa(page) + "&per_page=100"
			}
			for page := 1; page <= 3; page++ {
				if _, err := v.Save(ctx, read(page), []byte("page"), 0); err != nil {
					t.Fatalf("save p%d: %v", page, err)
				}
			}
			charges := map[uint32]bool{}
			var bound int64
			for _, entry := range indexEntries(t, v) {
				charges[entry.charge] = true
				bound += int64(entry.charge)
			}
			if len(charges) != 1 {
				t.Fatalf("UNKNOWN: the 3 pages charge %v, want one charge: p4's Save could evict more or fewer pages than one by the bytes", charges)
			}
			if value, _, err := v.Load(ctx, read(1)); err != nil || string(value) != "page" {
				t.Fatalf("UNKNOWN: the Load of p1 answered %q (%v), want the page, which a Load that finds it notes", value, err)
			}
			if _, err := raw.Get(v.usedKey()); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("UNKNOWN: before the yield validator.used reads %v, want no key: p1 is noted in memory alone", err)
			}

			// competitor is another process at the earliest moment it can take the lease a yields:
			// right after a's write of the lease lands, before a does anything more.
			var armed atomic.Bool
			var once sync.Once
			var ran, taken bool
			var usedAtYield, placed []uint64
			var usedErr, takeErr, saveErr error
			competitor := func() {
				ran = true
				if entry, err := raw.Get(v.usedKey()); err == nil {
					usedAtYield = decodeUsed(entry.Value())
				} else {
					usedErr = err
				}
				if row.idle {
					operator := &Sweeper{Holder: "operator", Open: open, Logger: logs.logger()}
					if takeErr = operator.openState(ctx); takeErr != nil {
						return
					}
					if _, held, err := operator.acquireLease(ctx, true); err != nil || !held {
						takeErr = fmt.Errorf("the operator took the idle lease: %t (%v)", held, err)
						return
					}
					operator.releaseLease(ctx)
				}
				b := &Sweeper{Holder: "b", Open: open, Logger: logs.logger()}
				if taken, takeErr = b.TakeLease(ctx); !taken || takeErr != nil {
					return
				}
				later := ListingValidator(open, "").(*listingValidator)
				later.maxBytes = bound
				if _, saveErr = later.Save(ctx, read(4), []byte("page"), 0); saveErr != nil {
					return
				}
				kv, err := later.bucket(ctx)
				var entries []validatorEntry
				if err == nil {
					_, entries, err = later.readIndex(ctx, kv)
				}
				if err != nil {
					saveErr = fmt.Errorf("read the index after p4's Save: %w", err)
					return
				}
				for _, entry := range entries {
					placed = append(placed, entry.page)
				}
			}
			yielding := bus.NewKeyValue(state.Legacy(), faultyHeadWrites{KeyValue: state.WatchHandle(), head: (&Sweeper{}).key(leaseKey),
				fault: func(write func() (uint64, error)) (uint64, error) {
					revision, err := write()
					if err == nil && armed.Load() {
						once.Do(competitor)
					}
					return revision, err
				}}, state.Streams())
			a := &Sweeper{Holder: "a", Open: func(context.Context) (bus.KeyValue, error) { return yielding, nil }, Logger: logs.logger(),
				BeforeLeaseYield: func(ctx context.Context) { FlushListingValidator(ctx, v) }}
			if held, err := a.TakeLease(ctx); err != nil || !held {
				t.Fatalf("UNKNOWN: sweeper a took the lease: %t (%v), want true: no yield without it", held, err)
			}
			armed.Store(true)
			row.yield(a, ctx)
			if !ran {
				t.Fatalf("UNKNOWN: a's yield wrote no lease, so no other process could take the lease after it")
			}
			if !taken || takeErr != nil || saveErr != nil {
				t.Fatalf("UNKNOWN: right after a's yield, sweeper b took the lease: %t (%v), and saved p4: %v; want the lease taken and p4 saved, the earliest Save of another process",
					taken, takeErr, saveErr)
			}
			p1, p3, p4 := readID(read(1)), readID(read(3)), readID(read(4))
			if want := []uint64{p1}; usedErr != nil || !slices.Equal(usedAtYield, want) {
				t.Errorf("checkpoint written-before-yield: when b could first take the lease validator.used named %x (%v), want %x, p1, which a loaded after its last Save",
					usedAtYield, usedErr, want)
			}
			if want := []uint64{p4, p1, p3}; !slices.Equal(placed, want) {
				t.Errorf("checkpoint placed: after b's Save of p4 the index names %x, want %x: p4, then p1, read since the last Save, then p3, p2 evicted", placed, want)
			}
			if value, _, err := ListingValidator(open, "").Load(ctx, read(1)); err != nil || string(value) != "page" {
				t.Errorf("checkpoint kept: a validator started after b's Save loads p1 as %q (%v), want the page: without it p1's next read is a full GET, 1 charged, where main's LRU answered 304",
					value, err)
			}
		})
	}
}

// A holder that takes the hook's lease back places the pages it wrote to validator.used before it
// yielded the lease where the key's writes put them, and the pages it loaded since after them: a
// write that succeeds drops the pages it named from those the process notes (dropWritten), so the
// process's next Save places none of them after a page another holder loaded later, as main's LRU,
// which noted each read as it was made, placed them. Here 3 pages of one charge are saved, p1, p2
// and p3, so the index names p3, p2 and p1. Sweeper a, whose validator's pages are written before a
// yields the lease, takes the lease; its validator loads p1, and a's pass ends: a writes p1 and
// marks the lease idle. An operator takes the idle lease and releases it. Sweeper b takes the
// lease, its validator loads p2, and b stops: b writes p2 and releases the lease. a takes the lease
// back; its validator loads p3 and, with its byte bound what the 3 pages charge, saves p4, of the
// same charge. Before that Save validator.used must name p1 and then p2 (checkpoint written); the
// Save must leave the index naming exactly p4, p3 and p2, in that order, p1 evicted, as main's LRU,
// which read p1, p2 and p3 in that order, evicted p1 (checkpoint placed); and a validator started
// after it must load p2's answer, so that p2's next read sends its ETag and GitHub answers 304, 0
// charged and 1 request, as main's did (checkpoint kept). Fails with the control that keeps the
// pages a write named as noted (controls/round10/validator-used-keeps-written-pages.patch): a's
// Save places p1 after p2, the index names p4, p3 and p1, and the later validator loads no answer
// for p2, whose read is then a full GET, 1 charged and 1 request, where main's was 0 and 1.
func TestAHolderThatTakesTheLeaseBackPlacesThePagesInTheOrderTheyWereRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	logs := &validatorLog{}
	validator := func() *listingValidator {
		v := ListingValidator(open, "").(*listingValidator)
		v.usedEvery, v.log = time.Hour, logs.logger()
		t.Cleanup(func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			if v.flush != nil {
				v.flush.Stop()
			}
		})
		return v
	}
	va, vb := validator(), validator()
	read := func(page int) string {
		return "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?cursor=v1_" + strconv.Itoa(page) + "&per_page=100"
	}
	for page := 1; page <= 3; page++ {
		if _, err := va.Save(ctx, read(page), []byte("page"), 0); err != nil {
			t.Fatalf("save p%d: %v", page, err)
		}
	}
	charges := map[uint32]bool{}
	var bound int64
	for _, entry := range indexEntries(t, va) {
		charges[entry.charge] = true
		bound += int64(entry.charge)
	}
	if len(charges) != 1 {
		t.Fatalf("UNKNOWN: the 3 pages charge %v, want one charge: p4's Save could evict more or fewer pages than one by the bytes", charges)
	}
	p1, p2, p3, p4 := readID(read(1)), readID(read(2)), readID(read(3)), readID(read(4))
	load := func(v *listingValidator, page int) {
		t.Helper()
		if value, _, err := v.Load(ctx, read(page)); err != nil || string(value) != "page" {
			t.Fatalf("UNKNOWN: the Load of p%d answered %q (%v), want the page, which a Load that finds it notes", page, value, err)
		}
	}
	sweeper := func(holder string, v *listingValidator) *Sweeper {
		return &Sweeper{Holder: holder, Open: open, Logger: logs.logger(),
			BeforeLeaseYield: func(ctx context.Context) { FlushListingValidator(ctx, v) }}
	}
	a, b := sweeper("a", va), sweeper("b", vb)
	take := func(s *Sweeper) {
		t.Helper()
		if held, err := s.TakeLease(ctx); err != nil || !held {
			t.Fatalf("UNKNOWN: sweeper %s took the lease: %t (%v), want true", s.Holder, held, err)
		}
	}

	take(a)
	load(va, 1)
	a.pauseHolding(ctx)
	operator := &Sweeper{Holder: "operator", Open: open, Logger: logs.logger()}
	if err := operator.openState(ctx); err != nil {
		t.Fatalf("UNKNOWN: the operator opened the bucket: %v", err)
	}
	if _, held, err := operator.acquireLease(ctx, true); err != nil || !held {
		t.Fatalf("UNKNOWN: the operator took the idle lease: %t (%v), want true: a's pass's end left no idle lease", held, err)
	}
	operator.releaseLease(ctx)
	take(b)
	load(vb, 2)
	b.stopHolding(ctx)
	take(a)
	load(va, 3)

	entry, err := raw.Get(va.usedKey())
	if err != nil {
		t.Fatalf("UNKNOWN: before a's Save validator.used reads %v, want the key a and b wrote", err)
	}
	if got, want := decodeUsed(entry.Value()), []uint64{p1, p2}; !slices.Equal(got, want) {
		t.Errorf("checkpoint written: before a's Save validator.used names %x, want %x: p1, which a wrote, then p2, which b wrote", got, want)
	}
	va.maxBytes = bound
	if _, err := va.Save(ctx, read(4), []byte("page"), 0); err != nil {
		t.Fatalf("UNKNOWN: a's Save of p4: %v", err)
	}
	var placed []uint64
	for _, entry := range indexEntries(t, va) {
		placed = append(placed, entry.page)
	}
	if want := []uint64{p4, p3, p2}; !slices.Equal(placed, want) {
		t.Errorf("checkpoint placed: after a's Save of p4 the index names %x, want %x: p4, then p3, which a read last, then p2, which b read after a read p1; p1 evicted, as main's LRU evicted it",
			placed, want)
	}
	if value, _, err := ListingValidator(open, "").Load(ctx, read(2)); err != nil || string(value) != "page" {
		t.Errorf("checkpoint kept: a validator started after a's Save loads p2 as %q (%v), want the page: without it p2's next read is a full GET, 1 charged, where main's LRU answered 304",
			value, err)
	}
}

// A page loaded again while a write of validator.used that names it runs stays noted once that
// write succeeds: the write drops from the pages noted only those it took and no Load noted again
// since (dropWritten), so the later read is written again, after any page another process wrote in
// between, as main's LRU noted each read as it was made. Here a validator whose timed write would
// start an hour after a Load saves p1 and p2 and loads p1; its write of validator.used
// (FlushListingValidator) loads p1 again right before its compare-and-set is sent. After that write
// validator.used must name p1 and the validator must still note p1 alone; with validator.used
// deleted, a second write must leave it naming p1; and a third, with nothing loaded since, must
// leave the key at the revision the second wrote. Fails with the control that drops every page
// noted once a write succeeds
// (controls/round10/validator-used-drops-pages-noted-during-write.patch): after the first write
// the validator notes nothing, and the second write leaves validator.used deleted.
func TestAPageLoadedAgainWhileItsWriteRunsStaysNoted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	read := func(page int) string {
		return "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?cursor=v1_" + strconv.Itoa(page) + "&per_page=100"
	}
	v := ListingValidator(nil, "").(*listingValidator)
	reloads := 0
	var reloadErr error
	handle := bus.NewKeyValue(state.Legacy(), faultyHeadWrites{KeyValue: state.WatchHandle(), head: v.usedKey(),
		fault: func(write func() (uint64, error)) (uint64, error) {
			if reloads == 0 {
				reloads++
				if value, _, err := v.Load(ctx, read(1)); err != nil || string(value) != "page" {
					reloadErr = fmt.Errorf("the Load of p1 while the write ran answered %q (%v), want the page", value, err)
				}
			}
			return write()
		}}, state.Streams())
	v.open = func(context.Context) (bus.KeyValue, error) { return handle, nil }
	v.usedEvery = time.Hour
	t.Cleanup(func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.flush != nil {
			v.flush.Stop()
		}
	})
	for page := 1; page <= 2; page++ {
		if _, err := v.Save(ctx, read(page), []byte("page"), 0); err != nil {
			t.Fatalf("save p%d: %v", page, err)
		}
	}
	if value, _, err := v.Load(ctx, read(1)); err != nil || string(value) != "page" {
		t.Fatalf("UNKNOWN: the Load of p1 answered %q (%v), want the page, which a Load that finds it notes", value, err)
	}
	p1 := readID(read(1))

	FlushListingValidator(ctx, v)
	if reloads != 1 || reloadErr != nil {
		t.Fatalf("UNKNOWN: the write of validator.used loaded p1 again %d times (%v), want once, with the page: nothing was noted while the write ran", reloads, reloadErr)
	}
	first, err := raw.Get(v.usedKey())
	if err != nil {
		t.Fatalf("UNKNOWN: after the first write validator.used reads %v, want the key naming p1: the write did not land", err)
	}
	if got := decodeUsed(first.Value()); !slices.Equal(got, []uint64{p1}) {
		t.Fatalf("UNKNOWN: after the first write validator.used names %x, want %x, p1", got, []uint64{p1})
	}
	v.mu.Lock()
	noted := slices.Clone(v.used)
	v.mu.Unlock()
	if want := []uint64{p1}; !slices.Equal(noted, want) {
		t.Errorf("after the first write the validator notes %x, want %x: p1, loaded again while the write ran", noted, want)
	}

	if err := raw.Delete(v.usedKey()); err != nil {
		t.Fatalf("delete validator.used: %v", err)
	}
	FlushListingValidator(ctx, v)
	second, err := raw.Get(v.usedKey())
	if err != nil {
		t.Fatalf("a second write left validator.used reading %v, want the key naming p1, loaded again while the first write ran", err)
	}
	if got := decodeUsed(second.Value()); !slices.Equal(got, []uint64{p1}) {
		t.Errorf("a second write left validator.used naming %x, want %x, p1", got, []uint64{p1})
	}
	FlushListingValidator(ctx, v)
	if third, err := raw.Get(v.usedKey()); err != nil {
		t.Errorf("a third write, with nothing loaded since the second, left validator.used reading %v, want the key the second wrote", err)
	} else if third.Revision() != second.Revision() {
		t.Errorf("a third write, with nothing loaded since the second, left validator.used at revision %d, want %d, the second's: it writes nothing",
			third.Revision(), second.Revision())
	}
}

// laggingGets is a handle on a bucket's keys whose direct gets of key answer as a copy of the
// bucket's stream that has not yet stored the key's writes answers: no value. Every other call goes
// to the handle.
type laggingGets struct {
	jetstream.KeyValue
	key string
}

func (l laggingGets) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	if key == l.key {
		return nil, jetstream.ErrKeyNotFound
	}
	return l.KeyValue.Get(ctx, key)
}

// A Save reads validator.used, and a write of it reads it, from the leader of the bucket's stream
// (getFromLeader), not with a direct get, which on a bucket of several copies a copy a write
// behind may answer (bus.KeyValue.Get): a write of the key that succeeded must be read, or a Save
// places none of its pages and may evict them, and a write creates the key over it, which fails.
// Here validator a, whose timed write would start an hour after a Load, saves p1, p2 and p3, of
// one charge each, so the index names p3, p2 and p1, loads p1 and writes it
// (FlushListingValidator): validator.used must name p1. Validator b reads the bucket through a
// handle whose direct gets of validator.used answer no value, as a copy that has not stored that
// write answers; a direct get through it must answer no value. b, whose byte bound is what the 3
// pages charge, saves p4, of the same charge: the index must then name exactly p4, p1 and p3, in
// that order, p2 evicted, and a validator started after it must load p1's answer (checkpoint Save).
// Then a loads p3 and writes it, and b loads p4 and writes it through its handle: b's write must
// leave validator.used naming what a's write left it naming, then p4, and log nothing at WARN
// (checkpoint write). 1 NATS read per Save and per write, as before, and no GitHub request. Fails
// with the control whose reads of validator.used are direct gets
// (controls/round10/validator-used-direct-read.patch): b's Save finds no page, places none and
// evicts p1, which the later validator loads no answer for, so p1's next read is a full GET, 1
// charged and 1 request, where main's was a 304, 0 and 1; and b's write creates the key, which
// exists, so its compare-and-set fails, it logs 1 line at WARN and the key does not name p4. Fails
// at checkpoint Save with the control whose Save alone reads with a direct get
// (controls/round10/validator-used-save-direct-read.patch), and at checkpoint write with the
// control whose write alone does (controls/round10/validator-used-write-direct-read.patch).
func TestTheReadsOfThePagesUsedGoToTheStreamsLeader(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	logs := &validatorLog{}
	validator := func(kv bus.KeyValue) *listingValidator {
		v := ListingValidator(func(context.Context) (bus.KeyValue, error) { return kv, nil }, "").(*listingValidator)
		v.usedEvery, v.log = time.Hour, logs.logger()
		t.Cleanup(func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			if v.flush != nil {
				v.flush.Stop()
			}
		})
		return v
	}
	read := func(page int) string {
		return "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?cursor=v1_" + strconv.Itoa(page) + "&per_page=100"
	}
	a := validator(state)
	for page := 1; page <= 3; page++ {
		if _, err := a.Save(ctx, read(page), []byte("page"), 0); err != nil {
			t.Fatalf("save p%d: %v", page, err)
		}
	}
	charges := map[uint32]bool{}
	var bound int64
	for _, entry := range indexEntries(t, a) {
		charges[entry.charge] = true
		bound += int64(entry.charge)
	}
	if len(charges) != 1 {
		t.Fatalf("UNKNOWN: the 3 pages charge %v, want one charge: p4's Save could evict more or fewer pages than one by the bytes", charges)
	}
	p1, p3, p4 := readID(read(1)), readID(read(3)), readID(read(4))
	load := func(v *listingValidator, page int) {
		t.Helper()
		if value, _, err := v.Load(ctx, read(page)); err != nil || string(value) != "page" {
			t.Fatalf("UNKNOWN: the Load of p%d answered %q (%v), want the page, which a Load that finds it notes", page, value, err)
		}
	}
	load(a, 1)
	FlushListingValidator(ctx, a)
	written, err := raw.Get(a.usedKey())
	if err != nil {
		t.Fatalf("UNKNOWN: a's write left validator.used reading %v, want the key naming p1: no write for a copy to lag behind", err)
	}
	if got := decodeUsed(written.Value()); !slices.Equal(got, []uint64{p1}) {
		t.Fatalf("UNKNOWN: a's write left validator.used naming %x, want %x, p1", got, []uint64{p1})
	}
	behind := bus.NewKeyValue(state.Legacy(), laggingGets{KeyValue: state.WatchHandle(), key: a.usedKey()}, state.Streams())
	if _, err := behind.GetWithin(ctx, a.usedKey()); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("UNKNOWN: a direct get of validator.used through b's handle answered %v, want no value: the handle shows no copy a write behind", err)
	}

	b := validator(behind)
	b.maxBytes = bound
	if _, err := b.Save(ctx, read(4), []byte("page"), 0); err != nil {
		t.Fatalf("UNKNOWN: b's Save of p4: %v", err)
	}
	var placed []uint64
	for _, entry := range indexEntries(t, b) {
		placed = append(placed, entry.page)
	}
	if want := []uint64{p4, p1, p3}; !slices.Equal(placed, want) {
		t.Errorf("checkpoint Save: after b's Save of p4 the index names %x, want %x: p4, then p1, which a wrote to validator.used, then p3, p2 evicted", placed, want)
	}
	if value, _, err := validator(state).Load(ctx, read(1)); err != nil || string(value) != "page" {
		t.Errorf("checkpoint Save: a validator started after b's Save loads p1 as %q (%v), want the page: without it p1's next read is a full GET, 1 charged, where main's LRU answered 304",
			value, err)
	}

	load(a, 3)
	FlushListingValidator(ctx, a)
	before, err := raw.Get(a.usedKey())
	if err != nil {
		t.Fatalf("UNKNOWN: a's second write left validator.used reading %v, want the key: b's write would find nothing a copy lags behind", err)
	}
	load(b, 4)
	warned := len(logs.warnings())
	FlushListingValidator(ctx, b)
	want := append(decodeUsed(before.Value()), p4)
	if after, err := raw.Get(a.usedKey()); err != nil {
		t.Errorf("checkpoint write: b's write left validator.used reading %v, want the key naming %x", err, want)
	} else if got := decodeUsed(after.Value()); !slices.Equal(got, want) {
		t.Errorf("checkpoint write: b's write left validator.used naming %x, want %x: what a's write left, then p4", got, want)
	}
	if warnings := logs.warnings()[warned:]; len(warnings) != 0 {
		t.Errorf("checkpoint write: b's write logged %q at WARN, want nothing: its compare-and-set reads the key from the stream's leader", warnings)
	}
}

// failingUsedReads is a bucket's handle whose reads of key from the stream's leader fail while fail
// is set, as a read the leader does not answer fails; every other read from the leader goes to
// leader, and every other call to the handle.
type failingUsedReads struct {
	nats.KeyValue
	leader bus.KeyValue
	key    string
	fail   *atomic.Bool
}

func (f failingUsedReads) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if key == f.key && f.fail.Load() {
		return nil, errors.New("the stream's leader did not answer the read")
	}
	return f.leader.NewestFromLeader(ctx, key)
}

// failingUsedReadsOf is a handle on state whose reads of validator.used from the stream's leader
// fail while fail is set (failingUsedReads).
func failingUsedReadsOf(state bus.KeyValue, fail *atomic.Bool) bus.KeyValue {
	key := ListingValidator(nil, "").(*listingValidator).usedKey()
	return bus.NewKeyValue(failingUsedReads{KeyValue: state.Legacy(), leader: state, key: key, fail: fail}, state.WatchHandle(), state.Streams())
}

// usedPageRead is the read of the listing's page n, as the client keys it.
func usedPageRead(page int) string {
	return "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?cursor=v1_" + strconv.Itoa(page) + "&per_page=100"
}

// recencyValidator answers a validator on kv, logging to logs, whose timed write of validator.used
// would start an hour after a Load, so that FlushListingValidator alone writes that key.
func recencyValidator(t *testing.T, kv bus.KeyValue, logs *validatorLog) *listingValidator {
	t.Helper()
	v := ListingValidator(func(context.Context) (bus.KeyValue, error) { return kv, nil }, "").(*listingValidator)
	v.usedEvery, v.log = time.Hour, logs.logger()
	t.Cleanup(func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.flush != nil {
			v.flush.Stop()
		}
	})
	return v
}

// savePagesOfOneCharge saves pages 1 to count through v, each of one charge, so that the index
// names them newest first, and answers what they charge in all.
func savePagesOfOneCharge(t *testing.T, v *listingValidator, count int) int64 {
	t.Helper()
	for page := 1; page <= count; page++ {
		if _, err := v.Save(t.Context(), usedPageRead(page), []byte("page"), 0); err != nil {
			t.Fatalf("save p%d: %v", page, err)
		}
	}
	charges := map[uint32]bool{}
	var bound int64
	for _, entry := range indexEntries(t, v) {
		charges[entry.charge] = true
		bound += int64(entry.charge)
	}
	if len(charges) != 1 {
		t.Fatalf("UNKNOWN: the %d pages charge %v, want one charge: a Save could evict more or fewer pages than one by the bytes", count, charges)
	}
	return bound
}

// loadPage loads page n through v, which must find its answer, and so note the page.
func loadPage(t *testing.T, v *listingValidator, page int) {
	t.Helper()
	if value, _, err := v.Load(t.Context(), usedPageRead(page)); err != nil || string(value) != "page" {
		t.Fatalf("UNKNOWN: the Load of p%d answered %q (%v), want the page, which a Load that finds it notes", page, value, err)
	}
}

// indexPages answers the pages v's index names, in its order.
func indexPages(t *testing.T, v *listingValidator) []uint64 {
	t.Helper()
	var pages []uint64
	for _, entry := range indexEntries(t, v) {
		pages = append(pages, entry.page)
	}
	return pages
}

// usedNames answers the pages validator.used names as raw reads it, and fails the test where the
// key holds no value: what names asks for is there to check.
func usedNames(t *testing.T, raw nats.KeyValue, v *listingValidator, names string) []uint64 {
	t.Helper()
	entry, err := raw.Get(v.usedKey())
	if err != nil {
		t.Fatalf("UNKNOWN: %s: validator.used reads %v, want the key", names, err)
	}
	return decodeUsed(entry.Value())
}

// keptOn reports whether a validator started on state loads page n's answer: where it does, the
// page's next read sends its ETag, which GitHub answers 304, 0 charged and 1 request.
func keptOn(t *testing.T, state bus.KeyValue, page int) bool {
	t.Helper()
	value, _, err := ListingValidator(func(context.Context) (bus.KeyValue, error) { return state, nil }, "").Load(t.Context(), usedPageRead(page))
	return err == nil && string(value) == "page"
}

// A Save whose read of validator.used fails still places the pages its process wrote to that key
// since its last Save, where no Save wrote the index after that write (unplaced), as main's LRU,
// which noted each read as it was made, placed them. Here 3 pages of one charge are saved, p1, p2
// and p3, so the index names p3, p2 and p1; the validator loads p1 and writes it
// (FlushListingValidator): validator.used must name p1. Then its reads of validator.used from the
// stream's leader fail, and, with its byte bound what the 3 pages charge, it saves p4, of the same
// charge: the Save must log 1 line at WARN naming validator.used, leave the index naming exactly
// p4, p1 and p3, in that order, p2 evicted, as main's LRU, which read p1 after it saved p3, evicted
// p2 (checkpoint placed), and a validator started after it must load p1's answer, so that p1's next
// read sends its ETag and GitHub answers 304, 0 charged and 1 request, as main's did (checkpoint
// kept). Fails with the control whose Save places none of the pages its process's writes took
// (controls/round11/validator-used-no-fallback.patch): the index names p4, p3 and p2, and the later
// validator loads no answer for p1, whose read is then a full GET, 1 charged and 1 request, where
// main's was 0 and 1.
func TestASaveThatCannotReadThePagesUsedPlacesThePagesItsProcessWrote(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	logs := &validatorLog{}
	fail := &atomic.Bool{}
	v := recencyValidator(t, failingUsedReadsOf(state, fail), logs)
	bound := savePagesOfOneCharge(t, v, 3)
	p1, p3, p4 := readID(usedPageRead(1)), readID(usedPageRead(3)), readID(usedPageRead(4))
	loadPage(t, v, 1)
	FlushListingValidator(ctx, v)
	if got := usedNames(t, raw, v, "after the write"); !slices.Equal(got, []uint64{p1}) {
		t.Fatalf("UNKNOWN: after the write validator.used names %x, want %x, p1: the write did not land", got, []uint64{p1})
	}

	fail.Store(true)
	warned := len(logs.warnings())
	v.maxBytes = bound
	if _, err := v.Save(ctx, usedPageRead(4), []byte("page"), 0); err != nil {
		t.Fatalf("UNKNOWN: the Save of p4: %v", err)
	}
	if warnings := logs.warnings()[warned:]; len(warnings) != 1 || !strings.Contains(warnings[0], " key="+v.usedKey()+" ") {
		t.Fatalf("UNKNOWN: the Save of p4 logged %q at WARN, want exactly 1 line naming key=%s: its read of validator.used did not fail", warnings, v.usedKey())
	}
	if got, want := indexPages(t, v), []uint64{p4, p1, p3}; !slices.Equal(got, want) {
		t.Errorf("checkpoint placed: after the Save of p4 the index names %x, want %x: p4, then p1, which the validator wrote, then p3, p2 evicted, as main's LRU evicted it", got, want)
	}
	if !keptOn(t, state, 1) {
		t.Errorf("checkpoint kept: a validator started after the Save loads no answer for p1: its next read is a full GET, 1 charged, where main's LRU answered 304")
	}
}

// A Save places none of the pages its process wrote to validator.used that another process's Save
// placed after that write, where its read of that key fails: the index that Save wrote since shows
// it (unplaced), so no such page goes ahead of a page that process read later, as main's LRU, which
// noted each read as it was made, kept them. Here validator a saves p1, p2 and p3, of one charge
// each, so the index names p3, p2 and p1, loads p1 and writes it (FlushListingValidator):
// validator.used must name p1. Validator b loads p2 and saves p4: the index must then name exactly
// p4, p2, p1 and p3, in that order, and validator.used nothing. Then a's reads of validator.used
// from the stream's leader fail, and a, with its byte bound what 3 pages charge, saves p5, of the
// same charge: the Save must log 1 line at WARN naming validator.used, leave the index naming
// exactly p5, p4 and p2, in that order, p1 and p3 evicted, as main's LRU, which read p1, then p2,
// then saved p4 and p5, evicted them (checkpoint placed), and a validator started after it must
// load p2's answer (checkpoint kept). Fails with the control that places each page a write took
// whatever the index's revision (controls/round11/validator-used-fallback-over-a-later-save.patch):
// a's Save places p1 again, ahead of p2, the index names p5, p1 and p4, and the later validator
// loads no answer for p2, whose read is then a full GET, 1 charged and 1 request, where main's was
// 0 and 1.
func TestASaveThatCannotReadThePagesUsedLeavesThePagesAnotherSavePlaced(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	logs := &validatorLog{}
	fail := &atomic.Bool{}
	a, b := recencyValidator(t, failingUsedReadsOf(state, fail), logs), recencyValidator(t, state, logs)
	bound := savePagesOfOneCharge(t, a, 3)
	p1, p2, p3, p4, p5 := readID(usedPageRead(1)), readID(usedPageRead(2)), readID(usedPageRead(3)), readID(usedPageRead(4)), readID(usedPageRead(5))
	loadPage(t, a, 1)
	FlushListingValidator(ctx, a)
	if got := usedNames(t, raw, a, "after a's write"); !slices.Equal(got, []uint64{p1}) {
		t.Fatalf("UNKNOWN: after a's write validator.used names %x, want %x, p1: the write did not land", got, []uint64{p1})
	}
	loadPage(t, b, 2)
	if _, err := b.Save(ctx, usedPageRead(4), []byte("page"), 0); err != nil {
		t.Fatalf("UNKNOWN: b's Save of p4: %v", err)
	}
	if got, want := indexPages(t, b), []uint64{p4, p2, p1, p3}; !slices.Equal(got, want) {
		t.Fatalf("UNKNOWN: after b's Save of p4 the index names %x, want %x: b's Save placed p1, which a wrote, then p2, which b read", got, want)
	}
	if _, err := raw.Get(a.usedKey()); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("UNKNOWN: after b's Save validator.used reads %v, want no key: b's Save deletes the key it placed", err)
	}

	fail.Store(true)
	warned := len(logs.warnings())
	a.maxBytes = bound
	if _, err := a.Save(ctx, usedPageRead(5), []byte("page"), 0); err != nil {
		t.Fatalf("UNKNOWN: a's Save of p5: %v", err)
	}
	if warnings := logs.warnings()[warned:]; len(warnings) != 1 || !strings.Contains(warnings[0], " key="+a.usedKey()+" ") {
		t.Fatalf("UNKNOWN: a's Save of p5 logged %q at WARN, want exactly 1 line naming key=%s: its read of validator.used did not fail", warnings, a.usedKey())
	}
	if got, want := indexPages(t, a), []uint64{p5, p4, p2}; !slices.Equal(got, want) {
		t.Errorf("checkpoint placed: after a's Save of p5 the index names %x, want %x: p5, p4, then p2, which b read after a read p1; p1 and p3 evicted, as main's LRU evicted them", got, want)
	}
	if !keptOn(t, state, 2) {
		t.Errorf("checkpoint kept: a validator started after a's Save loads no answer for p2: its next read is a full GET, 1 charged, where main's LRU answered 304")
	}
}

// A Save places the pages its process's write of validator.used left out of the key for want of
// room (encodeUsed keeps the newest validatorUsedPages), where no Save wrote the index after that
// write (unplaced), as main's LRU, which noted any number of reads, placed them. Here a validator
// whose writes of validator.used name at most 1 page saves p1, p2 and p3, of one charge each, so
// the index names p3, p2 and p1, loads p1 and then p2 and writes them (FlushListingValidator):
// validator.used must name p2 alone. Then, with its byte bound what the 3 pages charge, it saves
// p4, of the same charge: the Save must log nothing at WARN, leave the index naming exactly p4, p2
// and p1, in that order, p3 evicted, as main's LRU, which read p1 and p2 after it saved p3, evicted
// p3 (checkpoint placed), and a validator started after it must load p1's answer (checkpoint kept).
// Fails with the control whose writes keep only the pages the key names
// (controls/round11/validator-used-fallback-drops-left-out-pages.patch), and with the control whose
// Save places none of the pages its process's writes took
// (controls/round11/validator-used-no-fallback.patch): the Save places p2 alone, the index names
// p4, p2 and p3, and the later validator loads no answer for p1, whose read is then a full GET, 1
// charged and 1 request, where main's was 0 and 1.
func TestASaveKeepsThePagesAWriteOfThePagesUsedLeftOut(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	logs := &validatorLog{}
	v := recencyValidator(t, state, logs)
	v.usedPages = 1
	bound := savePagesOfOneCharge(t, v, 3)
	p1, p2, p4 := readID(usedPageRead(1)), readID(usedPageRead(2)), readID(usedPageRead(4))
	loadPage(t, v, 1)
	loadPage(t, v, 2)
	FlushListingValidator(ctx, v)
	if got := usedNames(t, raw, v, "after the write"); !slices.Equal(got, []uint64{p2}) {
		t.Fatalf("UNKNOWN: after the write validator.used names %x, want %x, p2 alone: the write left out no page", got, []uint64{p2})
	}

	warned := len(logs.warnings())
	v.maxBytes = bound
	if _, err := v.Save(ctx, usedPageRead(4), []byte("page"), 0); err != nil {
		t.Fatalf("UNKNOWN: the Save of p4: %v", err)
	}
	if warnings := logs.warnings()[warned:]; len(warnings) != 0 {
		t.Fatalf("UNKNOWN: the Save of p4 logged %q at WARN, want nothing: its read of validator.used failed", warnings)
	}
	if got, want := indexPages(t, v), []uint64{p4, p2, p1}; !slices.Equal(got, want) {
		t.Errorf("checkpoint placed: after the Save of p4 the index names %x, want %x: p4, then p2, then p1, which the write left out, p3 evicted, as main's LRU evicted it", got, want)
	}
	if !keptOn(t, state, 1) {
		t.Errorf("checkpoint kept: a validator started after the Save loads no answer for p1: its next read is a full GET, 1 charged, where main's LRU answered 304")
	}
}

// A Save whose read of validator.used lands places none of the pages the key names where a Save
// wrote the index after the key's last write (recentPages.at): the Save before it, whose read of
// the key failed, placed the pages its process wrote (unplaced), and to place them again would put
// them ahead of the pages saved since, where main's LRU, which noted each read as it was made, had
// none of them. Here a validator saves p1, p2 and p3, of one charge each, with its byte bound then
// what the 3 pages charge, so the index names p3, p2 and p1; it loads p1 and writes it
// (FlushListingValidator): validator.used must name p1. Then its reads of validator.used from the
// stream's leader fail, and it saves p4: the Save must log 1 line at WARN naming validator.used and
// leave the index naming p4, p1 and p3. Its reads then land, and it saves p5: the Save must log
// nothing at WARN, leave the index naming exactly p5, p4 and p1, in that order, p3 evicted, as
// main's LRU, which read p1 and then saved p4 and p5, named them (checkpoint landed), and delete
// validator.used. Then it saves p6: the index must name exactly p6, p5 and p4, p1 evicted, as
// main's LRU evicted it (checkpoint evicted), and a validator started after it must load p4's
// answer, so that p4's next read sends its ETag and GitHub answers 304, 0 charged and 1 request, as
// main's did (checkpoint kept). Fails with the control whose Save places the key's pages whatever
// the index's revision (controls/round12/validator-used-stale-key-placed.patch): the Save of p5
// places p1 again, ahead of p4, so the index names p5, p1 and p4, then p6, p5 and p1, p4 evicted,
// and the later validator loads no answer for p4, whose read is then a full GET, 1 charged and 1
// request, where main's was 0 and 1.
func TestASaveAfterAFailedReadOfThePagesUsedPlacesNoneOfThemLate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	logs := &validatorLog{}
	fail := &atomic.Bool{}
	v := recencyValidator(t, failingUsedReadsOf(state, fail), logs)
	v.maxBytes = savePagesOfOneCharge(t, v, 3)
	p1, p3, p4, p5, p6 := readID(usedPageRead(1)), readID(usedPageRead(3)), readID(usedPageRead(4)), readID(usedPageRead(5)), readID(usedPageRead(6))
	loadPage(t, v, 1)
	FlushListingValidator(ctx, v)
	if got := usedNames(t, raw, v, "after the write"); !slices.Equal(got, []uint64{p1}) {
		t.Fatalf("UNKNOWN: after the write validator.used names %x, want %x, p1: the write did not land", got, []uint64{p1})
	}
	save := func(page int) []string {
		t.Helper()
		warned := len(logs.warnings())
		if _, err := v.Save(ctx, usedPageRead(page), []byte("page"), 0); err != nil {
			t.Fatalf("UNKNOWN: the Save of p%d: %v", page, err)
		}
		return logs.warnings()[warned:]
	}

	fail.Store(true)
	if warnings := save(4); len(warnings) != 1 || !strings.Contains(warnings[0], " key="+v.usedKey()+" ") {
		t.Fatalf("UNKNOWN: the Save of p4 logged %q at WARN, want exactly 1 line naming key=%s: its read of validator.used did not fail", warnings, v.usedKey())
	}
	if got, want := indexPages(t, v), []uint64{p4, p1, p3}; !slices.Equal(got, want) {
		t.Fatalf("UNKNOWN: after the Save of p4 the index names %x, want %x: the Save did not place p1, which its process wrote", got, want)
	}
	fail.Store(false)
	if warnings := save(5); len(warnings) != 0 {
		t.Fatalf("UNKNOWN: the Save of p5 logged %q at WARN, want nothing: its read of validator.used failed", warnings)
	}
	if got, want := indexPages(t, v), []uint64{p5, p4, p1}; !slices.Equal(got, want) {
		t.Errorf("checkpoint landed: after the Save of p5 the index names %x, want %x: p5, p4, then p1, which validator.used names from before the Save of p4; p3 evicted, as main's LRU evicted it", got, want)
	}
	if _, err := raw.Get(v.usedKey()); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Errorf("after the Save of p5 validator.used reads %v, want no key: the Save deletes the key it read", err)
	}
	save(6)
	if got, want := indexPages(t, v), []uint64{p6, p5, p4}; !slices.Equal(got, want) {
		t.Errorf("checkpoint evicted: after the Save of p6 the index names %x, want %x: p1 evicted, as main's LRU evicted it", got, want)
	}
	if !keptOn(t, state, 4) {
		t.Errorf("checkpoint kept: a validator started after the Save of p6 loads no answer for p4: its next read is a full GET, 1 charged, where main's LRU answered 304")
	}
}

// A Save whose read of validator.used lands places none of the pages the key names where a Save
// wrote the index after the key's last write, also where another process wrote the key after this
// process did: the Save whose read of the key failed placed the pages this process wrote (unplaced)
// and left the other process's where the last Save put them (ListingValidator's named limit,
// recency, failed writes), and neither goes first later, ahead of the pages saved since
// (recentPages.at). A delete of the key by compare-and-set over the revision of this process's last
// write, made by the Save whose read failed, does not do it: the key is at the other process's
// write. Here validator a saves p1, p2 and p3, of one charge each, with its byte bound then what
// the 3 pages charge, so the index names p3, p2 and p1; a loads p1 and writes it, and validator b
// loads p3 and writes it (FlushListingValidator), after p1: validator.used must name p1 and then
// p3. Then a's reads of validator.used from the stream's leader fail, and a saves p4: the Save must
// log 1 line at WARN naming validator.used and leave the index naming p4, p1 and p3, p2 evicted, as
// main's LRU, which read p1 and p3, evicted it. a's reads then land, and a saves p5: the Save must
// log nothing at WARN and leave the index naming exactly p5, p4 and p1, in that order (checkpoint
// landed): p3 keeps the place the Save of p4 gave it, behind p1, and is evicted, where main's LRU,
// which read p3 after p1, evicted p1 (the named limit). Then a saves p6: the index must name
// exactly p6, p5 and p4, as main's LRU named them (checkpoint evicted), and a validator started
// after it must load p4's answer (checkpoint kept). Fails with the control whose Save places the
// key's pages whatever the index's revision
// (controls/round12/validator-used-stale-key-placed.patch), and with the control in its place whose
// Save that cannot read the key deletes it by compare-and-set over the revision of its process's
// last write (controls/round12/validator-used-failed-read-deletes-own-write.patch), which the key,
// written since by b, is not at: the Save of p5 places p1 and p3 again, ahead of p4, so the index
// names p5, p3 and p1, p4 evicted, then p6, p5 and p3, and the later validator loads no answer for
// p4, whose read is then a full GET, 1 charged and 1 request, where main's was 0 and 1.
func TestAPageAnotherProcessWroteBeforeAFailedReadOfThePagesUsedIsNotPlacedLate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	logs := &validatorLog{}
	fail := &atomic.Bool{}
	a, b := recencyValidator(t, failingUsedReadsOf(state, fail), logs), recencyValidator(t, state, logs)
	a.maxBytes = savePagesOfOneCharge(t, a, 3)
	p1, p3, p4, p5, p6 := readID(usedPageRead(1)), readID(usedPageRead(3)), readID(usedPageRead(4)), readID(usedPageRead(5)), readID(usedPageRead(6))
	loadPage(t, a, 1)
	FlushListingValidator(ctx, a)
	loadPage(t, b, 3)
	FlushListingValidator(ctx, b)
	if got, want := usedNames(t, raw, a, "after a's and b's writes"), []uint64{p1, p3}; !slices.Equal(got, want) {
		t.Fatalf("UNKNOWN: after a's and b's writes validator.used names %x, want %x: p1, which a wrote, then p3, which b wrote", got, want)
	}
	save := func(page int) []string {
		t.Helper()
		warned := len(logs.warnings())
		if _, err := a.Save(ctx, usedPageRead(page), []byte("page"), 0); err != nil {
			t.Fatalf("UNKNOWN: a's Save of p%d: %v", page, err)
		}
		return logs.warnings()[warned:]
	}

	fail.Store(true)
	if warnings := save(4); len(warnings) != 1 || !strings.Contains(warnings[0], " key="+a.usedKey()+" ") {
		t.Fatalf("UNKNOWN: a's Save of p4 logged %q at WARN, want exactly 1 line naming key=%s: its read of validator.used did not fail", warnings, a.usedKey())
	}
	if got, want := indexPages(t, a), []uint64{p4, p1, p3}; !slices.Equal(got, want) {
		t.Fatalf("UNKNOWN: after a's Save of p4 the index names %x, want %x: the Save did not place p1, which a wrote", got, want)
	}
	fail.Store(false)
	if warnings := save(5); len(warnings) != 0 {
		t.Fatalf("UNKNOWN: a's Save of p5 logged %q at WARN, want nothing: its read of validator.used failed", warnings)
	}
	if got, want := indexPages(t, a), []uint64{p5, p4, p1}; !slices.Equal(got, want) {
		t.Errorf("checkpoint landed: after a's Save of p5 the index names %x, want %x: p5, p4, then p1 and p3 where the Save of p4 put them, p3 evicted; neither goes ahead of p4", got, want)
	}
	save(6)
	if got, want := indexPages(t, a), []uint64{p6, p5, p4}; !slices.Equal(got, want) {
		t.Errorf("checkpoint evicted: after a's Save of p6 the index names %x, want %x, as main's LRU named them", got, want)
	}
	if !keptOn(t, state, 4) {
		t.Errorf("checkpoint kept: a validator started after a's Save of p6 loads no answer for p4: its next read is a full GET, 1 charged, where main's LRU answered 304")
	}
}

// A write of validator.used keeps none of the pages the key names where a Save wrote the index
// after the key's last write (writeUsed): a Save placed them, or left them where the last Save put
// them, since its read of the key failed (recentPages.at), and a write that kept them would put
// them first again at the next Save, ahead of the pages saved since. The writer takes the index's
// revision from its own last write of the index, or reads the index's first key from the stream's
// leader where it has not written the index, or read it so, since it started or last let the hook's
// lease pass (latestIndex). Here validator s saves p1, p2 and p3, of one charge each, so the index
// names p3, p2 and p1, and lets the lease pass (FlushListingValidator); validator a loads p1 and
// writes it: validator.used must name p1. Then a's reads of validator.used from the stream's leader
// fail, and a, with its byte bound what the 3 pages charge, saves p4: the index must name p4, p1
// and p3. a's reads then land. The row's writer, of the same byte bound, then loads p3 and writes
// it: a; a validator started since; or s. validator.used must then name p3 alone (checkpoint
// written). The writer then saves p5: the index must name exactly p5, p3 and p4, in that order, p1
// evicted, as main's LRU, which read p1, saved p4, read p3 and saved p5, named them (checkpoint
// placed), and a validator started after it must load p4's answer (checkpoint kept). Fails, in each
// row, with the control whose write keeps the key's pages whatever the index's revision
// (controls/round12/validator-used-stale-key-carried.patch); in the rows of the validator started
// since and of s, with the control that never reads the index's first key
// (controls/round12/validator-used-index-never-read.patch); and in the row of s, with the control
// that keeps the index's revision known after the lease passes
// (controls/round12/validator-used-index-kept-past-yield.patch): validator.used names p1 and then
// p3, the Save of p5 places p1 again, ahead of p4, so the index names p5, p3 and p1, p4 evicted,
// and the later validator loads no answer for p4, whose read is then a full GET, 1 charged and 1
// request, where main's was 0 and 1.
func TestAWriteOfThePagesUsedLeavesOutThePagesOfAKeyOlderThanTheIndex(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		writer string
	}{
		{name: "the process whose read failed writes next", writer: "a"},
		{name: "a process started since writes next", writer: "started"},
		{name: "a process that let the lease pass writes next", writer: "s"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			state, raw := validatorBucket(t)
			logs := &validatorLog{}
			fail := &atomic.Bool{}
			s, a := recencyValidator(t, state, logs), recencyValidator(t, failingUsedReadsOf(state, fail), logs)
			bound := savePagesOfOneCharge(t, s, 3)
			FlushListingValidator(ctx, s)
			p1, p3, p4, p5 := readID(usedPageRead(1)), readID(usedPageRead(3)), readID(usedPageRead(4)), readID(usedPageRead(5))
			loadPage(t, a, 1)
			FlushListingValidator(ctx, a)
			if got := usedNames(t, raw, a, "after a's write"); !slices.Equal(got, []uint64{p1}) {
				t.Fatalf("UNKNOWN: after a's write validator.used names %x, want %x, p1: the write did not land", got, []uint64{p1})
			}
			fail.Store(true)
			a.maxBytes = bound
			if _, err := a.Save(ctx, usedPageRead(4), []byte("page"), 0); err != nil {
				t.Fatalf("UNKNOWN: a's Save of p4: %v", err)
			}
			if got, want := indexPages(t, a), []uint64{p4, p1, p3}; !slices.Equal(got, want) {
				t.Fatalf("UNKNOWN: after a's Save of p4 the index names %x, want %x: the Save did not place p1, which a wrote", got, want)
			}
			fail.Store(false)

			writer := a
			switch row.writer {
			case "started":
				writer = recencyValidator(t, state, logs)
			case "s":
				writer = s
			}
			writer.maxBytes = bound
			loadPage(t, writer, 3)
			FlushListingValidator(ctx, writer)
			if got, want := usedNames(t, raw, writer, "after the write of p3"), []uint64{p3}; !slices.Equal(got, want) {
				t.Errorf("checkpoint written: after the write of p3 validator.used names %x, want %x, p3 alone: p1, which a's Save of p4 placed, would go first again", got, want)
			}
			if _, err := writer.Save(ctx, usedPageRead(5), []byte("page"), 0); err != nil {
				t.Fatalf("UNKNOWN: the writer's Save of p5: %v", err)
			}
			if got, want := indexPages(t, writer), []uint64{p5, p3, p4}; !slices.Equal(got, want) {
				t.Errorf("checkpoint placed: after the Save of p5 the index names %x, want %x: p5, p3, then p4; p1 evicted, as main's LRU evicted it", got, want)
			}
			if !keptOn(t, state, 4) {
				t.Errorf("checkpoint kept: a validator started after the Save of p5 loads no answer for p4: its next read is a full GET, 1 charged, where main's LRU answered 304")
			}
		})
	}
}

// A Save that fails and whose clean-up writes the index (dropFromIndex) notes again the pages it
// would have placed first, validator.used's included: that write leaves the key older than the
// index, so the next Save places none of the key's pages (recentPages.at), and without the note
// they would keep the places the last Save gave them. Here validator a saves p1, p2 and p3, of one
// charge each, so the index names p3, p2 and p1, loads p1 and writes it (FlushListingValidator):
// validator.used must name p1. Validator v, whose byte bound is what the 3 pages charge and whose
// first index write fails, a write that does not land, loads p2 and saves p4: the Save must answer
// an error, exactly 1 index write must fail, the index must still name p3, p2 and p1,
// validator.used must still hold a's write, and v must note exactly p1 and then p2 (checkpoint
// noted). v then loads p4, which its failed Save withdrew, and saves it again over the revision
// that Load answered, as the client does after the full GET limit C counts: the index must name
// exactly p4, p2 and p1, in that order, p3 evicted, as main's LRU, which read p1 and p2 and then
// saved p4, named them (checkpoint placed), and a validator started after it must load p1's answer,
// so that p1's next read sends its ETag and GitHub answers 304, 0 charged and 1 request, as main's
// did (checkpoint kept). Fails with the control whose failed Save notes again only the pages its
// process noted and has not written
// (controls/round12/validator-failed-save-restores-own-only.patch): v notes p2 alone, the second
// Save of p4 places p2 alone, so the index names p4, p2 and p3, p1 evicted, and the later validator
// loads no answer for p1, whose read is then a full GET, 1 charged and 1 request, where main's was
// 0 and 1.
func TestAFailedSaveWhoseCleanUpWritesTheIndexNotesItsPagesAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	logs := &validatorLog{}
	a := recencyValidator(t, state, logs)
	bound := savePagesOfOneCharge(t, a, 3)
	p1, p2, p3, p4 := readID(usedPageRead(1)), readID(usedPageRead(2)), readID(usedPageRead(3)), readID(usedPageRead(4))
	loadPage(t, a, 1)
	FlushListingValidator(ctx, a)
	written, err := raw.Get(a.usedKey())
	if err != nil {
		t.Fatalf("UNKNOWN: after a's write validator.used reads %v, want the key naming p1: the write did not land", err)
	}
	if got := decodeUsed(written.Value()); !slices.Equal(got, []uint64{p1}) {
		t.Fatalf("UNKNOWN: after a's write validator.used names %x, want %x, p1", got, []uint64{p1})
	}

	var fail atomic.Bool
	var failed atomic.Int64
	handle, err := faultyIndexBucket(state, func(write func() (uint64, error)) (uint64, error) {
		if fail.CompareAndSwap(true, false) {
			failed.Add(1)
			return 0, errLostWriteReply
		}
		return write()
	})(ctx)
	if err != nil {
		t.Fatalf("UNKNOWN: open the handle whose index write fails: %v", err)
	}
	v := recencyValidator(t, handle, logs)
	v.maxBytes = bound
	loadPage(t, v, 2)
	fail.Store(true)
	if _, err := v.Save(ctx, usedPageRead(4), []byte("page"), 0); err == nil || failed.Load() != 1 {
		t.Fatalf("UNKNOWN: v's Save of p4 answered %v, and %d index writes failed; want an error and 1: its index write did not fail", err, failed.Load())
	}
	if got, want := indexPages(t, v), []uint64{p3, p2, p1}; !slices.Equal(got, want) {
		t.Fatalf("UNKNOWN: after v's failed Save of p4 the index names %x, want %x: its clean-up did not write it as it was", got, want)
	}
	if entry, err := raw.Get(v.usedKey()); err != nil || entry.Revision() != written.Revision() {
		t.Fatalf("UNKNOWN: after v's failed Save of p4 validator.used reads %v (%v), want a's write, at revision %d", entry, err, written.Revision())
	}
	v.mu.Lock()
	noted := slices.Clone(v.used)
	v.mu.Unlock()
	if want := []uint64{p1, p2}; !slices.Equal(noted, want) {
		t.Errorf("checkpoint noted: after v's failed Save of p4 v notes %x, want %x: p1, which validator.used names, then p2, which v loaded", noted, want)
	}

	value, withdrawn, err := v.Load(ctx, usedPageRead(4))
	if err != nil || value != nil {
		t.Fatalf("UNKNOWN: v's Load of p4 answered %q at revision %d (%v), want no answer: its failed Save withdrew it", value, withdrawn, err)
	}
	if _, err := v.Save(ctx, usedPageRead(4), []byte("page"), withdrawn); err != nil {
		t.Fatalf("UNKNOWN: v's second Save of p4: %v", err)
	}
	if got, want := indexPages(t, v), []uint64{p4, p2, p1}; !slices.Equal(got, want) {
		t.Errorf("checkpoint placed: after v's second Save of p4 the index names %x, want %x: p4, then p2 and p1, read after p3 was saved; p3 evicted, as main's LRU evicted it", got, want)
	}
	if !keptOn(t, state, 1) {
		t.Errorf("checkpoint kept: a validator started after v's second Save of p4 loads no answer for p1: its next read is a full GET, 1 charged, where main's LRU answered 304")
	}
}

// A process whose write of validator.used before it lets the hook's lease pass fails keeps the
// pages it noted by then before the pages another process reads after the lease passes, at its next
// write or Save (heldGen, heldRev, recentPages.at, writeUsed), as main's LRU, which noted each read
// as it was made, ordered them. Here validator a saves p1, p2 and p3, of one charge each, with its
// byte bound then what the 3 pages charge, so the index names p3, p2 and p1, and lets the lease
// pass (FlushListingValidator), so that it no longer knows the index's revision; validator b loads
// p3 and writes it: validator.used must name p3. a loads p1, and its write before the lease passes
// fails: in one row its read of the index's first key from the stream's leader fails (latestIndex),
// in another its read of validator.used does; it must log 1 line at WARN and leave validator.used
// naming p3. b then loads p2 and writes it: validator.used must name p3 and then p2. a loads p3
// and, in the row that says so, writes it: validator.used must then name p1, p2 and p3, in that
// order. a then saves p4: the index must name exactly p4, p3 and p2, in that order, p1 evicted, as
// main's LRU, which read p3, p1, p2 and p3 in that order and then saved p4, named them (checkpoint
// placed), and a validator started after it must load p2's answer, so that p2's next read sends its
// ETag and GitHub answers 304, 0 charged and 1 request, as main's did (checkpoint kept). Fails, in
// the rows where a saves without a write, with the control whose Save puts the held pages after the
// key's (controls/round12/validator-held-after-the-key-at-save.patch), and, in the row where a
// writes first, with the control whose write does
// (controls/round12/validator-held-after-the-key-at-write.patch): the index names p4, p3 and p1, p2
// evicted, and the later validator loads no answer for p2, whose read is then a full GET, 1 charged
// and 1 request, where main's was 0 and 1. In the last row b loads p2 and then p1 again, so
// validator.used names p3, p2 and p1; a's write must name p2, p1 and p3, the index must name p4,
// p3 and p1, p2 evicted, as main's LRU, which read p3, p1, p2, p1 and p3, named them, and the later
// validator must load p1's answer (readAgain). Fails with the control whose write puts the held
// p1 back first (controls/round13/validator-held-read-again.patch): the write names p1, p2 and p3,
// the index names p4, p3 and p2, and p1's next read is a full GET, 1 charged, where main's was 0.
func TestAFailedWriteBeforeTheLeasePassesKeepsTheOrderOfReads(t *testing.T) {
	t.Parallel()
	index := ListingValidator(nil, "").(*listingValidator).indexKeys(0, 0)
	used := ListingValidator(nil, "").(*listingValidator).usedKey()
	for _, row := range []struct {
		name   string
		failed string
		write  bool
		again  bool
	}{
		{name: "its read of the index fails and it saves", failed: index},
		{name: "its read of validator.used fails and it saves", failed: used},
		{name: "its read of the index fails and it writes, then saves", failed: index, write: true},
		{name: "b reads p1 again, and a writes, then saves", failed: index, write: true, again: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			state, raw := validatorBucket(t)
			logs := &validatorLog{}
			fail := &atomic.Bool{}
			failing := bus.NewKeyValue(failingUsedReads{KeyValue: state.Legacy(), leader: state, key: row.failed, fail: fail}, state.WatchHandle(), state.Streams())
			a, b := recencyValidator(t, failing, logs), recencyValidator(t, state, logs)
			a.maxBytes = savePagesOfOneCharge(t, a, 3)
			FlushListingValidator(ctx, a)
			p1, p2, p3, p4 := readID(usedPageRead(1)), readID(usedPageRead(2)), readID(usedPageRead(3)), readID(usedPageRead(4))
			loadPage(t, b, 3)
			FlushListingValidator(ctx, b)
			if got := usedNames(t, raw, b, "after b's first write"); !slices.Equal(got, []uint64{p3}) {
				t.Fatalf("UNKNOWN: after b's first write validator.used names %x, want %x, p3", got, []uint64{p3})
			}

			loadPage(t, a, 1)
			fail.Store(true)
			warned := len(logs.warnings())
			FlushListingValidator(ctx, a)
			fail.Store(false)
			if warnings := logs.warnings()[warned:]; len(warnings) != 1 {
				t.Fatalf("UNKNOWN: a's write before the lease passed logged %q at WARN, want exactly 1 line: it did not fail", warnings)
			}
			if got := usedNames(t, raw, a, "after a's failed write"); !slices.Equal(got, []uint64{p3}) {
				t.Fatalf("UNKNOWN: after a's failed write validator.used names %x, want %x, p3: the write landed", got, []uint64{p3})
			}
			loadPage(t, b, 2)
			named, written, placed, kept := []uint64{p3, p2}, []uint64{p1, p2, p3}, []uint64{p4, p3, p2}, 2
			if row.again {
				loadPage(t, b, 1)
				named, written, placed, kept = []uint64{p3, p2, p1}, []uint64{p2, p1, p3}, []uint64{p4, p3, p1}, 1
			}
			FlushListingValidator(ctx, b)
			if got := usedNames(t, raw, b, "after b's second write"); !slices.Equal(got, named) {
				t.Fatalf("UNKNOWN: after b's second write validator.used names %x, want %x", got, named)
			}
			loadPage(t, a, 3)
			if row.write {
				FlushListingValidator(ctx, a)
				if got := usedNames(t, raw, a, "after a's write"); !slices.Equal(got, written) {
					t.Errorf("checkpoint written: after a's write validator.used names %x, want %x: the pages in the order of their last reads, a held page b read again at b's place", got, written)
				}
			}
			if _, err := a.Save(ctx, usedPageRead(4), []byte("page"), 0); err != nil {
				t.Fatalf("UNKNOWN: a's Save of p4: %v", err)
			}
			if got := indexPages(t, a); !slices.Equal(got, placed) {
				t.Errorf("checkpoint placed: after a's Save of p4 the index names %x, want %x: p4, p3, then the page read last of the rest; the other evicted, as main's LRU evicted it", got, placed)
			}
			if !keptOn(t, state, kept) {
				t.Errorf("checkpoint kept: a validator started after a's Save of p4 loads no answer for p%d: its next read is a full GET, 1 charged, where main's LRU answered 304", kept)
			}
		})
	}
}

// A process whose write of validator.used before it lets the hook's lease pass fails does not put
// the pages it held (heldGen) ahead of the pages another process's Save placed after that write
// read the key: where the index is later than heldIndex, its next write leaves them out and its
// next Save places none of them (writeUsed, recentPages.at), so they keep the places the last Save
// before them gave them, behind the pages read after them, as main's LRU ordered them. Here
// validator a saves p1, p2 and p3, of one charge each, with its byte bound then what the 3 pages
// charge, so the index names p3, p2 and p1, and lets the lease pass (FlushListingValidator);
// validator b loads p3 and writes it: validator.used must name p3. a loads p1, and its write before
// the lease passes fails: in one row its read of the index's first key from the stream's leader
// fails, in another its read of validator.used does; it must log 1 line at WARN and leave
// validator.used naming p3. b then loads p2 and saves it again over the revision that Load
// answered: the Save must consume validator.used, which then holds no value, and the index must
// name p2 first. a loads p3 and, in the rows that say so, writes it: validator.used must then name
// p3 alone (checkpoint written). a then saves p4: the index must name exactly p4, p3 and p2, in
// that order, p1 evicted, as main's LRU, which read p3, p1, p2 and p3 in that order and then saved
// p4, named them (checkpoint placed), and a validator started after it must load p2's answer, so
// that p2's next read sends its ETag and GitHub answers 304, 0 charged and 1 request, as main's did
// (checkpoint kept). Fails with the control whose failed write takes no later index as a Save's
// (controls/round13/validator-held-after-another-save.patch): the write names p1 and then p3, the
// index names p4, p3 and p1, p2 evicted, and the later validator loads no answer for p2, whose read
// is then a full GET, 1 charged and 1 request, where main's was 0 and 1.
func TestAHeldPageDoesNotGoAheadOfAnotherProcesssSave(t *testing.T) {
	t.Parallel()
	index := ListingValidator(nil, "").(*listingValidator).indexKeys(0, 0)
	used := ListingValidator(nil, "").(*listingValidator).usedKey()
	for _, row := range []struct {
		name   string
		failed string
		write  bool
	}{
		{name: "its read of the index fails and it saves", failed: index},
		{name: "its read of validator.used fails and it saves", failed: used},
		{name: "its read of the index fails and it writes, then saves", failed: index, write: true},
		{name: "its read of validator.used fails and it writes, then saves", failed: used, write: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			state, raw := validatorBucket(t)
			logs := &validatorLog{}
			fail := &atomic.Bool{}
			failing := bus.NewKeyValue(failingUsedReads{KeyValue: state.Legacy(), leader: state, key: row.failed, fail: fail}, state.WatchHandle(), state.Streams())
			a, b := recencyValidator(t, failing, logs), recencyValidator(t, state, logs)
			a.maxBytes = savePagesOfOneCharge(t, a, 3)
			FlushListingValidator(ctx, a)
			p2, p3, p4 := readID(usedPageRead(2)), readID(usedPageRead(3)), readID(usedPageRead(4))
			loadPage(t, b, 3)
			FlushListingValidator(ctx, b)
			if got := usedNames(t, raw, b, "after b's write"); !slices.Equal(got, []uint64{p3}) {
				t.Fatalf("UNKNOWN: after b's write validator.used names %x, want %x, p3", got, []uint64{p3})
			}

			loadPage(t, a, 1)
			fail.Store(true)
			warned := len(logs.warnings())
			FlushListingValidator(ctx, a)
			fail.Store(false)
			if warnings := logs.warnings()[warned:]; len(warnings) != 1 {
				t.Fatalf("UNKNOWN: a's write before the lease passed logged %q at WARN, want exactly 1 line: it did not fail", warnings)
			}
			if got := usedNames(t, raw, a, "after a's failed write"); !slices.Equal(got, []uint64{p3}) {
				t.Fatalf("UNKNOWN: after a's failed write validator.used names %x, want %x, p3: the write landed", got, []uint64{p3})
			}
			value, current, err := b.Load(ctx, usedPageRead(2))
			if err != nil || string(value) != "page" {
				t.Fatalf("UNKNOWN: b's Load of p2 answered %q (%v), want the page, which a Load that finds it notes", value, err)
			}
			if _, err := b.Save(ctx, usedPageRead(2), []byte("page"), current); err != nil {
				t.Fatalf("UNKNOWN: b's Save of p2: %v", err)
			}
			if _, err := raw.Get(used); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("UNKNOWN: after b's Save of p2 validator.used reads %v, want no value: the Save did not consume the key", err)
			}
			if got := indexPages(t, b); len(got) == 0 || got[0] != p2 {
				t.Fatalf("UNKNOWN: after b's Save of p2 the index names %x, want p2 first", got)
			}
			loadPage(t, a, 3)
			if row.write {
				FlushListingValidator(ctx, a)
				if got, want := usedNames(t, raw, a, "after a's write"), []uint64{p3}; !slices.Equal(got, want) {
					t.Errorf("checkpoint written: after a's write validator.used names %x, want %x, p3 alone: p1, read before b's Save placed p2, would go ahead of p2 at the next Save", got, want)
				}
			}
			if _, err := a.Save(ctx, usedPageRead(4), []byte("page"), 0); err != nil {
				t.Fatalf("UNKNOWN: a's Save of p4: %v", err)
			}
			if got, want := indexPages(t, a), []uint64{p4, p3, p2}; !slices.Equal(got, want) {
				t.Errorf("checkpoint placed: after a's Save of p4 the index names %x, want %x: p4, p3, then p2, which b read after a read p1; p1 evicted, as main's LRU evicted it", got, want)
			}
			if !keptOn(t, state, 2) {
				t.Errorf("checkpoint kept: a validator started after a's Save of p4 loads no answer for p2: its next read is a full GET, 1 charged, where main's LRU answered 304")
			}
		})
	}
}

// An index write that answers an error takes the index's revision as unknown (indexKnown), since
// the write may have landed, so that a later write of validator.used reads the index's first key
// from the stream's leader and keeps no page of a key older than the index (latestIndex,
// writeUsed). Here a validator whose writes of validator.used run only when called saves p1, p2 and
// p3, of one charge each, with its byte bound then what the 3 pages charge, so the index names p3,
// p2 and p1; it loads p1 and its timed write (flushUsed) writes it: validator.used must name p1. It
// saves p4, and its index write lands but its reply is lost and the Save's context ends right
// after, so the Save can neither read the index back nor withdraw p4: the Save must answer an
// error, exactly 1 index write must fail, and the index must name p4, p1 and p3. It loads p3 and
// writes it (FlushListingValidator): validator.used must name p3 alone (checkpoint written). It
// saves p5: the index must name exactly p5, p3 and p4, in that order, p1 evicted, as main's LRU,
// which read p1, saved p4, read p3 and saved p5, named them (checkpoint placed), and a validator
// started after it must load p4's answer (checkpoint kept). Fails with the control whose index
// write that answers an error leaves the index's revision known
// (controls/round12/validator-index-unknown-after-a-lost-reply.patch): the write keeps p1,
// validator.used names p1 and then p3, the index names p5, p3 and p1, p4 evicted, and the later
// validator loads no answer for p4, whose read is then a full GET, 1 charged and 1 request, where
// main's was 0 and 1.
func TestAnIndexWriteWhoseReplyIsLostLeavesTheIndexUnknown(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	logs := &validatorLog{}
	var fail atomic.Bool
	var failed atomic.Int64
	var cancelSave context.CancelFunc
	handle, err := faultyIndexBucket(state, func(write func() (uint64, error)) (uint64, error) {
		if !fail.CompareAndSwap(true, false) {
			return write()
		}
		failed.Add(1)
		if _, err := write(); err != nil {
			return 0, err
		}
		cancelSave()
		return 0, errLostWriteReply
	})(ctx)
	if err != nil {
		t.Fatalf("UNKNOWN: open the handle whose index write loses its reply: %v", err)
	}
	v := recencyValidator(t, handle, logs)
	v.maxBytes = savePagesOfOneCharge(t, v, 3)
	p1, p3, p4, p5 := readID(usedPageRead(1)), readID(usedPageRead(3)), readID(usedPageRead(4)), readID(usedPageRead(5))
	loadPage(t, v, 1)
	v.flushUsed()
	if got := usedNames(t, raw, v, "after the timed write"); !slices.Equal(got, []uint64{p1}) {
		t.Fatalf("UNKNOWN: after the timed write validator.used names %x, want %x, p1", got, []uint64{p1})
	}

	saveCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cancelSave = cancel
	fail.Store(true)
	if _, err := v.Save(saveCtx, usedPageRead(4), []byte("page"), 0); err == nil || failed.Load() != 1 {
		t.Fatalf("UNKNOWN: the Save of p4 answered %v, and %d index writes lost their reply; want an error and 1", err, failed.Load())
	}
	if got, want := indexPages(t, v), []uint64{p4, p1, p3}; !slices.Equal(got, want) {
		t.Fatalf("UNKNOWN: after the Save of p4 the index names %x, want %x: its index write did not land", got, want)
	}
	loadPage(t, v, 3)
	FlushListingValidator(ctx, v)
	if got, want := usedNames(t, raw, v, "after the write of p3"), []uint64{p3}; !slices.Equal(got, want) {
		t.Errorf("checkpoint written: after the write of p3 validator.used names %x, want %x, p3 alone: p1, which the Save of p4 placed, would go first again", got, want)
	}
	if _, err := v.Save(ctx, usedPageRead(5), []byte("page"), 0); err != nil {
		t.Fatalf("UNKNOWN: the Save of p5: %v", err)
	}
	if got, want := indexPages(t, v), []uint64{p5, p3, p4}; !slices.Equal(got, want) {
		t.Errorf("checkpoint placed: after the Save of p5 the index names %x, want %x: p5, p3, then p4; p1 evicted, as main's LRU evicted it", got, want)
	}
	if !keptOn(t, state, 4) {
		t.Errorf("checkpoint kept: a validator started after the Save of p5 loads no answer for p4: its next read is a full GET, 1 charged, where main's LRU answered 304")
	}
}

// A Save whose index write answers an error that may have landed, and which can neither read the
// index back nor withdraw its page, does not note again the pages it noted and had not written: it
// keeps them, with published, at a revision just after the index that write was set over (tried),
// so the next Save places them first only where that write did not land (save, placeIndex). Here a
// validator whose writes of validator.used run only when called saves p1, p2 and p3, of one charge
// each, with its byte bound then what the 3 pages charge, so the index names p3, p2 and p1; it
// loads p1 and writes nothing. It saves p4, and its index write lands but its reply is lost and the
// Save's context ends right after: the Save must answer an error, exactly 1 index write must fail,
// and the index must name p4, p1 and p3. It loads p3 and writes it (FlushListingValidator):
// validator.used must name p3 alone (checkpoint written). It saves p5: the index must name exactly
// p5, p3 and p4,
// in that order, p1 evicted, as main's LRU, which read p1, saved p4, read p3 and saved p5, named
// them (checkpoint placed), and a validator started after it must load p4's answer (checkpoint
// kept). Fails with the control whose placeIndex answers no tried revision
// (controls/round13/validator-landed-index-keeps-pages-published.patch): the Save notes p1 again,
// validator.used names p1 and then p3, the index names p5, p3 and p1, p4 evicted, and the later
// validator loads no answer for p4, whose read is then a full GET, 1 charged and 1 request, where
// main's was 0 and 1.
func TestALandedIndexWriteWhoseReplyIsLostDoesNotPlaceItsPagesAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	logs := &validatorLog{}
	var fail atomic.Bool
	var failed atomic.Int64
	var cancelSave context.CancelFunc
	handle, err := faultyIndexBucket(state, func(write func() (uint64, error)) (uint64, error) {
		if !fail.CompareAndSwap(true, false) {
			return write()
		}
		failed.Add(1)
		if _, err := write(); err != nil {
			return 0, err
		}
		cancelSave()
		return 0, errLostWriteReply
	})(ctx)
	if err != nil {
		t.Fatalf("UNKNOWN: open the handle whose index write loses its reply: %v", err)
	}
	v := recencyValidator(t, handle, logs)
	v.maxBytes = savePagesOfOneCharge(t, v, 3)
	p1, p3, p4, p5 := readID(usedPageRead(1)), readID(usedPageRead(3)), readID(usedPageRead(4)), readID(usedPageRead(5))
	loadPage(t, v, 1)

	saveCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cancelSave = cancel
	fail.Store(true)
	if _, err := v.Save(saveCtx, usedPageRead(4), []byte("page"), 0); err == nil || failed.Load() != 1 {
		t.Fatalf("UNKNOWN: the Save of p4 answered %v, and %d index writes lost their reply; want an error and 1", err, failed.Load())
	}
	if got, want := indexPages(t, v), []uint64{p4, p1, p3}; !slices.Equal(got, want) {
		t.Fatalf("UNKNOWN: after the Save of p4 the index names %x, want %x: its index write did not land", got, want)
	}
	loadPage(t, v, 3)
	FlushListingValidator(ctx, v)
	if got, want := usedNames(t, raw, v, "after the write of p3"), []uint64{p3}; !slices.Equal(got, want) {
		t.Errorf("checkpoint written: after the write of p3 validator.used names %x, want %x, p3 alone: p1, which the Save of p4 placed, would go first again", got, want)
	}
	if _, err := v.Save(ctx, usedPageRead(5), []byte("page"), 0); err != nil {
		t.Fatalf("UNKNOWN: the Save of p5: %v", err)
	}
	if got, want := indexPages(t, v), []uint64{p5, p3, p4}; !slices.Equal(got, want) {
		t.Errorf("checkpoint placed: after the Save of p5 the index names %x, want %x: p5, p3, then p4; p1 evicted, as main's LRU evicted it", got, want)
	}
	if !keptOn(t, state, 4) {
		t.Errorf("checkpoint kept: a validator started after the Save of p5 loads no answer for p4: its next read is a full GET, 1 charged, where main's LRU answered 304")
	}
}

// A Save whose read of validator.used, from the stream's leader, fails places the pages its process
// noted and has not written, and those it wrote that no Save placed since (unplaced), alone, and
// the failed read is logged (readUsed). Here readUsed reads the key, which holds nothing, with a
// live context: it must answer no pages and revision 0 and log nothing at WARN; then with a context
// already canceled, so the read fails: it must answer no pages and revision 0 and log exactly 1
// line at WARN naming validator.used. Fails with the control that logs the failed read below WARN
// (controls/round8/validator-used-read-failure-unlogged.patch): it logs no line at WARN.
func TestAFailedReadOfThePagesUsedIsLogged(t *testing.T) {
	t.Parallel()
	state, _ := validatorBucket(t)
	logged := &validatorLog{}
	v := ListingValidator(func(context.Context) (bus.KeyValue, error) { return state, nil }, "").(*listingValidator)
	v.log = logged.logger()
	if pages, revision := v.readUsed(t.Context(), state); pages != nil || revision != 0 || len(logged.warnings()) != 0 {
		t.Fatalf("UNKNOWN: a read of validator.used, which holds nothing, answered %x at revision %d and logged %q at WARN, want none, 0 and no line",
			pages, revision, logged.warnings())
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	pages, revision := v.readUsed(canceled, state)
	if pages != nil || revision != 0 {
		t.Errorf("a failed read of validator.used answered %x at revision %d, want none and 0", pages, revision)
	}
	if warnings := logged.warnings(); len(warnings) != 1 || !strings.Contains(warnings[0], " key="+v.usedKey()+" ") {
		t.Errorf("a failed read of validator.used logged %q at WARN, want exactly 1 line naming key=%s", warnings, v.usedKey())
	}
}

// Limit C for a failed Load (ListingValidator's named limits): a failed validator load gives at
// most 1 charged full GET per page per failed load, and the answer that read saves keeps the page
// for a later listener. Here one page is read by 4 listeners in turn, each started with an empty
// memory, through the client: A, whose Load fails, with the store empty; B, whose Loads work; C,
// whose Load fails, with the store holding A's answer; and D, whose Loads work. A must be asked
// exactly [the page with no If-None-Match, answered 200] and its 1 Save must keep the answer; B
// exactly [the page with A's ETag, answered 304]; C exactly [the page with no If-None-Match,
// answered 200], 1 charged full GET where B's read was free, and its 1 Save must answer an error
// that wraps githubapp.ErrDurableSaveStale and leave the page's first key at its revision; and D
// exactly [the page with the ETag, answered 304]. Each failing listener's Load must fail exactly
// once. Fails with the integrator's control that saves nothing after a failed Load
// (controls/round6/conditional-no-save-after-a-failed-load.patch, in githubapp's conditional.go):
// A keeps nothing, so B's read is a full GET, 1 charged; and with the control that creates a
// page's first key over a kept one (controls/round6/validator-create-over-a-kept-page.patch): C's
// Save replaces A's answer.
func TestAFailedValidatorLoadCostsOneChargedFullGetThenNone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state, raw := validatorBucket(t)
	open := func(context.Context) (bus.KeyValue, error) { return state, nil }
	_, pemText := githubtest.Key(t)
	github := newPagedListing(t, servedPage{cursor: "page", attempts: 100, next: "page-next"})
	listen := func(store githubapp.DurableRead, who string) []pageAsk {
		t.Helper()
		before := len(github.asked())
		if _, err := listingReader(t, pemText, github.server.URL, store).DeliveryPage(ctx, github.server.URL+"/app/hook/deliveries?cursor=page"); err != nil {
			t.Fatalf("%s's read of the page: %v", who, err)
		}
		return github.asked()[before:]
	}
	full := []pageAsk{{cursor: "page", sent: "", status: http.StatusOK}}
	free := []pageAsk{{cursor: "page", sent: `"page"`, status: http.StatusNotModified}}

	a := &failingLoads{DurableRead: ListingValidator(open, "")}
	a.fail.Store(true)
	if got := listen(a, "listener A"); !slices.Equal(got, full) {
		t.Errorf("listener A, whose Load failed, was asked %+v, want %+v", got, full)
	}
	keys, errs := a.saved()
	if a.failures.Load() != 1 || len(keys) != 1 {
		t.Fatalf("UNKNOWN: listener A's Load failed %d times and it saved %d times, want 1 and 1", a.failures.Load(), len(keys))
	}
	if errs[0] != nil {
		t.Errorf("listener A's Save answered %v, want none: the store was empty", errs[0])
	}
	if got := listen(ListingValidator(open, ""), "listener B"); !slices.Equal(got, free) {
		t.Errorf("listener B was asked %+v, want %+v: the answer listener A read after its failed Load was not kept", got, free)
	}
	head := ListingValidator(nil, "").(*listingValidator).pageKeys(readID(keys[0]))(0, 0)
	kept, err := raw.Get(head)
	if err != nil {
		t.Fatalf("read the page's first key: %v", err)
	}

	c := &failingLoads{DurableRead: ListingValidator(open, "")}
	c.fail.Store(true)
	if got := listen(c, "listener C"); !slices.Equal(got, full) {
		t.Errorf("listener C, whose Load failed, was asked %+v, want %+v: 1 charged full GET", got, full)
	}
	_, errs = c.saved()
	if c.failures.Load() != 1 || len(errs) != 1 {
		t.Fatalf("UNKNOWN: listener C's Load failed %d times and it saved %d times, want 1 and 1", c.failures.Load(), len(errs))
	}
	if !errors.Is(errs[0], githubapp.ErrDurableSaveStale) {
		t.Errorf("listener C's Save answered %v, want an error that wraps %q: the store holds A's answer", errs[0], githubapp.ErrDurableSaveStale)
	}
	if now, err := raw.Get(head); err != nil || now.Revision() != kept.Revision() {
		t.Errorf("after listener C the page's first key is %v (%v), want it at A's revision, %d", now, err, kept.Revision())
	}
	if got := listen(ListingValidator(open, ""), "listener D"); !slices.Equal(got, free) {
		t.Errorf("listener D was asked %+v, want %+v", got, free)
	}
}

// D2 at the bucket's TTL (validatorRefreshAge's named limit): a page no listener reads in the 71
// hours between the refresh age and the TTL after its last Save loses its answer, so its next read
// is exactly 1 charged full GET, after which it is kept again; a page read within that time is
// kept. Here time runs 36,000 times faster: the TTL is 7.2 s for 72 hours and the refresh age
// 0.1 s for an hour, and each listener starts with an empty memory. At hour 0 a listener reads
// pages idle and read in full; at hour 23 a listener reads read, and its Load saves it again; at
// hour 84 a listener reads read, then idle, and another listener reads idle. GitHub must be asked
// exactly: idle with no If-None-Match, 200; read with none, 200; read with its ETag, 304; read with
// its ETag, 304; idle with none, 200; idle with its ETag, 304. Hour 84, not 80: the NATS server
// removes an expired value at its next expiry check, which runs at least 250 ms apart, so idle's
// answer, stored at about 0 s, is gone by about 7.55 s; read's, stored again at about 2.3 s, stays
// to about 9.5 s; the reads at 8.4 s are 0.85 s and 1.1 s clear of each. Fails with the control
// that never refreshes (controls/round6/validator-refresh-never-runs.patch): read's answer too is
// gone at hour 84, so its read there is a full GET.
func TestAPageNoListenerReadsFor71HoursIsReadInFullOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const ttl = 7200 * time.Millisecond
	scale := retention / ttl
	at := func(hours time.Duration) time.Duration { return hours * time.Hour / scale }
	kv := ttlBucket(t, "validator_71h", ttl)
	start := time.Now()
	clock := clocktest.New(start)
	store := func() *listingValidator {
		return &listingValidator{open: func(context.Context) (bus.KeyValue, error) { return kv, nil }, key: validatorKey,
			maxPages: validatorPages, maxBytes: validatorBytes, refreshAge: validatorRefreshAge / scale, now: clock.Now}
	}
	_, pemText := githubtest.Key(t)
	github := newPagedListing(t, servedPage{cursor: "idle", attempts: 100, next: "idle-next"}, servedPage{cursor: "read", attempts: 100, next: "read-next"})
	listen := func(hours time.Duration, store githubapp.DurableRead, cursors ...string) {
		t.Helper()
		time.Sleep(time.Until(start.Add(at(hours))))
		clock.Advance(start.Add(at(hours)).Sub(clock.Now()))
		client := listingReader(t, pemText, github.server.URL, store)
		for _, cursor := range cursors {
			if _, err := client.DeliveryPage(ctx, github.server.URL+"/app/hook/deliveries?cursor="+cursor); err != nil {
				t.Fatalf("the read of %s at %d hours: %v", cursor, hours, err)
			}
		}
	}
	saves := &savedAnswers{DurableRead: store()}
	listen(0, saves, "idle", "read")
	kept := saves.all()
	if len(kept) != 2 {
		t.Fatalf("UNKNOWN: the first listener kept %d answers of the 2 pages it read in full", len(kept))
	}
	listen(23, store(), "read")
	time.Sleep(time.Until(start.Add(at(84))))
	checker := store()
	if value, _, _, err := checker.get(ctx, kv, checker.pageKeys(readID(kept[0].key))(0, 0)); err != nil || value != nil {
		t.Fatalf("UNKNOWN: at %s, past the TTL of idle's Save, its first key holds %d bytes (%v): the TTL has not removed it, so the test shows nothing",
			time.Since(start).Round(time.Millisecond), len(value), err)
	}
	listen(84, store(), "read", "idle")
	done := time.Since(start)
	listen(84, store(), "idle")
	want := []pageAsk{
		{cursor: "idle", sent: "", status: http.StatusOK},
		{cursor: "read", sent: "", status: http.StatusOK},
		{cursor: "read", sent: `"read"`, status: http.StatusNotModified},
		{cursor: "read", sent: `"read"`, status: http.StatusNotModified},
		{cursor: "idle", sent: "", status: http.StatusOK},
		{cursor: "idle", sent: `"idle"`, status: http.StatusNotModified},
	}
	if got := github.asked(); !slices.Equal(got, want) {
		if done >= at(92) {
			t.Fatalf("UNKNOWN: GitHub was asked %+v, want %+v, but the reads at hour 84 ended at %s, past hour 92, where read's answer may have expired", got, want, done)
		}
		t.Errorf("GitHub was asked %+v, want %+v: the page read at hour 23 was not kept to hour 84, or the page no listener read for 71 hours cost other than 1 charged full GET", got, want)
	}
}

// errLoadRefused is what failingLoads's Load answers while it fails.
var errLoadRefused = errors.New("the bucket refused the read")

// failingLoads is a DurableRead whose Load, while fail is set, answers errLoadRefused and counts
// the failure, as a store the listener cannot read does, and that keeps the key and the error of
// each Save.
type failingLoads struct {
	githubapp.DurableRead
	fail     atomic.Bool
	failures atomic.Int64
	mu       sync.Mutex
	keys     []string
	errs     []error
}

func (f *failingLoads) Load(ctx context.Context, key string) ([]byte, uint64, error) {
	if f.fail.Load() {
		f.failures.Add(1)
		return nil, 0, errLoadRefused
	}
	return f.DurableRead.Load(ctx, key)
}

func (f *failingLoads) Save(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	revision, err := f.DurableRead.Save(ctx, key, value, last)
	f.mu.Lock()
	f.keys, f.errs = append(f.keys, key), append(f.errs, err)
	f.mu.Unlock()
	return revision, err
}

func (f *failingLoads) saved() ([]string, []error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.keys), slices.Clone(f.errs)
}

// quickUsedEvery is a usedEvery whose write of validator.used starts 10 ms after a Load and has
// githubapp.DurableReadTimeout to end, as a listener's write has (flushDelay).
const quickUsedEvery = githubapp.DurableReadTimeout + 10*time.Millisecond

// awaitUsedWrites waits until v has no write of validator.used pending or running: none is set
// (flush is nil) while usedMu, which a write holds from its start until it has ended or set itself
// to run again (writeNoted), is free. validator.used then holds what v's last write wrote.
func awaitUsedWrites(t *testing.T, v *listingValidator) {
	t.Helper()
	testwait.Eventually(t, "the listener's writes of validator.used to end", func() bool {
		v.usedMu.Lock()
		defer v.usedMu.Unlock()
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.flush == nil
	})
}

// validatorLog is the output of a logger a test gives a validator: the lines slog's text handler
// writes.
type validatorLog struct {
	mu  sync.Mutex
	out bytes.Buffer
}

func (l *validatorLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out.Write(p)
}

func (l *validatorLog) logger() *slog.Logger { return slog.New(slog.NewTextHandler(l, nil)) }

// warnings answers the lines logged at WARN.
func (l *validatorLog) warnings() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var lines []string
	for line := range strings.SplitSeq(l.out.String(), "\n") {
		if strings.Contains(line, " level=WARN ") {
			lines = append(lines, line)
		}
	}
	return lines
}

// faultyIndexBucket opens state with the writes of the index's first key, as a listing validator of
// no hook names it, going through fault (faultyHeadWrites).
func faultyIndexBucket(state bus.KeyValue, fault func(write func() (uint64, error)) (uint64, error)) func(context.Context) (bus.KeyValue, error) {
	index := ListingValidator(nil, "").(*listingValidator).indexKeys(0, 0)
	handle := bus.NewKeyValue(state.Legacy(), faultyHeadWrites{KeyValue: state.WatchHandle(), head: index, fault: fault}, state.Streams())
	return func(context.Context) (bus.KeyValue, error) { return handle, nil }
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

// validatorKeys lists the validator keys raw holds that keep answers or the index: every key under
// validatorKey but validator.used, which a process writes on a timer of its own (flushUsed), so
// that a count of keys does not depend on when that timer ran.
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
		if key == validatorKey || (strings.HasPrefix(key, validatorKey+".") && key != validatorKey+".used") {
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
	_, entries, err := v.readIndex(t.Context(), kv)
	if err != nil {
		t.Fatalf("read the index: %v", err)
	}
	return entries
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

// servedPage is a page pagedListing serves: its cursor; its count of attempts; next, the cursor of
// the page its answer's Link names with rel="next", none where next is empty, as on the listing's
// last page; and short, whether each attempt holds its ID and GUID alone (attemptsJSON).
type servedPage struct {
	cursor   string
	attempts int
	next     string
	short    bool
}

// pagedListing answers the App webhook's listing as GitHub answers a conditional read of it: each
// page under its cursor, with an ETag of its own, the cursor quoted, in full, a 200 with a Link
// that names the page's next page where it has one, and 304 to a request whose If-None-Match names
// that ETag. It keeps, in order, the cursor each request named, the If-None-Match it sent and the
// status it answered.
type pagedListing struct {
	server *httptest.Server
	pages  map[string][]byte
	next   map[string]string
	mu     sync.Mutex
	asks   []pageAsk
}

type pageAsk struct {
	cursor, sent string
	status       int
}

func newPagedListing(t *testing.T, pages ...servedPage) *pagedListing {
	t.Helper()
	g := &pagedListing{pages: map[string][]byte{}, next: map[string]string{}}
	for i, page := range pages {
		g.pages[page.cursor] = attemptsJSON(t, 90_000_000_000+int64(i)*1000, page.attempts, page.short)
		g.next[page.cursor] = page.next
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
		if next := g.next[cursor]; next != "" {
			w.Header().Set("Link", "<"+g.server.URL+"/app/hook/deliveries?cursor="+next+"&per_page=100>; rel=\"next\"")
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

// readPages reads each cursor's page of github's listing through client, in order, and answers the
// requests GitHub was sent for them.
func readPages(t *testing.T, github *pagedListing, client *githubapp.Client, cursors ...string) []pageAsk {
	t.Helper()
	before := len(github.asked())
	for _, cursor := range cursors {
		if _, err := client.DeliveryPage(t.Context(), github.server.URL+"/app/hook/deliveries?cursor="+cursor); err != nil {
			t.Fatalf("the listing's page %s: %v", cursor, err)
		}
	}
	return github.asked()[before:]
}

// fullGets counts, for each page, the requests of asks GitHub answered in full, a 200, which counts
// against the App's rate limit; a 304 does not.
func fullGets(asks []pageAsk) map[string]int {
	full := map[string]int{}
	for _, ask := range asks {
		if ask.status == http.StatusOK {
			full[ask.cursor]++
		}
	}
	return full
}

// savedCursors names each answer saves kept by the cursor of its page, one cursor an answer, in the
// order they were kept, and answers the cursor of each page's ID. It fails the test where saves
// kept other than one answer a cursor.
func savedCursors(t *testing.T, saves *savedAnswers, cursors ...string) map[uint64]string {
	t.Helper()
	kept := saves.all()
	if len(kept) != len(cursors) {
		t.Fatalf("UNKNOWN: %d answers were kept, want %d, one for each of %q", len(kept), len(cursors), cursors)
	}
	named := make(map[uint64]string, len(kept))
	for i, cursor := range cursors {
		named[readID(kept[i].key)] = cursor
	}
	return named
}

// indexCursors answers the cursor of each page v's index names, in the index's order, "?" for a
// page cursors does not name.
func indexCursors(t *testing.T, v *listingValidator, cursors map[uint64]string) []string {
	t.Helper()
	var named []string
	for _, entry := range indexEntries(t, v) {
		cursor, found := cursors[entry.page]
		if !found {
			cursor = "?"
		}
		named = append(named, cursor)
	}
	return named
}

// attemptsJSON is a listing page of count attempts, IDs from first, with the fields GitHub lists
// for each, about 270 bytes of JSON an attempt, so a full page of 100 is over 25 KiB; where short
// is set, each attempt holds its ID and GUID alone, about 70 bytes, so a full page of 100 is under
// 8 KiB.
func attemptsJSON(t *testing.T, first int64, count int, short bool) []byte {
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
	type shortAttempt struct {
		ID   int64  `json:"id"`
		GUID string `json:"guid"`
	}
	at := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	attempts := make([]attempt, count)
	shortened := make([]shortAttempt, count)
	for i := range attempts {
		id := first + int64(i)
		attempts[i] = attempt{ID: id, GUID: fmt.Sprintf("%08x-a1e0-11ec-9d2f-%012x", id%(1<<32), id),
			DeliveredAt: at.Add(-time.Duration(i) * time.Second).Format(time.RFC3339), Duration: 0.27, Status: "OK",
			StatusCode: http.StatusOK, Event: "check_run", Action: "completed", InstallationID: 41_000_000, RepositoryID: 512_000_000}
		shortened[i] = shortAttempt{ID: attempts[i].ID, GUID: attempts[i].GUID}
	}
	var data []byte
	var err error
	if short {
		data, err = json.Marshal(shortened)
	} else {
		data, err = json.Marshal(attempts)
	}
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

// mainCharge is what main's conditional reads charged an answer they kept (main's
// conditionalEntrySize): the capacity main's encodeAnswer gave the encoded answer, which grew an
// empty slice by the answer's length (slices.Grow, the capacity append gives), plus the length of
// the key memory kept it under, plus conditionalEntryBytes, 256, which validatorEntryBytes copies.
// value is the answer as the client saves it (githubapp's packDurable): a format byte, 1, then the
// uvarint length of that key, then the encoded answer, DEFLATE-compressed. It reads value itself,
// not through githubapp, so a charge githubapp answers is checked against main's rule.
func mainCharge(t *testing.T, value []byte) int64 {
	t.Helper()
	if len(value) == 0 || value[0] != 1 {
		t.Fatalf("UNKNOWN: a saved answer is not packed as githubapp's packDurable packs it: it starts %q", value[:min(len(value), 8)])
	}
	keyBytes, n := binary.Uvarint(value[1:])
	if n <= 0 || keyBytes == 0 {
		t.Fatalf("UNKNOWN: a saved answer holds no length of its memory key")
	}
	answer, err := io.ReadAll(flate.NewReader(bytes.NewReader(value[1+n:])))
	if err != nil {
		t.Fatalf("UNKNOWN: unpack a saved answer: %v", err)
	}
	return int64(cap(append([]byte(nil), make([]byte, len(answer))...))) + int64(keyBytes) + validatorEntryBytes
}
