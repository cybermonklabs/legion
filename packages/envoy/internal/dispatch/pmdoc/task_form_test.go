package pmdoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
)

// The near set shares the corpus fixture's browser oracle, but not its promise that every
// writer accepts the document. In particular, a block HTML comment is a Go schema refusal.
func loadTaskFormNear(t *testing.T) []fixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "task-form-near.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []fixture
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	return fixtures
}

func taskFormCorpus(t *testing.T) []fixture {
	t.Helper()
	var fixtures []fixture
	for _, fx := range loadFixtures(t) {
		if strings.HasPrefix(fx.Name, "task-") && fx.Name != "task-markers" {
			fixtures = append(fixtures, fx)
		}
	}
	return fixtures
}

// taskFormFixtureLookup loads the corpus once for a parent test and looks up each fixture by
// name. Like fixtureNamed, the first fixture of a name wins and a missing name fails its row.
func taskFormFixtureLookup(t *testing.T) func(*testing.T, string) fixture {
	t.Helper()
	byName := make(map[string]fixture)
	for _, fx := range loadFixtures(t) {
		if _, held := byName[fx.Name]; !held {
			byName[fx.Name] = fx
		}
	}
	return func(t *testing.T, name string) fixture {
		t.Helper()
		if fx, found := byName[name]; found {
			return fx
		}
		t.Fatalf("fixture %q not found", name)
		return fixture{}
	}
}

func taskFormOracle(t *testing.T, fx fixture) *Node {
	t.Helper()
	doc, err := FromJSON(fx.PMJSON)
	if err != nil {
		t.Fatalf("%s browser oracle: %v", fx.Name, err)
	}
	return doc
}

func expectTaskFormTree(t *testing.T, got, want *Node) {
	t.Helper()
	if !got.Equal(want) {
		g, _ := got.JSON()
		w, _ := want.JSON()
		t.Errorf("reading differs from browser oracle\n got: %s\nwant: %s", g, w)
	}
}

// Each row states the form independently of the browser JSON: where the task stands, its
// state, and every following block's type and words. Whole-tree equality also holds attributes
// and the surrounding containers to the browser oracle.
type taskFormWant struct {
	path       []int
	checked    bool
	blocks     []string
	words      []string
	order      int
	emptyFirst bool
	nested     bool
}

// taskFormBlocks is each block other than a paragraph that a list item may hold after its first
// paragraph, as the fixtures write it: the file-name suffix, the node type and its words.
var taskFormBlocks = []struct{ name, typ, words string }{
	{"heading", "heading", "Heading CHARLIE"},
	{"bullet-list", "bullet_list", "nested CHARLIE"},
	{"ordered-list", "ordered_list", "nested CHARLIE"},
	{"quote", "blockquote", "quoted CHARLIE"},
	{"table", "table", "abCHARLIEd"},
	{"code", "code_block", "code CHARLIE"},
	{"rule", "hr", ""},
	{"footnote-definition", "footnote_definition", "note CHARLIE"},
	{"callout", "callout", "CHARLIE"},
}

func taskFormWants() map[string]taskFormWant {
	wants := make(map[string]taskFormWant)
	for _, state := range []string{"checked", "unchecked", "upper"} {
		for _, block := range taskFormBlocks {
			want := taskFormWant{path: []int{0, 0}, checked: state != "unchecked", blocks: []string{block.typ}, words: []string{block.words}}
			if block.typ == "ordered_list" {
				want.order = 1
			}
			wants["task-form-"+state+"-"+block.name] = want
		}
	}
	wants["task-form-checked-aligned-table"] = taskFormWant{
		path: []int{0, 0}, checked: true, blocks: []string{"table"}, words: []string{"abcLEFTCENTERRIGHT"},
	}
	for _, name := range []string{"in-quote", "in-callout", "in-footnote-definition", "ordered-paren", "nested", "second-item", "tab", "spread", "two-blocks", "no-block"} {
		want := taskFormWant{path: []int{0, 0}, checked: true, blocks: []string{"heading"}, words: []string{"h"}}
		switch name {
		case "in-quote", "in-callout", "in-footnote-definition":
			want.path = []int{0, 0, 0}
		case "nested":
			want.path = []int{0, 0, 1, 0}
		case "second-item":
			want.path = []int{0, 1}
		case "two-blocks":
			want.blocks, want.words = []string{"heading", "blockquote"}, []string{"h", "q"}
		case "no-block":
			want.blocks, want.words = nil, nil
		}
		wants["task-form-"+name] = want
	}
	for _, state := range []string{"checked", "unchecked"} {
		for _, family := range []string{"blank-ordered-start-2", "blank-empty-first-item", "blank-empty-first-item-then-words", "nested-task"} {
			want := taskFormWant{path: []int{0, 0}, checked: state == "checked", blocks: []string{"bullet_list"}, words: []string{"nested CHARLIE"}}
			switch family {
			case "blank-ordered-start-2":
				want.blocks, want.order = []string{"ordered_list"}, 2
			case "blank-empty-first-item":
				want.words, want.emptyFirst = []string{""}, true
			case "blank-empty-first-item-then-words":
				want.emptyFirst = true
			case "nested-task":
				want.words, want.nested = []string{"Heading CHARLIE"}, true
			}
			wants["task-form-"+family+"-"+state] = want
		}
	}
	wants["task-form-blank-empty-ordered-first-item-checked"] = taskFormWant{
		path: []int{0, 0}, checked: true, blocks: []string{"ordered_list"}, words: []string{"nested CHARLIE"}, order: 1, emptyFirst: true,
	}
	for _, typ := range []string{"ask", "check", "decision", "plan_task", "plan_role", "requirement"} {
		wants["task-form-typed-"+typ] = taskFormWant{path: []int{0, 0}, checked: true, blocks: []string{typ}, words: []string{"CHARLIE"}}
	}
	return wants
}

