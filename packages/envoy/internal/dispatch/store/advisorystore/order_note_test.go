package advisorystore

//ci:reads .dispatch/architecture/dispatch-store.md TestTheStoreNoteStatesThePublishedOrder reads the published lock order between its markers.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	orderStart = "<!-- advisory lock order -->"
	orderEnd   = "<!-- end of advisory lock order -->"
)

// The store's architecture note states the order the registry publishes, one class a line
// between its markers, each line "- `<class>`" (dispatch://INFRA-7303/spec#b-r-order).
func TestTheStoreNoteStatesThePublishedOrder(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "..", "..", ".dispatch", "architecture", "dispatch-store.md")
	note, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stated, err := statedOrder(string(note))
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	for i := range max(len(stated), len(Order)) {
		switch {
		case i >= len(stated):
			t.Fatalf("%s states %d classes of the order, and stops before %s, the %d. of Order", path, len(stated), Order[i], i+1)
		case i >= len(Order):
			t.Fatalf("%s states %s as the %d. class, past the %d classes of Order", path, stated[i], i+1, len(Order))
		case stated[i] != Order[i]:
			t.Fatalf("%s states %s as the %d. class of the order, where Order has %s", path, stated[i], i+1, Order[i])
		}
	}
}

// statedOrder reads the classes between the order markers of note.
func statedOrder(note string) ([]string, error) {
	_, rest, found := strings.Cut(note, orderStart)
	if !found {
		return nil, errNote("no " + orderStart + " marker")
	}
	list, _, found := strings.Cut(rest, orderEnd)
	if !found {
		return nil, errNote("no " + orderEnd + " marker after the order")
	}
	var classes []string
	for line := range strings.Lines(list) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		class, opened := strings.CutPrefix(line, "- `")
		class, closed := strings.CutSuffix(class, "`")
		if !opened || !closed || class == "" {
			return nil, errNote("a line of the order is not \"- `<class>`\": " + line)
		}
		classes = append(classes, class)
	}
	return classes, nil
}

type errNote string

func (e errNote) Error() string { return string(e) }
