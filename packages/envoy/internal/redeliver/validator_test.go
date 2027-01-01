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

// D2's bound: the listing's validators (ListingValidator) keep at most validatorSlots pages, each
// in at most validatorParts keys, beside one index, however many pages a sweep reads or many sweeps
// over a growing listing save. The page a Save evicts is the one used least recently, so a page a
// sweep loaded since the last Save keeps its slot, and an answer past validatorPartBytes is kept in
// parts and loads back whole. Fails if the keys outgrow the bound, if a Save evicts a page loaded
// since the last Save before one nobody used, or if a kept answer in parts loads back other bytes.
func TestTheListingValidatorsKeepABoundedCountOfKeys(t *testing.T) {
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
	store := ListingValidator(func(context.Context) (bus.KeyValue, error) { return state, nil }, "")
	read := func(page int) string {
		return "app\x00application/vnd.github+json\x00https://api.github.com/app/hook/deliveries?cursor=v1_" + strconv.Itoa(page) + "&per_page=100"
	}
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
	const bound = 1 + validatorSlots*validatorParts
	large := make([]byte, 600<<10)
	if _, err := rand.Read(large); err != nil {
		t.Fatalf("random bytes: %v", err)
	}
	save(0, large)
	if got := load(0); !bytes.Equal(got, large) {
		t.Fatalf("page 0, kept in parts, loaded back %d bytes, want the %d saved", len(got), len(large))
	}
	for page := 1; page < validatorSlots-1; page++ {
		save(page, []byte("page "+strconv.Itoa(page)))
	}
	if got := load(0); !bytes.Equal(got, large) {
		t.Fatalf("UNKNOWN: page 0 loaded back %d bytes before the slots filled, want the %d saved", len(got), len(large))
	}
	for page := validatorSlots - 1; page <= validatorSlots+8; page++ {
		save(page, []byte("page "+strconv.Itoa(page)))
	}
	if got := load(1); got != nil {
		t.Errorf("page 1, used least recently, still loads %q after %d later pages took every slot", got, validatorSlots)
	}
	if got := load(0); !bytes.Equal(got, large) {
		t.Errorf("page 0, loaded since the Save before the slots filled, lost its slot to a newer page: it loads %d bytes, want the %d saved", len(got), len(large))
	}
	if got, want := load(validatorSlots+8), "page "+strconv.Itoa(validatorSlots+8); string(got) != want {
		t.Errorf("the newest page loads %q, want %q", got, want)
	}
	if got, want := keys(), 1+validatorSlots+2; got != want {
		t.Errorf("the bucket holds %d validator keys, want %d: the index, %d slots and page 0's 2 later parts", got, want, validatorSlots)
	}
	for page := validatorSlots + 9; page < 6*validatorSlots; page++ {
		save(page, []byte("page "+strconv.Itoa(page)))
		if got := keys(); got > bound {
			t.Fatalf("after page %d the bucket holds %d validator keys, past the bound of %d", page, got, bound)
		}
	}
}
