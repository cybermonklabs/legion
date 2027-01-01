//go:build testhooks

package docs

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func settleOnceWithAnEditBeforeItsWrite(t *testing.T, service *Service, document string, edit func(tree *pmdoc.Node)) {
	t.Helper()
	delay := testServiceDeps(service.store).Settle
	var edited atomic.Bool
	service.afterSettleReconcile = func(room string) {
		if room == document && edited.CompareAndSwap(false, true) {
			service.settle = delay
			editAsPeer(t, service, document, func(tree *pmdoc.Node) *pmdoc.Node {
				edit(tree)
				pmdoc.EnsureBlockIDs(tree)
				return tree
			})
		}
	}
	settleCurrentGeneration(t, service, document)
	if !edited.Load() {
		t.Fatal("the settlement never reached the window between its read and its write")
	}
}

func TestAnEditBetweenASettlementsReadAndItsWriteLosesAndDoublesNothing(t *testing.T) {
	t.Parallel()
	changeTheLine := func(tree *pmdoc.Node) {
		optionsOf(tree).Children[1].Children[0].Children[0].Text = "Evening: Leaves at seven."
	}
	for name, test := range map[string]struct {
		before, between func(tree *pmdoc.Node)
		evening         []string
		reads           string
		comment         string
	}{
		"the paragraph beside the changed one, on which a comment stands, gets a word": {
			before: func(tree *pmdoc.Node) {
				question := firstAsk(tree).Children[0].Children
				last := question[len(question)-1]
				last.Text = strings.Replace(last.Text, "which train", "which cart", 1)
			},
			between: func(tree *pmdoc.Node) {
				second := firstAsk(tree).Children[1].Children
				second[len(second)-1].Text = " today."
			},
			evening: []string{"plan_task load", "ask crew"}, reads: "which train carries the parcels?", comment: "before you answer",
		},
		"the option whose line changed is deleted": {
			before:  changeTheLine,
			between: func(tree *pmdoc.Node) { optionsOf(tree).Children = optionsOf(tree).Children[:1] },
			evening: []string{"plan_task load", "ask crew"}, reads: eveningOption,
		},
		"what stood under a deleted option is put back elsewhere": {
			before: func(tree *pmdoc.Node) { optionsOf(tree).Children = optionsOf(tree).Children[:1] },
			between: func(tree *pmdoc.Node) {
				under := parsedBlockOf(t, parcelsWithUnderEvening(taskUnderIt + openAskUnderIt)[len("Context\n\n"):])
				tree.Children = append(tree.Children, detached(under, "load"), detached(under, "crew"))
			},
			reads: eveningOption,
		},
		"a second list is added to the ask": {
			before: changeTheLine,
			between: func(tree *pmdoc.Node) {
				firstAsk(tree).Children = append(firstAsk(tree).Children, parsedBlockOf(t, "- At night: Leaves at ten.\n"))
			},
			evening: []string{"plan_task load", "ask crew"}, reads: "At night: Leaves at ten.",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcelsIn(t, parcelsWithUnderEvening(taskUnderIt+openAskUnderIt))
			requireUnderEvening(t, service, document, "plan_task load", "ask crew")
			blockID := ""
			if test.comment != "" {
				blockID = anchorOn(t, service, document, MarkComment, test.comment, 0)
			}
			service.settle = time.Hour
			typedInto(test.before)(t, service, document)
			settleOnceWithAnEditBeforeItsWrite(t, service, document, test.between)
			testwait.Until(t, "the settlement that the edit owes to leave each block once, in its place, and asked", func() (string, bool) {
				tree, markdown := persistedProofTree(t, service.store, document), storedMarkdown(t, service.store, document)
				options, open := listItems(askBlockLists(firstAsk(tree))), openAsksOf(t, service, document)
				if len(options) < 2 {
					return "one option alone", false
				}
				under := typedBlocksIn(options[1])
				settled := slices.Equal(typedBlocksIn(tree), []string{"ask parcels", "plan_task load", "ask crew"}) &&
					slices.Equal(under, test.evening) && strings.Contains(markdown, test.reads) && slices.Equal(open, []string{"crew"})
				return fmt.Sprintf("open asks on %q, under the second option %q, and the text\n%s", open, under, markdown), settled
			})
			if test.comment != "" {
				requireAnchorRow(t, service, MarkComment, test.comment, blockID, false)
			}
		})
	}
}