// taskLiteralWants states, independently of the browser JSON, the reading of a literal box before
// each block, as Go writes it (`- [x]` then the block) and as the browser writers escape it
// (`* \[x]`): no task, but a plain item whose paragraph holds the box as text, then the block.
// Its checked field names the box the text holds.
func taskLiteralWants() map[string]taskFormWant {
	wants := map[string]taskFormWant{
		"task-literal-box-go":      {path: []int{0, 0}, checked: true, blocks: []string{"heading"}, words: []string{"Heading CHARLIE"}},
		"task-literal-box-browser": {path: []int{0, 0}, checked: true, blocks: []string{"heading"}, words: []string{"Heading CHARLIE"}},
	}
	for _, state := range []string{"checked", "unchecked"} {
		for _, block := range taskFormBlocks {
			if state == "checked" && block.name == "heading" {
				continue // task-literal-box-go
			}
			wants["task-literal-box-"+state+"-"+block.name] = taskFormWant{
				path: []int{0, 0}, checked: state == "checked", blocks: []string{block.typ}, words: []string{block.words},
			}
		}
	}
	return wants
}

func expectLiteralReading(t *testing.T, doc *Node, want taskFormWant) {
	t.Helper()
	item := doc
	for _, index := range want.path {
		if index >= len(item.Children) {
			t.Fatalf("item path %v stops at %s with %d children", want.path, item.Type, len(item.Children))
		}
		item = item.Children[index]
	}
	if _, task := attrsOf[ListItemAttrs](item.Attrs.Core).Checked.Get(); item.Type != "list_item" || task {
		t.Errorf("item at %v = %s, task %t; want a plain item", want.path, item.Type, task)
	}
	if len(item.Children) != len(want.blocks)+1 || item.Children[0].Type != "paragraph" {
		t.Fatalf("item children = %s, want its paragraph then %v", BlockNames(item.Children), want.blocks)
	}
	box := "[ ]"
	if want.checked {
		box = "[x]"
	}
	if got := TextContent(item.Children[0]); got != box {
		t.Errorf("first paragraph = %q, want the literal box %q", got, box)
	}
	for index, typ := range want.blocks {
		block := item.Children[index+1]
		if block.Type != typ || TextContent(block) != want.words[index] {
			t.Errorf("following block %d = %s %q, want %s %q", index, block.Type, TextContent(block), typ, want.words[index])
		}
	}
	if got := CountTasks(doc); got != (TaskProgress{}) {
		t.Errorf("CountTasks = %+v, want no task", got)
	}
}

func expectFormReading(t *testing.T, doc *Node, want taskFormWant, body bool) {
	t.Helper()
	item := doc
	for _, index := range want.path {
		if index >= len(item.Children) {
			t.Fatalf("task path %v stops at %s with %d children", want.path, item.Type, len(item.Children))
		}
		item = item.Children[index]
	}
	checked, task := attrsOf[ListItemAttrs](item.Attrs.Core).Checked.Get()
	if item.Type != "list_item" || !task || checked != want.checked {
		t.Errorf("task at %v = %s checked %t, set %t; want checked %t", want.path, item.Type, checked, task, want.checked)
	}
	if len(item.Children) != len(want.blocks)+1 || item.Children[0].Type != "paragraph" {
		t.Fatalf("task children = %s, want its paragraph then %v", BlockNames(item.Children), want.blocks)
	}
	first := item.Children[0]
	if body {
		if len(first.Children) != 0 {
			t.Errorf("body first paragraph holds %s, want empty", BlockNames(first.Children))
		}
	} else if len(first.Children) != 1 || first.Children[0].Type != "html" || attrsOf[HTMLAttrs](first.Children[0].Attrs.Core).Value.Value() != TaskFormComment {
		t.Errorf("first paragraph = %+v, want only the inline HTML atom <!-- -->", first)
	}
	for index, typ := range want.blocks {
		block := item.Children[index+1]
		if block.Type != typ || TextContent(block) != want.words[index] {
			t.Errorf("following block %d = %s %q, want %s %q", index, block.Type, TextContent(block), typ, want.words[index])
		}
	}
	if want.order != 0 {
		list := item.Children[1]
		if got := IntOr(attrsOf[OrderedListAttrs](list.Attrs.Core).Order, 1); got != want.order {
			t.Errorf("ordered start = %d, want %d", got, want.order)
		}
	}
	if want.emptyFirst {
		list := item.Children[1]
		if len(list.Children) == 0 || list.Children[0].Type != "list_item" || len(list.Children[0].Children) != 1 || list.Children[0].Children[0].Type != "paragraph" || len(list.Children[0].Children[0].Children) != 0 {
			t.Errorf("first subitem = %+v, want an item with one empty paragraph", list)
		}
	}
	if want.nested {
		nested := taskFormWant{path: []int{1, 0}, checked: !want.checked, blocks: []string{"heading"}, words: []string{"Heading CHARLIE"}}
		expectFormReading(t, item, nested, body)
	}
}

