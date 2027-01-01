package redeliver

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"strconv"
	"strings"
	"testing"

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
