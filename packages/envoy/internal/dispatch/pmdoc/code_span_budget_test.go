package pmdoc

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func codeBudgetLimits(t *testing.T, reads, writings int) *bytes.Buffer {
	t.Helper()
	r, w := codeLineReadBudget, codeLineWritingBudget
	codeLineReadBudget, codeLineWritingBudget = reads, writings
	var logs bytes.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	t.Cleanup(func() { codeLineReadBudget, codeLineWritingBudget = r, w })
	return &logs
}

func codeBudgetDocument(t *testing.T, template, value string) *Node {
	t.Helper()
	doc, err := Parse(template)
	if err != nil {
		t.Fatal(err)
	}
	Walk(doc, func(n *Node) bool {
		if n.Type == "text" && n.Text == "probe" && HasMark(n, "inlineCode") {
			n.Text = value
		}
		return true
	})
	return doc
}

func codeBudgetRender(t *testing.T, doc *Node) *renderer {
	t.Helper()
	r := codeBudgetWork(t, doc)
	// These are the renderer's bytes, read with its read-back budget, not an upload's budget.
	back, err := ParseRendering(r.b.String())
	if err != nil {
		t.Fatalf("reading %q: %v", r.b.String(), err)
	}
	if !back.Equal(r.writtenTree()) {
		t.Fatalf("Go read %q as a different tree", r.b.String())
	}
	return r
}

// codeBudgetWork renders doc and holds its code work to the limits, for a document whose text Go
// does not read back as written (codeSpanReadbackInput), which codeBudgetRender would refuse.
func codeBudgetWork(t *testing.T, doc *Node) *renderer {
	t.Helper()
	r, err := render(doc, maxSpanCells)
	if err != nil {
		t.Fatal(err)
	}
	if r.codeWork == nil {
		t.Fatal("render did not share its code work")
	}
	if r.codeWork.readUnits > codeLineReadBudget || r.codeWork.writingUnits > codeLineWritingBudget {
		t.Fatalf("work exceeded its limits: %+v, B=%d W=%d", r.codeWork, codeLineReadBudget, codeLineWritingBudget)
	}
	if codeLineReadBytes == 1 && r.codeWork.readUnits != r.codeWork.reads+r.codeWork.bytes {
		t.Fatalf("read units do not account for every call and byte: %+v", r.codeWork)
	}
	return r
}

