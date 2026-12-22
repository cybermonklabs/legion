package docs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// An edit inserting a block after the 300-node paragraph whose tries are forced to find their tree
// unspelled spells it once under its lock, slowed past H, so the hold path stores it, and is
// stored: the judgement of the text it stores reads that held rendering as the hold path stores
// it, not in the release before's bytes, which a search past H would write every candidate in.
func TestAnInsertSpelledUnderItsLockPastTheHoldBoundIsStored(t *testing.T) {
	// Not parallel: it slows every spelling the package makes within a place
	// (pmdoc.SlowSpellingsForTest).
	service, artifactID, _ := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	service.SetSpellPlacesForTest(2, 50*time.Millisecond)
	seedRoom(t, service, artifactID, "Start.\n", pmdoctest.CraftedDocument())
	forgotten := service.ForgetSpellingsForTest(maxSpellingTries)
	restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(200 * time.Millisecond))
	testcleanup.Add(t, restore)

	tries := editRequest(t, service, artifactID, insertOneBlock, nil)
	restore()

	if forgotten() != maxSpellingTries || tries != maxSpellingTries {
		t.Fatalf("the request made %d tries, %d of them forced, want %d, each forced", tries, forgotten(), maxSpellingTries)
	}
	if counts := spellingEventCounts(t, registry); counts[spellingEventUnderLock] != 1 || counts[spellingEventHoldBound] != 1 {
		t.Fatalf("the series counts %v, want one spelling under the lock, stopped at the hold bound", counts)
	}
	back, err := pmdoc.ParseRendering(latestVersionMarkdown(t, service, artifactID))
	if err != nil {
		t.Fatalf("the version does not read: %v", err)
	}
	if last := back.Children[len(back.Children)-1]; last.Type != "paragraph" || pmdoc.TextContent(last) != "Inserted." {
		t.Fatalf("the version's last block reads %s %q, want the inserted paragraph", last.Type, pmdoc.TextContent(last))
	}
}

