package uploadtest_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/uploadtest"
)

func TestTheWholeUploadStoresItsDocument(t *testing.T) {
	t.Parallel()
	for _, upload := range uploadtest.Uploads(t) {
		t.Run(upload.Name, func(t *testing.T) {
			t.Parallel()
			stored := readStored(t, upload.Stored)
			_, document, err := readWhole(stored.tree, upload.Uploaded)
			if refusal := refusalOf(err); refusal != upload.Refusal || document != upload.Document {
				t.Errorf("the whole upload stores %q and refuses with %q, want %q and %q", document, refusal, upload.Document, upload.Refusal)
			}
		})
	}
}

func TestTheChangedBlocksNeedWhatTheUploadSays(t *testing.T) {
	t.Parallel()
	names := map[string]bool{}
	for _, upload := range uploadtest.Uploads(t) {
		if names[upload.Name] {
			t.Errorf("two uploads are named %q", upload.Name)
		}
		names[upload.Name] = true
		t.Run(upload.Name, func(t *testing.T) {
			t.Parallel()
			stored := readStored(t, upload.Stored)
			lines := linesOf(strings.TrimPrefix(pmdoc.LineFeeds(upload.Uploaded), "\ufeff"))
			if parts := stored.partsOf(lines); len(parts) > 0 && parts[0].last-parts[0].first == len(stored.units) {
				t.Fatal("the changed blocks are the whole document, so they show nothing")
			}
			want, document, wholeErr := readWhole(stored.tree, upload.Uploaded)
			needs := uploadtest.More
			for _, known := range uploadtest.Needs[:len(uploadtest.Needs)-1] {
				tree, text, err := stored.readParts(lines, known)
				if wholeErr == nil && err == nil && text == document && tree.Equal(want) {
					needs = known
					break
				}
				t.Logf("knowing %s, the parts store %q (%v)", known, text, err)
			}
			if needs != upload.Needs {
				t.Errorf("the changed blocks need %s, want %s", needs, upload.Needs)
			}
		})
	}
}

func linesOf(text string) []string {
	lines := strings.SplitAfter(text, "\n")
	if lines[len(lines)-1] == "" {
		return lines[:len(lines)-1]
	}
	return lines
}

func readWhole(live *pmdoc.Node, uploaded string) (*pmdoc.Node, string, error) {
	tree, _, _, err := pmdoc.ParseWritten(uploaded, live)
	if err == nil {
		err = changedAskError(live, tree)
	}
	if err != nil {
		return nil, "", err
	}
	document, err := pmdoc.Render(tree)
	return tree, document, err
}

func changedAskError(live, tree *pmdoc.Node) error {
	held := map[string]*pmdoc.Node{}
	pmdoc.Walk(live, func(node *pmdoc.Node) bool {
		if pmdoc.TypeWaitsOnPerson(node.Type) {
			held[node.ID()] = node
		}
		return true
	})
	var broken error
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if ask := held[node.ID()]; broken == nil && pmdoc.TypeWaitsOnPerson(node.Type) && (ask == nil || !ask.Equal(node)) {
			broken = pmdoc.AskWrittenContentError(node)
		}
		return broken == nil
	})
	return broken
}

func refusalOf(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

type unit struct {
	from, to int
	block    *pmdoc.Node
	row      int
}

func (u unit) isLaterRow() bool { return u.block.Type == "table" && u.row > 0 }

type storedDocument struct {
	tree  *pmdoc.Node
	lines []string
	units []unit
}

func readStored(t *testing.T, markdown string) storedDocument {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatalf("write the stored document: %v", err)
	}
	if rendered != markdown {
		t.Fatalf("the stored document is written %q, so Dispatch stores no %q", rendered, markdown)
	}
	stored := storedDocument{tree: tree, lines: linesOf(markdown)}
	for _, block := range tree.Children {
		at := slices.IndexFunc(offsets, func(offset pmdoc.BlockOffset) bool { return offset.ID == block.ID() })
		if at < 0 {
			t.Fatalf("no place for the %s %q", block.Type, block.ID())
		}
		from := strings.Count(markdown[:offsets[at].From], "\n")
		to := from + strings.Count(strings.TrimSuffix(markdown[offsets[at].From:offsets[at].To], "\n"), "\n") + 1
		if block.Type != "table" {
			stored.units = append(stored.units, unit{from: from, to: to, block: block})
			continue
		}
		stored.units = append(stored.units, unit{from: from, to: from + 2, block: block})
		for row := 1; row < len(block.Children); row++ {
			stored.units = append(stored.units, unit{from: from + row + 1, to: from + row + 2, block: block, row: row})
		}
	}
	return stored
}

var errCutDoesNotFit = errors.New("the blocks of the part do not fit the blocks beside it")

