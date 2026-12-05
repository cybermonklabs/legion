package pmdoc

import "testing"

// Each want is the tree the browser's parse gives the markdown on a build that creates math
// (proof-editor's createHeadlessProof with the manifest at the version after this one, as
// gen/engine.ts builds it for math-fixtures.json). A write on such a build must take the text
// and store that same tree, and the tree must read back from its own rendering.
func TestMathCreatingWriteKeepsTheBrowsersTree(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, row := range []struct{ name, markdown, want string }{
		{
			"tight bullet item holding display math",
			"- Item\n  $$\n  a\n  $$\n- Next $b$\n",
			`{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[` +
				`{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false,"checked":null},"content":[` +
				`{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Item"}]},` +
				`{"type":"math_block","attrs":{},"content":[{"type":"text","text":"a"}]}]},` +
				`{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false,"checked":null},"content":[` +
				`{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Next "},{"type":"math_inline","content":[{"type":"text","text":"b"}]}]}]}]}]}`,
		},
		{
			// The base and this build without the staged setting store this as a code block.
			"tight bullet item holding a math fence",
			"- Item\n  ```math\n  a\n  ```\n- Next b\n",
			`{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[` +
				`{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false,"checked":null},"content":[` +
				`{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Item"}]},` +
				`{"type":"math_block","attrs":{},"content":[{"type":"text","text":"a"}]}]},` +
				`{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false,"checked":null},"content":[` +
				`{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Next b"}]}]}]}]}`,
		},
		{
			"tight ordered item holding display math",
			"1. Ordered\n   $$\n   c\n   $$\n",
			`{"type":"doc","content":[{"type":"ordered_list","attrs":{"order":1,"spread":false},"content":[` +
				`{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false,"checked":null},"content":[` +
				`{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Ordered"}]},` +
				`{"type":"math_block","attrs":{},"content":[{"type":"text","text":"c"}]}]}]}]}`,
		},
		{
			// As a fenced code block's lines lose its opening fence's indentation.
			"display fence indented two spaces",
			"  $$\n  x + y\n  $$\n",
			`{"type":"doc","content":[{"type":"math_block","attrs":{},"content":[{"type":"text","text":"x + y"}]}]}`,
		},
		{
			"display fence indented past its lines",
			"   $$\n z_1\n    w_2\n   $$\n",
			`{"type":"doc","content":[{"type":"math_block","attrs":{},"content":[{"type":"text","text":"z_1\n w_2"}]}]}`,
		},
		{
			"formula in an image's alternative text",
			"Alt ![$y$](https://example.com/i.png) and ![a $y$ b](https://example.com/j.png).\n",
			`{"type":"doc","content":[{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Alt "},` +
				`{"type":"image","attrs":{"src":"https://example.com/i.png","alt":"y","title":null}},{"type":"text","text":" and "},` +
				`{"type":"image","attrs":{"src":"https://example.com/j.png","alt":"a y b","title":null}},{"type":"text","text":"."}]}]}`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			want, err := FromJSON([]byte(row.want))
			if err != nil {
				t.Fatal(err)
			}
			got, err := ParseForWrite(row.markdown, nil)
			if err != nil {
				t.Fatalf("a creating build refuses %q: %v", row.markdown, err)
			}
			if !got.Equal(want) {
				actual, _ := got.JSON()
				t.Fatalf("Go math parse differs from the browser's\ngot:  %s\nwant: %s", actual, row.want)
			}
			back, err := ReadBack(got)
			if err != nil || !back.Equal(got) {
				t.Fatalf("read-back of the written tree = %+v, %v", back, err)
			}
		})
	}
}

// A tight list item holding a math block, as the browser's editor builds it on the next release,
// reads back from this build's rendering of it: this build serves that document beside the next.
func TestMathTightListItemReadsBackOnTheReadingBuild(t *testing.T) {
	tree, err := FromJSON([]byte(`{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[` +
		`{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false,"checked":null},"content":[` +
		`{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Item"}]},` +
		`{"type":"math_block","attrs":{},"content":[{"type":"text","text":"a"}]}]},` +
		`{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false,"checked":null},"content":[` +
		`{"type":"paragraph","attrs":{},"content":[{"type":"text","text":"Next"}]}]}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := tree.Validate(); err != nil {
		t.Fatal(err)
	}
	rendered, err := Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ReadBack(tree)
	if err != nil || !back.Equal(tree) {
		t.Fatalf("the tight item does not read back from %q: %+v, %v", rendered, back, err)
	}
}

// A creating build never stores a link around a formula as something else: it keeps the text
// byte for byte or refuses the write. The base stores each of these as a link.
func TestMathCreatingWriteKeepsALinkAroundAFormula(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, markdown := range []string{
		"Link [$x$](https://example.com/a) end.\n",
		"Link [see $x$ now](https://example.com/a) end.\n",
	} {
		got, err := ParseForWrite(markdown, nil)
		if err != nil {
			continue
		}
		rendered, err := Render(got)
		if err != nil || rendered != markdown {
			t.Errorf("a creating build stores %q as %q (%v)", markdown, rendered, err)
		}
	}
}
