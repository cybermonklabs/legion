//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
)

func answeredParcelsLogging(t *testing.T, markdown string, prepare func(service *Service)) (service *Service, document string, logged *lockedLog) {
	t.Helper()
	logged = &lockedLog{}
	service, document = newTestServiceTo(t, slog.New(slog.NewJSONHandler(logged, nil)))
	if prepare != nil {
		prepare(service)
	}
	openParcels(t, service, document, markdown)
	decideParcels(t, service, document, true)
	settleCurrentGeneration(t, service, document)
	return service, document, logged
}

// This build stores no picture's link in a document that holds none, and refuses a write that brings
// one. A decided paragraph comes back from an earlier version, which can hold a link that the
// document has lost: it comes back without it, the log says so, and the document settles.
//
//nolint:paralleltest // it turns off what the whole process creates (pmdoc.CreateImageLinksForTest).
func TestAnAnsweredAskGetsALinkedPictureBackWithItsLinkOnlyWhereTheDocumentHoldsOne(t *testing.T) {
	const (
		platformMap = "![the platform map](https://trains.example/map.png)"
		yard        = "![the yard](https://trains.example/yard.png)"
		linkedMap   = "[" + platformMap + "](https://trains.example/platforms)"
		linkedYard  = "[" + yard + "](https://trains.example/yard)"
	)
	markdown := strings.NewReplacer(platformMap, linkedMap, "Leaves at six.", "Leaves at six: "+linkedYard).Replace(parcelsDocument)
	withoutTheMap := func(ask *pmdoc.Node) { ask.Children = slices.Delete(ask.Children, 1, 2) }
	for name, test := range map[string]struct {
		change  func(ask *pmdoc.Node)
		back    *strings.Replacer
		dropped bool
	}{
		"it holds none": {
			change: func(ask *pmdoc.Node) {
				unlinked, _ := pmdoc.WithoutImageLinks(ask)
				ask.Children = unlinked.Children
				withoutTheMap(ask)
			},
			back: strings.NewReplacer(linkedMap, platformMap, linkedYard, yard), dropped: true,
		},
		"it holds another": {change: withoutTheMap, back: strings.NewReplacer()},
	} {
		t.Run(name, func(t *testing.T) {
			service, document, logged := answeredParcelsLogging(t, markdown, nil)
			want := storedAsk(t, service, document)
			want.markdown = test.back.Replace(want.markdown)
			t.Cleanup(pmdoc.CreateImageLinksForTest(false))
			onAsk(test.change)(newRoomPeer(t, service, document, 1, typist, nil))
			settleTwiceBackTo(t, service, document, want)
			line := fmt.Sprintf(`"room":%q,"links":1`, document)
			if lines := logged.String(); strings.Contains(lines, line) != test.dropped {
				t.Errorf("the log says that one link was dropped: %t, want %t:\n%s", !test.dropped, test.dropped, lines)
			}
		})
	}
}

// A decided option comes back from an earlier version with what stood under it. Where this build may
// not create that and the document holds none, the option comes back as plain words, since a refused
// write would leave the document unsettled at every try.
//
//nolint:paralleltest // it changes what the whole process creates (pmdoc.CreateStagedForTest, pmdoc.CreateHeldPlanFields).
func TestAnAnsweredAsksOptionComesBackWithWhatStoodUnderItOnlyWhereThisBuildMayWriteIt(t *testing.T) {
	const withATask = "Leaves at six from [platform one](https://trains.example/platforms).\n\n  :::plan_task{#load role=\"loader\"}\n  Load the parcels.\n  :::\n"
	for name, test := range map[string]struct {
		closing string
		opened  bool
		plain   bool
		moved   bool
	}{
		"the document holds no other role":         {closing: "Closing words.", plain: true},
		"the task stands elsewhere without a role": {closing: "Closing words.", moved: true},
		"the document holds another role":          {closing: ":::plan_task{#ship role=\"clerk\"}\nShip the parcels.\n:::"},
		"the process creates the plan fields":      {closing: "Closing words.", opened: true},
	} {
		t.Run(name, func(t *testing.T) {
			var served pmdoc.BlockSchema
			if err := json.Unmarshal(pmdoc.SchemaJSON(), &served); err != nil {
				t.Fatal(err)
			}
			pmdoctest.UseBlockSchema(t, served)
			t.Cleanup(func() { pmdoc.CreateHeldPlanFields(false) })
			pmdoc.CreateHeldPlanFields(test.opened)
			restore := pmdoc.CreateStagedForTest()
			t.Cleanup(restore)
			markdown := strings.NewReplacer("Leaves at six.\n", withATask, "Closing words.", test.closing).Replace(parcelsDocument)
			service, document, logged := answeredParcelsLogging(t, markdown, func(service *Service) {
				if err := schemanodes.InstallFromStore(context.Background(), service.store.Pool); err != nil {
					t.Fatalf("install the store's schema: %v", err)
				}
			})
			restore()
			before := storedAsk(t, service, document)
			if !strings.Contains(before.markdown, `role="loader"`) {
				t.Fatalf("the answered ask holds no task with a role:\n%s", before.markdown)
			}
			newRoomPeer(t, service, document, 1, typist, nil).editTree(func(tree *pmdoc.Node) *pmdoc.Node {
				task := detached(tree, "load")
				options := optionsOf(tree)
				options.Children = options.Children[:1]
				if test.moved {
					delete(task.Attrs.Block, "role")
					tree.Children = append(tree.Children, task)
				}
				return tree
			})
			settleCurrentGeneration(t, service, document)
			settled := storedAsk(t, service, document)
			if test.plain || test.moved {
				option := "- Evening: Leaves at six from [platform one](https://trains.example/platforms).\n"
				if test.plain {
					option = "- Evening: Leaves at six from platform one.\n"
				}
				if !strings.Contains(settled.markdown, option) || strings.Contains(settled.markdown, "plan_task") || !strings.Contains(settled.markdown, "**Decision:**") {
					t.Errorf("the settled ask reads\n%s\nwant its option back as %q and the rest as it stood", settled.markdown, option)
				}
			} else if settled.markdown != before.markdown {
				t.Errorf("the settled ask reads\n%s\nwant\n%s", settled.markdown, before.markdown)
			}
			settleTwiceBackTo(t, service, document, settled)
			lines := logged.String()
			if strings.Contains(lines, "no earlier version holds a decided ask's words in a form that this build may write") != test.plain {
				t.Errorf("the log says that no version could be written: %t, want %t:\n%s", !test.plain, test.plain, lines)
			}
			if strings.Contains(lines, "dispatch: settle document") {
				t.Errorf("a settlement failed:\n%s", lines)
			}
		})
	}
}
