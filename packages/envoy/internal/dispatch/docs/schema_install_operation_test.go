//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func useCalloutKindUncreatable(t *testing.T) {
	t.Helper()
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
}

func installRespellingSchema(t *testing.T) {
	t.Helper()
	if err := pmdoc.Install(pmdoctest.CalloutKindDefault(t, 1, "note")); err != nil {
		t.Errorf("install the schema that makes a callout's kind creatable: %v", err)
	}
}

func installEarlierSchemaAgain(t *testing.T) {
	t.Helper()
	if err := pmdoc.Install(pmdoctest.CalloutKindDefault(t, pmdoc.BuiltSchemaVersion()+1, "note")); err != nil {
		t.Errorf("install the schema that makes a callout's kind not creatable: %v", err)
	}
}

func installThirdSpellingSchema(t *testing.T) {
	t.Helper()
	if err := pmdoc.Install(pmdoctest.CalloutKindDefault(t, 1, "warning")); err != nil {
		t.Errorf("install the schema whose callouts are warnings by default: %v", err)
	}
}

func installAtFirstTwoWriteChecks(t *testing.T, service *Service) *int {
	t.Helper()
	checks := new(int)
	service.OnWriteSchemaCheckForTest(func() {
		*checks++
		switch *checks {
		case 1:
			installRespellingSchema(t)
		case 2:
			installThirdSpellingSchema(t)
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	return checks
}

func installAtFirstWriteCheck(t *testing.T, service *Service, schema pmdoc.BlockSchema) {
	t.Helper()
	installed := false
	service.OnWriteSchemaCheckForTest(func() {
		if !installed {
			installed = true
			if err := pmdoc.Install(schema); err != nil {
				t.Errorf("install the schema that overtakes the write: %v", err)
			}
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
}

func residentEntrySchema(t *testing.T, service *Service, room *crdt.Doc) (pmdoc.Schema, bool) {
	t.Helper()
	rendering := service.renderingOf(room)
	if rendering == nil {
		t.Fatal("the resident room keeps no rendering state")
	}
	rendering.resident.mu.Lock()
	defer rendering.resident.mu.Unlock()
	if rendering.resident.entry == nil {
		return pmdoc.Schema{}, false
	}
	return rendering.resident.entry.schema, true
}

// An install that lands while a resident read renders makes the read answer the installed
// schema's whole rendering and keep its entry under that schema.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallDuringAResidentReadAnswersTheInstalledSchemasRendering(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	room := newRoomPeer(t, service, id, 1, reuseAlice, nil).room()
	installed := false
	service.OnResidentBuildForTest(func(string) {
		if !installed {
			installed = true
			installRespellingSchema(t)
		}
	})
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	requireResidentInstallReading(t, service, id, "a read an install overtook", room)
	if !installed {
		t.Fatal("the read built no resident entry, so no install landed inside it")
	}
	if schema, held := residentEntrySchema(t, service, room); !held || schema != pmdoc.ServedSchema() {
		t.Errorf("the read kept an entry %t under serial %d, want one under the served schema's serial %d", held, schema.Serial(), pmdoc.ServedSchema().Serial())
	}
}

// A resident read that two installs overtake renders a third time and answers what a read of the
// same text made after both installs answers, and keeps its entry under the served schema.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAResidentReadTwoInstallsOvertakeAnswersAsAReadMadeAfterThem(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	room := newRoomPeer(t, service, id, 1, reuseAlice, nil).room()
	builds := 0
	service.OnResidentBuildForTest(func(string) {
		builds++
		switch builds {
		case 1:
			installRespellingSchema(t)
		case 2:
			installThirdSpellingSchema(t)
		}
	})
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	got, blocks, err := service.TextWithBlocks(t.Context(), id)
	if err != nil || builds != 3 {
		t.Fatalf("a read two installs overtook answered %v after %d builds, want its text after 3", err, builds)
	}
	if schema, held := residentEntrySchema(t, service, room); !held || schema != pmdoc.ServedSchema() {
		t.Errorf("the read kept an entry %t under serial %d, want one under the served schema's serial %d", held, schema.Serial(), pmdoc.ServedSchema().Serial())
	}
	twin := createIssueDocument(t, service.store, 2, "# Second")
	seedServiceText(t, service, twin, calloutsDocument)
	want, twinBlocks, err := service.TextWithBlocks(t.Context(), twin)
	if err != nil {
		t.Fatalf("read the same text after the installs: %v", err)
	}
	if got != want || strings.Count(got, calloutKindThird) != 2 {
		t.Errorf("the overtaken read answered %q, want what the read after the installs answers, %q", got, want)
	}
	type placed struct {
		kind     string
		from, to int
	}
	places := func(blocks []model.ArtifactBlock) []placed {
		placements := make([]placed, len(blocks))
		for index, block := range blocks {
			placements[index] = placed{kind: block.Type, from: block.From, to: block.To}
		}
		return placements
	}
	if got, want := places(blocks), places(twinBlocks); !slices.Equal(got, want) {
		t.Errorf("the overtaken read placed the blocks %+v, want what the read after the installs places, %+v", got, want)
	}
	requireResidentInstallReading(t, service, id, "after a read two installs overtook", room)
}

// An agent's edit that an install overtakes after it rendered renders whole once under the
// installed schema and is taken: the edit and the version named after it store, in one version,
// what an edit made after the install stores.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditAnInstallOvertakesStoresOneVersionAsAWholeRenderDoes(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	versions, _ := documentRowCounts(t, service, id)
	met := liveTree(t, service, id)
	op := model.EditOp{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."}
	installAtFirstWriteCheck(t, service, pmdoctest.CalloutKindCreatableSince(t, 1))
	if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
		if _, err := service.ApplyOps(ctx, id, []model.EditOp{op}, reuseAgent, nil); err != nil {
			return err
		}
		_, err := service.SnapshotVersion(ctx, id, reuseAgent)
		return err
	}); err != nil {
		t.Fatalf("an edit an install overtook answered %v, want it taken", err)
	}
	edited, err := applyAlone(met, op)
	if err != nil {
		t.Fatal(err)
	}
	want, err := documentMarkdown(edited)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := documentRowCounts(t, service, id); got != versions+1 {
		t.Errorf("the edit stored %d versions, want one more than the %d before it", got, versions)
	}
	if stored := latestVersionMarkdown(t, service, id); stored != want || strings.Count(stored, calloutKindDefault) != 2 {
		t.Errorf("the edit stored %q, want the whole render under the installed schema %q", stored, want)
	}
}

// A write whose second operation runs again after an install still has its own copy of the
// document, whatever a browser changed between the two operations.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallBetweenTwoOperationsOfAWriteTakesTheSecondBesideABrowsersEdit(t *testing.T) {
	const (
		typed  = "Outside paragraph, typed."
		queued = "Inside the second callout, typed before the write stored anything."
		reread = "Inside the second callout, typed before the write stored anything, then edited by the write."
	)
	for _, write := range []struct {
		name          string
		first, second func(ctx context.Context, service *Service, id string) error
		check         func(t *testing.T, stored *crdt.Doc, text string)
	}{
		{
			name: "an anchored comment",
			first: func(ctx context.Context, service *Service, id string) error {
				_, err := service.MarkQuote(WithCommentMarks(ctx), id, MarkSpec{Kind: MarkComment, ID: "c-1", By: reuseAlice}, "Last paragraph", nil)
				return err
			},
			second: func(ctx context.Context, service *Service, id string) error {
				return service.ProjectMark(WithCommentMarks(ctx), id, "c-1", MarkRecord{
					Kind: "comment", By: MarkAuthorOf(reuseAlice), CreatedAt: "2026-12-30T00:00:00Z", Text: "a note",
				}, reuseAlice)
			},
			check: func(t *testing.T, stored *crdt.Doc, _ string) {
				t.Helper()
				if _, held := stored.GetMap(marksMapName).Get("c-1"); !held {
					t.Error("the document's marks hold no record of the comment")
				}
				tree, err := treeOf(stored)
				if err != nil {
					t.Fatal(err)
				}
				if anchors := marksOfType(tree, string(MarkComment)); anchors != 1 {
					t.Errorf("the document holds %d comment anchors, want 1", anchors)
				}
			},
		},
		{
			name: "two edits",
			first: func(ctx context.Context, service *Service, id string) error {
				_, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited once."}}, reuseAgent, nil)
				return err
			},
			second: func(ctx context.Context, service *Service, id string) error {
				_, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "replace", Find: "edited once.", With: "edited twice."}}, reuseAgent, nil)
				return err
			},
			check: func(t *testing.T, _ *crdt.Doc, text string) {
				t.Helper()
				if strings.Count(text, "Last paragraph, edited twice.") != 1 {
					t.Errorf("the document holds %q, want both edits once", text)
				}
			},
		},
	} {
		for _, meanwhile := range []struct {
			name                       string
			unstored, browser, install bool
		}{
			{"a browser's edit alone", false, true, false},
			{"an install alone", false, false, true},
			{"a browser's edit and an install", false, true, true},
			{"a browser's edit and an install after an edit no row held at the first", true, true, true},
		} {
			t.Run(write.name+", "+meanwhile.name, func(t *testing.T) {
				useCalloutKindUncreatable(t)
				service, id := newResidentReadService(t, calloutsDocument)
				newRoomPeer(t, service, id, 1, reuseAlice, nil)
				waitForLandedAppends(t, service, id)
				if err := joinedWrite(service, func(ctx context.Context) error {
					if meanwhile.unstored {
						tx, _ := txFromContext(ctx)
						if err := lockDocumentRoom(ctx, tx, id); err != nil {
							return err
						}
						editAsPeer(t, service, id, replaceRun("Inside the second callout.", queued))
						awaitAppendLandedOrQueued(t, service, id)
						if !service.hasDurableAppend(id) {
							t.Error("the browser's edit was stored before the first operation, so this row tests nothing")
						}
					}
					if err := write.first(ctx, service, id); err != nil {
						return fmt.Errorf("the first operation: %w", err)
					}
					if meanwhile.browser {
						editAsPeer(t, service, id, replaceRun("Outside paragraph.", typed))
						if !meanwhile.unstored {
							awaitAppendLandedOrQueued(t, service, id)
						}
					}
					if meanwhile.install {
						installNow(t, service, pmdoctest.CalloutKindCreatableSince(t, 1))
					}
					if err := write.second(ctx, service, id); err != nil {
						return fmt.Errorf("the second operation: %w", err)
					}
					if meanwhile.unstored {
						if _, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "replace", Find: queued, With: reread}}, reuseAgent, nil); err != nil {
							return fmt.Errorf("the write's edit of the words no row held at the first operation: %w", err)
						}
					}
					return nil
				}); err != nil {
					t.Fatalf("the write answered %v, want it taken", err)
				}
				waitForLandedAppends(t, service, id)
				stored, err := service.persistence.LoadDocument(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				tree, err := treeOf(stored.Doc)
				if err != nil {
					t.Fatal(err)
				}
				text, err := pmdoc.Render(tree)
				if err != nil {
					t.Fatal(err)
				}
				typings := 0
				if meanwhile.browser {
					typings = 1
				}
				if got := strings.Count(text, typed); got != typings {
					t.Errorf("the document holds %q, want the browser's edit in it %d times, got %d", text, typings, got)
				}
				held := 0
				if meanwhile.unstored {
					held = 1
				}
				if got := strings.Count(text, reread); got != held {
					t.Errorf("the document holds %q, want the edit from before the first operation in it %d times as the write left it, got %d", text, held, got)
				}
				write.check(t, stored.Doc, text)
			})
		}
	}
}