// A spelling slowed past H takes the hold path and is stored, never refused, logged once with
// cause=hold-bound and counted once, and the document owes no settlement after it. An upload's
// answer and its room hold the parse of the stored bytes; a settlement versions the held bytes
// while its room keeps the tree written into it. Where no rendering of the hold path reads back
// and the release before refuses the write, the write is refused as that release refuses it, and
// its stop is logged and counted once all the same.
func TestASpellingSlowedPastTheHoldBoundIsStoredAndOwesNoSettlement(t *testing.T) {
	// Not parallel: it slows every spelling the package makes within a place
	// (pmdoc.SlowSpellingsForTest), plants a refusal of the hold path's readings
	// (pmdoc.PlantHoldRefusalForTest) and counts the readings past H of the process.
	const hold, slowed = 50 * time.Millisecond, 200 * time.Millisecond
	pastHold := func(t *testing.T) (*Service, string, *storetest.LockedLog, *metrics.Registry) {
		t.Helper()
		service, artifactID, logs := roundTripService(t)
		registry := metrics.New()
		service.RegisterSpellingEvents(registry)
		service.SetSpellPlacesForTest(2, hold)
		return service, artifactID, logs, registry
	}
	requireOneHoldStop := func(t *testing.T, logs *storetest.LockedLog, registry *metrics.Registry, path string) {
		t.Helper()
		if counts := spellingEventCounts(t, registry); counts[spellingEventHoldBound] != 1 {
			t.Fatalf("the series counts %v, want 1 stop at the hold bound", counts)
		}
		lines := linesHolding(logs.String(), holdBoundStopMessage)
		if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, " cause=hold-bound") || !strings.Contains(lines, " path="+path) {
			t.Fatalf("the hold-bound lines are %q, want one, naming the %s", lines, path)
		}
	}
	requireOwesNothing := func(t *testing.T, service *Service, artifactID string) {
		t.Helper()
		owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
		if err != nil || owed {
			t.Fatalf("the document owes a settlement: %t (%v), want none", owed, err)
		}
	}

	t.Run("an upload", func(t *testing.T) {
		service, artifactID, logs, registry := pastHold(t)
		seedRoom(t, service, artifactID, "Start.\n", nil)
		restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(slowed))
		testcleanup.Add(t, restore)

		answer := uploadRequest(t, service, artifactID, craftedDocument)
		restore()

		requireOneHoldStop(t, logs, registry, "upload")
		back, err := pmdoc.ParseRendering(answer)
		if err != nil {
			t.Fatalf("the upload's answer does not read: %v", err)
		}
		if room := liveTree(t, service, artifactID); !room.Equal(back) {
			t.Fatal("the room holds another tree than the parse of the upload's answer")
		}
		// The upload hands its room the rendering it stored, which the settlement after it
		// versions with no spelling of its own.
		settleBrowserWrite(t, service, artifactID)
		if stored := latestVersionMarkdown(t, service, artifactID); stored != answer {
			t.Fatalf("the settlement after the upload versions %q, want the bytes the upload answered, %q", stored, answer)
		}
		requireOneHoldStop(t, logs, registry, "upload")
		requireOwesNothing(t, service, artifactID)
	})

	t.Run("a settlement", func(t *testing.T) {
		service, artifactID, logs, registry := pastHold(t)
		seedRoom(t, service, artifactID, "Start.\n", parsed(t, craftedDocument))
		written := liveTree(t, service, artifactID)
		number := latestVersionNumber(t, service, artifactID)
		restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(slowed))
		testcleanup.Add(t, restore)

		settleBrowserWrite(t, service, artifactID)
		restore()

		requireOneHoldStop(t, logs, registry, pathSettlement)
		if after := latestVersionNumber(t, service, artifactID); after <= number {
			t.Fatalf("the settlement left version %d as the latest, want a version of the held bytes", after)
		}
		if room := liveTree(t, service, artifactID); !room.EqualWithBlockIDs(written) {
			t.Fatal("the settlement changed the room's tree, want it kept as written")
		}
		requireOwesNothing(t, service, artifactID)
	})

	// An upload holding a block no rendering of the hold path lets the reader take (every reading
	// refused, pmdoc.PlantHoldRefusalForTest), whose title's second line opens a heading, which
	// the release before's bytes read back otherwise: it is refused as that release refuses it
	// (pmdoc.HeldRefusal), the caller's markdown to fix (ErrInvalidMarkdown) as that release's parse
	// of the upload answered it, not the write's own refusal (ErrDocSchema), and stores nothing,
	// logs its stop at the hold bound once, naming every top-level block, and counts it once,
	// retrying nothing; past H it reads the hold path's two readings and the release before's bytes
	// once more (pmdoc.ReadingsPastDeadlineForTest).
	t.Run("an upload whose hold path finds no readable rendering and whose base bytes misread", func(t *testing.T) {
		service, artifactID, logs, registry := pastHold(t)
		seedRoom(t, service, artifactID, "Start.\n", nil)
		number := latestVersionNumber(t, service, artifactID)
		const planted = "Planted."
		markdown := "See [x](https://u.test \"a&#10;# b\").\n\n" + planted + "\n"
		written, err := pmdoc.ParseForWrite(markdown, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, baseErr := pmdoc.BaseOutcome(written)
		if baseErr == nil {
			t.Fatal("control: the release before takes the upload's bytes, so it plants no refusal")
		}
		restorePlant := sync.OnceFunc(pmdoc.PlantHoldRefusalForTest(planted, -1, false))
		testcleanup.Add(t, restorePlant)
		restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(slowed))
		testcleanup.Add(t, restore)
		readings := pmdoc.ReadingsPastDeadlineForTest()

		_, refusal := uploadAnswer(t, service, artifactID, markdown)
		readings = pmdoc.ReadingsPastDeadlineForTest() - readings
		restore()
		restorePlant()

		if refusal == nil || !strings.HasSuffix(refusal.Error(), baseErr.Error()) {
			t.Fatalf("the upload answered %v, want the release before's refusal %v", refusal, baseErr)
		}
		if !errors.Is(refusal, ErrInvalidMarkdown) || errors.Is(refusal, ErrDocSchema) {
			t.Fatalf("the upload answered %v, want it the caller's markdown to fix (ErrInvalidMarkdown), as the release before answered it", refusal)
		}
		requireOneHoldStop(t, logs, registry, "upload")
		line := linesHolding(logs.String(), holdBoundStopMessage)
		if blocks := strings.Split(strings.Trim(lossField(line, "blocks"), `"`), ","); len(blocks) != len(written.Children) {
			t.Fatalf("the hold-bound line names blocks %v, want every top-level block, %d", blocks, len(written.Children))
		}
		if counts := spellingEventCounts(t, registry); counts[spellingEventRetry] != 0 {
			t.Fatalf("the series counts %v, want no retry", counts)
		}
		if readings != 3 {
			t.Fatalf("the upload read %d times past H, want the hold path's two readings and the release before's one", readings)
		}
		if after := latestVersionNumber(t, service, artifactID); after != number {
			t.Fatalf("the refused upload left version %d as the latest, want %d", after, number)
		}
	})

	// A room holding a block no rendering of the hold path lets the reader take, a plan task of
	// size zero: the settlement versions what the release before versions for the room, its bytes
	// with no read-back (pmdoc.BaseBytes), counts its stop at the hold bound once, retries and
	// defers nothing, and owes nothing after. A title whose second line opens a heading is one
	// that release's bytes read back otherwise, which its upload refused (pmdoc.BaseOutcome) and
	// its settlement versioned all the same.
	for _, row := range []struct {
		name, title string
		misread     bool
	}{
		{name: "a settlement whose hold path finds no readable rendering", title: "a\nb"},
		{name: "a settlement whose hold path finds no readable rendering and whose base bytes misread", title: "a\n# b", misread: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, artifactID, logs, registry := pastHold(t)
			doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{
				{Type: "text", Text: "see "},
				{Type: "text", Text: "x", Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some(row.title)}}}}},
			}}}}
			pmdoc.EnsureBlockIDs(doc)
			seedRoom(t, service, artifactID, "Start.\n", doc)
			if err := service.srv.Apply(context.Background(), artifactID, func(live *crdt.Doc, transact func(func(*crdt.Transaction))) {
				fragment := live.GetXmlFragment(fragmentName)
				transact(func(tx *crdt.Transaction) { writeSizedTask(tx, fragment, fragment.Len(), "zero-sized", 0) })
			}); err != nil {
				t.Fatalf("plant the zero-sized task: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			written := liveTree(t, service, artifactID)
			if _, err := pmdoc.BaseOutcome(written); (err != nil) != row.misread {
				t.Fatalf("the release before's read-back of the room's tree answers %v, want a refusal: %t", err, row.misread)
			}
			base, err := pmdoc.BaseBytes(written)
			if err != nil {
				t.Fatal(err)
			}
			restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(slowed))
			testcleanup.Add(t, restore)

			settleBrowserWrite(t, service, artifactID)
			restore()

			requireOneHoldStop(t, logs, registry, pathSettlement)
			if counts := spellingEventCounts(t, registry); counts[spellingEventRetry] != 0 || counts[spellingEventDeferral] != 0 {
				t.Fatalf("the series counts %v, want no retry and no deferral", counts)
			}
			if stored := latestVersionMarkdown(t, service, artifactID); stored != base {
				t.Fatalf("the settlement versioned %q, want the release before's bytes %q", stored, base)
			}
			if room := liveTree(t, service, artifactID); !room.Equal(written) {
				t.Fatal("the settlement changed the room's tree, want it kept as written")
			}
			requireOwesNothing(t, service, artifactID)
		})
	}
}
