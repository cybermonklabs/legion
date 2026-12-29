package docs

import (
	"errors"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAFindSpellingASpansMarkupInsideItWithAWithOfTheSameMarkupIsTaken(t *testing.T) {
	t.Parallel()
	const (
		bold   = "Intro **Sami said bold** end.\n"
		italic = "Say *keep this text* now.\n"
	)
	for _, test := range []struct {
		name, markdown, find, with string
		want                       string
	}{
		{name: "a bold word inside a bold span, written bold", markdown: bold, find: "**said**", with: "**X**", want: "Intro **Sami X bold** end.\n"},
		{name: "the start of a bold span, written bold", markdown: bold, find: "**Sami said**", with: "**Bob said**", want: "Intro **Bob said bold** end.\n"},
		{name: "an italic word inside an italic span, written italic", markdown: italic, find: "*this*", with: "*that*", want: "Say *keep that text* now.\n"},
		{name: "a bold word inside a bold span, written plain", markdown: bold, find: "**said**", with: "X"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			seedServiceText(t, service, artifactID, test.markdown)
			before, _ := latestVersionOf(t, service.store, artifactID)
			what := fmt.Sprintf("replace %q with %q in %q", test.find, test.with, test.markdown)
			_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: test.find, With: test.with}}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)
			if test.want == "" {
				var crosses *ErrFindCrossesSpan
				if !errors.As(err, &crosses) {
					t.Fatalf("%s: %v, want it refused with FIND_CROSSES_SPAN", what, err)
				}
				requireUnchanged(t, service, artifactID, before, test.markdown, what)
				return
			}
			if err != nil {
				t.Fatalf("%s: %v, want it taken: with spells the span's own markup, so its text lands inside the span", what, err)
			}
			requireDocument(t, service, artifactID, test.want, what)
		})
	}
}