// The no-blank controls are not all the comment-only form. In particular an ordered marker
// joins the first paragraph as literal words, whereas a nested task remains a nested task.
func expectTaskFormControl(t *testing.T, doc *Node, name string, body bool) {
	t.Helper()
	if strings.HasPrefix(name, "task-form-noblank-nested-task-") {
		expectFormReading(t, doc, taskFormWant{
			path: []int{0, 0}, checked: strings.HasSuffix(name, "-checked"),
			blocks: []string{"bullet_list"}, words: []string{"Heading CHARLIE"}, nested: true,
		}, body)
		return
	}
	var text string
	switch {
	case strings.HasPrefix(name, "task-form-noblank-ordered-start-2-"):
		text = " 2. nested CHARLIE"
	case name == "task-form-noblank-empty-ordered-first-item-checked":
		text = " 1. 2. nested CHARLIE"
	case name == "inline-two-spaces":
		text = " "
	case name == "inline-escaped-box":
		text = "[x] "
	case name == "near-box-with-words":
		text = "words"
	default:
		return
	}
	if len(doc.Children) == 0 || len(doc.Children[0].Children) == 0 {
		t.Fatal("control lost its list item")
	}
	item := doc.Children[0].Children[0]
	checked, task := attrsOf[ListItemAttrs](item.Attrs.Core).Checked.Get()
	wantTask := name != "inline-escaped-box"
	wantChecked := !strings.HasSuffix(name, "-unchecked")
	if item.Type != "list_item" || task != wantTask || task && checked != wantChecked {
		t.Errorf("control item = %s checked %t, set %t; want checked %t, set %t", item.Type, checked, task, wantChecked, wantTask)
	}
	if len(item.Children) == 0 || item.Children[0].Type != "paragraph" || TextContent(item.Children[0]) != text {
		t.Errorf("control first paragraph lost its exact text %q", text)
	}
	if strings.HasPrefix(name, "task-form-noblank-ordered-") || strings.HasPrefix(name, "task-form-noblank-empty-ordered-") {
		if len(item.Children) != 1 {
			t.Errorf("ordered control has %d blocks, want only its paragraph (the markers are text)", len(item.Children))
		}
	}
}

// Only comment atoms change in a supported form's body reading. A near miss with a block
// comment instead loses that whole paragraph, as the measured body reading does.
func taskFormBodyOracle(doc *Node, blockComments bool) *Node {
	out := cloneNode(doc)
	var drop func(*Node)
	drop = func(node *Node) {
		var kept []*Node
		for _, child := range node.Children {
			if child.Type == "html" && strings.HasPrefix(attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value(), "<!--") {
				continue
			}
			if blockComments && child.Type == "paragraph" && len(child.Children) == 1 && child.Children[0].Type == "html" && strings.HasPrefix(attrsOf[HTMLAttrs](child.Children[0].Attrs.Core).Value.Value(), "<!--") {
				continue
			}
			drop(child)
			kept = append(kept, child)
		}
		// As Go's conversion fills a container (emptyParagraphFirst, parse.go): a list item opening with no paragraph, a document holding nothing.
		if node.Type == "list_item" && (len(kept) == 0 || kept[0].Type != "paragraph") || node.Type == "doc" && len(kept) == 0 {
			kept = append([]*Node{{Type: "paragraph"}}, kept...)
		}
		node.Children = kept
	}
	drop(out)
	return out
}

func taskFormNearRefusesHTML(name string) bool {
	return name != "inline-escaped-box" && name != "inline-two-spaces" && name != "task-form-typed-plan_role" && name != "plan-role-outside-task"
}

func expectTaskFormSource(t *testing.T, markdown string, oracle *Node) {
	t.Helper()
	blocks, err := VersionSource(markdown, nil)
	if err != nil {
		t.Fatalf("VersionSource: %v", err)
	}
	var want []string
	var visit func(*Node, string)
	visit = func(parent *Node, prefix string) {
		for index, child := range parent.Children {
			if isInlineNodeType(child.Type) {
				continue
			}
			path := prefix + strconv.Itoa(index)
			want = append(want, path+" "+child.Type)
			visit(child, path+".")
		}
	}
	visit(oracle, "")
	if got := listedPaths(blocks); !slices.Equal(got, want) {
		t.Errorf("VersionSource paths = %v, want %v", got, want)
	}
	for _, block := range blocks {
		if IsTypedBlock(block.Type) {
			if block.Typed == nil || block.Typed.From < 0 || block.Typed.From >= block.Typed.To || block.Typed.To > len(markdown) {
				t.Errorf("typed block %s has no valid source range: %+v", block.Path, block.Typed)
				continue
			}
			cut := markdown[block.Typed.From:block.Typed.To]
			if !strings.HasPrefix(cut, ":::"+block.Type+"{") || (!strings.Contains(cut, "CHARLIE") && block.Type != "callout") || block.SavedID == "" {
				t.Errorf("typed block %s (%s) cuts %q with saved id %q", block.Path, block.Type, cut, block.SavedID)
			}
		}
	}
}

