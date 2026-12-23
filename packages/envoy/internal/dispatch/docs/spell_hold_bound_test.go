package docs

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
//
//nolint:paralleltest // it slows every spelling the package makes within a place (pmdoc.SlowSpellingsForTest).
func TestAnInsertSpelledUnderItsLockPastTheHoldBoundIsStored(t *testing.T) {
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
// while its room keeps the tree written into it. Where no rendering of the hold path reads back,
// the write takes the release before's outcome: where that release takes the write, its bytes are
// stored, and where it refuses the write, the write is refused as that release refuses it, and its
// stop is logged and counted once all the same.
//
//nolint:paralleltest // it slows every spelling of the process within a place (pmdoc.SlowSpellingsForTest), plants a refusal of its hold path's readings (pmdoc.PlantHoldRefusalForTest) and counts its readings past H.
func TestASpellingSlowedPastTheHoldBoundIsStoredAndOwesNoSettlement(t *testing.T) {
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

	// An upload as above whose title's second line is plain text, which the release before's
	// bytes read back, on the room its seed left warm: it stores those bytes as that release
	// stored them, its answer and its version alike, though no layout of this build's describes
	// them, renders nothing of them again, and so logs its stop at the hold bound once and counts
	// it once, retries nothing, and logs no loss.
	t.Run("an upload whose hold path finds no readable rendering and whose base bytes read back", func(t *testing.T) {
		service, artifactID, logs, registry := pastHold(t)
		seedRoom(t, service, artifactID, "Start.\n", nil)
		const planted = "Planted."
		markdown := "See [x](https://u.test \"a&#10;b\").\n\n" + planted + "\n"
		base, err := pmdoc.BaseOutcome(parsed(t, markdown))
		if err != nil {
			t.Fatalf("control: the release before refuses the upload's bytes: %v", err)
		}
		restorePlant := sync.OnceFunc(pmdoc.PlantHoldRefusalForTest(planted, -1, false))
		testcleanup.Add(t, restorePlant)
		restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(slowed))
		testcleanup.Add(t, restore)

		var written WrittenText
		var tryErr error
		err = service.SpellingTries(context.Background(), func(ctx context.Context) {
			service.SpellUploadBeforeLock(ctx, artifactID, markdown, false)
		}, func(ctx context.Context) {
			tryErr = func() error {
				tx, err := service.store.Pool.Begin(ctx)
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback(ctx) }()
				joined, ledger := service.Join(ctx, tx)
				defer ledger.Discard()
				if written, err = WriteDocumentText(joined, service, artifactID, markdown, spellRunAuthor, nil, false, nil); err != nil {
					return err
				}
				return ledger.Commit(ctx)
			}()
		})
		restore()
		restorePlant()

		if err != nil || tryErr != nil {
			t.Fatalf("the upload request ended with %v, its last try with %v, want it stored", err, tryErr)
		}
		// The write's own rendering is the version's bytes too, so the version's index takes it
		// rather than leaving the blocks to the reconciliation (IndexDocumentReferences).
		otherwise := linesHolding(logs.String(), "does not render as the version's markdown")
		if stored := latestVersionMarkdown(t, service, artifactID); written.Markdown != base || stored != base || otherwise != "" {
			t.Errorf("the upload answered %q and stored %q, its write's rendering otherwise: %q, want the release before's bytes %q", written.Markdown, stored, otherwise, base)
		}
		want := map[string]int{spellingEventHoldBound: 1, spellingEventWorkBound: 0, spellingEventRetry: 0, spellingEventUnderLock: 0, spellingEventDeferral: 0}
		if counts := spellingEventCounts(t, registry); !maps.Equal(counts, want) {
			t.Errorf("the series counts %v, want %v", counts, want)
		}
		lines := linesHolding(logs.String(), holdBoundStopMessage)
		if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, " cause=hold-bound") || !strings.Contains(lines, " path=upload") {
			t.Errorf("the hold-bound lines are %q, want one, naming the upload", lines)
		}
		if lost := linesHolding(logs.String(), roundTripLossLine) + linesHolding(logs.String(), "its writer did not spell"); lost != "" {
			t.Errorf("the upload logged losses no stop counted:\n%s", lost)
		}
	})

	// A room holding a block no rendering of the hold path lets the reader take, a plan task of
	// size zero (plantZeroSizedTask): a settlement, a snapshot and a named version each version what
	// the release before versions for the room, its bytes with no read-back (pmdoc.BaseBytes), and
	// count their stop at the hold bound once. A title whose second line opens a heading is one
	// that release's bytes read back otherwise, which its upload refused (pmdoc.BaseOutcome) and
	// its versions versioned all the same. A settlement retries and defers nothing, keeps the room's
	// tree and owes nothing after; a snapshot or a named version reads nothing beyond the hold
	// path's readings, not even the losses of those bytes, so it logs no loss, and its stop names
	// every top-level block.
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, row := range []struct {
		name, path, title string
		misread           bool
		// version writes a snapshot or a named version; nil settles the room.
		version func(ctx context.Context, service *Service, artifactID string) error
	}{
		{name: "a settlement whose hold path finds no readable rendering", path: pathSettlement, title: "a\nb"},
		{name: "a settlement whose hold path finds no readable rendering and whose base bytes misread", path: pathSettlement, title: "a\n# b", misread: true},
		{name: "a snapshot whose hold path finds no readable rendering and whose base bytes misread", path: pathSnapshot, title: "a\n# b", misread: true,
			version: func(ctx context.Context, service *Service, artifactID string) error {
				_, err := service.SnapshotVersion(ctx, artifactID, alice)
				return err
			}},
		{name: "a named version whose hold path finds no readable rendering and whose base bytes misread", path: pathNamedVersion, title: "a\n# b", misread: true,
			version: func(ctx context.Context, service *Service, artifactID string) error {
				_, err := service.NamedVersion(ctx, artifactID, "Named.", alice)
				return err
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, artifactID, logs, registry := pastHold(t)
			doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{
				{Type: "text", Text: "see "},
				{Type: "text", Text: "x", Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some(row.title)}}}}},
			}}}}
			pmdoc.EnsureBlockIDs(doc)
			seedRoom(t, service, artifactID, "Start.\n", doc)
			plantZeroSizedTask(t, service, artifactID)
			written := liveTree(t, service, artifactID)
			if _, err := pmdoc.BaseOutcome(written); (err != nil) != row.misread {
				t.Fatalf("the release before's read-back of the room's tree answers %v, want a refusal: %t", err, row.misread)
			}
			base, err := pmdoc.BaseBytes(written)
			if err != nil {
				t.Fatal(err)
			}
			number := latestVersionNumber(t, service, artifactID)
			restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(slowed))
			testcleanup.Add(t, restore)
			readings, pastDeadline := pmdoc.ReadingsForTest(), pmdoc.ReadingsPastDeadlineForTest()

			if row.version == nil {
				settleBrowserWrite(t, service, artifactID)
			} else if err := joinedWrite(service, func(ctx context.Context) error { return row.version(ctx, service, artifactID) }); err != nil {
				t.Fatalf("the %s is refused: %v", row.path, err)
			}
			readings, pastDeadline = pmdoc.ReadingsForTest()-readings, pmdoc.ReadingsPastDeadlineForTest()-pastDeadline
			restore()

			requireOneHoldStop(t, logs, registry, row.path)
			if after := latestVersionNumber(t, service, artifactID); after <= number {
				t.Fatalf("the %s left version %d as the latest, want a version of the room", row.path, after)
			}
			if stored := latestVersionMarkdown(t, service, artifactID); stored != base {
				t.Fatalf("the %s versioned %q, want the release before's bytes %q", row.path, stored, base)
			}
			if row.version == nil {
				if counts := spellingEventCounts(t, registry); counts[spellingEventRetry] != 0 || counts[spellingEventDeferral] != 0 {
					t.Fatalf("the series counts %v, want no retry and no deferral", counts)
				}
				if room := liveTree(t, service, artifactID); !room.Equal(written) {
					t.Fatal("the settlement changed the room's tree, want it kept as written")
				}
				requireOwesNothing(t, service, artifactID)
				return
			}
			line := linesHolding(logs.String(), holdBoundStopMessage)
			if blocks := strings.Split(strings.Trim(lossField(line, "blocks"), `"`), ","); len(blocks) != len(written.Children) {
				t.Fatalf("the hold-bound line names blocks %v, want every top-level block, %d", blocks, len(written.Children))
			}
			if readings != pastDeadline {
				t.Errorf("the %s made %d readings, %d of them the hold path's, want the hold path's alone", row.path, readings, pastDeadline)
			}
			if lost := linesHolding(logs.String(), roundTripLossLine) + linesHolding(logs.String(), "its writer did not spell"); lost != "" {
				t.Errorf("the %s logged losses no stop counted:\n%s", row.path, lost)
			}
		})
	}
}