// An agent's edit that two installs overtake runs a third time and is taken: the edit and the
// version named after it answer and store what the same edit of the same text made after both
// installs does.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditTwoInstallsOvertakeStoresWhatAnEditMadeAfterThemStores(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	checks := installAtFirstTwoWriteChecks(t, service)
	type stored struct {
		applied           int
		changed           bool
		versions, updates int
		version, live     string
	}
	op := model.EditOp{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."}
	edit := func(document string) (stored, int) {
		t.Helper()
		versions, updates := documentRowCounts(t, service, document)
		var outcome EditOutcome
		ran := 0
		if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
			before := *checks
			var err error
			outcome, err = service.ApplyOps(ctx, document, []model.EditOp{op}, reuseAgent, nil)
			ran = *checks - before
			if err != nil {
				return err
			}
			_, err = service.SnapshotVersion(ctx, document, reuseAgent)
			return err
		}); err != nil {
			t.Fatalf("an edit answered %v after %d runs, want it taken", err, ran)
		}
		waitForLandedAppends(t, service, document)
		afterVersions, afterUpdates := documentRowCounts(t, service, document)
		return stored{
			applied: outcome.Applied, changed: outcome.Changed,
			versions: afterVersions - versions, updates: afterUpdates - updates,
			version: latestVersionMarkdown(t, service, document), live: documentText(t, service, document),
		}, ran
	}
	got, ran := edit(id)
	if ran != 3 {
		t.Errorf("the edit two installs overtook ran %d times, want 3", ran)
	}
	twin := createIssueDocument(t, service.store, 2, "# Second")
	seedServiceText(t, service, twin, calloutsDocument)
	newRoomPeer(t, service, twin, 2, reuseAlice, nil)
	waitForLandedAppends(t, service, twin)
	want, undisturbed := edit(twin)
	if undisturbed != 1 {
		t.Fatalf("the edit after the installs ran %d times, want once", undisturbed)
	}
	if got != want || got.versions != 1 || !strings.Contains(got.version, "edited by an agent") || strings.Count(got.version, calloutKindThird) != 2 {
		t.Errorf("the edit two installs overtook answered and stored\n  %+v\nwant what the edit after them does, one version with the edit\n  %+v", got, want)
	}
}