func TestTaskFormInventory(t *testing.T) {
	t.Parallel()
	fixtureOf := taskFormFixtureLookup(t)
	var core []string
	if err := json.Unmarshal(blockNodeTypesJSON, &core); err != nil {
		t.Fatal(err)
	}
	var schema BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	// A second paragraph is outside the form's post-leading-paragraph block inventory.
	// Front matter is the root-only Markdown prelude, consumed before the body reader runs;
	// an indented YAML-looking fence is not a frontmatter block inside a list item.
	excluded := map[string]string{
		"paragraph":   "the inventory covers blocks other than a paragraph",
		"frontmatter": "only the document's opening prelude is read as front matter",
		"math_block":  "only the build that creates math reads it: TestATaskFormBeforeADisplayFormulaReadsAsTheBrowserReadsIt",
	}
	coreFixtures := map[string]string{
		"heading": "heading", "blockquote": "quote", "bullet_list": "bullet-list",
		"ordered_list": "ordered-list", "code_block": "code", "hr": "rule",
		"table": "table", "footnote_definition": "footnote-definition",
	}
	wants := taskFormWants()
	check := func(t *testing.T, fx fixture, typ string) {
		t.Helper()
		want, covered := wants[fx.Name]
		if !covered || len(want.blocks) != 1 || want.blocks[0] != typ {
			t.Fatalf("%s needs an independent reading of a task before %s", fx.Name, typ)
		}
		oracle := taskFormOracle(t, fx)
		expectFormReading(t, oracle, want, false)
		doc, err := Parse(fx.Markdown)
		if err != nil {
			t.Fatalf("Parse of %s: %v", fx.Name, err)
		}
		expectTaskFormTree(t, doc, oracle)
		expectFormReading(t, doc, want, false)
	}
	// A literal box before each block reads as a plain item, checked and unchecked.
	literals := taskLiteralWants()
	checkLiterals := func(t *testing.T, suffix, typ string) {
		t.Helper()
		for _, state := range []string{"checked", "unchecked"} {
			name := "task-literal-box-" + state + "-" + suffix
			if name == "task-literal-box-checked-heading" {
				name = "task-literal-box-go"
			}
			fx := fixtureOf(t, name)
			want, covered := literals[fx.Name]
			if !covered || len(want.blocks) != 1 || want.blocks[0] != typ {
				t.Fatalf("%s needs an independent reading of a literal box before %s", fx.Name, typ)
			}
			oracle := taskFormOracle(t, fx)
			expectLiteralReading(t, oracle, want)
			doc, err := Parse(fx.Markdown)
			if err != nil {
				t.Fatalf("Parse of %s: %v", fx.Name, err)
			}
			expectTaskFormTree(t, doc, oracle)
			expectLiteralReading(t, doc, want)
		}
	}
	for _, typ := range core {
		t.Run(typ, func(t *testing.T) {
			if reason, excluded := excluded[typ]; excluded {
				t.Log(reason)
				return
			}
			suffix, covered := coreFixtures[typ]
			if !covered {
				t.Fatalf("schema block %q needs a named task-form fixture", typ)
			}
			check(t, fixtureOf(t, "task-form-checked-"+suffix), typ)
			checkLiterals(t, suffix, typ)
		})
	}
	for _, typ := range schema.Types {
		if len(typ.Parents) != 0 {
			continue
		}
		t.Run("typed/"+typ.Name, func(t *testing.T) {
			if typ.Name == "callout" {
				check(t, fixtureOf(t, "task-form-checked-callout"), typ.Name)
				checkLiterals(t, "callout", typ.Name)
				return
			}
			if typ.Name == "plan_role" {
				// The one near-set exception is this exact fixture. Both Go and the headless
				// engine accept it; the live editor cannot create this type, inside or
				// outside a task. Its outside-task control must retain that same type.
				near := loadTaskFormNear(t)
				find := func(name string) fixture {
					for _, fx := range near {
						if fx.Name == name {
							return fx
						}
					}
					t.Fatalf("near set needs %s.md", name)
					return fixture{}
				}
				check(t, find("task-form-typed-plan_role"), typ.Name)
				control := find("plan-role-outside-task")
				oracle := taskFormOracle(t, control)
				if len(oracle.Children) != 1 || oracle.Children[0].Type != "plan_role" || TextContent(oracle.Children[0]) != "CHARLIE" {
					t.Fatal("outside-task browser control must hold one plan_role with CHARLIE")
				}
				doc, err := Parse(control.Markdown)
				if err != nil {
					t.Fatal(err)
				}
				expectTaskFormTree(t, doc, oracle)
				return
			}
			check(t, fixtureOf(t, "task-form-typed-"+typ.Name), typ.Name)
		})
	}
}

