//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func requireServedVersion(t *testing.T, service *Service, id, what, holds string, builds int64) {
	t.Helper()
	before := service.ResidentReadBuildsForTest()
	stored, token, served, err := service.storedText(t.Context(), id)
	if err != nil || !served || !strings.Contains(stored.Text, holds) {
		t.Fatalf("%s: the stored version is served %t as %q (%v), want it served and holding %q", what, served, stored.Text, err, holds)
	}
	if built := service.ResidentReadBuildsForTest() - before; built != builds {
		t.Errorf("%s: the text read built the room's read %d times, want %d", what, built, builds)
	}
	if want := roomMarkdown(t, service, id); stored.Text != want {
		t.Errorf("%s: the text read answered %q, want the room's text %q", what, stored.Text, want)
	}
	if want, err := nodeToken(liveTree(t, service, id)); err != nil || token != want {
		t.Errorf("%s: the text read answered the token %s, want the room's token %s (%v)", what, token, want, err)
	}
}

// A version names the schema its text was made under, so a text read serves it with no build of the
// room's read, which each edit drops.
func TestATextReadAfterAWriteOfThisProcessBuildsNoDocumentRead(t *testing.T) {
	t.Parallel()
	replace := func(find, with string) []model.EditOp {
		return []model.EditOp{{Op: "replace", Find: find, With: with}}
	}
	for _, row := range []struct {
		name  string
		write func(t *testing.T, service *Service, id, find, with string) error
	}{
		{"an edit that stores its version", func(_ *testing.T, service *Service, id, find, with string) error {
			return joinedWrite(service, func(ctx context.Context) error {
				if _, err := service.ApplyOps(ctx, id, replace(find, with), reuseAgent, nil); err != nil {
					return err
				}
				_, err := service.SnapshotVersion(ctx, id, reuseAgent)
				return err
			})
		}},
		{"an edit whose version the settlement stores", func(t *testing.T, service *Service, id, find, with string) error {
			_, err := joinedApplyOps(service, id, replace(find, with), reuseAgent, nil)
			settleCurrentGeneration(t, service, id)
			return err
		}},
		{"an upload", func(t *testing.T, service *Service, id, _, with string) error {
			base := liveDocumentToken(t, service, id)
			return joinedWrite(service, func(ctx context.Context) error {
				stored, err := service.ReplaceText(ctx, id, "The "+with+" fox.\n", reuseAgent, base)
				if err != nil {
					return err
				}
				ledger := ledgerFrom(ctx)
				_, err = ledger.QueueVersion(ctx, id, stored, []model.Actor{reuseAgent}, nil)
				return err
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, id := newResidentReadService(t, "The quick fox.\n")
			newRoomPeer(t, service, id, 1, reuseAlice, nil)
			for _, step := range [][2]string{{"quick", "red"}, {"red", "sly"}} {
				if err := row.write(t, service, id, step[0], step[1]); err != nil {
					t.Fatalf("write %q: %v", step[1], err)
				}
				waitForLandedAppends(t, service, id)
				requireServedVersion(t, service, id, "after the write of "+step[1], step[1], 0)
			}
		})
	}
}

// A process that did not store a version trusts the schema the version names. A version that an
// earlier release stored names none, so it is compared with the room's rendering after each edit.
func TestATextReadComparesOnlyAnotherProcesssVersionThatNamesNoSchema(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		store  string
		builds int64
	}{
		{name: "a version of this release"},
		{name: "a version of the release before", builds: 1, store: `
			update artifact_version_forms form set schema_digest = '' from artifact_versions version
			where form.version_id = version.id and version.artifact_id = $1`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			id := createDocument(t, database, "# First")
			writer := newTestServiceOn(t, database)
			writer.settle = heldRoomIdleTimeout
			seedSettledDocument(t, writer, id, "The quick fox.\n")
			if row.store != "" {
				if tag, err := database.Pool.Exec(t.Context(), row.store, id); err != nil || tag.RowsAffected() == 0 {
					t.Fatalf("store the version as the release before does: %v, %v", tag, err)
				}
			}
			reader := newTestServiceOn(t, database)
			reader.settle = heldRoomIdleTimeout
			holdRoomsResident(t, reader)
			newRoomPeer(t, reader, id, 1, reuseAlice, nil)
			requireServedVersion(t, reader, id, "the first read", "quick", row.builds)
			requireServedVersion(t, reader, id, "a second read", "quick", 0)
			reader.renderingOf(reader.srv.GetDoc(id)).moveGeneration()
			requireServedVersion(t, reader, id, "a read after the room dropped its own", "quick", row.builds)
		})
	}
}

