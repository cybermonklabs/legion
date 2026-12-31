//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const askTypedOnAPage = ":::ask{urgency=\"med\" multiple=\"false\"}\nShip it?\n:::"

var mintedAskID = regexp.MustCompile(`:::ask\{#\S+`)

type closeRecord struct {
	writeRecord
	contentChanges                 int
	shown, stored, asks, requested string
}

func readCloseRecord(t *testing.T, service *Service, id string) closeRecord {
	t.Helper()
	record := closeRecord{writeRecord: readWriteRecord(t, service, id)}
	record.stored = mintedAskID.ReplaceAllString(latestVersionMarkdown(t, service, id), ":::ask{#minted")
	if err := service.store.Pool.QueryRow(t.Context(), `
		select (select count(*) from doc_updates where artifact_id = $1 and content_changed),
		       coalesce(string_agg(concat_ws(' ', kind, question, author ->> 'id', state), '; ' order by question), ''),
		       coalesce(string_agg(concat_ws(' ', approval -> 'documents' -> 0 ->> 'version', approval -> 'documents' -> 0 ->> 'requested_version'), '; ' order by question), '')
		from asks where issue_key = 'DOC-1'
	`, id).Scan(&record.contentChanges, &record.asks, &record.requested); err != nil {
		t.Fatalf("read the document's content changes and the issue's asks: %v", err)
	}
	return record
}

func closeIssue(t *testing.T, service *Service, id string) (string, error) {
	t.Helper()
	before, _ := newestVersion(t, service, id)
	var prepared string
	if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
		if err := service.PrepareIssueClose(ctx, "DOC-1", nil); err != nil {
			return err
		}
		prepared, _, _ = ledgerFrom(ctx).PreparedDocumentMarkdown(id)
		return nil
	}); err != nil {
		return "", err
	}
	if after, stored := newestVersion(t, service, id); after != before && stored != prepared {
		t.Errorf("the close showed its caller %q and stored %q", prepared, stored)
	}
	want := spelledByTheServedSchema(t, prepared)
	if shown, _, err := service.TextWithBlocks(t.Context(), id); err != nil || shown != want {
		t.Errorf("after the close the room reads %q (%v), want the %q that the close showed its caller", shown, err, want)
	}
	return prepared, nil
}

func spelledByTheServedSchema(t *testing.T, markdown string) string {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("read the close's text under the served schema: %v", err)
	}
	spelled, _, err := renderTreeWithOffsets(tree)
	if err != nil {
		t.Fatalf("render the close's text under the served schema: %v", err)
	}
	return spelled
}

// A close that an install overtakes while it stamps or renders stores what the same close stores
// after the install: one text in the installed schema's spelling, each typed ask opened once and
// each approval request moved once. An install after the close's last render leaves what the same
// close leaves before the install. The new spelling of a stored text is no change of its content.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestACloseAcrossAnInstallStoresWhatACloseAfterItStores(t *testing.T) {
	const noInstall, lastRender = -1, 2
	for _, document := range []struct {
		name, typed string
		steps       int
		requested   bool
		versioned   bool
	}{
		{name: "a typed paragraph with no block id", typed: typedOnAPage, steps: 2},
		{name: "a typed ask with no block id", typed: askTypedOnAPage, steps: 2},
		{name: "an open approval request", typed: typedOnAPage, steps: 3, requested: true},
		{name: "a stored version whose typed paragraph has no block id", typed: typedOnAPage, steps: 2, versioned: true},
	} {
		t.Run(document.name, func(t *testing.T) {
			write := func(t *testing.T, at int) (closeRecord, bool) {
				t.Helper()
				useCalloutKindUncreatable(t)
				service, id := newResidentReadService(t, calloutsDocument)
				if document.requested {
					version, _ := newestVersion(t, service, id)
					openStoredApprovalAsk(t, service.store, id, version)
				}
				peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
				typeUnstampedBlock(t, peer, document.typed)
				waitForLandedAppends(t, service, id)
				if document.versioned {
					snapshotAndCommitVersion(t, service, id, reuseAlice)
				}
				if at == 0 {
					installRespellingSchema(t)
				}
				checks := 0
				service.OnWriteSchemaCheckForTest(func() {
					if checks++; checks == at {
						installRespellingSchema(t)
					}
				})
				testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
				shown, err := closeIssue(t, service, id)
				if err != nil {
					t.Fatalf("the close answered %v, want it taken", err)
				}
				requireRoomOpen(t, service, id, "after the close")
				record := readCloseRecord(t, service, id)
				record.shown = mintedAskID.ReplaceAllString(shown, ":::ask{#minted")
				return record, checks >= at
			}
			var earlier, later closeRecord
			closed := false
			t.Run("the close precedes the install", func(t *testing.T) { earlier, _ = write(t, noInstall) })
			t.Run("the close follows the install", func(t *testing.T) { later, closed = write(t, 0) })
			if !closed {
				return
			}
			if strings.Contains(earlier.shown, calloutKindDefault) || strings.Count(later.shown, calloutKindDefault) != 2 {
				t.Fatalf("the close before the install shows %q and after it %q, want both callouts in the installed schema's spelling after it alone", earlier.shown, later.shown)
			}
			if typed := strings.SplitN(document.typed, "\n", 3); strings.Count(later.shown, typed[min(1, len(typed)-1)]) != 1 {
				t.Fatalf("the close after the install shows %q, want the typed %q once", later.shown, document.typed)
			}
			overtaken := 0
			for at, installed := 1, true; installed; at++ {
				t.Run(fmt.Sprintf("an install at check %d", at), func(t *testing.T) {
					installed = false
					var record closeRecord
					if record, installed = write(t, at); !installed {
						return
					}
					overtaken++
					want := later
					if at > lastRender {
						want = earlier
					}
					if record != want {
						t.Errorf("the overtaken close left\n  %+v\nwant\n  %+v", record, want)
					}
				})
			}
			if overtaken < document.steps {
				t.Errorf("an install overtook %d checks of the close, want one in each of its %d steps", overtaken, document.steps)
			}
		})
	}
}

