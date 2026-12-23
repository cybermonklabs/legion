package itemblocks

import (
	"errors"
	"strings"
	"testing"
	"unsafe"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func tablePastThePaddingBudget(columns, rows int) string {
	return strings.Repeat("| a ", columns) + "|\n" +
		strings.Repeat("| - ", columns) + "|\n" +
		strings.Repeat("| x |\n", rows)
}

var decisionRefusalRows = []struct {
	reason    string
	trigger   string
	body      string
	position  int
	blockType string
	parsed    bool
}{
	{
		reason:    "no refusal: the control, a body the parser reads",
		trigger:   "nothing beside the ask block",
		body:      theAsk + "\n\n",
		position:  1,
		blockType: "ask",
		parsed:    true,
	},
	{
		reason:    "blockRefusal default: unsupported markdown block <kind>",
		trigger:   "a link reference definition",
		body:      theAsk + "\n\n" + "[a]: http://x\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "blockRefusal *ast.HTMLBlock: ErrBlockHTML",
		trigger:   "a block-level HTML comment",
		body:      theAsk + "\n\n" + "<!-- legion-outbox:1 -->\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "htmlFlowRefusal: browserBlockHTML",
		trigger:   "a quoted line whose tab opens block HTML for the browser's parser alone",
		body:      theAsk + "\n\n" + "> </a\t>\n> text\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "typedDirectiveRefusal: unknown typed block",
		trigger:   "a typed block of a type the schema does not declare",
		body:      theAsk + "\n\n" + ":::unknown{#b1}\nBody.\n:::\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "typedDirectiveRefusal: undeclaredAttributes",
		trigger:   "a callout carrying an attribute its type does not declare",
		body:      theAsk + "\n\n" + ":::callout{kind=\"note\" title=\"T\" priority=\"high\"}\nBody.\n:::\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "typedDirectiveRefusal: parseTypedAttributeValue",
		trigger:   "a callout whose kind is outside its enum",
		body:      theAsk + "\n\n" + ":::callout{kind=\"urgent\" title=\"T\"}\nBody.\n:::\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "typedDirectiveRefusal: unclosed at document level",
		trigger:   "a callout left unclosed at document level",
		body:      theAsk + "\n\n" + ":::callout{kind=\"note\" title=\"\"}\nBody.\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "typedDirectiveRefusal: lazyTypedParagraphAttr",
		trigger:   "a lazy line continuing a paragraph inside a quoted callout",
		body:      theAsk + "\n\n" + "> :::callout{kind=\"note\" title=\"\"}\n> Body.\nlazy\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "blockRefusal *extensionast.Footnote: nested definition",
		trigger:   "a footnote definition inside another footnote definition",
		body:      theAsk + "\n\n" + "x[^n]\n\n[^n]: a\n\n    [^m]: b\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "blockRefusal *extensionast.Footnote: label holds whitespace",
		trigger:   "a footnote definition whose label holds a space",
		body:      theAsk + "\n\n" + "[^x y]: note\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "typedDefinitionRefusal: typedDefinitionInItem",
		trigger:   "a footnote definition inside a callout with a list item around it",
		body:      theAsk + "\n\n" + ":::callout{kind=\"note\" title=\"\"}\n- item\n\n  [^n]: a\n:::\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "typedDefinitionRefusal: typedDefinitionHoldingBlock",
		trigger:   "a footnote definition inside a callout holding a list",
		body:      theAsk + "\n\n" + ":::callout{kind=\"note\" title=\"\"}\nText[^n]\n\n[^n]: a\n\n    - b\n:::\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "blockRefusal *extensionast.Table: lazyRowAttr",
		trigger:   "a quoted table a lazy line would be a row of",
		body:      theAsk + "\n\n" + "> | a |\n> | - |\n> | b |\ntail\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "blockRefusal *extensionast.Table: blockRowAttr",
		trigger:   "a table a list item line would be a row of",
		body:      theAsk + "\n\n" + "| a | b |\n| - | - |\n| 1 | 2 |\n2. a\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "blockRefusal *extensionast.Table: wideRowAttr",
		trigger:   "a table row holding more cells than its table",
		body:      theAsk + "\n\n" + "| a | b |\n| - | - |\n| `x | y` | z |\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "blockRefusal *ast.Heading: underlinedTextAttr",
		trigger:   "a lone - under a table that text stands before",
		body:      theAsk + "\n\n" + "text\n| a | b |\n| - | - |\n| 1 | 2 |\n-\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "blockRefusal *ast.FencedCodeBlock: decoded language",
		trigger:   "a fenced code block whose language holds a backslash escape",
		body:      theAsk + "\n\n" + "```a\\*b\nx\n```\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "blockRefusal *ast.CodeBlock: held open by a list",
		trigger:   "an indented code block right after a list",
		body:      theAsk + "\n\n" + "100. a\n\n    x\n    y\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "blockRefusal *ast.CodeBlock: held open by a quote",
		trigger:   "an indented code block right after a quote",
		body:      theAsk + "\n\n" + ">\n    a\n    b\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "paragraphDirectiveReason: opening continues a paragraph",
		trigger:   "an indented ask opening continuing a paragraph",
		body:      theAsk + "\n\n" + "Context\n    :::ask{urgency=\"med\"}\nShip it?\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "unsupportedDirective: malformedDirectiveReason",
		trigger:   "a Pandoc fenced div",
		body:      theAsk + "\n\n" + "::: {.callout}\nBody.\n:::\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "unsupportedDirective: leaf directives",
		trigger:   "a leaf directive",
		body:      theAsk + "\n\n" + "::callout{#b4}\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "unsupportedDirective: text directives",
		trigger:   "a text directive",
		body:      theAsk + "\n\n" + ":callout{#b4}\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "browserListSpacing: emptyItemEndsOuterItem",
		trigger:   "an empty list item before a blank line and a block its outer item holds",
		body:      theAsk + "\n\n" + "- t\n\n  -\n\n  para\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "nestingError: maxNesting blocks",
		trigger:   "101 nested quotes",
		body:      theAsk + "\n\n" + "> > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > > deep\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "nestingError: maxTypedNesting typed blocks",
		trigger:   "33 nested callouts",
		body:      theAsk + "\n\n" + strings.Repeat(":::callout{kind=\"note\" title=\"\"}\n", 33) + "deep\n" + strings.Repeat(":::\n", 33),
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "nestingError: maxInlineNesting marks",
		trigger:   "101 nested strong marks",
		body:      theAsk + "\n\n" + "**********************************************************************************************************************************************************************************************************deep**********************************************************************************************************************************************************************************************************\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "Validate: typed block content",
		trigger:   "a requirement block holding a list where its rule takes paragraphs",
		body:      theAsk + "\n\n" + ":::requirement{}\n- a\n:::\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "ErrTooManyElements: MaxDocumentElements",
		trigger:   "16,385 headings, past the element cap",
		body:      theAsk + "\n\n" + strings.Repeat("# a\n\n", pmdoc.MaxDocumentElements/4+1),
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "ErrTablePadding: maxTablePaddingCells",
		trigger:   "a 110-column table with 95 one-cell rows",
		body:      theAsk + "\n\n" + tablePastThePaddingBudget(110, 95),
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "unsupportedDirective: malformedDirectiveReason (a ::::ask with no attributes, whose ask the rewrite opens)",
		trigger:   "the four-colon ask of packages/dispatch/e2e/unknown-directive.stub.e2e.ts:50, holding a :::note after its list",
		body:      "Lead **bold**\n\n::::ask\nWhich option?\n\n- first\n\n:::note\nA note line\n:::\n::::\n",
		position:  2,
		blockType: "ask",
	},
	{
		reason:    "unsupportedDirective: malformedDirectiveReason (an unknown :::note container)",
		trigger:   "an unknown :::note container, the ask block standing inside it",
		body:      "Some **bold** text\n\n:::note\n:::ask{urgency=\"med\"}\nWhich transport should we expose?\n\n- REST: the platform's own\n- gRPC: streaming\n:::\n:::\n",
		position:  3,
		blockType: "ask",
	},
	{
		reason:    "unsupportedDirective: malformedDirectiveReason (an opening line carrying no attributes)",
		trigger:   "an ask block whose opening line carries no attributes",
		body:      ":::ask\nWhich one?\n\n- A: first\n- B: second\n:::\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "unsupportedDirective: malformedDirectiveReason (an opening line of four colons)",
		trigger:   "an ask block opened with four colons and no attributes",
		body:      "::::ask\nWhich one?\n\n- A: first\n- B: second\n::::\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "unsupportedDirective: malformedDirectiveReason (the production probe)",
		trigger:   "the attribute-less ask block written into production to measure what it does",
		body:      ":::ask\nDoes production refuse this?\n\n- Yes: refused\n- No: stored\n:::\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "unsupportedDirective: malformedDirectiveReason (an attribute-less opening line in a quote)",
		trigger:   "a quoted ask block whose opening line carries no attributes",
		body:      "Lead text.\n\n> :::ask\n> Which one?\n>\n> - A: first\n> - B: second\n> :::\n",
		position:  2,
		blockType: "blockquote",
	},
	{
		reason:    "unsupportedDirective: malformedDirectiveReason (an attribute-less opening line in a callout)",
		trigger:   "an ask block inside a callout whose opening line carries no attributes",
		body:      ":::callout{#c1 kind=\"note\"}\nA note.\n\n:::ask\nWhich one?\n\n- A: first\n- B: second\n:::\n:::\n",
		position:  1,
		blockType: "callout",
	},
	{
		reason:    "unsupportedDirective: malformedDirectiveReason (an attribute-less opening line in a list item)",
		trigger:   "an ask block inside a list item whose opening line carries no attributes",
		body:      "Lead text.\n\n- Context for the question\n\n  :::ask\n  Which one?\n  :::\n",
		position:  2,
		blockType: "bullet_list",
	},
	{
		reason:    "unsupportedDirective: malformedDirectiveReason (an attribute-less opening line with no closing fence)",
		trigger:   "an ask block carrying no attributes and left unclosed at the body's end",
		body:      ":::ask\nWhich one?\n\n- A: first\n- B: second\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "unsupportedDirective: malformedDirectiveReason (a label before the attributes)",
		trigger:   "an ask block whose opening line carries a directive label",
		body:      ":::ask[Q]{#b1}\nWhich one?\n\n- A: first\n- B: second\n:::\n",
		position:  1,
		blockType: "ask",
	},
	{
		reason:    "no refusal: an ask block holding a heading",
		trigger:   "a heading inside the ask block, which the browser reader draws no card for",
		body:      ":::ask{#b1}\n# A heading\n\nWhich one?\n:::\n",
		position:  1,
		blockType: "ask",
		parsed:    true,
	},
	{
		reason:    "no refusal: an ask block whose paragraph follows its list",
		trigger:   "a paragraph after the ask block's list, which the browser reader draws no card for",
		body:      ":::ask{#b1}\nWhich one?\n\n- A: first\n- B: second\n\nAfter the list\n:::\n",
		position:  1,
		blockType: "ask",
		parsed:    true,
	},
}

const decisionRefusalReasons = 43

// If this test fails because it is brittle, delete it.
func TestCheckRefusesEveryMeasuredBodyTheReaderOpensAnAskIn(t *testing.T) {
	for _, test := range decisionRefusalRows {
		t.Run(test.reason, func(t *testing.T) {
			if _, doc := split(test.body); (doc != nil) != test.parsed {
				t.Fatalf("the parse reads the body = %v, want %v: the row no longer drives %q (%s)",
					doc != nil, test.parsed, test.reason, test.trigger)
			}
			err := requireRefusal(t, test.reason, test.body,
				decisionRefusal("body", test.position, test.blockType))
			var decision *DecisionBlock
			if !errors.As(err, &decision) {
				t.Fatalf("Check returned %T, want *DecisionBlock", err)
			}
			if decision.Position != test.position || decision.Type != test.blockType {
				t.Fatalf("Check = %+v, want position %d, type %q", decision, test.position, test.blockType)
			}
		})
	}
	if len(decisionRefusalRows) != decisionRefusalReasons {
		t.Fatalf("the table holds %d bodies, want the %d measured", len(decisionRefusalRows), decisionRefusalReasons)
	}
}

var carriageReturnRows = []struct {
	name      string
	body      string
	position  int
	blockType string
}{
	{
		name:      "an ask block whose line endings are lone carriage returns",
		body:      ":::ask{#b1}\rWhich one?\r\r- A: first\r- B: second\r:::\r",
		position:  1,
		blockType: "ask",
	},
	{
		name:      "an ask block carrying no attributes whose line endings are lone carriage returns",
		body:      ":::ask\rWhich one?\r\r- A: first\r- B: second\r:::\r",
		position:  1,
		blockType: "ask",
	},
	{
		name:      "an ask block whose line endings are CR LF pairs",
		body:      ":::ask{#b1}\r\nWhich one?\r\n\r\n- A: first\r\n- B: second\r\n:::\r\n",
		position:  1,
		blockType: "ask",
	},
	{
		name: "a body of lone carriage returns holding no ask block",
		body: "Which one?\r\r- REST: the platform's own\r- gRPC: streaming\r",
	},
}

func TestCheckReadsTheLineEndingsTheReaderReads(t *testing.T) {
	for _, test := range carriageReturnRows {
		t.Run(test.name, func(t *testing.T) {
			if test.blockType == "" {
				requirePasses(t, test.name, test.body)
			} else {
				err := requireRefusal(t, test.name, test.body,
					decisionRefusal("body", test.position, test.blockType))
				var decision *DecisionBlock
				if !errors.As(err, &decision) {
					t.Fatalf("Check returned %T, want *DecisionBlock", err)
				}
				if decision.Position != test.position || decision.Type != test.blockType {
					t.Fatalf("Check = %+v, want position %d, type %q", decision, test.position, test.blockType)
				}
			}
			for index, block := range Split(test.body) {
				if strings.Contains(block.Text, "\n") != strings.Contains(test.body, "\n") {
					t.Fatalf("block %d of the body reads %q, want the line endings the body was written with",
						index+1, block.Text)
				}
			}
		})
	}
}

var byteOrderMarkRows = []struct {
	name      string
	body      string
	position  int
	blockType string
}{
	{
		name:      "an ask block behind one byte-order mark",
		body:      "\ufeff:::ask{#q urgency=\"med\"}\nWhich?\n\n- A: one\n:::",
		position:  1,
		blockType: "ask",
	},
	{
		name:      "an ask block carrying no attributes behind one byte-order mark",
		body:      "\ufeff:::ask\nWhich?\n\n- A: one\n:::",
		position:  1,
		blockType: "ask",
	},
	{
		name:      "an ask block behind one byte-order mark whose line endings are lone carriage returns",
		body:      "\ufeff:::ask\rWhich?\r:::",
		position:  1,
		blockType: "ask",
	},
	{
		name:      "an ask block behind one byte-order mark whose line endings are CR LF pairs",
		body:      "\ufeff:::ask{#q urgency=\"med\"}\r\nWhich?\r\n\r\n- A: one\r\n:::\r\n",
		position:  1,
		blockType: "ask",
	},
	{
		name: "an ask block behind two byte-order marks, whose second the reader reads as text",
		body: "\ufeff\ufeff:::ask{#q urgency=\"med\"}\nWhich?\n\n- A: one\n:::",
	},
	{
		name: "a body behind a byte-order mark holding no ask block",
		body: "\ufeffWhich one?\n\n- REST: the platform's own\n- gRPC: streaming\n",
	},
}

func TestCheckReadsTheByteOrderMarkTheReaderDrops(t *testing.T) {
	for _, test := range byteOrderMarkRows {
		t.Run(test.name, func(t *testing.T) {
			if test.blockType == "" {
				requirePasses(t, test.name, test.body)
			} else {
				err := requireRefusal(t, test.name, test.body,
					decisionRefusal("body", test.position, test.blockType))
				var decision *DecisionBlock
				if !errors.As(err, &decision) {
					t.Fatalf("Check returned %T, want *DecisionBlock", err)
				}
				if decision.Position != test.position || decision.Type != test.blockType {
					t.Fatalf("Check = %+v, want position %d, type %q", decision, test.position, test.blockType)
				}
			}
			blocks := Split(test.body)
			if len(blocks) == 0 || blocks[0].From != 0 {
				t.Fatalf("the body's blocks are %+v, want the first to start at byte 0, on the mark", blocks)
			}
			marks := 0
			for _, block := range blocks {
				marks += strings.Count(block.Text, "\ufeff")
			}
			if want := strings.Count(test.body, "\ufeff"); marks != want {
				t.Fatalf("the body's blocks hold %d byte-order marks, want the %d it was written with",
					marks, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestReaderCopyReadsABodyBehindAByteOrderMarkAgain(t *testing.T) {
	for _, test := range []struct {
		body, want      string
		differs, copies bool
	}{
		{"\ufeff:::ask\nWhich?\n:::", "\ufeff:::ask\nWhich?\n:::", true, false},
		{"\ufeff\ufeff:::ask\r\nWhich?\r\n:::\r\n", "\ufeff\ufeff:::ask\r\nWhich?\r\n:::\r\n", true, false},
		{"\ufeff\ufeff:::ask\rWhich?\r:::", "\ufeff\ufeff:::ask\nWhich?\n:::", true, true},
		{":::ask\nWhich?\n:::", ":::ask\nWhich?\n:::", false, false},
		{":::ask\r\nWhich?\r\n:::\r\n", ":::ask\r\nWhich?\r\n:::\r\n", false, false},
		{"Words and \ufeff later.", "Words and \ufeff later.", false, false},
	} {
		copied, differs := readerCopy(test.body)
		if differs != test.differs || copied != test.want {
			t.Errorf("readerCopy(%q) = %q, %v, want %q, %v", test.body, copied, differs, test.want, test.differs)
		}
		if !test.copies && unsafe.StringData(copied) != unsafe.StringData(test.body) {
			t.Errorf("readerCopy(%q) copied a body that holds no lone carriage return", test.body)
		}
	}
}