// A version leaves out what an old ask in the room holds of its answer, so its text is not the
// room's, and a text read answers from the room.
func TestATextReadAfterANamedVersionKeepsTheAnswerAnOldAskHolds(t *testing.T) {
	t.Parallel()
	service, id := newTestService(t)
	service.settle = heldRoomIdleTimeout
	held := seedAnsweredAskBlock(t, service, id)
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.NamedVersion(ctx, id, "The answer is in", reuseAlice)
		return err
	}); err != nil {
		t.Fatalf("name a version: %v", err)
	}
	waitForLandedAppends(t, service, id)
	if stored := latestVersionMarkdown(t, service, id); strings.Contains(stored, "selected=") {
		t.Fatalf("the version holds %q, want it without the answer's selection, so that its text is not the room's", stored)
	}
	if text, _, err := service.TextWithToken(t.Context(), id); err != nil || text != held {
		t.Errorf("after the named version the text read answered %q (%v), want the room's %q", text, err, held)
	}
}

// After an install a stored version names another schema than the served one: the version of the
// schema before it, which spells the room's callouts otherwise, is compared and not served.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestATextReadAfterAnInstallServesNoVersionOfTheSchemaBeforeIt(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := applyOps(service, id, reuseAgent, model.EditOp{Op: "replace", Find: "Outside paragraph.", With: "Outside paragraph, edited."})(ctx); err != nil {
			return err
		}
		_, err := service.SnapshotVersion(ctx, id, reuseAgent)
		return err
	}); err != nil {
		t.Fatalf("edit the document and store its version: %v", err)
	}
	waitForLandedAppends(t, service, id)
	requireServedVersion(t, service, id, "before the install", "Outside paragraph, edited.", 0)
	for _, install := range []struct {
		schema func(*testing.T)
		spells string
	}{{installRespellingSchema, calloutKindDefault}, {installThirdSpellingSchema, calloutKindThird}} {
		install.schema(t)
		if stored, _, served, err := service.storedText(t.Context(), id); err != nil || served {
			t.Fatalf("after the install at serial %d the version of the schema before it is served %t as %q (%v), want it not served",
				pmdoc.ServedSchema().Serial(), served, stored.Text, err)
		}
		text, _, err := service.TextWithToken(t.Context(), id)
		if err != nil || strings.Count(text, install.spells) != 2 {
			t.Fatalf("after the install the text read answered %q (%v), want both callouts spelled %s", text, err, install.spells)
		}
	}
}

// A write keeps the text of its last operation, and an install can overtake a version that the write
// stores of it. What the write then reads of the document is made again under the later schema.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAWriteReusesNoTextOfTheSchemaBeforeTheInstallThatOvertookItsVersion(t *testing.T) {
	mark := func(ctx context.Context, service *Service, id, comment string) error {
		_, err := service.MarkQuote(ctx, id, MarkSpec{Kind: MarkComment, ID: comment, By: reuseAgent}, "Outside paragraph.", nil)
		return err
	}
	name := func(ctx context.Context, service *Service, id, summary string) error {
		_, err := service.NamedVersion(ctx, id, summary, reuseAgent)
		return err
	}
	for _, row := range []struct {
		name string
		next func(ctx context.Context, service *Service, id string) error
		then func(t *testing.T, service *Service, id string)
	}{
		{
			name: "another version",
			next: func(ctx context.Context, service *Service, id string) error { return name(ctx, service, id, "second") },
			then: func(t *testing.T, service *Service, id string) {
				requireServedVersion(t, service, id, "after the second version", calloutKindDefault, 0)
			},
		},
		{
			name: "another mark, which changes no text",
			next: func(ctx context.Context, service *Service, id string) error { return mark(ctx, service, id, "second") },
			then: func(t *testing.T, service *Service, id string) {
				if changed, err := service.ChangedSinceVersion(t.Context(), id, roomMarkdown(t, service, id)); err != nil || changed {
					t.Errorf("after two marks beside a version the document is changed since it: %t (%v), want unchanged", changed, err)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			useCalloutKindUncreatable(t)
			service, id := newResidentReadService(t, calloutsDocument)
			newRoomPeer(t, service, id, 1, reuseAlice, nil)
			if err := joinedWrite(service, func(ctx context.Context) error {
				if err := mark(ctx, service, id, "first"); err != nil {
					return err
				}
				installAtFirstWriteCheck(t, service, pmdoctest.CalloutKindCreatableSince(t, 1))
				if err := name(ctx, service, id, "first"); err != nil {
					return err
				}
				if err := row.next(ctx, service, id); err != nil {
					return err
				}
				if write := joinedLiveWrite(ctx, id); write.actor != nil {
					t.Errorf("a write that marks the document and changes no text credits %+v with an edit", *write.actor)
				}
				return nil
			}); err != nil {
				t.Fatalf("the write: %v", err)
			}
			waitForLandedAppends(t, service, id)
			if stored := latestVersionMarkdown(t, service, id); strings.Count(stored, calloutKindDefault) != 2 {
				t.Errorf("the newest version holds %q, want both callouts spelled %s", stored, calloutKindDefault)
			}
			row.then(t, service, id)
		})
	}
}
