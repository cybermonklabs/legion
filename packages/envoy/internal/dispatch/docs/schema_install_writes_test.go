//go:build testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestANamedVersionAfterAnEditsAnchorRefreshAcrossAnInstallStoresTheInstalledSpelling(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	steps := 0
	service.OnWriteStepForTest(func(*Ledger) {
		if steps++; steps == 2 {
			installRespellingSchema(t)
		}
	})
	testcleanup.Add(t, func() { service.OnWriteStepForTest(nil) })
	if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
		if _, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."}}, reuseAgent, nil); err != nil {
			return err
		}
		_, err := service.NamedVersion(ctx, id, "Named after the edit", model.Actor{Kind: "session", ID: "session-0123456789abcdef"})
		return err
	}); err != nil {
		t.Fatalf("an edit and a named version an install overtook answered %v, want them taken", err)
	}
	if steps < 2 {
		t.Fatalf("the write ran %d schema-dependent steps, so no install landed after the edit's", steps)
	}
	if stored := latestVersionMarkdown(t, service, id); strings.Count(stored, calloutKindDefault) != 2 || !strings.Contains(stored, "edited by an agent") {
		t.Errorf("the named version stored %q, want the edit with both callouts in the installed schema's spelling", stored)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnUploadAnInstallOvertakesAnswersAndStoresTheInstalledSpelling(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, "Outside paragraph.\n\nLast paragraph.\n")
	placeUploadAnchors(t, service, id, []uploadAnchor{{MarkComment, "Outside paragraph."}})
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	base := liveDocumentToken(t, service, id)
	installAtFirstWriteCheck(t, service, pmdoctest.CalloutKindCreatableSince(t, 1))
	uploaded := strings.Replace(calloutsDocument, "Last paragraph.", "Last paragraph, uploaded.", 1)
	var answered string
	if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
		stored, err := service.ReplaceText(ctx, id, uploaded, reuseAgent, base)
		if err != nil {
			return err
		}
		answered = stored.Markdown
		ledger := ledgerFrom(ctx)
		_, err = ledger.QueueVersion(ctx, id, stored, []model.Actor{reuseAgent}, nil)
		return err
	}); err != nil {
		t.Fatalf("an upload an install overtook answered %v, want it taken", err)
	}
	if strings.Count(answered, calloutKindDefault) != 2 || !strings.Contains(answered, "uploaded") {
		t.Errorf("the upload answered %q, want the uploaded text with both callouts in the installed schema's spelling", answered)
	}
	if stored := latestVersionMarkdown(t, service, id); stored != answered {
		t.Errorf("the version queued after the upload holds %q, want the %q the upload answered", stored, answered)
	}
	number := latestVersionNumber(t, service, id)
	if stored, held := versionTokens(t, service, id, number); stored != held {
		t.Errorf("version %d holds the token %q, want the one of the document at that version, %s", number, stored, held)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestASeedsVersionQueuedAfterATighteningInstallKeepsTheSeedsStamp(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	service, id := newTestService(t)
	seeder := model.Actor{Kind: "user", ID: "seed"}
	if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
		stored, err := service.SeedText(ctx, id, ":::callout{#c1}\n- An item.\n:::\n\nA paragraph.\n", seeder)
		if err != nil {
			return err
		}
		if err := pmdoc.Install(pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs)); err != nil {
			t.Fatalf("install the schema whose callout holds paragraphs alone: %v", err)
		}
		ledger := ledgerFrom(ctx)
		_, err = ledger.QueueVersion(ctx, id, stored, []model.Actor{seeder}, nil)
		return err
	}); err != nil {
		t.Fatalf("the seed and its version answered %v, want them taken", err)
	}
	var token *string
	var renderer *int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select document_token, renderer_version from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, id).Scan(&token, &renderer); err != nil {
		t.Fatalf("read the version's render stamp: %v", err)
	}
	if token == nil || renderer == nil {
		t.Errorf("the seed's version stored the render stamp %v, %v; want the stamp the seed made", token, renderer)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestARebuildAcrossAWaitingTypesInstallStatesNoRemovalItsFirstRunStaged(t *testing.T) {
	schema := installedSchema(t)
	pmdoctest.UseBlockSchema(t, schema)
	for _, install := range []bool{false, true} {
		name := "no install"
		if install {
			name = "waiting types install"
		}
		t.Run(name, func(t *testing.T) {
			if err := pmdoc.Install(schema); err != nil {
				t.Fatal(err)
			}
			const head = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n"
			issue := newSpecIssue(t, head+specAskBlock("q-gone", "Which store holds the corpus?"))
			ask := issue.answer(issue.spec, "q-gone", "The database we run.")
			reconcileBlockIndex(t, issue.service, "")
			var waiting int
			if err := issue.database.Pool.QueryRow(context.Background(), `
				select count(*) from document_blocks where artifact_id = $1 and block_id = 'q-gone' and type = any($2::text[])
			`, issue.spec, pmdoc.WaitingTypes()).Scan(&waiting); err != nil || waiting != 1 {
				t.Fatalf("the spec's block index holds %d waiting blocks q-gone (%v), want the answered ask's block", waiting, err)
			}
			closeDocumentRoom(t, issue.service, issue.spec)
			corruptStoredHistory(t, issue.database, issue.spec)
			installed := false
			issue.service.OnWriteSchemaCheckForTest(func() {
				if install && !installed {
					installed = true
					if err := pmdoc.Install(pmdoctest.WaitingCopySchema("poll")); err != nil {
						t.Errorf("install the schema in which poll and not ask waits: %v", err)
					}
				}
			})
			testcleanup.Add(t, func() { issue.service.OnWriteSchemaCheckForTest(nil) })
			markdown := head
			if err := joinedWrite(issue.service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				_, written, err := issue.service.RebuildDocument(ctx, issue.spec, &markdown, model.Actor{Kind: "user", ID: "alice"}, nil)
				if err != nil {
					return err
				}
				if !written.Wrote {
					t.Error("the rebuild wrote no replacement version")
				}
				return causeInWritePhase(ctx, tx, written.Blocks, graphstore.NoEvent)
			}); err != nil || installed != install {
				t.Fatalf("a rebuild an install overtook answered %v, installed %t; want it taken, install %t", err, installed, install)
			}
			held, err := graphstore.History(context.Background(), issue.database.Pool, graphstore.KindAsk, ask, graphstore.TupleRemovedBy)
			if err != nil {
				t.Fatalf("read the removals of the ask: %v", err)
			}
			if !install {
				if len(held) != 1 || !held[0].Asserted || held[0].ToKind != graphstore.KindPerson || held[0].ToID != "alice" {
					t.Errorf("the no-install rebuild stated the removals %+v, want one asserted removal by alice", held)
				}
			} else if len(held) != 0 {
				t.Errorf("the rebuild stated the removals %+v of an ask whose type no longer waits, want none", held)
			}
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditATighteningInstallOvertakesAfterItsChangeAnswersTheEditsOwnRefusal(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	service, id := newResidentReadService(t, "First paragraph.\n\nOutside paragraph.\n")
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
	edit := applyOps(service, id, reuseAgent, model.EditOp{Op: "replace", Find: "Outside paragraph.", With: ":::callout{#c2}\n- An item.\n:::"})
	overtaken := joinedWrite(service, edit)
	if !installed {
		t.Fatal("the edit changed nothing, so no install landed after its change")
	}
	again := joinedWrite(service, edit)
	if again == nil {
		t.Fatal("the same edit sent after the install was taken, want it refused")
	}
	if overtaken == nil || overtaken.Error() != again.Error() || errors.Is(overtaken, ErrServiceUnavailable) {
		t.Errorf("the edit the install overtook answered %v, want the refusal the same edit gets after the install: %v", overtaken, again)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestANamedVersionAcrossAWaitingTypesInstallJudgesTheRoomsRemovalsInItsStep(t *testing.T) {
	schema := installedSchema(t)
	pmdoctest.UseBlockSchema(t, schema)
	for _, install := range []bool{false, true} {
		name := "no install"
		if install {
			name = "waiting types install"
		}
		t.Run(name, func(t *testing.T) {
			if err := pmdoc.Install(schema); err != nil {
				t.Fatal(err)
			}
			const question = "Which store holds the corpus?"
			service, id := newResidentReadService(t, "Outside paragraph.\n\n:::ask{#q-gone urgency=\"med\" multiple=\"false\"}\n"+question+"\n:::\n")
			alice := model.Actor{Kind: "user", ID: "alice"}
			peer := newRoomPeer(t, service, id, 1, alice, nil)
			settleCurrentGeneration(t, service, id)
			ask := blockAskOn(t, service, id, "q-gone")
			answer, at := "The database we run.", time.Now().UTC()
			change := asks.Answered(model.AskAnswer{User: "alice", Selected: []string{}, Text: &answer, At: at})
			change.Who, change.At = alice, at
			settleAskAs(t, service, id, "q-gone", ask.ID, alice, change)
			reconcileBlockIndex(t, service, "")
			var waiting int
			if err := service.store.Pool.QueryRow(context.Background(), `
				select count(*) from document_blocks where artifact_id = $1 and block_id = 'q-gone' and type = any($2::text[])
			`, id, pmdoc.WaitingTypes()).Scan(&waiting); err != nil || waiting != 1 {
				t.Fatalf("the document's block index holds %d waiting blocks q-gone (%v), want the answered ask's block", waiting, err)
			}
			peer.sync()
			peer.send(func(tx *crdt.Transaction) { peer.fragment.Delete(tx, 1, 1) })
			waitForLandedAppends(t, service, id)
			steps := 0
			service.OnWriteStepForTest(func(*Ledger) {
				if steps++; steps == 1 && install {
					if err := pmdoc.Install(pmdoctest.WaitingCopySchema("poll")); err != nil {
						t.Errorf("install the schema in which poll and not ask waits: %v", err)
					}
				}
			})
			testcleanup.Add(t, func() { service.OnWriteStepForTest(nil) })
			if err := joinedCommit(t, service, func(ctx context.Context, tx pgx.Tx) error {
				written, err := service.NamedVersion(ctx, id, "Named after the drop", reuseAgent)
				if err != nil {
					return err
				}
				if !written.Wrote {
					t.Error("the named version wrote no replacement version")
				}
				return causeInWritePhase(ctx, tx, written.Blocks, graphstore.NoEvent)
			}); err != nil || steps == 0 {
				t.Fatalf("a named version an install overtook answered %v after %d steps, want it taken", err, steps)
			}
			if stored := latestVersionMarkdown(t, service, id); strings.Contains(stored, question) {
				t.Fatalf("the named version stored %q, want the person's drop of the ask's block", stored)
			}
			held, err := graphstore.History(context.Background(), service.store.Pool, graphstore.KindAsk, ask.ID, graphstore.TupleRemovedBy)
			if err != nil {
				t.Fatalf("read the removals of the ask: %v", err)
			}
			if !install {
				if len(held) != 1 || !held[0].Asserted || held[0].ToKind != graphstore.KindPerson || held[0].ToID != "alice" {
					t.Errorf("the no-install named version stated the removals %+v, want one asserted removal by alice", held)
				}
			} else if len(held) != 0 {
				t.Errorf("the named version stated the removals %+v of an ask whose type no longer waits, want none", held)
			}
		})
	}
}

func renderedLive(ctx context.Context, t *testing.T, tx pgx.Tx, service *Service, id string) (renderedTree, error) {
	t.Helper()
	render := func() (renderedTree, error) {
		return renderStorable(ctx, tx, id, func() (*pmdoc.Node, error) { return liveTree(t, service, id), nil })
	}
	rendered, err := render()
	rendered.again = render
	return rendered, err
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAVersionStoresOnlyTheMetadataItsCheckedStepMade(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	checks := 0
	service.OnWriteSchemaCheckForTest(func() {
		checks++
		if checks != 1 {
			return
		}
		schema := installedSchema(t)
		for index := range schema.Types {
			if schema.Types[index].Name != "callout" {
				continue
			}
			for attribute := range schema.Types[index].Attributes {
				if kind := &schema.Types[index].Attributes[attribute]; kind.Name == "kind" {
					kind.Since, kind.CreatableSince = schema.Version, schema.Version
				}
			}
		}
		if err := pmdoc.Install(schema); err != nil {
			t.Errorf("install the schema that writes a callout's kind and raises its declared minimum: %v", err)
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	var made stagedVersion
	if err := joinedCommit(t, service, func(ctx context.Context, tx pgx.Tx) error {
		rendered, err := renderedLive(ctx, t, tx, service, id)
		if err != nil {
			return err
		}
		made, err = service.stageVersion(ctx, id, rendered, nil)
		if err != nil {
			return err
		}
		if err := pmdoc.Install(pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs)); err != nil {
			return err
		}
		_, err = service.writeVersionTx(ctx, tx, id, made.rendered, reuseAgent, &versionWrite{
			named: true, authors: []model.Actor{reuseAgent}, staged: &made,
		})
		return err
	}); err != nil {
		t.Fatalf("store the checked version after the next install: %v", err)
	}
	if checks != 2 || made.since != pmdoc.SchemaVersion() || made.stamp.Token == nil || made.stamp.Renderer == nil {
		t.Fatalf("the version step made since %d, stamp %+v after %d checks, want the minimum of the kind that its text names, and a token with the renderer, after two checks", made.since, made.stamp, checks)
	}
	var declared int
	var token *string
	var renderer *int
	if err := service.store.Pool.QueryRow(t.Context(), `
		select coalesce(`+versions.SchemaVersionOf("v")+`, 0), document_token, renderer_version
		from artifact_versions v where artifact_id = $1 order by number desc limit 1
	`, id).Scan(&declared, &token, &renderer); err != nil {
		t.Fatalf("read the stored version's checked metadata: %v", err)
	}
	if declared != made.since || token == nil || *token != *made.stamp.Token || renderer == nil || *renderer != *made.stamp.Renderer {
		t.Errorf("the version stored since %d, token %v, renderer %v, want checked since %d and stamp %+v", declared, token, renderer, made.since, made.stamp)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnOvertakenUploadItsCallerLeftHoldsNoRemovalItDecided(t *testing.T) {
	const head = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n"
	alice := model.Actor{Kind: "user", ID: "alice"}
	agent := model.Actor{Kind: "session", ID: "session-overtaken-removal"}
	for _, row := range []struct {
		name    string
		browser bool
		actor   model.Actor
		stated  bool
	}{
		{name: "a person's drop of the answered ask", actor: alice},
		{name: "the room's removal of the answered ask", browser: true, actor: agent, stated: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			issue := newSpecIssue(t, head+specAskBlock("q-own", "Which store holds the corpus?"))
			ask := issue.answer(issue.spec, "q-own", "The database we run.")
			if row.browser {
				browserReplaceText(t, issue.service, issue.spec, head, alice)
			}
			base := liveDocumentToken(t, issue.service, issue.spec)
			checks := 0
			var leave context.CancelFunc
			issue.service.OnWriteSchemaCheckForTest(func() {
				checks++
				switch checks {
				case 1:
					installRespellingSchema(t)
				case 2:
					installEarlierSchemaAgain(t)
					leave()
				}
			})
			testcleanup.Add(t, func() { issue.service.OnWriteSchemaCheckForTest(nil) })
			var between time.Time
			if err := joinedWrite(issue.service, func(ctx context.Context) error {
				upload := strings.Replace(head, "holds the corpus", "holds the whole corpus", 1)
				uploading, end := context.WithCancel(ctx)
				defer end()
				leave = end
				if _, err := issue.service.ReplaceText(uploading, issue.spec, upload, row.actor, base); !errors.Is(err, context.Canceled) || checks != 2 {
					t.Fatalf("the upload whose caller left in its second overtaken run answered %v after %d checks, want %v after 2", err, checks, context.Canceled)
				}
				between = time.Now()
				if _, err := issue.service.ApplyOps(ctx, issue.spec, []model.EditOp{{Op: "replace", Find: "The store holds the corpus.", With: "The store holds the whole corpus."}}, alice, nil); err != nil {
					return err
				}
				written, err := issue.service.SnapshotVersion(ctx, issue.spec, alice)
				if err != nil {
					return err
				}
				if !written.Wrote {
					t.Fatal("the write's snapshot wrote no version, so no removal is stated")
				}
				tx, _ := txFromContext(ctx)
				return causeInWritePhase(ctx, tx, written.Blocks, graphstore.NoEvent)
			}); err != nil {
				t.Fatalf("the write: %v", err)
			}
			held := heldRemovalsOf(t, issue.database, ask)
			if !row.stated {
				if len(held) != 0 {
					t.Errorf("the ask %s holds the removals %+v, want none: only the overtaken upload dropped it", ask, held)
				}
				return
			}
			if len(held) != 1 || !held[0].Asserted || held[0].ToID != "alice" || held[0].At.Before(between) {
				t.Errorf("the ask %s holds the removals %+v, want one asserted to alice that the version decided after %s", ask, held, between)
			}
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAVersionAnInstallOvertookLeavesATokenThatAnEditTakes(t *testing.T) {
	for _, test := range []struct {
		name  string
		check int
		write func(t *testing.T, service *Service, id string)
	}{
		{"a settlement", 1, settleCurrentGeneration},
		{"a named version", 1, func(t *testing.T, service *Service, id string) {
			if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
				_, err := service.NamedVersion(ctx, id, "Named across an install", reuseAgent)
				return err
			}); err != nil {
				t.Fatalf("name a version across an install: %v", err)
			}
		}},
		{"a close that writes nothing", 2, func(t *testing.T, service *Service, id string) {
			if _, err := closeIssue(t, service, id); err != nil {
				t.Fatalf("close across an install: %v", err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			service, id := newResidentReadService(t, calloutsDocument)
			settleNow(service, id)
			editAsBrowserPeer(t, service, id, 1, reuseBob, appendBlocks(t, "Bob's line.\n"))
			waitForLandedAppends(t, service, id)
			if repairs := storedBlockIDRepairs(t, service, id); repairs != 0 {
				t.Fatalf("the document owes %d block ids before the write, want none, so that the write stores the version alone", repairs)
			}
			checks := 0
			service.OnWriteSchemaCheckForTest(func() {
				if checks++; checks == test.check {
					installRespellingSchema(t)
				}
			})
			testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })

			test.write(t, service, id)

			stored := latestVersionMarkdown(t, service, id)
			if checks <= test.check || strings.Count(stored, calloutKindDefault) != 2 || strings.Count(stored, "Bob's line.") != 1 {
				t.Fatalf("after %d schema checks the version holds %q, want the edit with both callouts in the installed schema's spelling", checks, stored)
			}
			evictRoomLoadRoom(t, service, id)
			if err := service.warmLiveDocument(t.Context(), id); err != nil {
				t.Fatalf("load the room again: %v", err)
			}
			markdown, token, err := service.TextWithToken(t.Context(), id)
			if err != nil || markdown != stored {
				t.Fatalf("the loaded document reads %q (%v), want its version's text %q", markdown, err, stored)
			}
			if _, err := joinedApplyOps(service, id, []model.EditOp{
				{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."},
			}, reuseAgent, &model.EditPrecondition{Document: token}); err != nil {
				t.Errorf("an edit that names the token of an unchanged document answered %v, want it taken", err)
			}
		})
	}
}

// An edit mints an id for each block that has none, new ones in each run of its step.
//
//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnEditAnInstallOvertakesNamesTheBlockOfItsSecondRunOnTheCommentItOrphans(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	typeUnstampedBlock(t, newRoomPeer(t, service, id, 1, reuseAlice, nil), "Alpha, bravo.")
	waitForLandedAppends(t, service, id)
	placed := markOccurrence(t, service, id, uploadCommentID(0), "bravo", nil)
	if placed.held != "" {
		t.Fatalf("the paragraph just typed holds the id %q before the edit, want none", placed.held)
	}
	runs := 0
	service.afterLiveChange = func() { runs++ }
	installAtFirstWriteCheck(t, service, pmdoctest.CalloutKindCreatableSince(t, 1))
	if _, err := joinedApplyOps(service, id, []model.EditOp{{Op: "delete", Find: ", bravo"}}, reuseAgent, nil); err != nil {
		t.Fatalf("the edit an install overtook answered %v, want it taken", err)
	}
	if runs != 2 {
		t.Fatalf("the edit's step ran %d times, want once more after the install", runs)
	}
	var written string
	pmdoc.Walk(liveTree(t, service, id), func(node *pmdoc.Node) bool {
		if node.Type == "paragraph" && blockTextOf(node) == "Alpha." {
			written = node.ID()
		}
		return true
	})
	if stored := loadAnchor(t, service, "comments", placed.id); !stored.Orphaned || written == "" {
		t.Fatalf("after the edit the comment is orphaned %t and its paragraph holds the id %q, want an orphan and an id", stored.Orphaned, written)
	}
	if named := anchorBlockID(t, service, "comments", placed.id); named != written {
		t.Errorf("the comment names the block %q, want %q, the paragraph the second run of the edit wrote", named, written)
	}
}