// Once its caller's context has ended, an edit that an install overtakes answers the context's
// error, runs no further and stores nothing.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnOvertakenEditEndsWithItsCaller(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	versions, updates := documentRowCounts(t, service, id)
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	checks := 0
	service.OnWriteSchemaCheckForTest(func() {
		checks++
		if checks == 1 {
			installRespellingSchema(t)
			leave()
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	_, err = service.ApplyOps(joined, id, []model.EditOp{{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."}}, reuseAgent, nil)
	if !errors.Is(err, context.Canceled) || checks != 1 {
		t.Fatalf("an overtaken edit whose caller ended answered %v after %d runs, want %v after one", err, checks, context.Canceled)
	}
	ledger.Discard()
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatalf("roll the ended edit back: %v", err)
	}
	if gotVersions, gotUpdates := documentRowCounts(t, service, id); gotVersions != versions || gotUpdates != updates {
		t.Errorf("the ended edit left %d versions and %d updates, want the %d and %d before it", gotVersions, gotUpdates, versions, updates)
	}
	if text := documentText(t, service, id); strings.Contains(text, "edited by an agent") {
		t.Errorf("after the ended edit the document holds %q, want its text from before the edit", text)
	}
}

// Each repeat of an overtaken edit whose document was loaded before the owner's lock starts from
// the stored document: the run before it has already written into the copy that the load handed over.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnOvertakenEditOfADocumentLoadedBeforeTheLockIsStoredOnce(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, database, loads, id := newPreloadService(t, preloadedText)
	loaded := loadBeforeTheLock(t, service, loads, id)
	checks := installAtFirstTwoWriteChecks(t, service)
	ops := []model.EditOp{{Op: "insert", After: "end", Markdown: "Delta paragraph.\n"}}
	outcome, repeats := editUnderTheLock(t, service, loads, loaded, id, ops, nil)
	if *checks < 3 || repeats != 2 {
		t.Fatalf("the edit ran to %d write checks and loaded the stored document %d times under the lock, want two overtaken runs and one load for each repeat", *checks, repeats)
	}
	requireEditStored(t, database, id, outcome, preloadedText+"\nDelta paragraph.\n")
}

// An install of the schema the process already serves, landing during an agent's edit, neither
// refuses the edit nor makes the room render the document whole.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnUnchangedInstallDuringAnEditRefusesNothingAndRendersNothingWhole(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	served := pmdoc.ServedSchema()
	service.OnWriteSchemaCheckForTest(func() {
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
			t.Errorf("install the served schema again: %v", err)
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	whole := service.renderPaths.noteRendered.Load()
	if err := joinedWrite(service, applyOps(service, id, reuseAgent,
		model.EditOp{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."})); err != nil {
		t.Fatalf("an edit an unchanged install overtook: %v", err)
	}
	waitForLandedAppends(t, service, id)
	if pmdoc.ServedSchema() != served {
		t.Error("an install of the served schema replaced the served schema")
	}
	if rendered := service.renderPaths.noteRendered.Load() - whole; rendered != 0 {
		t.Errorf("the room rendered the document whole %d times for the edit, want none", rendered)
	}
}

// A named version whose write an install overtakes stores its version spelled whole under the
// installed schema.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestANamedVersionAcrossAnInstallStoresTheServedSchemasWholeRender(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument+"\n:::ask{#ttl urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n")
	versions, _ := documentRowCounts(t, service, id)
	installAtFirstWriteCheck(t, service, pmdoctest.CalloutKindCreatableSince(t, 1))
	if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
		_, err := service.NamedVersion(ctx, id, "Named during an install", model.Actor{Kind: "session", ID: "session-0123456789abcdef"})
		return err
	}); err != nil {
		t.Fatalf("a named version an install overtook answered %v, want it taken", err)
	}
	if got, _ := documentRowCounts(t, service, id); got != versions+1 {
		t.Errorf("the named version left %d versions, want %d", got, versions+1)
	}
	stored := latestVersionMarkdown(t, service, id)
	if strings.Count(stored, calloutKindDefault) != 2 || !strings.Contains(stored, "Which cache TTL?") {
		t.Errorf("the named version stored %q, want the ask and both callouts in the installed schema's spelling", stored)
	}
}

// A write that drops its image links to fit, and that an install overtakes, answers what it
// stores, spelled whole under the installed schema, and logs the dropped links once.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallDuringAWriteThatDropsItsImageLinksAnswersWhatItStores(t *testing.T) {
	const address = "https://u.com/"
	linked := "\n" + strings.Repeat("[![](i)]("+address+strings.Repeat("a", 9_900)+")\n\n", 104)
	prose := strings.TrimSpace(strings.Repeat("word ", 6_000))
	for _, test := range []struct {
		name, before string
		write        func(ctx context.Context, service *Service, id string) (answer string, err error)
		answers      func(text, token string) string
	}{
		{"an upload", calloutsDocument, func(ctx context.Context, service *Service, id string) (string, error) {
			answered, err := service.ReplaceText(ctx, id, calloutsDocument+linked+prose+"\n", reuseAgent, nil)
			return answered.Markdown, err
		}, func(text, _ string) string { return text }},
		{"an edit", calloutsDocument + linked, func(ctx context.Context, service *Service, id string) (string, error) {
			outcome, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "insert", After: "end", Markdown: prose}}, reuseAgent, nil)
			return outcome.Token, err
		}, func(_, token string) string { return token }},
	} {
		t.Run(test.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			database := storetest.Open(t)
			id := createDocument(t, database, "# First")
			logs, logger := testLogger(slog.LevelWarn)
			service := newTestServiceOnTo(t, database, logger)
			service.settle = time.Hour
			seedServiceText(t, service, id, test.before)
			installAtFirstWriteCheck(t, service, pmdoctest.CalloutKindCreatableSince(t, 1))
			var answer string
			if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) (err error) {
				if answer, err = test.write(ctx, service, id); err != nil {
					return err
				}
				_, err = service.SnapshotVersion(ctx, id, reuseAgent)
				return err
			}); err != nil {
				t.Fatalf("a write an install overtook answered %v, want it taken", err)
			}

			stored := latestVersionMarkdown(t, service, id)
			if strings.Count(stored, calloutKindDefault) != 2 || strings.Count(stored, "![](i)") != 104 || strings.Contains(stored, address) || !strings.HasSuffix(stored, prose+"\n") {
				t.Errorf("the version holds %d bytes opening %.120q, want both callouts in the installed schema's spelling, the images with no link and the prose", len(stored), stored)
			}
			text, token, err := service.TextWithToken(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if text != stored {
				t.Errorf("the document reads %d bytes opening %.120q, want the %d of its version", len(text), text, len(stored))
			}
			if want := test.answers(stored, token); answer != want {
				t.Errorf("the write answers %d bytes opening %.120q, want %d opening %.120q", len(answer), answer, len(want), want)
			}
			if said := strings.Count(logs.String(), "without their links"); said != 1 || !strings.Contains(logs.String(), " links=104") {
				t.Errorf("the log names dropped links %d times, want its 104 once: %.600s", said, logs)
			}
		})
	}
}