func TestCodeSpanBudgetZeroReadsTheExistingRowsBack(t *testing.T) {
	// Not parallel: changes the read budget and the default logger.
	codeBudgetLimits(t, 0, codeLineWritingBudget)
	raw, err := os.ReadFile(codeSpanLinesPath)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Rows []codeSpanLineRow `json:"rows"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	templates := map[string]string{
		"at the top level":                    "a `probe`\n\nnext\n\n# after\n",
		"in a quote":                          "> a `probe`\n\nnext\n\n# after\n",
		"in an ordered list item":             "1. a `probe`\n\nnext\n\n# after\n",
		"in a footnote definition":            "x[^1]\n\n[^1]: a `probe`\n\n    next\n\n    # after\n",
		"in a quote in an ordered list item":  "1. > a `probe`\n\nnext\n\n# after\n",
		"in a quote in a footnote definition": "x[^1]\n\n[^1]: > a `probe`\n\n    next\n\n    # after\n",
		"in an ordered list item in a quote":  "> 1. a `probe`\n\nnext\n\n# after\n",
	}
	var markdowns []string
	var trees []*Node
	for _, row := range fixture.Rows {
		for _, write := range row.Writes {
			if write.By == "browser" || write.Code == nil {
				continue
			}
			doc := codeBudgetDocument(t, templates[write.Place], row.Value)
			r := codeBudgetRender(t, doc)
			if r.codeWork.reads != 0 || r.codeWork.bytes != 0 || r.codeWork.readUnits != 0 {
				t.Fatalf("zero budget read: %+v", r.codeWork)
			}
			markdowns = append(markdowns, r.b.String())
			trees = append(trees, r.writtenTree())
		}
	}
	for index, back := range engineReadings(t, markdowns) {
		if !back.Equal(trees[index]) {
			t.Fatalf("browser read %q as a different tree", markdowns[index])
		}
	}
}

func TestCodeSpanBudgetSafeRuleLiteralRows(t *testing.T) {
	// Not parallel: changes the read budget and the default logger.
	codeBudgetLimits(t, 27, codeLineWritingBudget)
	// The first paragraph keeps #not-a-heading exactly. The second reaches the read limit and
	// joins it; every line of the row after these paragraphs is therefore past the limit.
	before := "p `q\n#not-a-heading`\n\np `q\n#not-a-heading`\n\n"
	writtenBefore := "p `q\n#not-a-heading`\n\np `q #not-a-heading`\n\n"
	value := "b\nA\n  Beta\n\tGamma\n#not-a-heading\nz"
	rows := []struct{ name, template, value, want string }{
		{"top", "a `probe`\n\nnext\n\n# after\n", value, "a `b\nA\n  Beta\n\tGamma #not-a-heading\nz`\n\nnext\n\n# after\n"},
		{"quote", "> a `probe`\n\nnext\n\n# after\n", value, "> a `b\nA\n  Beta\n\tGamma #not-a-heading\nz`\n\nnext\n\n# after\n"},
		{"item", "1. a `probe`\n\nnext\n\n# after\n", value, "1. a `b\nA\n  Beta\n   \tGamma #not-a-heading\nz`\n\nnext\n\n# after\n"},
		{"footnote", "x[^1]\n\n[^1]: a `probe`\n\n    next\n\n    # after\n", value, "x[^1]\n\n[^1]: a `b\nA\n  Beta\n    \tGamma #not-a-heading\nz`\n\n    next\n\n    # after\n"},
		{"opening fence", "`probe`\n\nnext\n\n# after\n", "b\nc``d\ne`f", "```b c``d\ne`f```\n\nnext\n\n# after\n"},
		{"midline fence", "a `probe`\n\nnext\n\n# after\n", "b\nc``d\ne`f", "a ```b\nc``d\ne`f```\n\nnext\n\n# after\n"},
		{"typed full and short prefix", "- a\n\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n  a `probe`\n  :::\n\nnext\n\n# after\n", "b\n  Alpha\nBeta\n  Gamma\n#not-a-heading\nz", "- a\n\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n  a `b\n    Alpha Beta\n    Gamma #not-a-heading z`\n  :::\n\nnext\n\n# after\n"},
	}
	var markdowns []string
	var trees []*Node
	for _, row := range rows {
		r := codeBudgetRender(t, codeBudgetDocument(t, before+row.template, row.value))
		want := writtenBefore + row.want
		if got := r.b.String(); got != want {
			t.Errorf("%s: got %q, want %q", row.name, got, want)
		}
		if !r.codeWork.spent || r.codeWork.limit.kind != "reads" || r.codeWork.reads != 3 || r.codeWork.limit.at.run != 1 || r.codeWork.limit.at.offset >= len(writtenBefore) {
			t.Fatalf("%s: the limit was not before the row: %+v", row.name, r.codeWork)
		}
		markdowns = append(markdowns, want)
		trees = append(trees, r.writtenTree())
	}
	if t.Failed() {
		return
	}
	for index, back := range engineReadings(t, markdowns) {
		if !back.Equal(trees[index]) {
			t.Fatalf("browser read row %s as a different tree", rows[index].name)
		}
	}
}

// The safe rule's opening-fence check (opensBacktickFence) holds a line to CommonMark's opening
// fence of backticks: at most three spaces, three backticks or more, and no backtick after them.
// Text before the span on its line is no fence.
func TestCodeSpanBudgetOpeningFenceControls(t *testing.T) {
	t.Parallel()
	for spaces := range 5 {
		for _, fence := range []string{"``", "```", "````"} {
			for _, info := range []string{"b", "b`", "b c", "b``d"} {
				line := strings.Repeat(" ", spaces) + fence + info
				want := spaces <= 3 && len(fence) >= 3 && !strings.Contains(info, "`")
				if got := opensBacktickFence([]byte(line)); got != want {
					t.Fatalf("opensBacktickFence(%q) = %v, want %v", line, got, want)
				}
				if opensBacktickFence([]byte("a " + line)) {
					t.Fatalf("a fence after text on its line opened: %q", "a "+line)
				}
			}
		}
	}
}

