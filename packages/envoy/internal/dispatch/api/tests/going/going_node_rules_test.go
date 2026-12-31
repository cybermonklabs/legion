//go:build testhooks

package going_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestEveryNodeKindTheGraphAnswersHasARuleForWhatAnAnswerIsMadeFrom(t *testing.T) {
	t.Parallel()
	kinds := refs.ResolvableKinds()
	if len(kinds) == 0 {
		t.Fatal("the graph answers no node kind, so this census read nothing")
	}
	holders := []string{core.GoingHeldByKeyForTest, core.GoingHeldBesideForTest, core.GoingHeldBySubjectForTest}
	for _, kind := range kinds {
		rule, stated := core.GoingNodeRulesForTest[kind]
		said := 0
		for _, way := range []string{core.GoingNodeRuleSourceForTest(&rule), core.GoingNodeRuleHolderForTest(&rule), core.GoingNodeRuleOpenForTest(&rule), core.GoingNodeRuleUnknownForTest(&rule)} {
			if way != "" {
				said++
			}
		}
		switch {
		case !stated:
			t.Errorf("the graph answers nodes of kind %q and goingNodeRules states no rule for it: name the source it is, what holds it, why every reader reads it, or why it is unknown", kind)
		case said != 1:
			t.Errorf("the rule of %q states %d of a source, a holder, a reason every reader reads it and a reason it is unknown, want one", kind, said)
		case core.GoingNodeRuleHolderForTest(&rule) != "" && !slices.Contains(holders, core.GoingNodeRuleHolderForTest(&rule)):
			t.Errorf("the rule of %q is held by %q, which is none of %q", kind, core.GoingNodeRuleHolderForTest(&rule), holders)
		case core.GoingNodeRuleOpenForTest(&rule) != "" && !refs.ReadByEveryReader(kind):
			t.Errorf("the rule of %q says every reader reads it, and the graph's access rule for it admits only some readers", kind)
		}
	}
	for kind := range core.GoingNodeRulesForTest {
		if !slices.Contains(kinds, kind) {
			t.Errorf("goingNodeRules states a rule for %q, a kind the graph answers no node of", kind)
		}
	}
	if !refs.ReadByEveryReader(graphstore.KindLensKind) || refs.ReadByEveryReader(graphstore.KindLens) {
		t.Error("refs.ReadByEveryReader does not tell a lens kind, which every reader reads, from a lens, which its project holds")
	}
}