// A close whose step two installs overtake runs that step a third time, and stores what the same
// close stores after both installs. The second install takes back the spelling of the first, so a
// close that stopped at its second run would store the first one's.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestACloseThatTwoInstallsOvertakeStoresWhatACloseAfterThemStores(t *testing.T) {
	const before = 0
	write := func(t *testing.T, step int) closeRecord {
		t.Helper()
		useCalloutKindUncreatable(t)
		service, id := newResidentReadService(t, calloutsDocument)
		peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
		typeUnstampedBlock(t, peer, askTypedOnAPage)
		waitForLandedAppends(t, service, id)
		installed, steps := 0, 0
		install := func() {
			installed++
			since := 1
			if installed == 2 {
				since = pmdoc.BuiltSchemaVersion() + 1
			}
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
				t.Errorf("install the schema that makes callout's kind creatable from %d: %v", since, err)
			}
		}
		if step == before {
			install()
			install()
		}
		service.OnWriteStepForTest(func(*Ledger) { steps++ })
		service.OnWriteSchemaCheckForTest(func() {
			if steps == step && installed < 2 {
				install()
			}
		})
		testcleanup.Add(t, func() {
			service.OnWriteStepForTest(nil)
			service.OnWriteSchemaCheckForTest(nil)
		})
		shown, err := closeIssue(t, service, id)
		if err != nil {
			t.Fatalf("the close answered %v, want it taken", err)
		}
		if installed != 2 {
			t.Fatalf("%d installs landed, want two", installed)
		}
		record := readCloseRecord(t, service, id)
		record.shown = mintedAskID.ReplaceAllString(shown, ":::ask{#minted")
		return record
	}
	var later closeRecord
	closed := false
	t.Run("the close follows both installs", func(t *testing.T) { later, closed = write(t, before), true })
	if !closed {
		return
	}
	for step := 1; step <= 2; step++ {
		t.Run(fmt.Sprintf("during step %d", step), func(t *testing.T) {
			if record := write(t, step); record != later {
				t.Errorf("the overtaken close left\n  %+v\nwant what the close after both installs leaves\n  %+v", record, later)
			}
		})
	}
}

// A close whose text the installed schema refuses names the content that it read, which holds no edit
// that came later. So a caller that defers what it names meets the later content once, defers that
// too, and closes the issue without the document.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestACloseThatAnInstallRefusesNamesTheContentItRead(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	database := storetest.Open(t)
	id := createDocument(t, database, "# First")
	appends := &heldStore{VersionedStore: NewPgVersioned(database), room: id, entered: make(chan struct{}), release: make(chan struct{})}
	service := newShutdownTestService(t, database, appends)
	testcleanup.Add(t, appends.let)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, id, "A paragraph.\n\n:::callout{#c1}\n- An item.\n:::\n")
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	paragraph := peer.text("A paragraph.")
	waitForLandedAppends(t, service, id)
	appends.armed.Store(true)
	checks := 0
	service.OnWriteSchemaCheckForTest(func() {
		if checks++; checks > 1 {
			return
		}
		peer.send(func(tx *crdt.Transaction) { paragraph.Insert(tx, len("A paragraph."), " Edited.", nil) })
		testwait.Receive(t, "the page's update to reach the room's persistence", appends.entered)
		if err := pmdoc.Install(pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs)); err != nil {
			t.Errorf("install the schema whose callout holds paragraphs alone: %v", err)
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	prepare := func(deferred ...CloseSnapshot) error {
		return joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
			return service.PrepareIssueClose(ctx, "DOC-1", deferred)
		})
	}
	err := prepare()
	var failed *ClosePreparationError
	if !errors.As(err, &failed) || !errors.Is(err, ErrDocSchema) {
		t.Fatalf("the close answered %v after %d checks, want the document's own failure under the installed schema", err, checks)
	}
	var later *ClosePreparationError
	if err := prepare(failed.Snapshot); !errors.As(err, &later) || later.Snapshot == failed.Snapshot {
		t.Fatalf("the close that defers the named content answered %v, want the failure of the content with the page's edit", err)
	}
	if err := prepare(failed.Snapshot, later.Snapshot); err != nil {
		t.Errorf("the close that defers both contents answered %v, want it taken", err)
	}
}