type codeBudgetColdRow struct {
	Template, Value, Want     string
	ReadBudget, WritingBudget int
}

func TestCodeSpanBudgetBoundariesAreDeterministic(t *testing.T) {
	// Not parallel: changes the work budgets and the default logger; children are fresh renders.
	if encoded := os.Getenv("PMDOC_CODE_BUDGET_CHILD"); encoded != "" {
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatal(err)
		}
		var row codeBudgetColdRow
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		codeBudgetLimits(t, row.ReadBudget, row.WritingBudget)
		r := codeBudgetRender(t, codeBudgetDocument(t, row.Template, row.Value))
		if r.b.String() != row.Want {
			t.Fatalf("fresh process got %q want %q", r.b.String(), row.Want)
		}
		t.Log("fresh budget rendering matched")
		return
	}
	logs := codeBudgetLimits(t, 27, 100)
	row := codeBudgetColdRow{
		Template:   "a `probe`\n\na `probe`\n\na `probe`\n\nnext\n\n# after\n",
		Value:      "b\n#not-a-heading",
		Want:       "a `b\n#not-a-heading`\n\na `b #not-a-heading`\n\na `b #not-a-heading`\n\nnext\n\n# after\n",
		ReadBudget: 27, WritingBudget: 100,
	}
	for range 2 {
		logs.Reset()
		r := codeBudgetRender(t, codeBudgetDocument(t, row.Template, row.Value))
		if r.b.String() != row.Want {
			t.Fatalf("got %q want %q", r.b.String(), row.Want)
		}
		work := r.codeWork
		if work.readUnits != 27 || work.reads != 3 || work.limit.kind != "reads" || work.limit.at.run != 1 || work.limit.at.lineBreak != 0 || work.limit.at.offset != strings.Index(row.Want, "\n\na `b")+2+len("a `b") {
			t.Fatalf("unexpected boundary %+v", work)
		}
		if n := strings.Count(logs.String(), "code span decision budget reached"); n != 1 {
			t.Fatalf("logged %d times: %s", n, logs.String())
		}
	}
	raw, _ := json.Marshal(row)
	out, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^TestCodeSpanBudgetBoundariesAreDeterministic$", "PMDOC_CODE_BUDGET_CHILD="+base64.StdEncoding.EncodeToString(raw), "GOMAXPROCS=2")
	if err != nil || !strings.Contains(out, "fresh budget rendering matched") {
		t.Fatalf("fresh render: %v\n%s%s", err, out, stderr)
	}
}

// Each paragraph's reading writes `# c`'s line ending as a space (1 unit), then tries it as it is
// again (1 unit more), which its reading refuses, so a budget of 2 units covers the first
// paragraph and the second paragraph's writing again reaches the limit, which they share.
func TestCodeSpanBudgetWritingLimitIsShared(t *testing.T) {
	// Not parallel: changes the work budgets and the default logger.
	logs := codeBudgetLimits(t, 100000, 2)
	template := strings.Repeat("a `probe`\n\n", 8) + "next\n\n# after\n"
	doc := codeBudgetDocument(t, template, "b\n# c")
	r := codeBudgetRender(t, doc)
	if r.codeWork.writings != 2 || r.codeWork.writingUnits != 2 || r.codeWork.limit.kind != "writings" || r.codeWork.limit.at.run != 1 || r.codeWork.limit.at.lineBreak != -1 {
		t.Fatalf("unexpected writing bound %+v", r.codeWork)
	}
	if n := strings.Count(logs.String(), "code span decision budget reached"); n != 1 {
		t.Fatalf("logged %d times", n)
	}
	// An exchange's bodies must share the same work just as a render's paragraphs do.
	writer := &exchangeWriter{labels: definedFootnoteLabels(doc), codeWork: &codeLineWork{}}
	for _, block := range doc.Children {
		if _, err := writer.body(block); err != nil {
			t.Fatal(err)
		}
	}
	if writer.codeWork.writings != 2 || !writer.codeWork.spent || writer.codeWork.limit.at.run != 1 {
		t.Fatalf("exchange did not share the limit: %+v", writer.codeWork)
	}
}

