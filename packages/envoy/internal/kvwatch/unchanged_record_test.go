package kvwatch_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

var errUndecodable = errors.New("undecodable value")

type decodeCounter struct {
	decoded []string
	removed []string
}

func (d *decodeCounter) rows(entryAlone bool) kvwatch.Rows[string] {
	return kvwatch.Rows[string]{
		DecodesEntryAlone: entryAlone,
		Decode: func(entry kvwatch.Entry) (string, bool, error) {
			value := string(entry.Value)
			d.decoded = append(d.decoded, value)
			if value == "undecodable" {
				return "", false, errUndecodable
			}
			return value, value != "not kept", nil
		},
		Removed: func(_, value string) { d.removed = append(d.removed, value) },
	}
}

// TestARereadDecodesARecordAgainUnlessTheCopyHoldsItsDecodedValue: a first read delivers one record at
// revision 7, something happens to the copy, and a second read delivers one entry of the same key. Only
// a put of the revision and time that the copy decoded its value from is not decoded again.
func TestARereadDecodesARecordAgainUnlessTheCopyHoldsItsDecodedValue(t *testing.T) {
	t.Parallel()
	stored := time.Date(2026, 12, 30, 6, 0, 0, 0, time.UTC)
	record := func(value string, revision uint64, created time.Time) kvwatch.Entry {
		return kvwatch.Entry{Key: "K", Value: []byte(value), Revision: revision, Created: created, Op: kvwatch.OpPut}
	}
	marker := func(op kvwatch.Op, revision uint64) kvwatch.Entry {
		return kvwatch.Entry{Key: "K", Revision: revision, Created: stored, Op: op}
	}
	first := record("first", 7, stored)
	_, kv := bucket(t, testnats.URL(t))
	for _, row := range []struct {
		name           string
		decodesByState bool
		first          kvwatch.Entry
		between        func(*testing.T, *kvwatch.Copy[string], *kvwatch.Watcher)
		read           kvwatch.Read
		second         kvwatch.Entry
		decoded        []string
		removed        []string
		held           string
		fence          uint64
		err            error
	}{
		{name: "the same record", first: first, second: first, held: "first", fence: 7},
		{
			name: "the same record in a cache that decodes by more than the entry", decodesByState: true,
			first: first, second: first, decoded: []string{"first"}, held: "first", fence: 7,
		},
		{
			name: "a recreated bucket's record at the same revision", first: first, read: kvwatch.Read{Epoch: 1, Recreated: true},
			second: record("new bucket", 7, stored), decoded: []string{"new bucket"}, held: "new bucket", fence: 7,
		},
		{
			name: "a recreated bucket's record at a lower revision", first: first, read: kvwatch.Read{Epoch: 1, Recreated: true},
			second: record("new bucket", 2, stored.Add(time.Minute)), decoded: []string{"new bucket"}, held: "new bucket", fence: 2,
		},
		{
			name: "another record at the same revision, as a restored stream can hold", first: first,
			second: record("restored", 7, stored.Add(time.Minute)), decoded: []string{"restored"}, held: "restored", fence: 7,
		},
		{
			name: "a key that Remove took out", first: first,
			between: func(_ *testing.T, copied *kvwatch.Copy[string], _ *kvwatch.Watcher) { copied.Remove("K") },
			second:  first, decoded: []string{"first"}, held: "first", fence: 7,
		},
		{
			name: "a key that Forget took out", first: first,
			between: func(_ *testing.T, copied *kvwatch.Copy[string], _ *kvwatch.Watcher) { copied.Forget("K") },
			second:  first, decoded: []string{"first"}, held: "first", fence: 7,
		},
		{
			name: "a record that Decode does not keep", first: record("not kept", 7, stored),
			second: record("not kept", 7, stored), decoded: []string{"not kept"}, fence: 7,
		},
		{
			name: "a record that Decode cannot read", first: record("undecodable", 7, stored),
			second: record("undecodable", 7, stored), decoded: []string{"undecodable"}, fence: 7, err: errUndecodable,
		},
		{
			name: "the cache's own Put at the same revision", first: first,
			between: func(t *testing.T, copied *kvwatch.Copy[string], w *kvwatch.Watcher) {
				t.Helper()
				if outcome := copied.Put(w, w.Epoch(), "K", "put", 7); outcome != kvwatch.Applied {
					t.Fatalf("Put at the held revision came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
				}
			},
			second: first, decoded: []string{"first"}, held: "first", fence: 7,
		},
		{
			name: "the cache's own Put of a record stored at the zero of Unix time", first: record("first", 7, time.Unix(0, 0)),
			between: func(t *testing.T, copied *kvwatch.Copy[string], w *kvwatch.Watcher) {
				t.Helper()
				if outcome := copied.Put(w, w.Epoch(), "K", "put", 7); outcome != kvwatch.Applied {
					t.Fatalf("Put at the held revision came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
				}
			},
			second: record("first", 7, time.Unix(0, 0)), decoded: []string{"first"}, held: "first", fence: 7,
		},
		{
			name: "a lower revision", first: first,
			second: record("older", 6, stored), held: "first", fence: 7,
		},
		{
			name: "a higher revision", first: first,
			second: record("newer", 8, stored), decoded: []string{"newer"}, held: "newer", fence: 8,
		},
		{
			name: "a delete marker", first: first,
			second: marker(kvwatch.OpDelete, 8), removed: []string{"first"}, fence: 8,
		},
		{
			name: "a delete marker at the held revision", first: first,
			second: marker(kvwatch.OpDelete, 7), removed: []string{"first"}, fence: 7,
		},
		{
			name: "a purge marker", first: first,
			second: marker(kvwatch.OpPurge, 8), removed: []string{"first"}, fence: 8,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := kvwatch.New("test cache", kv, newSeen())
			counter := &decodeCounter{}
			copied := kvwatch.NewCopy(counter.rows(!row.decodesByState))
			copied.BeginRead(kvwatch.Read{})
			_ = copied.Delivered(row.first)
			copied.CompleteRead()
			if row.between != nil {
				row.between(t, &copied, w)
			}
			counter.decoded, counter.removed = nil, nil

			copied.BeginRead(row.read)
			if err := copied.Delivered(row.second); !errors.Is(err, row.err) {
				t.Fatalf("the second read's delivery: %v, want %v", err, row.err)
			}
			copied.CompleteRead()

			if !slices.Equal(counter.decoded, row.decoded) {
				t.Errorf("the second read decoded %q, want %q", counter.decoded, row.decoded)
			}
			if !slices.Equal(counter.removed, row.removed) {
				t.Errorf("the second read removed %q, want %q", counter.removed, row.removed)
			}
			if held, kept := copied.Get("K"); held != row.held || kept != (row.held != "") {
				t.Errorf("after the second read K = %q, held %v; want %q", held, kept, row.held)
			}
			if fence := copied.FenceFor(row.read.Epoch, "K"); fence != row.fence {
				t.Errorf("after the second read K's fence is at %d, want %d", fence, row.fence)
			}
		})
	}
}