func TestTaskFormReadings(t *testing.T) {
	t.Parallel()
	wants := taskFormWants()
	literals := taskLiteralWants()
	sets := []struct {
		name     string
		fixtures []fixture
		near     bool
	}{
		{"corpus", taskFormCorpus(t), false},
		{"near", loadTaskFormNear(t), true},
	}
	for _, set := range sets {
		for _, fx := range set.fixtures {
			if !set.near && !strings.HasPrefix(fx.Name, "task-form-") && !strings.HasPrefix(fx.Name, "task-literal-box-") {
				continue
			}
			t.Run(set.name+"/"+fx.Name, func(t *testing.T) {
				oracle := taskFormOracle(t, fx)
				want, form := wants[fx.Name]
				literalWant, literal := literals[fx.Name]
				if !set.near && !form && !literal && !strings.HasPrefix(fx.Name, "task-form-noblank-") {
					t.Fatalf("fixture %q has no independent expected reading", fx.Name)
				}
				refused := set.near && taskFormNearRefusesHTML(fx.Name)
				for _, spelling := range []struct{ name, markdown string }{
					{"LF", fx.Markdown},
					{"CRLF", strings.ReplaceAll(fx.Markdown, "\n", "\r\n")},
				} {
					t.Run(spelling.name, func(t *testing.T) {
						t.Run("Parse", func(t *testing.T) {
							// Parse reads line feeds alone (LineFeeds): a write converts the
							// caller's CR LF where it enters, before Parse. Every other row
							// reads the CRLF spelling as it was sent.
							doc, err := Parse(LineFeeds(spelling.markdown))
							if refused {
								if !errors.Is(err, ErrBlockHTML) {
									t.Fatalf("Parse = %v, want ErrBlockHTML", err)
								}
								return
							}
							if err != nil {
								t.Fatal(err)
							}
							expectTaskFormTree(t, doc, oracle)
							expectTaskFormControl(t, doc, fx.Name, false)
							if form {
								expectFormReading(t, doc, want, false)
								progress := TaskProgress{Total: 1}
								if want.checked {
									progress.Done = 1
								}
								if want.nested {
									progress = TaskProgress{Done: 1, Total: 2}
								}
								if got := CountTasks(doc); got != progress {
									t.Errorf("CountTasks = %+v, want %+v", got, progress)
								}
							}
							if literal {
								expectLiteralReading(t, doc, literalWant)
							}
						})
						t.Run("ParseWritten", func(t *testing.T) {
							var live *Node
							if fx.Name == "task-form-typed-plan_role" || fx.Name == "plan-role-outside-task" {
								// This build reads plan_role but cannot create it. A write may keep
								// one already present; creating it must keep its actual refusal.
								if _, _, err := ParseWritten(spelling.markdown, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `typed block "plan_role"`) || !strings.Contains(err.Error(), "cannot write it yet") {
									t.Errorf("new plan_role write = %v, want its uncreatable-type refusal", err)
								}
								live = oracle
							}
							doc, readback, err := ParseWritten(spelling.markdown, live)
							if refused {
								if !errors.Is(err, ErrBlockHTML) {
									t.Fatalf("ParseWritten = %v, want ErrBlockHTML", err)
								}
								return
							}
							if err != nil {
								t.Fatal(err)
							}
							expectTaskFormTree(t, doc, oracle)
							expectTaskFormTree(t, readback.Tree, oracle)
							expectTaskFormControl(t, doc, fx.Name, false)
							expectTaskFormControl(t, readback.Tree, fx.Name, false)
							if form {
								expectFormReading(t, doc, want, false)
								expectFormReading(t, readback.Tree, want, false)
							}
							if literal {
								expectLiteralReading(t, doc, literalWant)
								expectLiteralReading(t, readback.Tree, literalWant)
							}
						})
						for _, mode := range []struct {
							name string
							mode DisplayMode
						}{
							{"DisplayLatest", DisplayLatest}, {"DisplayVersion", DisplayVersion}, {"DisplayBody", DisplayBody},
						} {
							t.Run(mode.name, func(t *testing.T) {
								doc := ReadForDisplay(spelling.markdown, mode.mode)
								if err := doc.Validate(); err != nil {
									t.Fatal(err)
								}
								// DisplayLatest and DisplayBody give each server-owned attribute its
								// default (DisplayMode); the expectation is a copy, and DisplayVersion
								// keeps the oracle's attributes.
								expected := oracle
								switch mode.mode {
								case DisplayLatest:
									expected = cloneNode(oracle)
									StripServerOwnedAttrs(expected)
								case DisplayBody:
									expected = taskFormBodyOracle(oracle, refused)
									StripServerOwnedAttrs(expected)
								}
								expectTaskFormTree(t, doc, expected)
								expectTaskFormControl(t, doc, fx.Name, mode.mode == DisplayBody)
								if form {
									expectFormReading(t, doc, want, mode.mode == DisplayBody)
								}
								if literal {
									expectLiteralReading(t, doc, literalWant)
								}
							})
						}
						t.Run("VersionSource", func(t *testing.T) {
							if refused {
								if _, err := VersionSource(spelling.markdown, nil); !errors.Is(err, ErrBlockHTML) {
									t.Fatalf("VersionSource = %v, want ErrBlockHTML", err)
								}
								return
							}
							expectTaskFormSource(t, spelling.markdown, oracle)
						})
					})
				}
			})
		}
	}
}

