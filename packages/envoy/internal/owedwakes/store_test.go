package owedwakes_test

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/owedwakes"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOwedWakeRecordsAreWrittenOverTheirRevisionInABucketThatAgesThemOut(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	const maxAge = 73 * time.Hour
	store, err := owedwakes.Open(ctx, conn, 1, maxAge, slog.Default())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo("KV_" + bus.OwedWakeBucket)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	if info.Config.MaxAge != maxAge {
		t.Errorf("the bucket keeps a record %s, want %s", info.Config.MaxAge, maxAge)
	}
	for _, key := range []string{"wake.a1", "session.x", "A1B2C3D4E5F60718293A4B5C6D7E8F90", ""} {
		if _, err := store.Put(ctx, key, []byte(`{}`), 0); !errors.Is(err, owedwakes.ErrInvalidKey) {
			t.Errorf("a write under %q answered %v, want ErrInvalidKey", key, err)
		}
	}
	key := fmt.Sprintf("%032x.%032x", 0xa1, 0xb2)
	if value, revision, err := store.Get(ctx, key); err != nil || revision != 0 || value != nil {
		t.Fatalf("an absent record read as %q at %d (%v), want nothing at revision 0", value, revision, err)
	}
	first, err := store.Put(ctx, key, []byte(`{"wakes":[1]}`), 0)
	if err != nil {
		t.Fatalf("create the record: %v", err)
	}
	if _, err := store.Put(ctx, key, []byte(`{"wakes":[2]}`), 0); !bus.IsCASConflict(err) {
		t.Errorf("a second create answered %v, want a revision conflict", err)
	}
	second, err := store.Put(ctx, key, []byte(`{"wakes":[1,2]}`), first)
	if err != nil {
		t.Fatalf("update the record over its revision: %v", err)
	}
	if _, err := store.Put(ctx, key, []byte(`{"wakes":[3]}`), first); !bus.IsCASConflict(err) {
		t.Errorf("an update over the overtaken revision answered %v, want a revision conflict", err)
	}
	var listed []string
	if err := store.Each(ctx, ">", func(key string, value []byte, revision uint64) error {
		listed = append(listed, key+"="+string(value))
		return nil
	}); err != nil {
		t.Fatalf("list the records: %v", err)
	}
	if want := []string{key + `={"wakes":[1,2]}`}; !slices.Equal(listed, want) {
		t.Errorf("the records listed %q, want %q", listed, want)
	}
	if err := store.Delete(ctx, key, first); !bus.IsCASConflict(err) {
		t.Errorf("a delete at the overtaken revision answered %v, want a revision conflict", err)
	}
	if err := store.Delete(ctx, key, second); err != nil {
		t.Fatalf("delete the record at its revision: %v", err)
	}
	if _, revision, err := store.Get(ctx, key); err != nil || revision != 0 {
		t.Fatalf("the deleted record read at revision %d (%v), want none", revision, err)
	}
}
