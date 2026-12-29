package itemblocks

import (
	"reflect"
	"strings"
	"testing"
)

func TestDocumentWindowsOmitPlanBindingsBeforeCutting(t *testing.T) {
	for _, attribute := range []string{"needs", "issue"} {
		t.Run(attribute, func(t *testing.T) {
			plain := ":::plan_task{#build owner=\"writer\" }\nBuild the cinnabar compass.\n:::"
			bound := strings.Replace(plain, " }", " "+attribute+"=\"dispatch://PRIV-1/"+strings.Repeat("binding", WindowTextChars)+"\"}", 1)
			blocks := func(body string) []WindowBlock {
				return []WindowBlock{{ID: "build", Type: "plan_task", Text: body}}
			}
			want := DocumentWindows("plan.md", blocks(plain))
			got := DocumentWindows("plan.md", blocks(bound))
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("bound text produced %d windows, want the same %d windows as the text without its binding", len(got), len(want))
			}
		})
	}
}

func TestDocumentWindowsOmitAskServerAttributesAndKeepQuestionAndOptions(t *testing.T) {
	plain := ":::ask{#region urgency=\"med\"       }\nWhich region?\n\n- East: Near the users\n:::"
	stored := ":::ask{#region urgency=\"med\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-12-01T00:00:00Z\" selected=\"[&#x22;East&#x22;]\" answer=\"Choose east\" copied_from=\"abc\" copied_from_document=\"def\"}\nWhich region?\n\n- East: Near the users\n:::"
	windows := func(body string) []Window {
		return DocumentWindows("regions.md", []WindowBlock{{ID: "region", Type: "ask", Text: body}})
	}
	if got, want := windows(stored), windows(plain); !reflect.DeepEqual(got, want) {
		t.Fatalf("ask windows = %+v, want its question and options without server attributes: %+v", got, want)
	}
}
