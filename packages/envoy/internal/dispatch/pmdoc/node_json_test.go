package pmdoc

import (
	"errors"
	"strings"
	"testing"
)

func TestFromJSONRefusesATreeOutsideTheSchema(t *testing.T) {
	t.Parallel()
	for _, input := range []string{
		`{"type":"doc","content":[{"type":"no_such_node"}]}`,
		`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"x","marks":[{"type":"no_such_mark"}]}]}]}`,
		`{"type":"doc","content":[{"type":"text","text":"not a block"}]}`,
		`{"type":"doc","content":[null]}`,
		`null`,
	} {
		t.Run(input, func(t *testing.T) {
			if doc, err := FromJSON([]byte(input)); !errors.Is(err, ErrSchema) || doc != nil {
				t.Fatalf("FromJSON(%s) = %+v, %v, want no tree and ErrSchema", input, doc, err)
			}
		})
	}
}

func TestFromJSONRefusesMalformedJSON(t *testing.T) {
	t.Parallel()
	for _, input := range []string{`{`, `{"type":"doc"} {"type":"doc"}`, `{"type":"doc","content":{}}`} {
		if doc, err := FromJSON([]byte(input)); err == nil || doc != nil {
			t.Errorf("FromJSON(%s) = %+v, %v, want no tree and an error", input, doc, err)
		}
	}
}

// The engine's tree reaches the server as JSON, so a tree nested past MaxTreeDepth is refused
// before it is built, as a Yjs read refuses one.
func TestFromJSONRefusesATreePastTheDepthBound(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString(`{"type":"doc","content":[`)
	for range MaxTreeDepth {
		b.WriteString(`{"type":"blockquote","content":[`)
	}
	b.WriteString(`{"type":"paragraph"}`)
	for range MaxTreeDepth {
		b.WriteString(`]}`)
	}
	b.WriteString(`]}`)
	if _, err := FromJSON([]byte(b.String())); !errors.Is(err, ErrSchema) {
		t.Fatalf("FromJSON of a tree %d levels deep = %v, want ErrSchema", MaxTreeDepth+2, err)
	}
}