// A settlement that an install overtakes runs once, counts no failure, and stores its version
// spelled whole under the installed schema, with the text a page typed once.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestASettlementAcrossAnInstallStoresTheServedSchemasWholeRender(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	outside := peer.text("Outside paragraph")
	peer.send(func(tx *crdt.Transaction) {
		outside.Insert(tx, len("Outside paragraph"), ", typed on a page", nil)
	})
	waitForLandedAppends(t, service, id)
	starts := 0
	service.beforeSettleStart = func(string) {
		starts++
		if starts == 1 {
			installRespellingSchema(t)
		}
	}
	settleCurrentGeneration(t, service, id)
	if starts != 1 {
		t.Fatalf("the settlement started %d times, want once", starts)
	}
	requireRoomOpen(t, service, id, "after a settlement an install overtook")
	if stored := latestVersionMarkdown(t, service, id); strings.Count(stored, "typed on a page") != 1 || strings.Count(stored, calloutKindDefault) != 2 {
		t.Errorf("the settlement stored %q, want the typed text once and both callouts in the installed schema's spelling", stored)
	}
}

func joinedCommit(t *testing.T, service *Service, operate func(ctx context.Context, tx pgx.Tx) error) error {
	t.Helper()
	return joinedCommitThrough(t, service, func(tx pgx.Tx) pgx.Tx { return tx }, operate)
}

