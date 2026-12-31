//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A plain text read of a room loaded before an install that respells the document answers the
// installed schema's spelling, not the version stored before the install.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAPlainTextReadAfterAnInstallAnswersTheInstalledSpelling(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	settleCurrentGeneration(t, service, id)
	stored := latestVersionMarkdown(t, service, id)
	if markdown, _, err := service.TextWithToken(context.Background(), id); err != nil || markdown != stored {
		t.Fatalf("before the install the read answered %q (%v), want the stored %q", markdown, err, stored)
	}
	installRespellingSchema(t)
	markdown, _, err := service.TextWithToken(context.Background(), id)
	if err != nil || strings.Count(markdown, calloutKindDefault) != 2 {
		t.Errorf("after the install the read answered %q (%v), want both callouts in the installed schema's spelling", markdown, err)
	}
}

// A plain text read answers what the served schema makes of the document, also where the room was
// opened after an install and the last version was stored before it. Only a version that the
// served schema still spells alike is served as it is stored, and no such read renders.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAPlainTextReadOfADocumentOpenedAfterAnInstallAnswersTheInstalledSchema(t *testing.T) {
	for _, opened := range []struct {
		name string
		open func(t *testing.T, service *Service, id string) *Service
	}{
		{"a room opened again", func(t *testing.T, service *Service, id string) *Service {
			evictRoomLoadRoom(t, service, id)
			return service
		}},
		{"a server started after the install", func(t *testing.T, service *Service, _ string) *Service {
			started, _ := newTestServiceInstance(t, service.store)
			started.settle = time.Hour
			holdRoomsResident(t, started)
			return started
		}},
	} {
		for _, test := range []struct {
			name, markdown string
			moved          bool
		}{
			{"a default that the document takes moved", calloutsDocument, true},
			{"nothing that the document holds changed", "First paragraph.\n\nLast paragraph.\n", false},
		} {
			t.Run(opened.name+", "+test.name, func(t *testing.T) {
				pmdoctest.UseBlockSchema(t, calloutDefaults(t, nil, nil))
				service, id := newResidentReadService(t, test.markdown)
				settleCurrentGeneration(t, service, id)
				_, before, err := service.TextWithToken(context.Background(), id)
				if err != nil {
					t.Fatalf("read before the install: %v", err)
				}
				installCalloutDefaults(t, "warning", nil)
				cold, _ := newTestServiceInstance(t, service.store)
				want, wantToken, err := cold.TextWithToken(context.Background(), id)
				if err != nil || (wantToken != before) != test.moved {
					t.Fatalf("a cold read after the install answered the token %q (%v), want one other than %q: %t", wantToken, err, before, test.moved)
				}

				reader := opened.open(t, service, id)
				warmRooms(t, reader, []string{id})
				renders := countRenders(t)
				for range 2 {
					markdown, token, err := reader.TextWithToken(context.Background(), id)
					if err != nil || markdown != want || token != wantToken {
						t.Fatalf("the read answered %q with the token %q (%v), want a cold read's %q with %q", markdown, token, err, want, wantToken)
					}
				}
				stored, err := reader.TextWithSchemaVersion(context.Background(), id)
				if err != nil || (stored.RendererVersion != nil) == test.moved {
					t.Errorf("the read served the stored version: %t (%v), want %t", stored.RendererVersion != nil, err, !test.moved)
				}
				if made := renders(); len(made) != 0 {
					t.Errorf("the reads of the opened room rendered %d times:\n%s", len(made), renderedList(made))
				}
				if _, err := joinedApplyOps(reader, id, []model.EditOp{{Op: "insert", After: "end", Markdown: "The agent's line."}}, reuseAgent, &model.EditPrecondition{Document: wantToken}); err != nil {
					t.Errorf("an edit that names the token of the read answered %v", err)
				}
			})
		}
	}
}

