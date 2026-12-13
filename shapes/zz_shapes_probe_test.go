package pmdoc

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestZZShapesProbe parses each Markdown of $PMDOC_SHAPES with Parse and prints its outcome:
// the refusal, or the tree's block outline. It is copied into an archive of the revision to probe.
func TestZZShapesProbe(t *testing.T) {
	data, err := os.ReadFile(os.Getenv("PMDOC_SHAPES"))
	if err != nil {
		t.Skip("PMDOC_SHAPES names no file")
	}
	var shapes []struct{ Name, Markdown string }
	if err := json.Unmarshal(data, &shapes); err != nil {
		t.Fatal(err)
	}
	for _, shape := range shapes {
		tree, err := Parse(shape.Markdown)
		if err != nil {
			fmt.Printf("%s\trefused\t%v\n", shape.Name, err)
			continue
		}
		fmt.Printf("%s\tread\t%s\n", shape.Name, zzOutline(tree))
	}
}

func zzOutline(node *Node) string {
	var b strings.Builder
	b.WriteString(node.Type)
	if node.Type == "text" {
		return fmt.Sprintf("%q", node.Text)
	}
	if len(node.Children) > 0 {
		b.WriteString("(")
		for i, child := range node.Children {
			if i > 0 {
				b.WriteString(" ")
			}
			b.WriteString(zzOutline(child))
		}
		b.WriteString(")")
	}
	return b.String()
}

// TestZZAskProbe prints the question blocks QuestionBlocks finds in each Markdown of $PMDOC_ASKS.
func TestZZAskProbe(t *testing.T) {
	data, err := os.ReadFile(os.Getenv("PMDOC_ASKS"))
	if err != nil {
		t.Skip("PMDOC_ASKS names no file")
	}
	var shapes []struct{ Name, Markdown string }
	if err := json.Unmarshal(data, &shapes); err != nil {
		t.Fatal(err)
	}
	for _, shape := range shapes {
		var ids []string
		for _, block := range QuestionBlocks(shape.Markdown) {
			ids = append(ids, block.ID)
		}
		fmt.Printf("%s\t%q\n", shape.Name, ids)
	}
}
