package docs

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func suggestAroundNode(t *testing.T, kind string, between func(tree *pmdoc.Node) *pmdoc.Node) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "Intro.\n\nA blue sky.\n\nOther ![a](https://example.com/a.png) and <kbd> and[^1] too.\n\n[^1]: Note.\n")
	alice := model.Actor{Kind: "user", ID: "alice"}
	attrs := &pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{ID: pmdoc.Some("s1"), By: pmdoc.Some("user:alice"), Kind: pmdoc.Some(kind)}}
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: alice, Attrs: attrs}, "blue sky", nil); err != nil {
		t.Fatalf("suggest on the two words: %v", err)
	}
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		line := tree.Children[1]
		at := slices.IndexFunc(line.Children, func(run *pmdoc.Node) bool { return run.Text == "blue sky" })
		if at < 0 {
			t.Fatal("no run holds the two words alone")
		}
		before, after := *line.Children[at], *line.Children[at]
		before.Text, after.Text = "blue", " sky"
		line.Children = slices.Replace(slices.Clone(line.Children), at, at+1, &before, between(tree), &after)
		return tree
	})
	return service, artifactID
}

func TestAnAcceptRemovesNothingThatStandsUnmarkedBetweenTheWords(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	for _, suggestion := range []struct{ kind, with string }{{"replace", "green"}, {"delete", ""}} {
		for _, inline := range []string{"image", "html", "footnote_reference"} {
			t.Run("a "+suggestion.kind+" around a node "+inline, func(t *testing.T) {
				t.Parallel()
				service, artifactID := suggestAroundNode(t, suggestion.kind, func(tree *pmdoc.Node) *pmdoc.Node {
					others := tree.Children[2]
					at := slices.IndexFunc(others.Children, func(node *pmdoc.Node) bool { return node.Type == inline })
					node := others.Children[at]
					others.Children = slices.Delete(slices.Clone(others.Children), at, at+1)
					return node
				})
				written := func() string {
					encoded, err := liveTree(t, service, artifactID).JSON()
					if err != nil {
						t.Fatalf("encode the live document: %v", err)
					}
					return string(encoded)
				}
				before := written()
				var refused *ErrInvalidOp
				if err := joinedAcceptSuggestion(service, artifactID, "s1", suggestion.with, bob); !errors.As(err, &refused) || refused.Field != "anchor" {
					t.Errorf("the accept answered %v, want a refusal of its anchor", err)
				}
				if after := written(); after != before || !strings.Contains(after, `"type":"`+inline+`"`) {
					t.Fatalf("the accept left\n\t%s\nwant it unchanged\n\t%s", after, before)
				}
				if err := joinedRejectSuggestion(service, artifactID, "s1", bob); err != nil {
					t.Fatalf("reject the suggestion: %v", err)
				}
				tree := liveTree(t, service, artifactID)
				if _, _, marked := pmdoc.FindMark(tree, string(MarkSuggestion), "s1"); marked {
					t.Error("the reject left the suggestion's mark")
				}
				if after := written(); !strings.Contains(after, `"type":"`+inline+`"`) {
					t.Errorf("the reject left no node %s\n\t%s", inline, after)
				}
			})
		}
	}
	t.Run("a line break is white space", func(t *testing.T) {
		t.Parallel()
		service, artifactID := suggestAroundNode(t, "replace", func(*pmdoc.Node) *pmdoc.Node {
			return &pmdoc.Node{Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(false)}}}
		})
		if err := joinedAcceptSuggestion(service, artifactID, "s1", "green", bob); err != nil {
			t.Fatalf("accept over a line break: %v", err)
		}
		if _, err := pmdoc.FindQuote(liveTree(t, service, artifactID), "A green.", nil, nil); err != nil {
			t.Errorf("find %q after the accept: %v", "A green.", err)
		}
	})
}