// An edit that fits only without its image links under the schema that an install replaces keeps
// them where the installed schema spells the document shorter.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditThatDroppedItsImageLinksKeepsThemWhereAnInstallMakesRoom(t *testing.T) {
	useCalloutKindUncreatable(t)
	const link = "https://u.test"
	const prefix, suffix = ":::callout{#c1 title=\"\"}\nInside the callout.\n:::\n\n", "\n\n[![x](i.png)](" + link + ") The end.\n"
	service, id := newResidentReadService(t, prefix+strings.Repeat("a", pmdoc.MaxDocumentBytes-len(prefix)-len(suffix)-1)+suffix)
	if before, err := service.Text(context.Background(), id); err != nil || len(before) != pmdoc.MaxDocumentBytes-1 || !strings.Contains(before, link) {
		t.Fatalf("the document holds %d bytes with link=%t before the edit (%v), want %d with it", len(before), strings.Contains(before, link), err, pmdoc.MaxDocumentBytes-1)
	}
	installRespellingSchema(t)
	installAtSchemaCheck(t, service, 1, func() {
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
			t.Errorf("install the schema that leaves a callout's kind out: %v", err)
		}
	})

	answer, err := joinedApplyOps(service, id, []model.EditOp{{Op: "replace", Find: "The end.", With: "The end.."}}, reuseAgent, nil)
	if err != nil {
		t.Fatalf("the edit across the install = %.300v, want it taken", err)
	}
	stored, token, err := service.TextWithToken(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != pmdoc.MaxDocumentBytes || !strings.Contains(stored, link) || !strings.HasSuffix(stored, "The end..\n") {
		t.Errorf("the edit stored %d bytes with link=%t, want %d with the link", len(stored), strings.Contains(stored, link), pmdoc.MaxDocumentBytes)
	}
	if answer.Token != token || !strings.Contains(answer.Written, link) {
		t.Errorf("the edit answers the token %q with link=%t, want the stored document's %q with it", answer.Token, strings.Contains(answer.Written, link), token)
	}
}

// After an install that changes which block types wait, a commit beside the blocks, made after a
// resident read rebuilt the room's rendering under the installed schema, notes the asks the
// installed schema reads: an ask block that no longer waits is no longer one.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestACommitAfterAWaitingTypesInstallNotesTheInstalledSchemasAsks(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	service, id := newResidentReadService(t, ":::ask{#ttl urgency=\"med\" multiple=\"false\"}\nWhich cache TTL?\n:::\n\nOutside paragraph.\n")
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	if err := pmdoc.Install(pmdoctest.WaitingCopySchema("poll")); err != nil {
		t.Fatalf("install the schema in which poll and not ask waits: %v", err)
	}
	if _, _, err := service.TextWithBlocks(context.Background(), id); err != nil {
		t.Fatalf("the resident read after the install: %v", err)
	}
	notes := make(chan []byte, 8)
	service.OnCommitNoteForTest(func(room string, note []byte) {
		if room == id {
			notes <- bytes.Clone(note)
		}
	})
	testcleanup.Add(t, func() { service.OnCommitNoteForTest(nil) })
	peer.sync()
	outside := peer.text("Outside paragraph")
	peer.send(func(tx *crdt.Transaction) {
		outside.Insert(tx, len("Outside paragraph"), ", typed on a page", nil)
	})
	note, err := decodeCommitNote(testwait.Receive(t, "the note of the commit beside the ask", notes))
	if err != nil {
		t.Fatal(err)
	}
	if len(note.Asks) != 0 {
		t.Errorf("the commit beside the ask after the install noted the asks %v, want none: ask no longer waits", note.Asks)
	}
}

// A document's windows that an install overtakes while the pass writes them are not committed;
// the next pass writes them.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestADocumentsWindowsAnInstallOvertakesAreLeftForTheNextPass(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newTestService(t)
	installed := false
	service.beforeIndexCheck = func(string) {
		if !installed {
			installed = true
			installRespellingSchema(t)
		}
	}
	if windowed, err := service.windowDocument(context.Background(), id); err != nil || windowed || !installed {
		t.Fatalf("a window pass an install overtook = %v (%v), installed %t; want nothing written and no failure", windowed, err, installed)
	}
	if windowed, err := service.windowDocument(context.Background(), id); err != nil || !windowed {
		t.Fatalf("the next window pass = %v (%v), want the windows written", windowed, err)
	}
}

