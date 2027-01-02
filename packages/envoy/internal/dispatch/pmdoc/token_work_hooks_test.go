//go:build testhooks

package pmdoc

import (
	"fmt"
	"strings"
	"testing"
)

//nolint:paralleltest // it counts the nodes that the whole process compares (CountTreeWorkForTest).
func TestComparingTwoTokensReadsEachBlockOnce(t *testing.T) {
	quoted := strings.Repeat("> ", 30)
	left, right := parseFixture(t, quoted+"Alpha.\n"), parseFixture(t, quoted+"Bravo.\n")
	nodes := 0
	Walk(left, func(*Node) bool {
		nodes++
		return true
	})
	read := 0
	stop := CountTreeWorkForTest(func(count int) { read += count })
	same, err := SameToken(left, right)
	stop()

	if err != nil || same {
		t.Fatalf("SameToken = %t, %v, want false", same, err)
	}
	if read != nodes {
		t.Errorf("the comparison of two documents of %d nodes reads %d, want each once", nodes, read)
	}
}

//nolint:paralleltest // it counts the marks that the whole process encodes (CountMarkTextsForTest).
func TestEachReadingEncodesAnOpenMarkOnce(t *testing.T) {
	const open = expectedMaxInlineNesting - 1
	written := callerReader{name: "write", parse: func(markdown string) (*Node, error) { return ParseForWrite(markdown, nil) }}
	for _, mark := range []struct {
		name string
		tag  func(index int) string
	}{
		{name: "suggestions", tag: func(int) string { return `<span data-proof="suggestion">` }},
		{name: "comments by different people", tag: func(index int) string {
			return fmt.Sprintf(`<span data-proof="comment" data-by="user:%02d">`, open-index)
		}},
	} {
		var tags strings.Builder
		for index := range open {
			tags.WriteString(mark.tag(index))
		}
		for _, reader := range append(append(fieldReaders(), displayReaders()...), written) {
			t.Run(mark.name+"/"+reader.name, func(t *testing.T) {
				for _, pieces := range []int{10, 20} {
					encoded := 0
					stop := CountMarkTextsForTest(func(count int) { encoded += count })
					doc, err := reader.parse("a " + tags.String() + strings.Repeat("*x* ", pieces) + "b")
					stop()
					if err != nil {
						t.Fatal(err)
					}
					texts := doc.Children[0].Children
					if last := texts[len(texts)-1]; len(texts) != 2*pieces+1 || len(last.Marks) != open {
						t.Fatalf("the text reads as %d pieces, the last under %d marks, want %d pieces under %d", len(texts), len(last.Marks), 2*pieces+1, open)
					}
					if encoded != open {
						t.Errorf("%d marks over %d pieces of text are encoded %d times, want each once", open, 2*pieces, encoded)
					}
				}
			})
		}
	}
}
