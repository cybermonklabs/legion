package store

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

type fakeRemote struct {
	mu      sync.Mutex
	entries map[string][]byte
	corrupt bool
}

func (f *fakeRemote) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		f.entries[r.URL.Path] = body
	case http.MethodGet:
		body, ok := f.entries[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if f.corrupt {
			body = bytes.Replace(body, []byte("summary"), []byte("summarY"), 1)
		}
		_, _ = w.Write(body)
	}
}

func TestEachStoreGivesBackWhatItWasGiven(t *testing.T) {
	ctx := context.Background()
	fake := &fakeRemote{entries: map[string][]byte{}}
	server := httptest.NewServer(fake)
	defer server.Close()
	stores := map[string]Store{"memory": NewMemory(), "directory": Dir(t.TempDir()), "remote": NewRemote(server.URL)}
	key, other := Key("record", "a"), Key("record", "b")
	for name, st := range stores {
		if _, ok, err := st.Get(ctx, key); ok || err != nil {
			t.Fatalf("%s: an empty store answered %v, %v", name, ok, err)
		}
		if err := st.Put(ctx, key, []byte("summary")); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, ok, err := st.Get(ctx, key)
		if err != nil || !ok || string(got) != "summary" {
			t.Fatalf("%s: got %q, %v, %v", name, got, ok, err)
		}
		if _, ok, _ := st.Get(ctx, other); ok {
			t.Fatalf("%s: a record came back under another key", name)
		}
	}
	if len(fake.entries) != 1 {
		t.Fatalf("the remote holds %d entries, want one: a read or a write of a record is one request", len(fake.entries))
	}
	fake.corrupt = true
	if got, ok, err := stores["remote"].Get(ctx, key); ok || err == nil {
		t.Fatalf("an entry that came back with other bytes was read as %q", got)
	}
}

// An entry that the old form of a record left in the store, or that was cut or is no record at all,
// is an error and not a record: a record read from it could have any bytes.
func TestAnEntryOfAnotherFormIsNoRecord(t *testing.T) {
	ctx := context.Background()
	value := []byte("summary")
	// The old form: the entry names the record's blob and does not hold its bytes.
	var digest, file, old []byte
	digest = protowire.AppendTag(digest, 1, protowire.BytesType)
	digest = protowire.AppendString(digest, hashOf(value))
	digest = protowire.AppendTag(digest, 2, protowire.VarintType)
	digest = protowire.AppendVarint(digest, uint64(len(value)))
	file = protowire.AppendTag(file, 1, protowire.BytesType)
	file = protowire.AppendString(file, outputName)
	file = protowire.AppendTag(file, 2, protowire.BytesType)
	file = protowire.AppendBytes(file, digest)
	old = protowire.AppendTag(old, 2, protowire.BytesType)
	old = protowire.AppendBytes(old, file)
	whole := actionResult(value)
	entries := map[string][]byte{
		"the old form":            old,
		"a cut entry":             whole[:len(whole)-3],
		"bytes of no entry":       []byte("summary"),
		"an empty entry":          {},
		"a digest of other bytes": bytes.Replace(whole, []byte(hashOf(value)), []byte(hashOf([]byte("other"))), 1),
	}
	for name, entry := range entries {
		key := Key("record", name)
		fake := &fakeRemote{entries: map[string][]byte{"/ac/" + key: entry}}
		server := httptest.NewServer(fake)
		got, ok, err := NewRemote(server.URL).Get(ctx, key)
		server.Close()
		if ok || err == nil {
			t.Errorf("%s: read as the record %q, %v, %v", name, got, ok, err)
		}
	}
}

func TestKeyKeepsPartsApart(t *testing.T) {
	if Key("ab", "c") == Key("a", "bc") {
		t.Fatal("two lists of parts with the same bytes share a key")
	}
	if Key("ab", "c") != Key("ab", "c") {
		t.Fatal("one list of parts has two keys")
	}
}
