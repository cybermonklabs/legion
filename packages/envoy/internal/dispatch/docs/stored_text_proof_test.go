//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func requireServedVersion(t *testing.T, service *Service, id, what, holds string, builds int64) {
	t.Helper()
	before := service.ResidentReadBuildsForTest()
	stored, _, served, err := service.storedText(t.Context(), id)
	if err != nil || !served || !strings.Contains(stored.Text, holds) {
		t.Fatalf("%s: the stored version is served %t as %q (%v), want it served and holding %q", what, served, stored.Text, err, holds)
	}
	if built := service.ResidentReadBuildsForTest() - before; built != builds {
		t.Errorf("%s: the text read built the room's read %d times, want %d", what, built, builds)
	}
	if want := roomMarkdown(t, service, id); stored.Text != want {
		t.Errorf("%s: the text read answered %q, want the room's text %q", what, stored.Text, want)
	}
}

// A write proves the version it stores to its own process, so a text read serves it with no build
// of the room's read, which each edit drops.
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
		{"an upload", func(_ *testing.T, service *Service, id, _, with string) error {
			return joinedWrite(service, func(ctx context.Context) error {
				stored, err := service.ReplaceText(ctx, id, "The "+with+" fox.\n", reuseAgent, nil)
				if err != nil {
					return err
				}
				ledger := ledgerFrom(ctx)
				_, err = ledger.QueueVersion(ctx, id, stored.Markdown, []model.Actor{reuseAgent}, nil, ledger.SchemaVersionOf(id, stored.Markdown))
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

// A process that did not store a version compares it with its room's rendering once.
func TestATextReadComparesAVersionOfAnotherProcessOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocument(t, database, "# First")
	writer := newTestServiceOn(t, database)
	writer.settle = heldRoomIdleTimeout
	seedSettledDocument(t, writer, id, "The quick fox.\n")
	reader := newTestServiceOn(t, database)
	reader.settle = heldRoomIdleTimeout
	holdRoomsResident(t, reader)
	newRoomPeer(t, reader, id, 1, reuseAlice, nil)
	requireServedVersion(t, reader, id, "the first read", "quick", 1)
	live := reader.srv.GetDoc(id)
	reader.renderingOf(live).moveGeneration()
	requireServedVersion(t, reader, id, "a read after the room dropped its own", "quick", 0)
}

// An install ends the proof of a stored version: the version of the schema before it, which spells
// the room's callouts otherwise, is compared and not served.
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