func joinedCommitThrough(t *testing.T, service *Service, through func(tx pgx.Tx) pgx.Tx, operate func(ctx context.Context, tx pgx.Tx) error) error {
	t.Helper()
	begun, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	tx := through(begun)
	defer tx.Rollback(context.Background())
	ctx, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	if err := operate(ctx, tx); err != nil {
		return err
	}
	return ledger.Commit(context.Background())
}

// A move of an approval request to a new version that an install overtakes moves the request
// once.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnApprovalMoveAcrossAnInstallMovesOnce(t *testing.T) {
	useCalloutKindUncreatable(t)
	served := pmdoc.ServedSchema()
	service, id := newTestService(t)
	askID := openStoredApprovalAsk(t, service.store, id, 1)
	const moved = "# First\n\nA second paragraph.\n"
	installAtFirstWriteCheck(t, service, pmdoctest.CalloutKindCreatableSince(t, 1))
	if err := joinedCommit(t, service, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 2, $2, '[{"kind":"user","id":"alice"}]')
		`, id, moved); err != nil {
			t.Fatalf("write version 2: %v", err)
		}
		return MoveApprovalAsk(ctx, tx, service.events, id, model.Version{Number: 2}, moved, model.Actor{Kind: "user", ID: "alice"}, true)
	}); err != nil {
		t.Fatalf("an approval move an install overtook answered %v, want it taken", err)
	}
	if pmdoc.ServedSchema() == served {
		t.Fatal("the move checked no schema, so no install landed during it")
	}
	var version int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select (approval -> 'documents' -> 0 ->> 'version')::int from asks where id = $1
	`, askID).Scan(&version); err != nil {
		t.Fatalf("read the request: %v", err)
	}
	if version != 2 {
		t.Errorf("the move left the request on version %d, want 2", version)
	}
}

// A version whose approval request an install overtakes at any of the write's schema checks moves
// the request with it, although the installed schema refuses the version's text.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAVersionMovesItsApprovalRequestAcrossAnInstallThatRefusesItsText(t *testing.T) {
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	for _, write := range []struct {
		name          string
		checksItsMove bool
		store         func(t *testing.T, service *Service, id string) error
	}{
		{"a named version", false, func(t *testing.T, service *Service, id string) error {
			_, err := namedVersion(t, service, id, "Named across an install", session)
			return err
		}},
		{"a settled version", true, func(t *testing.T, service *Service, id string) error {
			return joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
				_, err := service.SettleVersion(ctx, id, session)
				return err
			})
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			moves := 0
			for at, installed := 1, true; installed; at++ {
				t.Run(fmt.Sprintf("an install at check %d", at), func(t *testing.T) {
					installed = false
					pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
					service, id := newResidentReadService(t, "# First\n\nA paragraph.\n\n:::callout{#c1}\n- An item.\n:::\n")
					before, _ := newestVersion(t, service, id)
					askID := openStoredApprovalAsk(t, service.store, id, before)
					peer := newRoomPeer(t, service, id, 1, model.Actor{Kind: "user", ID: "alice"}, nil)
					paragraph := peer.text("A paragraph.")
					peer.send(func(tx *crdt.Transaction) { paragraph.Insert(tx, len("A paragraph."), " Edited.", nil) })
					checks := 0
					service.OnWriteSchemaCheckForTest(func() {
						if checks++; checks == at {
							installed = true
							if err := pmdoc.Install(pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs)); err != nil {
								t.Errorf("install the schema whose callout holds paragraphs alone: %v", err)
							}
						}
					})
					testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
					if err := write.store(t, service, id); err != nil && !errors.Is(err, ErrDocSchema) {
						t.Fatalf("the write answered %v, want it taken or refused as outside the schema", err)
					}
					after, _ := newestVersion(t, service, id)
					var requested int
					if err := service.store.Pool.QueryRow(t.Context(), `
						select (approval -> 'documents' -> 0 ->> 'version')::int from asks where id = $1
					`, askID).Scan(&requested); err != nil {
						t.Fatalf("read the request: %v", err)
					}
					if requested != after {
						t.Errorf("the write left the request on version %d and the document on version %d", requested, after)
					}
					if !installed && after == before {
						t.Error("the write stored no version with no install")
					}
					if installed && after > before {
						moves++
					}
				})
			}
			if write.checksItsMove && moves == 0 {
				t.Error("no version was stored across an install, so no install overtook the request's move")
			}
		})
	}
}