func (s storedDocument) readParts(lines []string, known uploadtest.Need) (*pmdoc.Node, string, error) {
	out := assembly{tree: &pmdoc.Node{Type: "doc"}}
	line, next := 0, 0
	for _, part := range s.partsOf(lines) {
		out.keep(s.units[next:part.first])
		out.text.WriteString(strings.Join(s.lines[line:part.from], ""))
		if err := out.read(s, part, lines, known); err != nil {
			return nil, out.text.String(), err
		}
		line, next = part.to, part.last
	}
	out.keep(s.units[next:])
	out.text.WriteString(strings.Join(s.lines[line:], ""))
	if out.broken {
		return nil, out.text.String(), errCutDoesNotFit
	}
	return out.tree, out.text.String(), nil
}

type part struct {
	first, last    int
	from, to       int
	newFrom, newTo int
	tableHead      int
}

func (s storedDocument) partsOf(lines []string) []part {
	var parts []part
	shift, before := 0, 0
	moved := make([]int, len(s.lines)+1)
	for _, op := range difflib.NewMatcher(s.lines, lines).GetOpCodes() {
		for line := op.I1; op.Tag == 'e' && line < op.I2; line++ {
			moved[line] = op.J1 - op.I1
		}
		if op.Tag == 'e' {
			continue
		}
		first := slices.IndexFunc(s.units, func(u unit) bool { return u.to > op.I1 })
		if first < 0 {
			first = len(s.units)
		}
		last := first
		for last < len(s.units) && s.units[last].from < op.I2 {
			last++
		}
		first, last = max(0, first-1), min(len(s.units), last+1)
		before, shift = shift, op.J2-op.I2
		if len(parts) == 0 || first > parts[len(parts)-1].last {
			parts = append(parts, s.partFrom(first, before, moved))
		}
		p := &parts[len(parts)-1]
		p.last, p.to, p.newTo = last, len(s.lines), len(lines)
		if last < len(s.units) {
			p.to = s.units[last-1].to
			p.newTo = p.to + shift
		}
	}
	return parts
}

func (s storedDocument) partFrom(first, shift int, moved []int) part {
	p := part{first: first}
	if first > 0 {
		p.from = s.units[first].from
		p.newFrom = p.from + shift
	}
	if s.units[first].isLaterRow() {
		head := p.from - s.units[first].row - 1
		p.tableHead = head + moved[head]
	}
	return p
}

type assembly struct {
	tree   *pmdoc.Node
	text   strings.Builder
	open   *pmdoc.Node
	broken bool
}

func (a *assembly) keep(units []unit) {
	for _, u := range units {
		switch {
		case u.isLaterRow():
			a.addRows([]*pmdoc.Node{u.block.Children[u.row]})
		case u.block.Type == "table":
			a.addTable(&pmdoc.Node{Type: u.block.Type, Attrs: u.block.Attrs, Children: u.block.Children[:1:1]})
		default:
			a.open = nil
			a.tree.Children = append(a.tree.Children, u.block)
		}
	}
}

func (a *assembly) addTable(table *pmdoc.Node) {
	a.open = table
	a.tree.Children = append(a.tree.Children, table)
}

func (a *assembly) addRows(rows []*pmdoc.Node) {
	if a.open == nil {
		a.broken = true
		return
	}
	a.open.Children = append(a.open.Children, rows...)
}

func (a *assembly) read(s storedDocument, p part, lines []string, known uploadtest.Need) error {
	inTable := s.units[p.first].isLaterRow()
	piece := strings.Join(lines[p.newFrom:p.newTo], "")
	if inTable {
		piece = strings.Join(lines[p.tableHead:p.tableHead+2], "") + piece
	}
	var labels []string
	if known == uploadtest.Footnotes {
		labels = pmdoc.DefinedFootnoteLabels(strings.Join(lines, ""))
	}
	opens := p.first == 0 || known == uploadtest.Nothing
	tree, err := pmdoc.ParseFragmentReferring(piece, opens, labels, pmdoc.NewWriteBudget(), s.tree)
	if err != nil {
		return err
	}
	text, err := renderPart(tree, opens, labels)
	if err != nil {
		return err
	}
	blocks := tree.Children
	if inTable {
		if blocks[0].Type != "table" {
			return errCutDoesNotFit
		}
		a.addRows(blocks[0].Children[1:])
		blocks = blocks[1:]
		text = strings.SplitAfterN(text, "\n", 3)[2]
	}
	a.text.WriteString(text)
	for _, block := range blocks {
		if block.Type == "table" {
			a.addTable(block)
			continue
		}
		a.open = nil
		a.tree.Children = append(a.tree.Children, block)
	}
	return nil
}

func renderPart(tree *pmdoc.Node, opensDocument bool, labels []string) (string, error) {
	document := &pmdoc.Node{Type: "doc"}
	var before, after string
	if !opensDocument {
		before = "z\n\n"
		document.Children = append(document.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "z"}}})
	}
	document.Children = append(document.Children, tree.Children...)
	for _, label := range labels {
		definition := "[^" + label + "]: z\n"
		defined, err := pmdoc.Parse(definition)
		if err != nil {
			return "", err
		}
		after += "\n" + definition
		document.Children = append(document.Children, defined.Children...)
	}
	text, err := pmdoc.Render(document)
	return strings.TrimSuffix(strings.TrimPrefix(text, before), after), err
}