// plantZeroSizedTask appends to artifactID's room a plan task whose size is 0 minutes, written into
// the room's document as a crafted client writes it (pmdoc.Update refuses it): a count a stored
// document may keep but no write may set, which the hold path's parse, judging the stored bytes
// against no document, refuses on every pass.
func plantZeroSizedTask(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(tx *crdt.Transaction) { writeSizedTask(tx, fragment, fragment.Len(), "zero-sized", 0) })
	})
	if err != nil {
		t.Fatalf("plant the zero-sized task: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
}

// An edit request past H whose hold path finds no rendering the reader takes (every reading
// refused, pmdoc.PlantHoldRefusalForTest) takes the release before's outcome for the same edit of
// the same document. Where that release's bytes read the title back, it stored them as the
// version, and so does the request, its snapshot included. Where the title's second line opens a
// heading in them, that release refused the replace as an invalid operation, at its own read-back
// of the block, in words this build's read-back does not say; the request is refused in the same
// kind by its judgement of those bytes (judgeStored), never with the schema's refusal
// (ErrDocSchema), and stores no version. Either way it searches nothing past H, so it retries
// nothing and logs no loss that no stop counted, and it logs its stop at the hold bound once and
// counts it.
//
//nolint:paralleltest // it slows every spelling the package makes within a place and plants a refusal of the hold path's readings.
func TestAnEditPastTheHoldBoundWithNoReadableRenderingTakesTheReleaseBeforesOutcome(t *testing.T) {
	const hold, slowed = 50 * time.Millisecond, 200 * time.Millisecond
	const planted = "Planted."
	for _, row := range []struct {
		name, title string
		// stored is the version the release before stores for the edit, "" where it refuses it.
		stored string
	}{
		{name: "a title the release before's bytes read back", title: "a&#10;b", stored: planted + "\n\nsee [x](https://u.test \"a\nb\")\n"},
		{name: "a title whose second line opens a heading in the release before's bytes", title: "a&#10;# b"},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, artifactID, logs := roundTripService(t)
			registry := metrics.New()
			service.RegisterSpellingEvents(registry)
			service.SetSpellPlacesForTest(2, hold)
			seedRoom(t, service, artifactID, planted+"\n\n"+titledLink("a"), nil)
			number := latestVersionNumber(t, service, artifactID)
			edit := []model.EditOp{{Op: "replace", Find: `[x](https://u.test "a")`, With: `[x](https://u.test "` + row.title + `")`}}
			if _, err := pmdoc.BaseOutcome(parsed(t, planted+"\n\n"+titledLink(row.title))); (err == nil) != (row.stored != "") {
				t.Fatalf("control: the release before's read-back of the edited tree answers %v, want a refusal: %t", err, row.stored == "")
			}
			restorePlant := sync.OnceFunc(pmdoc.PlantHoldRefusalForTest(planted, -1, false))
			testcleanup.Add(t, restorePlant)
			restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(slowed))
			testcleanup.Add(t, restore)

			var tryErr error
			err := service.SpellingTries(context.Background(), func(ctx context.Context) {
				service.SpellEditBeforeLock(ctx, artifactID, edit, nil)
			}, func(ctx context.Context) {
				tryErr = editInTry(ctx, service, artifactID, edit)
			})
			restore()
			restorePlant()

			if err != nil {
				t.Fatalf("the edit request ended with %v, want its try's outcome", err)
			}
			if row.stored == "" {
				var invalid *ErrInvalidOp
				if !errors.As(tryErr, &invalid) || invalid.Field != "with" || !strings.HasPrefix(tryErr.Error(), "operation 0: ") || errors.Is(tryErr, ErrDocSchema) {
					t.Errorf("the edit answered %v, want the release before's refusal of operation 0's with as an invalid operation", tryErr)
				}
				if after := latestVersionNumber(t, service, artifactID); after != number {
					t.Errorf("the refused edit left version %d as the latest, want %d", after, number)
				}
			} else if stored := latestVersionMarkdown(t, service, artifactID); tryErr != nil || stored != row.stored {
				t.Errorf("the edit answered %v and stored %q, want it stored as the release before's version %q", tryErr, stored, row.stored)
			}
			want := map[string]int{spellingEventHoldBound: 1, spellingEventWorkBound: 0, spellingEventRetry: 0, spellingEventUnderLock: 0, spellingEventDeferral: 0}
			if counts := spellingEventCounts(t, registry); !maps.Equal(counts, want) {
				t.Errorf("the series counts %v, want %v", counts, want)
			}
			lines := linesHolding(logs.String(), holdBoundStopMessage)
			if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, " cause=hold-bound") || !strings.Contains(lines, " path="+pathEdit) {
				t.Errorf("the hold-bound lines are %q, want one, naming the edit", lines)
			}
			if lost := linesHolding(logs.String(), roundTripLossLine) + linesHolding(logs.String(), "its writer did not spell"); lost != "" {
				t.Errorf("the request logged losses no stop counted:\n%s", lost)
			}
		})
	}
}
