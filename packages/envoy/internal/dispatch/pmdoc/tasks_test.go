package pmdoc

import (
	"slices"
	"strings"
	"testing"
)

func countTasksMarkdown(markdown string) (TaskProgress, error) {
	read := ReadPiece(markdown, PieceForm{Stored: true, Whole: true})
	if len(read.Blocks) == 0 {
		return TaskProgress{}, read.Refused
	}
	return CountTasks(documentOf(read.Blocks)), nil
}

func TestCountTasks(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		markdown string
		want     TaskProgress
	}{
		{"no list", "A paragraph.\n", TaskProgress{}},
		{"plain list is not a task list", "- one\n- two\n", TaskProgress{}},
		{"flat", "- [ ] one\n- [x] two\n- [X] three\n", TaskProgress{Done: 2, Total: 3}},
		{"nested", "- [ ] parent\n  - [x] child\n  - [ ] child\n    - [x] grandchild\n", TaskProgress{Done: 2, Total: 4}},
		{"mixed list", "- [ ] task\n- plain\n- [x] task\n", TaskProgress{Done: 1, Total: 2}},
		{"ordered", "1. [x] one\n2. [ ] two\n", TaskProgress{Done: 1, Total: 2}},
		{"inside a callout", ":::callout{#c1 kind=\"note\" title=\"T\"}\n- [x] inside\n- [ ] inside\n:::\n\n- [ ] outside\n", TaskProgress{Done: 1, Total: 3}},
		{"inside a quote", "> - [x] quoted\n", TaskProgress{Done: 1, Total: 1}},
		{"code is text", "```\n- [ ] not a task\n```\n\n- [x] real\n", TaskProgress{Done: 1, Total: 1}},
		{"link is not a checkbox", "- [x](https://example.com) link\n", TaskProgress{}},
		{"a tab in the box", "- [\t] open\n- [x]\tdone\n", TaskProgress{Done: 1, Total: 2}},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got := CountTasks(doc); got != test.want {
				t.Fatalf("CountTasks = %+v, want %+v", got, test.want)
			}
			if got, err := countTasksMarkdown(test.markdown); err != nil || got != test.want {
				t.Fatalf("countTasksMarkdown = %+v, %v; want %+v", got, err, test.want)
			}
		})
	}
}

func TestCountTasksSkipsAnEmptyTaskItem(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{
		{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Label: Some("•"), ListType: Some("bullet"), Checked: Some(true), Spread: Some(false)}}, Children: []*Node{{Type: "paragraph"}}},
		{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Label: Some("•"), ListType: Some("bullet"), Checked: Some(true), Spread: Some(false)}}, Children: []*Node{{Type: "paragraph", Children: []*Node{typedLineBreak}}}},
		{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Label: Some("•"), ListType: Some("bullet"), Checked: Some(false), Spread: Some(false)}}, Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "real"}}}}},
	}}}}
	if got := CountTasks(doc); got != (TaskProgress{Done: 0, Total: 1}) {
		t.Fatalf("CountTasks = %+v, want 0/1: an empty checked item renders as a plain item", got)
	}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	back, err := ParseRendering(markdown)
	if err != nil {
		t.Fatalf("parse rendering %q: %v", markdown, err)
	}
	if got := CountTasks(back); got != (TaskProgress{Done: 0, Total: 1}) {
		t.Fatalf("CountTasks of the rendering %q = %+v, want 0/1", markdown, got)
	}
}

func TestCountTasksSkipsAnEmptiedTaskHoldingBlocks(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{bulletList(false,
		taskItem(true, paragraph(""), bulletList(false, taskItem(true, paragraph("C")), taskItem(false, paragraph("D")))),
		taskItem(false, paragraph("S")),
	)}}
	want := TaskProgress{Done: 1, Total: 3}
	if got := CountTasks(doc); got != want {
		t.Fatalf("CountTasks = %+v, want %+v: the emptied checked item renders as a plain item", got, want)
	}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	back, err := ParseRendering(markdown)
	if err != nil {
		t.Fatalf("parse rendering %q: %v", markdown, err)
	}
	if got := CountTasks(back); got != want {
		t.Fatalf("CountTasks of the rendering %q = %+v, want %+v", markdown, got, want)
	}
	if got, err := countTasksMarkdown(markdown); err != nil || got != want {
		t.Fatalf("countTasksMarkdown(%q) = %+v, %v, want %+v", markdown, got, err, want)
	}
}

func TestCountTasksMarkdownCountsPastATableTheSchemaRefuses(t *testing.T) {
	t.Parallel()
	const markdown = "## Requirements\n\n" +
		"| Requirement | Where it comes from |\n" +
		"| :--- | :--- |\n" +
		"| `describePhaseHandoffProblems` renders a missing `phase` as `phase: expected one of architect|plan|implement|test|review`. | Reviewer item 4. |\n" +
		"| `HANDOFF_SCHEMA_VERSION` stays 1. | LEGION-53 spec. |\n\n" +
		"## Tasks\n\n" +
		"- [x] Scope: map the server\n" +
		"- [ ] Implement: count items\n" +
		"  - [x] nested done\n" +
		"- [ ] Deliver\n"
	if _, err := ParseRendering(markdown); err == nil {
		t.Fatal("ParseRendering accepted the wide row; the test no longer stands for a refused document")
	} else if !strings.Contains(err.Error(), "a table row holding 6 cells where its table has 2") {
		t.Fatalf("ParseRendering refused for another reason: %v", err)
	}
	got, err := countTasksMarkdown(markdown)
	if err != nil {
		t.Fatalf("countTasksMarkdown: %v", err)
	}
	if got != (TaskProgress{Done: 2, Total: 4}) {
		t.Fatalf("countTasksMarkdown = %+v, want 2/4", got)
	}
}

