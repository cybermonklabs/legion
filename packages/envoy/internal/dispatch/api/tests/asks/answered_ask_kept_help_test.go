//go:build testhooks

package asks_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// The help of dispatch doc-edit must say who may take an answered ask's block out, because
// Dispatch takes that write from a credential that acts as its person, as
// dispatch://INFRA-1150/spec#b-r-answers-restored (R6) states: "The person's own write is taken",
// where "A version is a person's when its authors name a person, or an agent acting with the
// person scope". TestAnAgentCannotDropAnAnsweredAsk and the two answered-block rows of
// TestEachWriteTakesAnAskAsItsRowHoldsItWhereItsNodeDisagrees prove both halves of that rule on
// the routes; this test holds the text to it, so an agent is not told its removal is refused when
// the server takes it.
func TestTheDocEditHelpSaysWhoRemovesAnAnsweredAskBlock(t *testing.T) {
	t.Parallel()
	help := ""
	for _, tool := range toolspec.DispatchTools {
		if tool.Name == "dispatch_doc_edit" {
			help = tool.Description
		}
	}
	if help == "" {
		t.Fatal("the tool catalogue holds no dispatch_doc_edit")
	}
	for _, want := range []string{
		"For an answered block, a credential without the person scope gets ANSWERED_ASK_KEPT",
		"A credential with the person scope removes or retypes an answered block, and Dispatch records the removal under that person",
	} {
		if !strings.Contains(help, want) {
			t.Fatalf("the dispatch doc-edit help does not say %q:\n%s", want, help)
		}
	}
	if blanket := "A session also gets ANSWERED_ASK_KEPT for an answered block"; strings.Contains(help, blanket) {
		t.Fatalf("the dispatch doc-edit help still says %q, which a session acting as its person does not get", blanket)
	}
}
