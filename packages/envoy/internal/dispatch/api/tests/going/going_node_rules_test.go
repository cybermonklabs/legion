//go:build testhooks

package going_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestEveryNodeKindTheGraphAnswersHasARuleForWhatAnAnswerIsMadeFrom(t *testing.T) {
	t.Parallel()
	kinds := slices.DeleteFunc(refs.VisibilityKinds(), func(kind string) bool { return !refs.ResolvesNodeKind(kind) })
	if len(kinds) == 0 {
		t.Fatal("the graph answers no node kind, so this census read nothing")
	}
	holders := []string{going.GoingHeldByKeyForTest, going.GoingHeldBesideForTest, going.GoingHeldBySubjectForTest}
	for _, kind := range kinds {
		rule, stated := going.GoingNodeRulesForTest[kind]
		said := 0
		for _, way := range []string{going.GoingNodeRuleSourceForTest(&rule), going.GoingNodeRuleHolderForTest(&rule), going.GoingNodeRuleOpenForTest(&rule), going.GoingNodeRuleUnknownForTest(&rule)} {
			if way != "" {
				said++
			}
		}
		switch {
		case !stated:
			t.Errorf("the graph answers nodes of kind %q and goingNodeRules states no rule for it: name the source it is, what holds it, why every reader reads it, or why it is unknown", kind)
		case said != 1:
			t.Errorf("the rule of %q states %d of a source, a holder, a reason every reader reads it and a reason it is unknown, want one", kind, said)
		case going.GoingNodeRuleHolderForTest(&rule) != "" && !slices.Contains(holders, going.GoingNodeRuleHolderForTest(&rule)):
			t.Errorf("the rule of %q is held by %q, which is none of %q", kind, going.GoingNodeRuleHolderForTest(&rule), holders)
		case going.GoingNodeRuleOpenForTest(&rule) != "" && !refs.ReadByEveryReader(kind):
			t.Errorf("the rule of %q says every reader reads it, and the graph's access rule for it admits only some readers", kind)
		}
	}
	for kind := range going.GoingNodeRulesForTest {
		if !slices.Contains(kinds, kind) {
			t.Errorf("goingNodeRules states a rule for %q, a kind the graph answers no node of", kind)
		}
	}
	if !refs.ReadByEveryReader(graphstore.KindLensKind) || refs.ReadByEveryReader(graphstore.KindLens) {
		t.Error("refs.ReadByEveryReader does not tell a lens kind, which every reader reads, from a lens, which its project holds")
	}
}