func TestTaskMarkerParserAtEndOfInput(t *testing.T) {
	t.Parallel()
	fixtureOf := taskFormFixtureLookup(t)
	for _, row := range []struct{ variant, box string }{
		{"space", "[x]"}, {"tab", "[ ]"}, {"both", "[X]"},
	} {
		for _, ending := range []string{"", "-nl"} {
			fx := fixtureOf(t, "task-eof-"+row.variant+ending)
			source, err := os.ReadFile(filepath.Join("testdata", "corpus", fx.Name+".md"))
			if err != nil {
				t.Fatal(err)
			}
			fx.Markdown = string(source)
			t.Run(fx.Name+"/direct", func(t *testing.T) {
				// Recover only here, so a panic fails this row without preventing the remaining
				// direct inputs and real Markdown inputs from reaching the parser.
				defer func() {
					if recovered := recover(); recovered != nil {
						t.Errorf("taskMarkerParser.Parse panicked: %v", recovered)
					}
				}()
				source, found := bytes.CutPrefix([]byte(fx.Markdown), []byte("- "))
				if !found || !bytes.HasPrefix(source, []byte(row.box)) {
					t.Fatalf("EOF fixture does not open with its list prefix and %s: %q", row.box, fx.Markdown)
				}
				reader := gmtext.NewReader(source)
				parent := ast.NewParagraph()
				item := ast.NewListItem(0)
				item.AppendChild(item, parent)
				if got := (taskMarkerParser{}).Parse(parent, reader, parser.NewContext()); got != nil {
					t.Errorf("direct parse = %v, want no task marker", got)
				}
				if rest, _ := reader.PeekLine(); !bytes.Equal(rest, source) {
					t.Errorf("direct parse consumed literal box text: %q, want %q", rest, source)
				}
			})
			t.Run(fx.Name+"/Markdown", func(t *testing.T) {
				doc, err := Parse(fx.Markdown)
				if err != nil {
					t.Fatal(err)
				}
				expectTaskFormTree(t, doc, taskFormOracle(t, fx))
				if len(doc.Children) != 1 || len(doc.Children[0].Children) != 1 {
					t.Fatalf("EOF reading is not one list item: %+v", doc)
				}
				item := doc.Children[0].Children[0]
				if _, task := attrsOf[ListItemAttrs](item.Attrs.Core).Checked.Get(); task || len(item.Children) != 1 || item.Children[0].Type != "paragraph" || TextContent(item.Children[0]) != row.box {
					t.Errorf("EOF item = %+v, want a plain paragraph holding %q", item, row.box)
				}
			})
		}
	}
}

var taskHeadingBoxFixtures = []string{
	"task-heading-box-setext", "task-heading-box-setext-equals", "task-heading-box-atx", "task-heading-box-atx-comment",
	"task-form-noblank-empty-first-item-checked", "task-form-noblank-empty-first-item-unchecked",
	"task-form-noblank-empty-first-item-then-words-checked", "task-form-noblank-empty-first-item-then-words-unchecked",
}

func TestTaskHeadingBoxReadsAsText(t *testing.T) {
	t.Parallel()
	fixtureOf := taskFormFixtureLookup(t)
	for _, name := range taskHeadingBoxFixtures {
		fx := fixtureOf(t, name)
		t.Run(name, func(t *testing.T) {
			oracle := taskFormOracle(t, fx)
			reads := []struct {
				name string
				read func() (*Node, error)
				body bool
			}{
				{"Parse", func() (*Node, error) { return Parse(fx.Markdown) }, false},
				{"ParseWritten", func() (*Node, error) {
					doc, _, err := ParseWritten(fx.Markdown, nil)
					return doc, err
				}, false},
				{"DisplayLatest", func() (*Node, error) { return ReadForDisplay(fx.Markdown, DisplayLatest), nil }, false},
				{"DisplayVersion", func() (*Node, error) { return ReadForDisplay(fx.Markdown, DisplayVersion), nil }, false},
				{"DisplayBody", func() (*Node, error) { return ReadForDisplay(fx.Markdown, DisplayBody), nil }, true},
			}
			for _, read := range reads {
				t.Run(read.name, func(t *testing.T) {
					doc, err := read.read()
					if err != nil {
						t.Fatal(err)
					}
					want := oracle
					if read.body {
						want = taskFormBodyOracle(oracle, false)
					}
					expectTaskFormTree(t, doc, want)
					Walk(doc, func(node *Node) bool {
						if node.Type == "list_item" {
							if checked, task := attrsOf[ListItemAttrs](node.Attrs.Core).Checked.Get(); task {
								t.Errorf("heading item has task marker checked=%t", checked)
							}
						}
						return true
					})
					item := doc.Children[0].Children[0]
					if len(item.Children) < 2 || item.Children[1].Type != "heading" {
						t.Fatalf("item children = %s, want an empty paragraph and a heading", BlockNames(item.Children))
					}
					box := "[x]"
					if strings.HasSuffix(name, "unchecked") {
						box = "[ ]"
					}
					if text := TextContent(item.Children[1]); !strings.HasPrefix(text, box) {
						t.Errorf("heading text = %q, want literal %s", text, box)
					}
					if got := CountTasks(doc); got != (TaskProgress{}) {
						t.Errorf("CountTasks = %+v, want 0/0", got)
					}
				})
			}
			if got, err := CountTasksMarkdown(fx.Markdown, nil); err != nil || got != (TaskProgress{}) {
				t.Errorf("CountTasksMarkdown = %+v, %v; want 0/0", got, err)
			}
		})
	}
}

// itemSelectedByQuote asks the actual finder for each occurrence, rather than reproducing its
// matcher. Comparing the returned range with this paragraph distinguishes identical quotes in
// different items, including a nested task whose words repeat its parent's.
func itemSelectedByQuote(t *testing.T, finder *QuoteFinder, quote string, paragraph Range) bool {
	t.Helper()
	for occurrence := 0; ; occurrence++ {
		r, _, err := finder.FindListItem(quote, &occurrence)
		if errors.Is(err, ErrTargetNotFound) {
			return false
		}
		if err != nil {
			t.Fatalf("FindListItem(%q, %d): %v", quote, occurrence, err)
		}
		if r.From == paragraph.From && r.To <= paragraph.To {
			return true
		}
	}
}

