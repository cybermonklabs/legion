//go:build !race && testhooks

package documents_test

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	editChange     = "change"
	editRow        = "row"
	editListBeside = "list-beside"
)

const (
	editsInACell     = 5
	editPlacesWanted = 2*editsInACell + 2
	editedRowBytes   = 1500
	linkedIssues     = 20
)

var editVocabulary = strings.Fields(`the server reads each stored block and writes one change with its version while the
	page keeps its own copy of the text so that a reader sees what an agent wrote and when it was written a list a table
	and a paragraph stand beside each other in most documents here and every row names the issue that it belongs to`)

func editWords(seed, size int) string {
	var words strings.Builder
	for step := seed; words.Len() < size; step++ {
		if words.Len() > 0 {
			words.WriteByte(' ')
		}
		words.WriteString(editVocabulary[(step*31+step*step*7+seed)%len(editVocabulary)])
	}
	return words.String()
}

func linkedIssue(n int) string { return fmt.Sprintf("%s-%d", editProject, 1+n%linkedIssues) }

func markdownOf(t *testing.T, tree *pmdoc.Node) string {
	t.Helper()
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render a stored document: %v", err)
	}
	return markdown
}

type editPlace struct{ block, unlistedToken, phrase, text string }

type editPlaces struct {
	table           string
	columns         int
	change, inAList []editPlace
}

var plainText = regexp.MustCompile(`^[A-Za-z0-9 ,.-]+$`)

func plainTextOf(block *pmdoc.Node) string {
	var text strings.Builder
	for _, child := range block.Children {
		if child.Type != "text" || len(child.Marks) > 0 {
			return ""
		}
		text.WriteString(child.Text)
	}
	if !plainText.MatchString(text.String()) {
		return ""
	}
	return text.String()
}

func uniquePhrase(markdown, text string) string {
	const words = 6
	fields := strings.Fields(text)
	for first := 0; first+words <= len(fields); first++ {
		if phrase := strings.Join(fields[first:first+words], " "); strings.Contains(text, phrase) && strings.Count(markdown, phrase) == 1 {
			return phrase
		}
	}
	return ""
}

func fromTheMiddle(blocks []*pmdoc.Node) func(yield func(int, *pmdoc.Node) bool) {
	return func(yield func(int, *pmdoc.Node) bool) {
		for step := range blocks {
			at := (len(blocks)/2 + step) % len(blocks)
			if !yield(at, blocks[at]) {
				return
			}
		}
	}
}

func appendPlace(places []editPlace, wanted int, markdown string, paragraph *pmdoc.Node, suits bool) []editPlace {
	if !suits || len(places) == wanted || paragraph.Type != "paragraph" {
		return places
	}
	text := plainTextOf(paragraph)
	phrase := uniquePhrase(markdown, text)
	if phrase == "" {
		return places
	}
	return append(places, editPlace{block: paragraph.ID(), phrase: phrase, text: text})
}

func placesOf(t *testing.T, state []byte) editPlaces {
	t.Helper()
	tree := treeOf(t, decodedState(t, state))
	markdown := markdownOf(t, tree)
	for _, block := range tree.Children {
		if block.Type == "table" && len(pmdoc.TextContent(block)) > len(markdown)/2 {
			return rowPlaces(t, markdown, block)
		}
	}
	var places editPlaces
	isList := func(at int) bool {
		return at >= 0 && at < len(tree.Children) && strings.HasSuffix(tree.Children[at].Type, "_list")
	}
	for at, block := range fromTheMiddle(tree.Children) {
		places.change = appendPlace(places.change, editPlacesWanted, markdown, block, !isList(at-1) && !isList(at+1))
		if isList(at) && len(block.Children[0].Children) == 1 {
			places.inAList = appendPlace(places.inAList, editsInACell, markdown, block.Children[0].Children[0], true)
		}
	}
	return places
}

func rowPlaces(t *testing.T, markdown string, table *pmdoc.Node) editPlaces {
	t.Helper()
	places := editPlaces{table: table.ID(), columns: len(table.Children[0].Children)}
	for _, row := range fromTheMiddle(table.Children[1:]) {
		var paragraph *pmdoc.Node
		longest := ""
		for _, cell := range row.Children {
			pmdoc.Walk(cell, func(node *pmdoc.Node) bool {
				if text := plainTextOf(node); node.Type == "paragraph" && len(text) > len(longest) {
					paragraph, longest = node, text
				}
				return true
			})
		}
		if phrase := uniquePhrase(markdown, longest); phrase != "" {
			encoded, err := paragraph.TokenJSON()
			if err != nil {
				t.Fatalf("encode the paragraph of a cell: %v", err)
			}
			token := fmt.Sprintf("sha256:%x", sha256.Sum256(encoded))
			places.change = append(places.change, editPlace{block: paragraph.ID(), unlistedToken: token, phrase: phrase})
		}
		if len(places.change) == editPlacesWanted {
			break
		}
	}
	return places
}

func partsOf(text string, count int) []string {
	words := strings.Fields(text)
	parts := make([]string, count)
	for part := range parts {
		parts[part] = strings.Join(words[part*len(words)/count:(part+1)*len(words)/count], " ")
	}
	return parts
}

func (p editPlaces) operation(operation string, number int) (op model.EditOp, place editPlace, ok bool) {
	places := p.change
	switch operation {
	case editRow:
		if p.table == "" {
			places = nil
		}
	case editListBeside:
		places = p.inAList
	}
	if number > len(places) {
		return model.EditOp{}, editPlace{}, false
	}
	place = places[number-1]
	switch operation {
	case editChange:
		op = model.EditOp{Op: "replace", Find: place.phrase, With: place.phrase + " again"}
	case editRow:
		cells := slices.Repeat([]string{"open"}, p.columns)
		cells[0] = fmt.Sprintf("Added %05d", number)
		cells[p.columns-1] = fmt.Sprintf("A row for %s says that %s", linkedIssue(number), editWords(number, editedRowBytes-80))
		op = model.EditOp{Op: "insert", After: place.phrase, Markdown: "| " + strings.Join(cells, " | ") + " |"}
	case editListBeside:
		thirds := partsOf(place.text, 3)
		op = model.EditOp{Op: "replace", Find: place.text, With: thirds[0] + "\n\nThen " + thirds[1] + "\n\n- Then " + thirds[2]}
	}
	return op, place, true
}

func (p editPlaces) between(number int) model.EditOp {
	place := p.change[len(p.change)-number]
	return model.EditOp{Op: "replace", Find: place.phrase, With: place.phrase + " meanwhile"}
}

func (s *editServer) linkIssues(t *testing.T) {
	t.Helper()
	for n := range linkedIssues {
		s.issue(t, fmt.Sprintf("Linked work %d", n+1))
	}
}
