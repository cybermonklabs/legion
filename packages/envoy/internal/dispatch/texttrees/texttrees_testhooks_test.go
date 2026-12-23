//go:build testhooks

package texttrees_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// A tree stored at one display parser version is not read at another: a build whose reading of a
// text has changed reads every text again rather than serving a tree the build before it made.
func TestATreeStoredAtOneVersionIsNotReadAtAnother(t *testing.T) {
	ctx := context.Background()
	table := texttrees.New(storetest.Open(t).Pool)
	const text = "A tree the version before this one stored."
	if err := table.Store(ctx, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("store at this version: %v", err)
	}
	restore := pmdoc.SetDisplayTreeVersionForTest(pmdoc.DisplayTreeVersion + 1)
	defer restore()
	stored, err := table.ReadKeys(ctx, []texttrees.Key{keyOf(text, pmdoc.DisplayLatest)})
	if err != nil {
		t.Fatalf("read at the next version: %v", err)
	}
	if len(stored) != 0 {
		t.Fatalf("the read at version %d answered the tree stored at %d",
			pmdoc.DisplayTreeVersionNow(), pmdoc.DisplayTreeVersion)
	}
	// The next version stores its own reading beside the one before it, which stays where it is.
	if err := table.Store(ctx, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("store at the next version: %v", err)
	}
	if stored, err = table.ReadKeys(ctx, []texttrees.Key{keyOf(text, pmdoc.DisplayLatest)}); err != nil {
		t.Fatalf("read the next version's row: %v", err)
	}
	if len(stored) != 1 {
		t.Errorf("the read at version %d answered %d rows, want its own", pmdoc.DisplayTreeVersionNow(), len(stored))
	}
	restore()
	if stored, err = table.ReadKeys(ctx, []texttrees.Key{keyOf(text, pmdoc.DisplayLatest)}); err != nil {
		t.Fatalf("read this version's row again: %v", err)
	}
	if len(stored) != 1 {
		t.Errorf("the row stored at version %d is gone after the next version stored its own", pmdoc.DisplayTreeVersion)
	}
}

// A tree stored at display parser version 4, which read an address written after `](` on past its
// `)` and so held an email typed straight after that `)` as text, is not served at this build's
// version: the text is read again, and the email is the link this build's reading makes of it
// (text.DispatchSpans ends such an address at its `)`).
func TestATreeStoredBeforeALinkAddressEndedAtItsParenthesisIsReadAgain(t *testing.T) {
	ctx := context.Background()
	table := texttrees.New(storetest.Open(t).Pool)
	const text = `Mail \[w](dispatch://ACME-1)me@example.com now.`
	key := keyOf(text, pmdoc.DisplayLatest)
	old := json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[` +
		`{"type":"text","text":"Mail [w](dispatch://ACME-1)me@example.com now."}]}]}`)
	restore := pmdoc.SetDisplayTreeVersionForTest(4)
	err := table.StoreModeTrees(ctx, []texttrees.ModeTree{{Key: key, Tree: old}})
	restore()
	if err != nil {
		t.Fatalf("store the tree version 4 read: %v", err)
	}
	stored, err := table.ReadKeys(ctx, []texttrees.Key{key})
	if err != nil {
		t.Fatalf("read at version %d: %v", pmdoc.DisplayTreeVersion, err)
	}
	if len(stored) != 0 {
		t.Fatalf("the read at version %d answered the tree stored at version 4: %s", pmdoc.DisplayTreeVersion, stored[key])
	}
	reading := pmdoc.DisplayJSON(text, pmdoc.DisplayLatest)
	if !bytes.Contains(reading, []byte(`"href":"mailto:me@example.com"`)) {
		t.Fatalf("this build reads %q as\n\t%s\nwhich links no email", text, reading)
	}
	if err := table.Store(ctx, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("store at version %d: %v", pmdoc.DisplayTreeVersion, err)
	}
	if stored, err = table.ReadKeys(ctx, []texttrees.Key{key}); err != nil {
		t.Fatalf("read this version's row: %v", err)
	}
	if got := stored[key]; !bytes.Equal(got, reading) {
		t.Errorf("the tree stored at version %d is\n\t%s\nwant\n\t%s", pmdoc.DisplayTreeVersion, got, reading)
	}
}

// A store at a version no partition covers makes text_trees_v<N> and lands there.
func TestAStoreAtAVersionWithNoPartitionMakesItAndLandsThere(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersion + 5
	restore := pmdoc.SetDisplayTreeVersionForTest(version)
	defer restore()
	const text = "A text read at a version nothing has stored yet."
	if err := texttrees.New(database.Pool).Store(ctx, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("store at version %d: %v", version, err)
	}
	if table, held := partitionOf(t, database, text, pmdoc.DisplayLatest, version); !held || table != fmt.Sprintf("text_trees_v%d", version) {
		t.Errorf("the row landed in %q (held %t), want text_trees_v%d", table, held, version)
	}
}