// An install that lands after a version's write and before the approval carry of that version,
// which restores the approved text, leaves the version as it was written and carries the approval
// once.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnApprovalCarryAcrossAnInstallCarriesOnce(t *testing.T) {
	useCalloutKindUncreatable(t)
	served := pmdoc.ServedSchema()
	service, id := newTestService(t)
	service.SetFormGate(formKept)
	approved := storedVersionMarkdown(t, service.store, id, 1)
	approveStoredVersion(t, service.store, id, 1, "alice")
	reviews, _ := carriedReviews(t, service.store, id)
	installAtFirstWriteCheck(t, service, pmdoctest.CalloutKindCreatableSince(t, 1))
	if err := joinedCommit(t, service, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 2, $2, '[{"kind":"user","id":"alice"}]')
		`, id, approved); err != nil {
			t.Fatalf("write version 2: %v", err)
		}
		return CarryUploadedApproval(ctx, tx, service.events, formKept, id, 2, approved, nil)
	}); err != nil {
		t.Fatalf("an approval carry an install overtook answered %v, want it taken", err)
	}
	if pmdoc.ServedSchema() == served {
		t.Fatal("the carry checked no schema, so no install landed during it")
	}
	if got, _ := carriedReviews(t, service.store, id); got != reviews+1 {
		t.Errorf("the carry left %d reviews, want %d", got, reviews+1)
	}
	if stored := storedVersionMarkdown(t, service.store, id, 2); stored != approved {
		t.Errorf("version 2 holds %q after the carry, want the %q it was written with", stored, approved)
	}
}

// An install that lands while the form check of a carried approval runs, and under which the
// restored text breaks its form, leaves the version with no carried approval.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnApprovalCarryIsHeldToTheFormOfTheSchemaInstalledDuringItsCheck(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	service, id := newTestService(t)
	const approved = "# First\n\n:::callout{#c1}\n- An item.\n:::\n"
	if err := joinedCommit(t, service, func(ctx context.Context, tx pgx.Tx) error {
		insertStoredVersion(ctx, t, tx, id, 2, approved)
		return nil
	}); err != nil {
		t.Fatalf("store the version to approve: %v", err)
	}
	approveStoredVersion(t, service.store, id, 2, "alice")
	before, _ := carriedReviews(t, service.store, id)
	checks := 0
	gate := func(context.Context, pgx.Tx, *model.AskApproval, model.AskApprovalDocument) (bool, error) {
		_, refused := pmdoc.ParseRendering(approved)
		if checks++; checks == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs)); err != nil {
				t.Errorf("install the schema whose callout holds paragraphs alone: %v", err)
			}
		}
		return refused != nil, nil
	}
	if err := joinedCommit(t, service, func(ctx context.Context, tx pgx.Tx) error {
		insertStoredVersion(ctx, t, tx, id, 3, approved)
		return CarryUploadedApproval(ctx, tx, service.events, gate, id, 3, approved, nil)
	}); err != nil {
		t.Fatalf("an upload whose form check an install overtook answered %v, want it taken", err)
	}
	if checks == 0 {
		t.Fatal("the upload ran no form check, so no install landed during one")
	}
	if got, _ := carriedReviews(t, service.store, id); got != before {
		t.Errorf("the carry left %d reviews, want the %d before it: the installed schema refuses the text's form", got, before)
	}
}

// A task count that an install overtakes publishes nothing; the same pass counts the issue again
// under the installed schema and publishes it, with no failed transaction and no drift left.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestATaskCountAnInstallOvertakesIsCountedAgainInItsPass(t *testing.T) {
	useCalloutKindUncreatable(t)
	database := storetest.Open(t)
	key := seedUncountedIssue(t, database, 1, oneOfTwo)
	service, _ := taskProgressService(t, database)
	counts, publishes := 0, 0
	var failed []error
	service.taskProgressTest = &taskProgressTest{taskProgressSeams: taskProgressSeams{
		inCount: func(context.Context, []string) {
			counts++
			if counts == 1 {
				installRespellingSchema(t)
			}
		},
		afterTransaction: func(record taskProgressTransaction) {
			if record.err != nil {
				failed = append(failed, record.err)
			}
			if record.phase == "publish" {
				publishes++
			}
		},
	}}
	if drift := service.ReconcileTaskProgress(context.Background()); drift {
		t.Error("the pass left drift")
	}
	if counts != 2 || publishes != 1 || len(failed) != 0 {
		t.Errorf("the pass counted %d times, published %d times and failed %v; want two counts, one publish and no failure", counts, publishes, failed)
	}
	if done, total, _ := taskCount(t, database, key); done != 1 || total != 2 {
		t.Errorf("the issue's published count is %d of %d, want 1 of 2", done, total)
	}
}

// A task count that an install overtakes after its write reached the transaction is rolled back
// and counted again in the same pass.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestATaskCountAnInstallOvertakesBeforeItsCommitIsCountedAgainInItsPass(t *testing.T) {
	useCalloutKindUncreatable(t)
	database := storetest.Open(t)
	key := seedUncountedIssue(t, database, 1, oneOfTwo)
	service, _ := taskProgressService(t, database)
	counts, writes := 0, 0
	service.taskProgressTest = &taskProgressTest{taskProgressSeams: taskProgressSeams{
		inCount: func(context.Context, []string) { counts++ },
		publishWritten: func(context.Context, uint32) {
			writes++
			if writes == 1 {
				installRespellingSchema(t)
			}
		},
	}}
	if drift := service.ReconcileTaskProgress(context.Background()); drift {
		t.Error("the pass left drift")
	}
	if counts != 2 || writes != 2 {
		t.Errorf("the pass counted %d times and wrote %d times, want two of each", counts, writes)
	}
	if done, total, _ := taskCount(t, database, key); done != 1 || total != 2 {
		t.Errorf("the issue's published count is %d of %d, want 1 of 2", done, total)
	}
}

// An edit notice whose versions an install overtook while the sweep compared them sends nothing
// and fails nothing; the next sweep sends it.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditNoticeAnInstallOvertakesIsSentByTheNextSweep(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, _ := newTestService(t)
	document := createProjectDocument(t, service.store, "First.")
	addPersonsVersion(t, service.store, document, 2, "Second.\n", model.Actor{Kind: "user", ID: "alice@example.com"})
	installed := false
	service.afterEditNoticeRead = func(string) {
		if !installed {
			installed = true
			installRespellingSchema(t)
		}
	}
	if sent, err := service.sendDueEditNotices(context.Background()); err != nil || sent != 0 {
		t.Fatalf("the sweep an install overtook = %d sent, %v; want none sent and no failure", sent, err)
	}
	if edits := humanEdits(t, service.store, document); len(edits) != 0 {
		t.Fatalf("the sweep an install overtook sent %d notices, want none", len(edits))
	}
	if sent, err := service.sendDueEditNotices(context.Background()); err != nil || sent != 1 {
		t.Fatalf("the next sweep = %d sent, %v; want the notice sent", sent, err)
	}
	if edits := humanEdits(t, service.store, document); len(edits) != 1 {
		t.Errorf("after the next sweep the document has %d notices, want 1", len(edits))
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditNoticeThatAnInstallMeetsWhileItsStepWaitsIsSent(t *testing.T) {
	useCalloutKindUncreatable(t)
	ctx := context.Background()
	service, artifactID := newServiceWithEditNoticeInAnHour(t)
	makeEditNoticeDue(t, service.store, artifactID)
	release := storetest.HoldInTurn(t, service.store, store.IssueOwner("DOC-1"))
	type sweep struct {
		sent int
		err  error
	}
	swept := make(chan sweep, 1)
	go func() {
		sent, err := service.sendDueEditNotices(ctx)
		swept <- sweep{sent, err}
	}()
	if got, early := storetest.AwaitWriterInMemory(t, service.store, "the notice's step", swept); early {
		t.Fatalf("the sweep ended with %+v while a write held the issue", got)
	}
	installRespellingSchema(t)
	release()
	if got := testwait.Receive(t, "the sweep to end once the issue is free", swept); got.err != nil || got.sent != 1 {
		t.Errorf("the sweep ended with %d sent, %v; want the notice sent", got.sent, got.err)
	}
	if edits := humanEdits(t, service.store, artifactID); len(edits) != 1 {
		t.Errorf("the document has %d notices, want 1", len(edits))
	}
}

// An install that lands while an edit notice's write waits for another writer sends nothing and
// fails nothing; the next sweep sends the notice.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditNoticeWhoseWriteAnInstallOvertakesIsSentByTheNextSweep(t *testing.T) {
	useCalloutKindUncreatable(t)
	ctx := context.Background()
	service, _ := newTestService(t)
	document := createProjectDocument(t, service.store, "First.")
	addPersonsVersion(t, service.store, document, 2, "Second.\n", model.Actor{Kind: "user", ID: "alice@example.com"})
	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select artifact_id from document_edit_notices where artifact_id = $1 for update`, document); err != nil {
		t.Fatal(err)
	}
	type sweep struct {
		sent int
		err  error
	}
	swept := make(chan sweep, 1)
	go func() {
		sent, err := service.sendDueEditNotices(ctx)
		swept <- sweep{sent, err}
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	installRespellingSchema(t)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the sweep the install overtook", swept); got.err != nil || got.sent != 0 {
		t.Fatalf("the sweep an install overtook = %d sent, %v; want none sent and no failure", got.sent, got.err)
	}
	if edits := humanEdits(t, service.store, document); len(edits) != 0 {
		t.Fatalf("the sweep an install overtook sent %d notices, want none", len(edits))
	}
	if sent, err := service.sendDueEditNotices(ctx); err != nil || sent != 1 {
		t.Fatalf("the next sweep = %d sent, %v; want the notice sent", sent, err)
	}
	if edits := humanEdits(t, service.store, document); len(edits) != 1 {
		t.Errorf("after the next sweep the document has %d notices, want 1", len(edits))
	}
}

