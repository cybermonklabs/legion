package legionagents_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOwedWakeRecordsAreWrittenOverTheirRevisionAndListedApartFromTheEntries(t *testing.T) {
	t.Parallel()
	r := openRegistry(t)
	ctx := testwait.Context(t)
	if _, err := r.store.Put(ctx, agent("infra", "INFRA-8448", "tester", "ses_owed_beside", "2026-10-26T03:15:00Z")); err != nil {
		t.Fatalf("write an entry: %v", err)
	}
	for _, key := range []string{"session.ses_owed_beside", "wake.", "wake"} {
		if _, err := r.store.PutOwed(ctx, key, []byte(`{}`), 0); !errors.Is(err, legionagents.ErrInvalid) {
			t.Errorf("an owed-wake write under %q answered %v, want ErrInvalid", key, err)
		}
	}
	const key = legionagents.OwedPrefix + "a1"
	if value, revision, err := r.store.Owed(ctx, key); err != nil || revision != 0 || value != nil {
		t.Fatalf("an absent record read as %q at %d (%v), want nothing at revision 0", value, revision, err)
	}
	first, err := r.store.PutOwed(ctx, key, []byte(`{"wakes":[1]}`), 0)
	if err != nil {
		t.Fatalf("create the record: %v", err)
	}
	if _, err := r.store.PutOwed(ctx, key, []byte(`{"wakes":[2]}`), 0); !bus.IsCASConflict(err) {
		t.Errorf("a second create answered %v, want a revision conflict", err)
	}
	second, err := r.store.PutOwed(ctx, key, []byte(`{"wakes":[1,2]}`), first)
	if err != nil {
		t.Fatalf("update the record over its revision: %v", err)
	}
	if _, err := r.store.PutOwed(ctx, key, []byte(`{"wakes":[3]}`), first); !bus.IsCASConflict(err) {
		t.Errorf("an update over the overtaken revision answered %v, want a revision conflict", err)
	}
	var listed []string
	if err := r.store.EachOwed(ctx, func(key string, value []byte, revision uint64) error {
		listed = append(listed, key+"="+string(value))
		return nil
	}); err != nil {
		t.Fatalf("list the owed records: %v", err)
	}
	if want := []string{key + `={"wakes":[1,2]}`}; !slices.Equal(listed, want) {
		t.Errorf("the owed records listed %q, want %q and no entry", listed, want)
	}
	if err := r.store.DeleteOwed(ctx, key, first); !bus.IsCASConflict(err) {
		t.Errorf("a delete at the overtaken revision answered %v, want a revision conflict", err)
	}
	if err := r.store.DeleteOwed(ctx, key, second); err != nil {
		t.Fatalf("delete the record at its revision: %v", err)
	}
	if _, revision, err := r.store.Owed(ctx, key); err != nil || revision != 0 {
		t.Fatalf("the deleted record read at revision %d (%v), want none", revision, err)
	}
	if _, err := r.store.PutOwed(ctx, key, []byte(`{"wakes":[4]}`), 0); err != nil {
		t.Fatalf("create the record again after its delete: %v", err)
	}
}