// taskBoxQuoteMisses lists the tasks whose first-paragraph text the quote grammar cannot write at
// the start of the paragraph: text that opens with a tab, a space or a hard break, and the ordered
// controls whose first paragraph opens with the comment atom ahead of the marker text. Each entry
// names its fixture as TestTaskBoxQuotesAgree names the row and the item by its path, with every
// box quote of the item's text, in the item's own state, that does not select that item: the raw
// text after the box, and the writer's spelling of the paragraph (Render) after the box. Another
// item may still match such a quote; an entry says only that its own item is not selected.
var taskBoxQuoteMisses = []struct {
	fixture string
	path    []int
	quotes  []string
}{
	{"corpus/graph-excerpt-mention-in-an-indexed-callout-title-then-words", []int{0, 0, 0}, []string{"- [x]  AFTER", "- [X]  AFTER"}},
	{"corpus/graph-excerpt-mention-in-an-unindexed-callout-title-then-words", []int{0, 0, 0}, []string{"- [x]  AFTER", "- [X]  AFTER"}},
	{"corpus/inline-drawing-after-checked", []int{0, 0}, []string{"- [x]  AFTER", "- [X]  AFTER"}},
	{"corpus/inline-drawing-after-checked-at-the-answer-head-cut", []int{1, 0}, []string{"- [x]  AFTER", "- [X]  AFTER"}},
	{"corpus/inline-drawing-after-checked-at-the-item-head-cut", []int{1, 0}, []string{"- [x]  AFTER", "- [X]  AFTER"}},
	{"corpus/inline-drawing-after-unchecked", []int{0, 0}, []string{"- [ ]  AFTER"}},
	{"corpus/math-task-form-checked", []int{0, 0}, []string{
		"- [x]  $$ x^2 + y^2 $$", "- [X]  $$ x^2 + y^2 $$",
		"- [x] <!-- --> $$ x^2 + y^2 $$", "- [X] <!-- --> $$ x^2 + y^2 $$",
	}},
	{"corpus/math-task-form-unchecked", []int{0, 0}, []string{"- [ ]  $$ x^2 + y^2 $$", "- [ ] <!-- --> $$ x^2 + y^2 $$"}},
	{"corpus/math-task-form-upper", []int{0, 0}, []string{
		"- [x]  $$ x^2 + y^2 $$", "- [X]  $$ x^2 + y^2 $$",
		"- [x] <!-- --> $$ x^2 + y^2 $$", "- [X] <!-- --> $$ x^2 + y^2 $$",
	}},
	{"corpus/task-form-noblank-empty-ordered-first-item-checked", []int{0, 0}, []string{
		"- [x]  1. 2. nested CHARLIE", "- [X]  1. 2. nested CHARLIE",
		"- [x] <!-- --> 1. 2. nested CHARLIE", "- [X] <!-- --> 1. 2. nested CHARLIE",
	}},
	{"corpus/task-form-noblank-ordered-start-2-checked", []int{0, 0}, []string{
		"- [x]  2. nested CHARLIE", "- [X]  2. nested CHARLIE",
		"- [x] <!-- --> 2. nested CHARLIE", "- [X] <!-- --> 2. nested CHARLIE",
	}},
	{"corpus/task-form-noblank-ordered-start-2-unchecked", []int{0, 0}, []string{
		"- [ ]  2. nested CHARLIE", "- [ ] <!-- --> 2. nested CHARLIE",
	}},
	{"corpus/task-markers", []int{11, 0}, []string{"- [x] \tb", "- [X] \tb", "- [x] &#9;b", "- [X] &#9;b"}},
	{"corpus/task-markers", []int{13, 0}, []string{"- [x]  b", "- [X]  b", "- [x] &#32;b", "- [X] &#32;b"}},
	{"corpus/task-markers", []int{35, 0}, []string{"- [ ] \na", "- [ ] \\\na"}},
	{"near/inline-two-spaces", []int{0, 0}, []string{"- [x]  ", "- [X]  ", "- [x] &#32;<!-- -->", "- [X] &#32;<!-- -->"}},
}