// A repair of an owner's window block IDs that an install overtakes stores neither windows nor a
// reason, and leaves the owner listed; the next repair of the owner settles or refuses it.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAWindowMembershipRepairAnInstallOvertakesIsLeftForTheNextStep(t *testing.T) {
	document := func(t *testing.T, database *store.Store, service *Service) (string, string) {
		id := writeIndexedDocument(t, database, service, "overtaken", calloutsDocument)
		settle(t, database, id)
		if windowed, err := service.windowDocument(t.Context(), id); err != nil || !windowed {
			t.Fatalf("initial windows = %t, %v", windowed, err)
		}
		return id, id
	}
	for _, test := range []struct {
		name, kind, windowKind string
		make                   func(t *testing.T, database *store.Store, service *Service) (id, ownerKey string)
		refused                lastingRefusal
	}{
		{name: "a document", kind: "document", windowKind: refs.DocumentWindowKind, make: document},
		{name: "a document that the repair refuses", kind: "document", windowKind: refs.DocumentWindowKind, refused: refusedRetiredIndex,
			make: func(t *testing.T, database *store.Store, service *Service) (string, string) {
				id, key := document(t, database, service)
				retireCommitted(t, database, id)
				membershipExec(t, database, `delete from document_block_versions where artifact_id = $1`, id)
				return id, key
			}},
		{name: "a comment", kind: "comment", windowKind: "comment_block",
			make: func(t *testing.T, database *store.Store, service *Service) (string, string) {
				comment, _, _ := seedItemsWithBlocks(t, database)
				reconcileBlockIndex(t, service, "")
				return comment, "comment/" + comment
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			database, service := blockIndexService(t)
			id, key := test.make(t, database, service)
			want := windowsOf(t, database, test.windowKind, key)
			if len(want) == 0 {
				t.Fatal("the owner has no windows to repair")
			}
			membershipExec(t, database, `update embeddings set covers = array['obsolete'] where kind = $1`, test.windowKind)
			membershipExec(t, database, `update embedding_queue set covers = array['obsolete'] where kind = $1`, test.windowKind)
			membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ($1, $2)`, test.kind, id)
			before := windowsOf(t, database, test.windowKind, key)
			installed := false
			service.beforeIndexCheck = func(owner string) {
				if owner == id && !installed {
					installed = true
					installRespellingSchema(t)
				}
			}
			if settled, err := service.repairWindowOwner(t.Context(), test.kind, id); err != nil || settled || !installed {
				t.Fatalf("a repair an install overtook = %t (%v), installed %t; want nothing settled and no failure", settled, err, installed)
			}
			if reason, owed := membershipReasons(t, database)[id]; !owed || reason != "" {
				t.Fatalf("after the overtaken repair the owner is listed %t with the reason %q, want it listed with none", owed, reason)
			}
			if after := windowsOf(t, database, test.windowKind, key); !reflect.DeepEqual(after, before) {
				t.Fatalf("the overtaken repair left windows that cover %v, want what they covered before, %v", after, before)
			}
			settled, err := service.repairWindowOwner(t.Context(), test.kind, id)
			var refused lastingRefusal
			if errors.As(err, &refused); refused != test.refused || settled == (test.refused != "") || test.refused == "" && err != nil {
				t.Fatalf("the next repair = %t (%v), want it settled or refused with %q", settled, err, test.refused)
			}
			if test.refused != "" {
				want = before
			}
			if after := windowsOf(t, database, test.windowKind, key); !reflect.DeepEqual(after, want) {
				t.Errorf("after the next repair the windows cover %v, want %v", after, want)
			}
		})
	}
}

// An excerpt record whose read an install overtook is not committed and is left for the next
// pass, without a deferral; under the served schema the record is kept.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnExcerptRecordAnInstallOvertookIsLeftForTheNextPass(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newTestService(t)
	read := pmdoc.ServedSchema()
	installRespellingSchema(t)
	drift := refs.ExcerptDrift{FromID: id, Version: 1}
	if outcome, err := service.recordReconciledExcerpts(context.Background(), drift, nil, nil, read); err != nil || outcome != excerptOvertaken {
		t.Fatalf("an excerpt record whose read an install overtook = %v (%v), want it left for the next pass", outcome, err)
	}
	if outcome, err := service.recordReconciledExcerpts(context.Background(), drift, nil, nil, pmdoc.ServedSchema()); err != nil || outcome != excerptRecorded {
		t.Fatalf("the excerpt record read under the served schema = %v (%v), want it recorded", outcome, err)
	}
}

// A rebuild from new markdown of a document whose history cannot load, which an install
// overtakes, stores its version spelled whole under the installed schema.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestARebuildAcrossAnInstallStoresTheServedSchemasWholeRender(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newTestService(t)
	seedServiceText(t, service, id, "First paragraph.\n")
	closeDocumentRoom(t, service, id)
	corruptStoredHistory(t, service.store, id)
	installAtFirstWriteCheck(t, service)
	markdown := calloutsDocument
	if _, _, err := rebuildDocument(t, service, id, &markdown); err != nil {
		t.Fatalf("a rebuild an install overtook answered %v, want it taken", err)
	}
	if stored := latestVersionMarkdown(t, service, id); strings.Count(stored, calloutKindDefault) != 2 {
		t.Errorf("the rebuild stored %q, want both callouts in the installed schema's spelling", stored)
	}
}

// A rebuild from the stored updates leaves its version to the settlement it owes, and a rebuild from
// markdown stores its own.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestARebuildAcrossAnInstallLeavesAVersionThatNamesTheServedSchema(t *testing.T) {
	markdown := calloutsDocument
	for _, test := range []struct {
		name     string
		markdown *string
		from     RebuildFrom
		version  int
	}{
		{"from the stored updates", nil, FromStoredUpdates, 1},
		{"from markdown", &markdown, FromMarkdown, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "Outside paragraph.\n")
			base := newProofHistory(t, 1).write("Outside paragraph.\n")
			appendUpdates(t, NewPgVersioned(database), artifactID, base, newProofHistory(t, 2, base).write(calloutsDocument))
			service, held, _ := newUnloadableService(t, database)
			held.broken.Store(true)
			before := pmdoc.ServedSchema().Digest()
			installAtFirstWriteCheck(t, service)

			report, _, err := rebuildDocument(t, service, artifactID, test.markdown)
			if err != nil {
				t.Fatalf("a rebuild an install overtook answered %v, want it taken", err)
			}
			requireSource(t, report, test.from, test.version)
			settleCurrentGeneration(t, service, artifactID)

			served := pmdoc.ServedSchema().Digest()
			var named string
			if err := database.Pool.QueryRow(t.Context(), `
				select form.schema_digest from artifact_versions version
				join artifact_version_forms form on form.version_id = version.id
				where version.artifact_id = $1 order by version.number desc limit 1
			`, artifactID).Scan(&named); err != nil {
				t.Fatalf("read the schema the latest version names: %v", err)
			}
			if named != served || served == before {
				t.Errorf("the latest version names the schema %s, want the installed %s (%s before the install)", named, served, before)
			}
			if stored := latestVersionMarkdown(t, service, artifactID); strings.Count(stored, calloutKindDefault) != 2 {
				t.Errorf("the latest version holds %q, want both callouts in the installed schema's spelling", stored)
			}
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestARebuildAcrossAnInstallStillResolvesAClosedIssuesAsk(t *testing.T) {
	useCalloutKindUncreatable(t)
	before := pmdoc.ServedSchema()
	requireRebuildResolvesAClosedIssuesAsk(t, func(service *Service) { installAtFirstWriteCheck(t, service) })
	if pmdoc.ServedSchema() == before {
		t.Fatal("no install overtook the rebuild")
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestARebuildAcrossAnInstallTakesTheHeldBackEditThatTheInstalledSchemaAdmits(t *testing.T) {
	const saved = ":::callout{#c1}\nInside.\n:::\n\nOutside paragraph.\n"
	const edited = ":::callout{#c1}\nInside.\n:::\n\nOutside paragraph, edited.\n"
	const listed = ":::callout{#c1}\nInside.\n\n- A held-back item.\n:::\n\nOutside paragraph, edited.\n"
	for _, test := range []struct {
		name             string
		before, after    pmdoc.BlockContentRule
		heldBackEditTook int
	}{
		{"an install that admits a list in a callout", pmdoc.BlockContentParagraphs, pmdoc.BlockContentBlocks, 1},
		{"an install that refuses a list in a callout", pmdoc.BlockContentBlocks, pmdoc.BlockContentParagraphs, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := storetest.Open(t)
			artifactID := createDocument(t, database, saved)
			base := newProofHistory(t, 1).write(saved)
			edit := newProofHistory(t, 2, base).write(edited)
			heldBack := newProofHistory(t, 3, base, edit).write(listed)
			persist := NewPgVersioned(database)
			appendUpdates(t, persist, artifactID, base, edit)
			if _, _, err := persist.AppendGuardedUpdate(context.Background(), artifactID, heldBack); err != nil {
				t.Fatalf("append the edit that the server holds back: %v", err)
			}
			service, held, _ := newUnloadableService(t, database)
			held.broken.Store(true)
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutContentSchema(t, test.before))
			installed := false
			service.OnWriteSchemaCheckForTest(func() {
				if !installed {
					installed = true
					if err := pmdoc.Install(pmdoctest.CalloutContentSchema(t, test.after)); err != nil {
						t.Errorf("install the schema that overtakes the rebuild: %v", err)
					}
				}
			})
			testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })

			report, _, err := rebuildDocument(t, service, artifactID, nil)
			if err != nil || !installed {
				t.Fatalf("the rebuild answered %v, installed %t; want it taken under the installed schema", err, installed)
			}
			requireSource(t, report, FromStoredUpdates, 1)
			text, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the rebuilt document: %v", err)
			}
			if strings.Count(text, "Outside paragraph, edited.") != 1 {
				t.Errorf("the rebuilt document reads %q, want the edit of the paragraph once", text)
			}
			if took := strings.Count(text, "A held-back item."); took != test.heldBackEditTook {
				t.Errorf("the rebuilt document reads %q, which holds the held-back edit %d times, want %d", text, took, test.heldBackEditTook)
			}
		})
	}
}

// A seed that an install changing which block types wait overtakes before its commit records the
// authors of the ask blocks the seed was made with.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestASeedAcrossAWaitingTypesInstallRecordsTheAskAuthorsItWasMadeWith(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	service, id := newTestService(t)
	seeder := model.Actor{Kind: "user", ID: "seed"}
	if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
		if _, err := service.SeedText(ctx, id, ":::ask{#ttl urgency=\"med\" multiple=\"false\"}\nWhich cache TTL?\n:::\n", seeder); err != nil {
			return err
		}
		if err := pmdoc.Install(pmdoctest.WaitingCopySchema("poll")); err != nil {
			t.Fatalf("install the schema in which poll and not ask waits: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("the seed an install overtook answered %v, want it taken", err)
	}
	if recorded := recordedAskAuthors(t, service.store, id); recorded["ttl"] != seeder {
		t.Errorf("the seed recorded the ask authors %+v, want ttl recorded as the seeder", recorded)
	}
}

// An asked-text read that an install overtakes after its document read answers what a read made
// after the install answers, not the previous schema's read with asks taken under the installed one.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnAskedTextReadAnInstallOvertakesAnswersTheInstalledSchemasRead(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument+"\n:::ask{#ttl urgency=\"med\" multiple=\"false\"}\nWhich cache TTL?\n:::\n")
	installed := false
	service.afterDocumentRead = func(string) {
		if !installed {
			installed = true
			installRespellingSchema(t)
		}
	}
	overtaken, err := service.TextWithAsks(context.Background(), id, true)
	if err != nil || !installed {
		t.Fatalf("the asked-text read an install overtook answered %v, installed %t", err, installed)
	}
	fresh, err := service.TextWithAsks(context.Background(), id, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(overtaken, fresh) || strings.Count(overtaken.Markdown, calloutKindDefault) != 2 {
		t.Errorf("the read an install overtook answered\n  %+v\nwant the read after the install\n  %+v", overtaken, fresh)
	}
}

//nolint:paralleltest // it installs the process-wide schema while the nested read runs.
func TestAReadUnderACapturedSchemaLeavesItsRepeatsToTheOuterRead(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument+"\n:::ask{#ttl urgency=\"med\" multiple=\"false\"}\nWhich cache TTL?\n:::\n")
	for _, read := range []func(context.Context, string, bool) (AskedText, error){service.TextWithAsks, service.KeptText} {
		plain, err := read(t.Context(), id, true)
		if err != nil {
			t.Fatal(err)
		}
		captured, err := read(WithCapturedSchema(t.Context(), pmdoc.ServedSchema()), id, true)
		if err != nil || !reflect.DeepEqual(captured, plain) {
			t.Fatalf("an unchanged captured schema answered %+v (%v), want %+v", captured, err, plain)
		}
	}
	want, err := service.TextWithAsks(t.Context(), id, true)
	if err != nil {
		t.Fatal(err)
	}
	reads, attempts := 0, 0
	service.afterDocumentRead = func(string) {
		if reads++; reads > 2 {
			return
		}
		since := 1
		if reads == 2 {
			since = pmdoc.BuiltSchemaVersion() + 1
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { service.afterDocumentRead = nil })
	made, _, err := pmdoc.UnderOneSchema(t.Context(), func(schema pmdoc.Schema) (AskedText, error) {
		attempts++
		return service.TextWithAsks(WithCapturedSchema(t.Context(), schema), id, true)
	})
	if err != nil || attempts != 3 || reads != 3 || !reflect.DeepEqual(made, want) {
		t.Fatalf("outer attempts=%d nested reads=%d result=%+v error=%v, want three of each and an undisturbed read's %+v", attempts, reads, made, err, want)
	}
}

// A commit that leaves the document outside the schema leaves the room no rendering, so the next
// commit, which brings the document back inside the schema, renders it whole rather than taking the
// rendering from before the failed commit.
func TestACommitAfterOneOutsideTheSchemaRendersTheDocumentWhole(t *testing.T) {
	t.Parallel()
	const markdown = "First paragraph.\n\nSecond paragraph.\n"
	service, id := newResidentReadService(t, markdown)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	room := peer.room()
	waitForLandedAppends(t, service, id)
	if _, _, err := service.TextWithBlocks(context.Background(), id); err != nil {
		t.Fatalf("the resident read before the commits: %v", err)
	}
	notes := make(chan []byte, 8)
	service.OnCommitNoteForTest(func(name string, note []byte) {
		if name == id {
			notes <- bytes.Clone(note)
		}
	})
	testcleanup.Add(t, func() { service.OnCommitNoteForTest(nil) })
	if err := service.InjectSchemaInvalidForTest(context.Background(), id); err != nil {
		t.Fatalf("commit an element outside the schema: %v", err)
	}
	if note, err := decodeCommitNote(testwait.Receive(t, "the note of the commit outside the schema", notes)); err != nil || note.Verdict != "outside" {
		t.Fatalf("the commit outside the schema noted %+v (%v), want the verdict outside", note, err)
	}
	rendering := service.renderingOf(room)
	var held, cached *layoutRendering
	room.View(func(*crdt.ApplyView) {
		held = rendering.rendering
		rendering.resident.mu.Lock()
		cached = rendering.resident.rendering
		rendering.resident.mu.Unlock()
	})
	if held != nil || cached != nil {
		t.Fatalf("after the commit outside the schema the room holds the rendering %v and its reads the rendering %v, want neither", held, cached)
	}
	if text, _, err := service.TextWithBlocks(context.Background(), id); !errors.Is(err, ErrDocOutsideSchema) {
		t.Fatalf("a read after the commit outside the schema answered %q (%v), want %v", text, err, ErrDocOutsideSchema)
	}
	paths := commitNotePathsOf(service)
	peer.sync()
	peer.send(func(tx *crdt.Transaction) { peer.fragment.Delete(tx, 0, 1) })
	note, err := decodeCommitNote(testwait.Receive(t, "the note of the commit back inside the schema", notes))
	if err != nil {
		t.Fatal(err)
	}
	after := commitNotePathsOf(service)
	if got := (commitNotePaths{whole: after.whole - paths.whole, spliced: after.spliced - paths.spliced}); got != (commitNotePaths{whole: 1}) || note.Verdict != "inside" {
		t.Errorf("the commit back inside the schema rendered whole %d times and spliced %d times with the verdict %s, want one whole render inside the schema", got.whole, got.spliced, note.Verdict)
	}
	waitForLandedAppends(t, service, id)
	if text, _, err := service.TextWithBlocks(context.Background(), id); err != nil || text != markdown {
		t.Errorf("the read after the two commits answered %q (%v), want %q", text, err, markdown)
	}
}

// An agent's edit that an install overtakes between its change and its read of the changed
// document stores the edit spelled whole under the installed schema.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditOvertakenBeforeItReadsItsChangeIsTakenUnderTheInstalledSchema(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	met := liveTree(t, service, id)
	op := model.EditOp{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."}
	installed := false
	service.afterLiveChange = func() {
		if !installed {
			installed = true
			installRespellingSchema(t)
		}
	}
	if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
		if _, err := service.ApplyOps(ctx, id, []model.EditOp{op}, reuseAgent, nil); err != nil {
			return err
		}
		_, err := service.SnapshotVersion(ctx, id, reuseAgent)
		return err
	}); err != nil || !installed {
		t.Fatalf("an edit an install overtook before its read answered %v, installed %t; want it taken", err, installed)
	}
	edited, err := applyAlone(met, op)
	if err != nil {
		t.Fatal(err)
	}
	want, err := documentMarkdown(edited)
	if err != nil {
		t.Fatal(err)
	}
	if stored := latestVersionMarkdown(t, service, id); stored != want || strings.Count(stored, calloutKindDefault) != 2 {
		t.Errorf("the edit stored %q, want the whole render under the installed schema %q", stored, want)
	}
}

// An agent's edit that an install overtakes between its change and its read, where the installed
// schema leaves the document outside it, answers what the same edit sent after the install
// answers: the refusal of a document outside the schema, never an internal error.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditATighteningInstallOvertakesBeforeItReadsItsChangeIsRefusedAsOutsideTheSchema(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	service, id := newResidentReadService(t, ":::callout{#c1}\n- the first item\n- the second item\n:::\n\nOutside paragraph.\n")
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	installed := false
	service.afterLiveChange = func() {
		if !installed {
			installed = true
			if err := pmdoc.Install(pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs)); err != nil {
				t.Errorf("install the schema whose callout holds paragraphs alone: %v", err)
			}
		}
	}
	edit := applyOps(service, id, reuseAgent, model.EditOp{Op: "replace", Find: "Outside paragraph.", With: "Outside paragraph, edited by an agent."})
	if err := joinedWrite(service, edit); !installed || !errors.Is(err, ErrDocOutsideSchema) {
		t.Fatalf("an edit a tightening install overtook before its read answered %v, installed %t; want %v", err, installed, ErrDocOutsideSchema)
	}
	if err := joinedWrite(service, edit); !errors.Is(err, ErrDocOutsideSchema) {
		t.Errorf("the same edit sent after the install answered %v, want %v", err, ErrDocOutsideSchema)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestATextReadOfATreeAnInstallOvertakesAnswersUnderOneSchema(t *testing.T) {
	type read struct {
		markdown, token string
		blocks          any
	}
	readers := []struct {
		name string
		read func(ctx context.Context, service *Service, id string) (read, error)
	}{
		{"Text", func(ctx context.Context, service *Service, id string) (got read, err error) {
			got.markdown, err = service.Text(ctx, id)
			return got, err
		}},
		{"TextWithSchemaVersion", func(ctx context.Context, service *Service, id string) (read, error) {
			stored, err := service.TextWithSchemaVersion(ctx, id)
			return read{markdown: stored.Text}, err
		}},
		{"TextWithToken", func(ctx context.Context, service *Service, id string) (got read, err error) {
			got.markdown, got.token, err = service.TextWithToken(ctx, id)
			return got, err
		}},
		{"TextWithBlocks", func(ctx context.Context, service *Service, id string) (read, error) {
			markdown, blocks, err := service.TextWithBlocks(ctx, id)
			return read{markdown: markdown, blocks: blocks}, err
		}},
		{"TextWithTokenAndBlocks", func(ctx context.Context, service *Service, id string) (read, error) {
			markdown, token, blocks, err := service.TextWithTokenAndBlocks(ctx, id)
			return read{markdown: markdown, token: token, blocks: blocks}, err
		}},
		{"indexedRead", func(ctx context.Context, service *Service, id string) (read, error) {
			markdown, blocks, _, err := service.indexedRead(ctx, id)
			return read{markdown: markdown, blocks: blocks}, err
		}},
	}
	requireOneSchema := func(ctx context.Context, service *Service, id, newest string) {
		t.Helper()
		for _, reader := range readers {
			installCalloutDefaults(t, "note", nil)
			installed := false
			service.afterDocumentRead = func(string) {
				if !installed {
					installed = true
					installCalloutDefaults(t, "warning", "Draft")
				}
			}
			overtaken, err := reader.read(ctx, service, id)
			if err != nil || !installed {
				t.Fatalf("%s across the install answered %v, installed %t", reader.name, err, installed)
			}
			fresh, err := reader.read(ctx, service, id)
			if err != nil {
				t.Fatalf("%s after the install: %v", reader.name, err)
			}
			if strings.Count(fresh.markdown, ` kind="warning"`) != 2 || !strings.Contains(fresh.markdown, newest) {
				t.Fatalf("%s after the install answered %q, want both callouts of the kind warning, and %q", reader.name, fresh.markdown, newest)
			}
			if !reflect.DeepEqual(overtaken, fresh) {
				t.Errorf("%s across the install answered\n  %+v\nwant the read after the install\n  %+v", reader.name, overtaken, fresh)
			}
		}
	}
	t.Run("a room behind the stored head", func(t *testing.T) {
		pmdoctest.UseBlockSchema(t, calloutDefaults(t, nil, nil))
		database := storetest.Open(t)
		id := createDocument(t, database, "a room behind the head")
		history := newProofHistory(t, 731)
		appendUpdates(t, NewPgVersioned(database), id, history.write(calloutsDocument))
		reader := newBehindReader(t, database)
		reader.open(t, id)
		appendUpdates(t, NewPgVersioned(database), id, history.write(calloutsDocument+"\nFrom the other process.\n"))
		requireOneSchema(t.Context(), reader.Service, id, "From the other process.")
		if !roomBehind(t, reader.Service, id) {
			t.Error("the reader's room caught up with the head, so the reads took no tree of its own")
		}
	})
	t.Run("the copy of an open write", func(t *testing.T) {
		pmdoctest.UseBlockSchema(t, calloutDefaults(t, nil, nil))
		service, id := newResidentReadService(t, calloutsDocument)
		if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
			if _, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "insert", After: "end", Markdown: "The agent's line."}}, reuseAgent, nil); err != nil {
				return err
			}
			requireOneSchema(ctx, service, id, "The agent's line.")
			return nil
		}); err != nil {
			t.Fatalf("the write whose document was read answered %v, want it stored", err)
		}
	})
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditsGuardIsJudgedAgainAfterAnInstall(t *testing.T) {
	type tokens struct{ callout, paragraph string }
	for _, test := range []struct {
		name  string
		guard func(earlier, later tokens, paragraph string) model.EditBlockPrecondition
		fits  func(error) bool
	}{
		{"the token under the installed schema", func(_, later tokens, _ string) model.EditBlockPrecondition {
			return model.EditBlockPrecondition{ID: "c1", Token: later.callout}
		}, func(err error) bool { return err == nil }},
		{"the token under the schema before", func(earlier, _ tokens, _ string) model.EditBlockPrecondition {
			return model.EditBlockPrecondition{ID: "c1", Token: earlier.callout}
		}, func(err error) bool {
			var failed *ErrPreconditionFailed
			return errors.As(err, &failed)
		}},
		{"no token of the block that the edit removes", func(earlier, _ tokens, paragraph string) model.EditBlockPrecondition {
			return model.EditBlockPrecondition{ID: paragraph, Token: earlier.paragraph}
		}, func(err error) bool {
			var invalid *ErrInvalidPrecondition
			return errors.As(err, &invalid)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, calloutDefaults(t, nil, nil))
			service, id := newResidentReadService(t, calloutsDocument)
			read := func() (held tokens, paragraph string) {
				_, blocks, err := service.TextWithBlocks(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				for _, block := range blocks {
					switch {
					case block.ID == "c1":
						held.callout = block.Token
					case block.Type == "paragraph" && paragraph == "":
						held.paragraph, paragraph = block.Token, block.ID
					}
				}
				return held, paragraph
			}
			installCalloutDefaults(t, "warning", "Draft")
			later, _ := read()
			installCalloutDefaults(t, "note", nil)
			earlier, paragraph := read()
			if earlier.callout == later.callout || earlier.callout == "" || later.callout == "" || earlier.paragraph != later.paragraph || paragraph == "" {
				t.Fatalf("the two schemas give the tokens %+v and %+v, paragraph %q; want one that moves and one that stays", earlier, later, paragraph)
			}
			installAtSchemaCheck(t, service, 1, func() { installCalloutDefaults(t, "warning", "Draft") })

			err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
				_, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "delete", Block: "c1"}}, reuseAgent,
					&model.EditPrecondition{Blocks: []model.EditBlockPrecondition{test.guard(earlier, later, paragraph)}})
				return err
			})

			if !test.fits(err) {
				t.Errorf("the guarded edit across the install answered %v", err)
			}
			markdown, readErr := service.Text(t.Context(), id)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if held := strings.Contains(markdown, "Inside the first callout."); held != (err != nil) {
				t.Errorf("after the edit that answered %v the document holds the block %t:\n%s", err, held, markdown)
			}
		})
	}
}