func TestCountTasksMarkdownAgreesWithCountTasks(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"A paragraph.\n",
		"- one\n- two\n",
		"- [ ] one\n- [x] two\n- [X] three\n",
		"- [ ] parent\n  - [x] child\n  - [ ] child\n    - [x] grandchild\n",
		"1. [x] one\n2. [ ] two\n",
		":::callout{#c1 kind=\"note\" title=\"T\"}\n- [x] inside\n- [ ] inside\n:::\n\n- [ ] outside\n",
		"> - [x] quoted\n",
		"```\n- [ ] not a task\n```\n\n- [x] real\n",
		"- [x](https://example.com) link\n",
		"---\ntitle: Spec\n---\n\n- [x] after front matter\n- [ ] two\n",
		"---\n- [x] task one\n- [ ] task two\n",
		"---\n- [x] task one\n\n- [ ] after a blank\n",
		"- [ ] \n- [x] real\n",
	} {
		doc, err := ParseRendering(markdown)
		if err != nil {
			t.Fatalf("ParseRendering(%q): %v", markdown, err)
		}
		fromMarkdown, err := countTasksMarkdown(markdown)
		if err != nil {
			t.Fatalf("countTasksMarkdown(%q): %v", markdown, err)
		}
		if fromTree := CountTasks(doc); fromMarkdown != fromTree {
			t.Fatalf("countTasksMarkdown(%q) = %+v, CountTasks = %+v", markdown, fromMarkdown, fromTree)
		}
	}
	for _, fx := range taskFormCorpus(t) {
		t.Run(fx.Name, func(t *testing.T) {
			doc, err := ParseRendering(fx.Markdown)
			if err != nil {
				t.Fatalf("ParseRendering: %v", err)
			}
			fromMarkdown, err := countTasksMarkdown(fx.Markdown)
			if err != nil {
				t.Fatalf("countTasksMarkdown: %v", err)
			}
			fromTree := CountTasks(doc)
			if fromMarkdown != fromTree {
				t.Errorf("countTasksMarkdown = %+v, CountTasks = %+v", fromMarkdown, fromTree)
			}
			if slices.Contains(taskHeadingBoxFixtures, fx.Name) {
				if fromMarkdown != (TaskProgress{}) || fromTree != (TaskProgress{}) {
					t.Errorf("heading boxes counted as tasks: markdown %+v, tree %+v; want 0/0", fromMarkdown, fromTree)
				}
			}
		})
	}
	if _, err := countTasksMarkdown(strings.Repeat("> ", 200) + "- [x] deep\n"); err == nil {
		t.Fatal("countTasksMarkdown read markdown nested past the reader's bound")
	}
}

func TestCountTasksMarkdownDropsOneLeadingByteOrderMark(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		markdown string
		want     TaskProgress
	}{
		{"- [x] x", TaskProgress{Done: 1, Total: 1}},
		{"---\ntitle: Spec\n---\n\n- [x] after front matter\n- [ ] two\n", TaskProgress{Done: 1, Total: 2}},
		{"\ufeff- [x] x", TaskProgress{}},
	} {
		markdown := "\ufeff" + test.markdown
		got, err := countTasksMarkdown(markdown)
		if err != nil || got != test.want {
			t.Errorf("countTasksMarkdown(%q) = %+v, %v, want %+v", markdown, got, err, test.want)
		}
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatalf("Parse(%q): %v", markdown, err)
		}
		if fromTree := CountTasks(doc); fromTree != got {
			t.Errorf("countTasksMarkdown(%q) = %+v, CountTasks of Parse's tree = %+v", markdown, got, fromTree)
		}
	}
}

func TestCountTasksMarkdownCountsPastOtherSchemaRefusals(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, refusal string }{
		{"html block", "<div>\nx\n</div>\n\n- [x] one\n- [ ] two\n", "block HTML"},
		{"unknown typed block", ":::unknown{#b1}\nBody.\n:::\n\n- [x] one\n- [ ] two\n- [ ] three\n", "unknown typed block"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := ParseRendering(test.markdown); err == nil {
				t.Fatal("ParseRendering accepted the document; the test no longer stands for a refused one")
			} else if !strings.Contains(err.Error(), test.refusal) {
				t.Fatalf("ParseRendering refused for another reason: %v", err)
			}
			got, err := countTasksMarkdown(test.markdown)
			if err != nil {
				t.Fatalf("countTasksMarkdown: %v", err)
			}
			want := TaskProgress{Done: 1, Total: 2}
			if test.name == "unknown typed block" {
				want.Total = 3
			}
			if got != want {
				t.Fatalf("countTasksMarkdown = %+v, want %+v", got, want)
			}
		})
	}
}