func TestTaskBoxQuotesAgree(t *testing.T) {
	t.Parallel()
	sets := []struct {
		name     string
		fixtures []fixture
		near     bool
	}{
		{"corpus", loadFixtures(t), false}, {"near", loadTaskFormNear(t), true},
	}
	held := make(map[string]bool)
	for _, set := range sets {
		for _, fx := range set.fixtures {
			held[set.name+"/"+fx.Name] = true
		}
	}
	for _, miss := range taskBoxQuoteMisses {
		if !held[miss.fixture] {
			t.Errorf("recorded quote misses name %s, which neither set holds", miss.fixture)
		}
	}
	for _, set := range sets {
		for _, fx := range set.fixtures {
			name := set.name + "/" + fx.Name
			t.Run(name, func(t *testing.T) {
				reached := make(map[int]bool)
				defer func() {
					for index, miss := range taskBoxQuoteMisses {
						if miss.fixture == name && !reached[index] {
							t.Errorf("recorded quote misses at item %v: no list item opening with a paragraph stands there", miss.path)
						}
					}
				}()
				doc, err := Parse(fx.Markdown)
				if set.near && taskFormNearRefusesHTML(fx.Name) {
					if !errors.Is(err, ErrBlockHTML) {
						t.Fatalf("Parse = %v, want the near fixture's ErrBlockHTML", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				fromTree := CountTasks(doc)
				if got, err := CountTasksMarkdown(fx.Markdown, nil); err != nil || got != fromTree {
					t.Errorf("CountTasksMarkdown = %+v, %v; CountTasks = %+v", got, err, fromTree)
				}
				finder := NewQuoteFinder(doc)
				walk(doc, func(node *Node, path []int, pos, end int) bool {
					if node.Type != "list_item" || len(node.Children) == 0 || node.Children[0].Type != "paragraph" {
						return true
					}
					first := node.Children[0]
					paragraph := Range{From: pos + 2, To: pos + Size(first)}
					prefix := "- "
					if nodeAtPath(doc, path[:len(path)-1]).Type == "ordered_list" {
						prefix = "1. "
					}
					checked, task := attrsOf[ListItemAttrs](node.Attrs.Core).Checked.Get()
					text := TextContent(first)
					var recorded []string
					for index, miss := range taskBoxQuoteMisses {
						if miss.fixture != name || !slices.Equal(miss.path, path) {
							continue
						}
						reached[index] = true
						recorded = append(recorded, miss.quotes...)
						for _, quote := range miss.quotes {
							if quoteChecked := !strings.HasPrefix(quote, prefix+"[ ]"); !task || checked != quoteChecked || text == "" {
								t.Errorf("recorded miss %q: item %v is no task in the quote's state with text (task %t, checked %t, text %q)", quote, path, task, checked, text)
							}
							if itemSelectedByQuote(t, finder, quote, paragraph) {
								t.Errorf("recorded miss %q now selects item %v", quote, path)
							}
						}
					}
					for _, state := range []struct {
						box     string
						checked bool
					}{{"[x]", true}, {"[X]", true}, {"[ ]", false}} {
						quote := prefix + state.box + " " + text
						want := task && checked == state.checked && text != ""
						if want && slices.Contains(recorded, quote) {
							continue
						}
						if got := itemSelectedByQuote(t, finder, quote, paragraph); got != want {
							t.Errorf("item %v selected by raw quote %q = %t, want %t (task %t, checked %t, text %q)", path, quote, got, want, task, checked, text)
							if want {
								// A diagnostic for deciding an unrecorded miss, never a pass:
								// whether the writer's spelling of the paragraph selects the item.
								rendered, err := Render(&Node{Type: "doc", Children: []*Node{first}})
								if err != nil {
									t.Fatalf("render first paragraph for a quote: %v", err)
								}
								canonical := prefix + state.box + " " + strings.TrimSuffix(rendered, "\n")
								t.Logf("canonical quote candidate %q selects this item: %t", canonical, itemSelectedByQuote(t, finder, canonical, paragraph))
							}
						}
					}
					if task && text == "" {
						// A refused quote names text the tree holds where the task's words would
						// stand, in the task's own state: its paragraph's source (the empty comment)
						// and the words of the block after it. Only reading that text as the task's
						// could select it.
						box := "[ ]"
						if checked {
							box = "[x]"
						}
						own, err := Render(&Node{Type: "doc", Children: []*Node{first}})
						if err != nil {
							t.Fatalf("render first paragraph for a quote: %v", err)
						}
						quotes := []string{prefix + box, prefix + box + " "}
						for _, words := range []string{strings.TrimSpace(own), textAfter(doc, pos+1+Size(first))} {
							if words != "" {
								quotes = append(quotes, prefix+box+" "+words)
							}
						}
						for _, quote := range quotes {
							if itemSelectedByQuote(t, finder, quote, paragraph) {
								t.Errorf("textless task %v selected by %q", path, quote)
							}
						}
					}
					if !task && (strings.HasPrefix(text, "[x]") || strings.HasPrefix(text, "[X]") || strings.HasPrefix(text, "[ ]")) {
						// A bare box with no following whitespace is literal text to the finder,
						// even when the source escaped it or wrote it as a character reference.
						quote := prefix + text[:3]
						if !itemSelectedByQuote(t, finder, quote, paragraph) {
							t.Errorf("plain item %v holding %q not selected by literal quote %q", path, text, quote)
						}
					}
					for _, block := range node.Children[1:] {
						heading := TextContent(block)
						if block.Type != "heading" || !(strings.HasPrefix(heading, "[x]") || strings.HasPrefix(heading, "[X]") || strings.HasPrefix(heading, "[ ]")) {
							continue
						}
						// The finder takes the quote's first box as the task selector and matches the
						// text after it, so the heading's own text, its box included, follows one.
						quote := prefix + heading[:3] + " " + heading
						if itemSelectedByQuote(t, finder, quote, paragraph) {
							t.Errorf("heading box in item %v selected by task quote %q", path, quote)
						}
					}
					return true
				})
			})
		}
	}
}

// textAfter is the words of the first textblock at or after position from, in document order.
func textAfter(doc *Node, from int) string {
	var words string
	walk(doc, func(node *Node, _ []int, pos, _ int) bool {
		if pos >= from && isTextblock(node.Type) {
			words = TextContent(node)
		}
		return words == ""
	})
	return words
}
