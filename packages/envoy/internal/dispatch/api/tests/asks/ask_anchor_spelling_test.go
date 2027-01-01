//go:build testhooks

package asks_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAskReadersResolveAnUpperCaseOrBracedAnchorToItsDocument(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Anchor spellings", "The quick brown fox jumps over the lazy dog")
	blockDocument, _ := secondDocument(t, handler, issue.Key)
	spellings := []struct{ name, quote, question, artifactID, askID string }{
		{name: "upper case", quote: "brown", question: "Why brown?", artifactID: strings.ToUpper(issue.PrimaryArtifactID)},
		{name: "braces", quote: "lazy", question: "Why lazy?", artifactID: "{" + issue.PrimaryArtifactID + "}"},
	}
	for i, spelling := range spellings {
		spellings[i].askID = apitest.OpenAnchoredAsk(t, handler, issue.Key, "spec", spelling.quote, spelling.question)
		storeAnchorArtifactID(t, database, spellings[i].askID, blockDocument, `"`+spelling.artifactID+`"`)
	}
	want := anchorDocument(t, database, issue.PrimaryArtifactID)

	asks := issueAsks(t, handler, issue.Key)
	opened := openedAskAnchors(t, handler, issue.Key)
	for _, spelling := range spellings {
		if got := asks[spelling.askID].AnchorArtifact; got == nil || *got != want {
			t.Errorf("issue ask list: the %s anchor's document = %#v, want %#v", spelling.name, got, want)
		}
		if got := singleAsk(t, handler, spelling.askID).AnchorArtifact; got == nil || *got != want {
			t.Errorf("single ask read: the %s anchor's document = %#v, want %#v", spelling.name, got, want)
		}
		if got := opened[spelling.askID]; got == nil || *got != want {
			t.Errorf("issue events: the %s anchor's ask.opened document = %#v, want %#v", spelling.name, got, want)
		}
	}
}
