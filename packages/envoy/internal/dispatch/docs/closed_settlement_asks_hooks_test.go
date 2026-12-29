//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type documentWritesRead struct {
	versions int
	updates  int
	digest   string
}

func readDocumentWrites(t *testing.T, database *store.Store, artifactID string) documentWritesRead {
	t.Helper()
	var read documentWritesRead
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from artifact_versions where artifact_id = $1),
			(select count(*) from doc_updates where artifact_id = $1),
			(select coalesce(md5(string_agg(md5(update), ',' order by version)), '') from doc_updates where artifact_id = $1)
	`, artifactID).Scan(&read.versions, &read.updates, &read.digest); err != nil {
		t.Fatalf("read what the document stores: %v", err)
	}
	return read
}

func (f closedSettlementFixture) requireRefusedStoringNothing(t *testing.T, what string, err error, before documentWritesRead) {
	t.Helper()
	if !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("%s on the closed issue = %v, want ErrIssueClosed", what, err)
	}
	f.requireNothingStored(t, what, before)
}

func (f closedSettlementFixture) requireNothingStored(t *testing.T, what string, before documentWritesRead) {
	t.Helper()
	if after := readDocumentWrites(t, f.database, f.artifactID); after != before {
		t.Fatalf("%s on the closed issue left the document %d versions and %d stored updates (digest %s), want %d and %d as before (digest %s)",
			what, after.versions, after.updates, after.digest, before.versions, before.updates, before.digest)
	}
}

// If this test fails because it is brittle, delete it.
func TestAClosedIssuesDocumentStillRefusesAPersonsWrite(t *testing.T) {
	t.Parallel()
	f := newClosedSettlementFixture(t)
	ctx := context.Background()
	alice := f.admitBeforeTheClose(t)
	before := latestVersionNumber(t, f.service, f.artifactID)
	f.resume(t)
	f.requireSettledFromTheStore(t, before)
	f.waitForNoSettlement(t)
	person := model.Actor{Kind: "user", ID: "alice"}
	stored := readDocumentWrites(t, f.database, f.artifactID)

	_, err := joinedApplyOps(f.service, f.artifactID, []model.EditOp{
		{Op: "replace", Find: closedSettlementParagraph, With: "Edited through the mutation route."},
	}, person, nil)
	f.requireRefusedStoringNothing(t, "the document mutation route's edit (ApplyOps)", err, stored)
	_, err = namedVersion(t, f.service, f.artifactID, "Named after the close", person)
	f.requireRefusedStoringNothing(t, "a named version", err, stored)
	err = joinedWrite(f.service, func(ctx context.Context) error {
		_, err := f.service.SnapshotVersion(ctx, f.artifactID, person)
		return err
	})
	f.requireRefusedStoringNothing(t, "a snapshot version without the owner-verified mark", err, stored)
	err = f.service.srv.Apply(ctx, f.artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(txn *crdt.Transaction) {
			fragment.InsertElement(txn, 0, crdt.NewYXmlElement("paragraph"))
		})
	})
	f.requireRefusedStoringNothing(t, "an injection through the document socket without the owner-verified mark", err, stored)

	typeOver(t, alice, closedSettlementParagraph, refusedKeystroke)
	requireEnds(t, alice, "the refusal of alice's keystroke past the close margin closed her room")
	waitForRefusedAppendClose(t, f.service)
	f.requireNothingStored(t, "alice's keystroke past the close margin", stored)
	if markdown := storedMarkdown(t, f.database, f.artifactID); markdown == "" || strings.Contains(markdown, refusedKeystroke) {
		t.Fatalf("the store holds %q, want the settled text without the keystroke the closed issue refused", markdown)
	}

	f.waitForNoSettlement(t)
	if err := f.service.Evict(ctx, f.artifactID); err != nil {
		t.Fatalf("evict a room the settlement of alice's keystroke may have loaded: %v", err)
	}
	testwait.Until(t, "no room to hold the document", func() (string, bool) {
		if roomResident(f.service, f.artifactID) {
			return "room still resident", false
		}
		return "room absent", true
	})
	if _, err := f.database.Pool.Exec(ctx, `update doc_updates set update = '\xff'::bytea where artifact_id = $1`, f.artifactID); err != nil {
		t.Fatalf("make the document's history one that does not load: %v", err)
	}
	if _, err := NewPgVersioned(f.database).LoadDocument(ctx, f.artifactID); !errors.Is(err, ErrDocumentUnloadable) {
		t.Fatalf("load the document's history = %v, want ErrDocumentUnloadable", err)
	}
	unloadable := readDocumentWrites(t, f.database, f.artifactID)
	markdown := "Rebuilt from a person's markdown after the close.\n"
	_, _, err = rebuildDocument(t, f.service, f.artifactID, &markdown)
	f.requireRefusedStoringNothing(t, "a rebuild carrying markdown", err, unloadable)
}

// If this test fails because it is brittle, delete it.
func TestAnAskBlockOnAServiceThatHasNotHeardTheCloseGetsNoRow(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	pair := newProcessPairOnClock(t, nil, fake)
	serveTwoBuilds(t, pair.database)
	ctx := context.Background()
	b := pair.taskB
	if err := b.warmLiveDocument(ctx, pair.artifactID); err != nil {
		t.Fatalf("load task B's room while DOC-1 is open: %v", err)
	}
	var readOpen, readClosed atomic.Int64
	b.afterSettleLock = func(room string) {
		if room != pair.artifactID {
			return
		}
		if b.roomClosed(room) {
			readClosed.Add(1)
		} else {
			readOpen.Add(1)
		}
	}
	closeDOC1Ahead(t, pair.database)
	b.settle = roomSyncSendTimeout / 2

	bob := model.Actor{Kind: "user", ID: "bob"}
	b.addConnection(pair.artifactID, 1, bob)
	editAsPeer(t, b, pair.artifactID, appendBlocks(t, ":::ask{#unheard-close urgency=\"med\" multiple=\"false\"}\nAsked where the close is not heard?\n:::\n"))
	b.removeConnection(pair.artifactID, 1)
	waitForLandedAppends(t, b, pair.artifactID)
	fake.AwaitArmedAt(t, "task B's settlement of bob's edit", fake.Now().Add(b.settle))
	fake.Advance(b.settle)
	const resolved = `#unheard-close urgency="med" multiple="false" state="resolved"`
	testwait.Until(t, "task B's timer to settle the document on the closed issue", func() (string, bool) {
		version, markdown, _ := latestDocumentVersion(t, pair.database, pair.artifactID)
		owed, err := settlementPending(t.Context(), pair.database.Pool, pair.artifactID)
		saved := strings.Contains(markdown, "Asked where the close is not heard?")
		return fmt.Sprintf("version=%d, block text saved=%t, settlement pending=%t, error=%v", version, saved, owed, err),
			saved && err == nil && !owed
	})
	if readOpen.Load() == 0 || readClosed.Load() != 0 {
		t.Fatalf("task B's settlements read its room's record open %d times and closed %d times at the owner lock, want open every time: its process has not heard the close",
			readOpen.Load(), readClosed.Load())
	}
	if rows := askRowCount(t, pair.taskA, pair.artifactID, "unheard-close"); rows != 0 {
		t.Fatalf("the block written on the closed issue has %d ask rows, want none", rows)
	}
	if _, markdown, _ := latestDocumentVersion(t, pair.database, pair.artifactID); !strings.Contains(markdown, resolved) {
		t.Fatalf("the settled version reads:\n%s\nwant the block saved resolved: %s", markdown, resolved)
	}
	recorded, err := readRecordedAskAuthors(ctx, pair.database.Pool, pair.artifactID)
	if err != nil {
		t.Fatalf("read the document's recorded ask block authors: %v", err)
	}
	if author, ok := recorded["unheard-close"]; !ok || !author.SameAs(bob) {
		t.Fatalf("the block's recorded author is %+v (recorded %t), want bob, for the ask the reopen's settlement opens", author, ok)
	}
}
