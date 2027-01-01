package redeliver

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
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
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	state, err := OpenState(ctx, conn, js, 1)
	if err != nil {
		t.Fatalf("open the redelivery bucket: %v", err)
	}
	raw, err := js.KeyValue(bus.WebhookRedeliveryBucket)
	if err != nil {
		t.Fatalf("open the bucket's keys: %v", err)
	}
	keys := func() int {
		t.Helper()
		listed, err := raw.Keys()
		if errors.Is(err, nats.ErrNoKeysFound) {
			return 0
		}
		if err != nil {
			t.Fatalf("list the bucket's keys: %v", err)
		}
		count := 0
		for _, key := range listed {
			if key == validatorKey || strings.HasPrefix(key, validatorKey+".") {
				count++
			}
		}
		return count
	}
	read := func(page int) string {
		return "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?cursor=v1_" + strconv.Itoa(page) + "&per_page=100"
	}
	store := ListingValidator(func(context.Context) (bus.KeyValue, error) { return state, nil }, "").(*listingValidator)
	save := func(page int, value []byte) {
		t.Helper()
		if _, err := store.Save(ctx, read(page), value); err != nil {
			t.Fatalf("save page %d: %v", page, err)
		}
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
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	const ttl, refreshAge = 3 * time.Second, time.Second
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: "validator_ttl", History: 1, TTL: ttl}); err != nil {
		t.Fatalf("create a bucket with a %s TTL: %v", ttl, err)
	}
	kv, err := bus.OpenKeyValue(ctx, conn, js, "validator_ttl")
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	store := &listingValidator{open: func(context.Context) (bus.KeyValue, error) { return kv, nil }, key: validatorKey,
		maxPages: validatorPages, maxBytes: validatorBytes, refreshAge: refreshAge, now: time.Now}
	read := "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?per_page=100"
	if _, err := store.Save(ctx, read, []byte("page")); err != nil {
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