func requireRoomOpen(t *testing.T, service *Service, id, what string) {
	t.Helper()
	state := service.room(id)
	state.mu.Lock()
	failures, failed := state.settleFailures, state.failed
	state.mu.Unlock()
	if failures != 0 || failed != nil {
		t.Errorf("%s: the room counted %d settlement failures and failed with %v, want neither", what, failures, failed)
	}
	if service.srv.GetDoc(id) == nil {
		t.Errorf("%s: the document is no longer open", what)
	}
}

// An install that lands right after a settlement stamped the open document's block ids, and a
// second one before it commits, refuse nothing: the document stays open and the stamped ids are
// stored.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestInstallsAfterASettlementsStampRefuseNothing(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	tree, err := treeOf(peer.doc)
	if err != nil {
		t.Fatalf("read the page's document: %v", err)
	}
	typed, err := pmdoc.Parse("A paragraph typed on a page, with no block id yet.\n")
	if err != nil {
		t.Fatal(err)
	}
	typed.Children[0].SetID("")
	tree.Children = append(tree.Children, typed.Children...)
	var updateErr error
	peer.send(func(txn *crdt.Transaction) { updateErr = pmdoc.Update(txn, peer.fragment, tree) })
	if updateErr != nil {
		t.Fatalf("type the paragraph on the page: %v", updateErr)
	}
	waitForLandedAppends(t, service, id)
	stamps, commits := 0, 0
	service.afterSettleStamp = func(string) {
		stamps++
		if stamps == 1 {
			installRespellingSchema(t)
		}
	}
	service.beforeSettleCommit = func(string) {
		commits++
		if commits == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Errorf("install the first schema again: %v", err)
			}
		}
	}
	settleCurrentGeneration(t, service, id)
	if stamps != 1 || commits == 0 {
		t.Fatalf("the settlement stamped %d times and committed %d times, want one stamp and a commit", stamps, commits)
	}
	requireRoomOpen(t, service, id, "after installs that followed a settlement's stamp")
	stored, err := service.storedTree(context.Background(), id)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	if repairs := pmdoc.BlockIDRepairCount(stored); repairs != 0 {
		t.Errorf("the stored document still owes %d block ids, want the stamped ids stored", repairs)
	}
	if markdown := latestVersionMarkdown(t, service, id); strings.Count(markdown, "typed on a page") != 1 {
		t.Errorf("the settlement stored %q, want the typed paragraph once", markdown)
	}
}

