//go:build !race

// The decode cap is 1 << 20 items, which a document cannot shrink below under the race detector.
// This regression runs in envoy-go's race-impossible unit beside the other full-size ones.

package docs

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The record step refuses a write whose live state ygo could not decode in one update
// (refuseUndecodable), a step no trial reaches. Each passing trial's write is weighed as the record
// step weighs it, against the request's room (refuseRetryPastDecodeCap), so on a document a few
// items below the cap a refusal names no anchor whose retry the cap refuses, and gives that
// refusal as the anchor's cause. On the same document far below the cap the anchor is named, and
// its retry is taken.
func TestPlacementAdviceNamesNoAnchorWhoseRetryPassesTheDecodeCap(t *testing.T) {
	// Not parallel: the near-cap document holds about a million CRDT items.
	for _, nearCap := range []bool{false, true} {
		t.Run(fmt.Sprintf("near_cap_%t", nearCap), func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			document := createDocument(t, database, "")
			seeder := New(testServiceDeps(database))
			seeder.SetFormGate(formKept)
			seedServiceText(t, seeder, document, ":::requirement{#r1}\nRule.\n:::")
			if err := seeder.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			// The retry writes a heading and as many paragraphs as the margin, several items each,
			// so it adds more items than the margin leaves below the cap.
			const margin = 32
			if nearCap {
				versioned := NewPgVersioned(database)
				fill := maxUpdateItems - margin - loadDocument(t, versioned, document).Doc.StructCount()
				// Each entry of a map no reader reads is one item, so the stored state reaches the
				// margin below the cap without the walks a tree of that size costs.
				if err := AppendStoredChangeForTest(ctx, database, document, func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
					filler := transaction.GetMap("decode-cap-filler")
					for entry := range fill {
						filler.Set(transaction, strconv.Itoa(entry), true)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				loaded := loadDocument(t, versioned, document)
				if count := loaded.Doc.StructCount(); count != maxUpdateItems-margin {
					t.Fatalf("the stored document holds %d items, want %d", count, maxUpdateItems-margin)
				}
				if ceiling := structCeiling(loaded.Doc); ceiling > maxUpdateItems {
					t.Fatalf("the fixture is past the cap before any write: %d structs", ceiling)
				}
			}
			service := newTestServiceOnTo(t, database, nil)
			// A settlement would write the document while the test reads it.
			service.settle = time.Hour
			prior := liveTree(t, service, document)
			actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
			ops := []model.EditOp{{Op: "insert", After: "Rule.", Markdown: "## H\n\n" + strings.Repeat("More.\n\n", margin)}}
			_, err := joinedApplyOps(service, document, ops, actor, nil)
			var placement *ErrInsertDoesNotFit
			if !errors.As(err, &placement) || !strings.Contains(err.Error(), "operation 0:") {
				t.Fatalf("the refused insert = %T %v, want INSERT_DOES_NOT_FIT at operation 0", err, err)
			}
			if !liveTree(t, service, document).Equal(prior) {
				t.Fatal("a refused edit changed the document")
			}
			offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1)
			for _, anchor := range offered {
				retry := slices.Clone(ops)
				retry[0].After = ""
				if anchor[1] == "before" {
					retry[0].Before = "block:" + anchor[2]
				} else {
					retry[0].After = "block:" + anchor[2]
				}
				if _, err := joinedApplyOps(service, document, retry, actor, nil); err != nil {
					t.Fatalf("the identical batch at the named anchor %s was refused: %v", anchor[0], err)
				}
			}
			if nearCap && (len(offered) != 0 || !IsTooLarge(placement.OutsideRefused)) {
				t.Fatalf("the refusal offers %v with the cause %v, want no anchor and the decode cap's refusal: %v", offered, placement.OutsideRefused, err)
			}
			if !nearCap && len(offered) != 1 {
				t.Fatalf("the refusal offers %v, want the requirement's holder anchor: %v", offered, err)
			}
		})
	}
}

// A placement retry is weighed as the record step weighs a write: against the room the request's
// fork was read from (refuseRetryPastDecodeCap). A room whose keystrokes each stay a struct counts
// far more than its decoded fork, so a retry the fork's count clears can still carry the room past
// the decode cap, where the record step would refuse it once made. The retry is refused there too,
// so a refusal names no anchor whose retry the record step refuses. Well short of the cap the same
// retry passes both.
func TestAPlacementRetryIsWeighedAgainstTheRoomAtTheDecodeCap(t *testing.T) {
	// Not parallel: a row holds a room of about a million structs and decoded copies of it.
	retried, err := pmdoc.Parse("## H\n\n" + strings.Repeat("More.\n\n", 200))
	if err != nil {
		t.Fatalf("parse the retry's document: %v", err)
	}
	valid, err := pmdoc.ValidateDocument(retried, "the retry")
	if err != nil {
		t.Fatalf("validate the retry's document: %v", err)
	}
	held := &pmdoc.Node{Type: "doc"}
	for _, test := range []struct {
		name          string
		structs, runs int
		refused       bool
	}{
		{"past the cap on the room, within it on the fork", maxUpdateItems - 100, 30_000, true},
		{"well short of the cap", 2_000, 1_000, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			live := typedRoom(t, test.structs, test.runs)
			service := &Service{}
			write, fork, _ := liveWriteOn(t, live, func(*crdt.Doc) {})
			retryErr := service.refuseRetryPastDecodeCap(write, fork, valid, held)
			// The record step's answer on the same write, made on a fork of its own.
			made, madeFork, updates := liveWriteOn(t, live, func(fork *crdt.Doc) {
				fragment := fork.GetXmlFragment(fragmentName)
				if err := fork.TransactE(func(transaction *crdt.Transaction) error {
					return pmdoc.UpdateDocument(transaction, fragment, valid, held)
				}); err != nil {
					t.Fatalf("make the retry's write: %v", err)
				}
			})
			recordErr := service.refuseUndecodable(made, madeFork, updates)
			if !test.refused {
				if retryErr != nil || recordErr != nil {
					t.Fatalf("the retry was refused with %v and the record step with %v, want both to pass", retryErr, recordErr)
				}
				return
			}
			if forked := countRoomStructs(madeFork); forked > maxUpdateItems {
				t.Fatalf("the written fork holds %d structs, want it within the %d cap: the fork alone would refuse the retry", forked, maxUpdateItems)
			}
			if !IsTooLarge(recordErr) {
				t.Fatalf("the record step answered the retry's write %v, want the decode cap's refusal", recordErr)
			}
			if !IsTooLarge(retryErr) || !errors.Is(retryErr, errPastDecodeCap) {
				t.Fatalf("the retry was answered %v, want the decode cap's refusal the record step gives", retryErr)
			}
			runtime.KeepAlive(live)
		})
	}
}