// A writing again of a run costs 1 unit and 1 more for each Cw bytes of the run's writing before
// it, charged before it is written: a run of 2 Cw bytes costs 3 units. Its reading writes `# c`'s
// line ending as a space, one writing again, and then tries that line ending as it is again,
// another, which its reading refuses, so a budget of 2 writes it once, by the safe rule, and a
// budget of 6 writes it again twice and decides it by reading.
func TestCodeSpanBudgetChargesAWritingForItsRunsBytes(t *testing.T) {
	// Not parallel: changes the work budgets and the default logger.
	padding := strings.Repeat("p", 2*codeLineWritingBytes)
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: padding + " "}, {Type: "text", Text: "b\n# c\n(d)", Marks: []Mark{{Type: "inlineCode"}}},
	}}}}
	runBytes := len(padding + " `b\n# c\n(d)`")
	units := 1 + runBytes/codeLineWritingBytes
	if units != 3 {
		t.Fatalf("control: the run of %d bytes costs %d units", runBytes, units)
	}
	codeBudgetLimits(t, 100000, 2*units)
	r := codeBudgetRender(t, doc)
	if r.codeWork.spent || r.codeWork.writings != 2 || r.codeWork.writingUnits != 2*units {
		t.Fatalf("a budget of %d units did not write the run again twice: %+v", 2*units, r.codeWork)
	}
	if want := padding + " `b # c\n(d)`\n"; r.b.String() != want {
		t.Fatalf("got %q, want %q", r.b.String(), want)
	}
	codeBudgetLimits(t, 100000, units-1)
	r = codeBudgetRender(t, doc)
	if !r.codeWork.spent || r.codeWork.limit.kind != "writings" || r.codeWork.writings != 0 || r.codeWork.writingUnits != 0 {
		t.Fatalf("a budget of %d units wrote the run again: %+v", units-1, r.codeWork)
	}
	if want := padding + " `b # c (d)`\n"; r.b.String() != want {
		t.Fatalf("past the bound got %q, want the safe rule's %q", r.b.String(), want)
	}
}

func TestCodeSpanBudgetChargesBeforeWork(t *testing.T) {
	// Not parallel: changes the work limits and the default logger.
	logs := codeBudgetLimits(t, 1, 1)
	r := &renderer{codeWork: &codeLineWork{}}
	p := &codeLineProbe{render: r, position: codeLinePosition{run: 7, lineBreak: 3, offset: 91}}
	if !p.read(codeLineReadBytes - 1) {
		t.Fatal("a read shorter than C must cost one unit")
	}
	if p.read(0) {
		t.Fatal("read passed the bound")
	}
	snapshot := *r.codeWork
	for range 20 {
		if p.read(2*codeLineReadBytes) || *r.codeWork != snapshot {
			t.Fatal("work continued after the bound")
		}
	}
	if snapshot.readUnits != 1 || snapshot.reads != 1 || snapshot.bytes != codeLineReadBytes-1 || snapshot.limit.at != p.position {
		t.Fatalf("wrong charge or position: %+v", snapshot)
	}
	if strings.Count(logs.String(), "code span decision budget reached") != 1 {
		t.Fatalf("wrong warning count: %s", logs)
	}
	r = &renderer{codeWork: &codeLineWork{}}
	p = &codeLineProbe{render: r}
	if p.read(codeLineReadBytes) || r.codeWork.reads != 0 || r.codeWork.bytes != 0 || r.codeWork.readUnits != 0 {
		t.Fatalf("a read of C bytes costs two units, charged before the read: %+v", r.codeWork)
	}
}