// An install that lands while a page's own commit is queued for its append leaves the document
// open, and the typed text is stored once.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallDuringAPagesAppendKeepsTheDocumentOpen(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	installed := false
	service.OnClassQueuedForTest(func(string, *roomCursor, uint64, bool, bool) {
		if !installed {
			installed = true
			installRespellingSchema(t)
		}
	})
	testcleanup.Add(t, func() { service.OnClassQueuedForTest(nil) })
	outside := peer.text("Outside paragraph")
	peer.send(func(tx *crdt.Transaction) {
		outside.Insert(tx, len("Outside paragraph"), ", typed on a page", nil)
	})
	waitForLandedAppends(t, service, id)
	if !installed {
		t.Fatal("the page's commit queued no append, so no install landed during it")
	}
	requireRoomOpen(t, service, id, "after an install during a page's append")
	settleCurrentGeneration(t, service, id)
	requireRoomOpen(t, service, id, "after the settlement that followed")
	if stored := latestVersionMarkdown(t, service, id); strings.Count(stored, "typed on a page") != 1 || strings.Count(stored, calloutKindDefault) != 2 {
		t.Errorf("the settlement stored %q, want the typed text once and both callouts in the installed schema's spelling", stored)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestARefusedOperationAcrossInstallsKeepsOnlyTheKeptRunsLossCheck(t *testing.T) {
	for _, row := range []struct {
		name     string
		installs int
	}{
		{name: "one install", installs: 1},
		{name: "a second install during the step's second run", installs: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			service, id := newResidentReadService(t, calloutsDocument)
			newRoomPeer(t, service, id, 1, reuseAlice, nil)
			waitForLandedAppends(t, service, id)
			checks := 0
			service.OnWriteSchemaCheckForTest(func() {
				checks++
				switch {
				case checks == 1:
					installRespellingSchema(t)
				case checks == 2 && row.installs == 2:
					installEarlierSchemaAgain(t)
				}
			})
			testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if _, err := service.ApplyOps(joined, id, []model.EditOp{insertRefusedAfterItsText}, reuseAgent, nil); !errors.As(err, new(*ErrInvalidCICheck)) {
				t.Fatalf("the insert %d installs overtook answered %v, want the written tree's ci_check refusal", row.installs, err)
			}
			if checks != row.installs+1 {
				t.Fatalf("the insert's step was checked %d times, want once and once more after each of %d installs", checks, row.installs)
			}
			if err := ledger.Commit(ctx); err != nil {
				t.Fatalf("commit the write: %v", err)
			}
			if lost, known := ledger.LostOps(id); !known || !slices.Equal(lost, []int{0}) {
				t.Errorf("published verdict = %v (known %t), want the kept run's lost operation [0]", lost, known)
			}
		})
	}
}
