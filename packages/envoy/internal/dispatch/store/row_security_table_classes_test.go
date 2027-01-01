package store

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// TestTheTwoListsOfClassesAgree: table_classes.txt tells people whose rows a table holds, and RowSecurityClasses gives the
// table its rule. A view that reads with its caller's rights is an asker in the text, and has the class of its rows in the
// registry. A table or view that nobody has decided is open in both, and the row security switch refuses until it is
// decided (tablesLeftOpen).
func TestTheTwoListsOfClassesAgree(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile("table_classes.txt")
	if err != nil {
		t.Fatal(err)
	}
	stated := map[string]string{}
	for line := range strings.Lines(string(text)) {
		if fields := strings.Fields(line); len(fields) == 3 && !strings.HasPrefix(line, "#") && !strings.Contains(fields[0], ".") {
			stated[fields[0]] = fields[1]
		}
	}
	if len(stated) == 0 {
		t.Fatal("table_classes.txt states no class, so nothing is compared")
	}
	names := maps.Clone(stated)
	for name := range RowSecurityClasses {
		names[name] = ""
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		table, ruled := RowSecurityClasses[name]
		class, listed := stated[name]
		want := string(table.Class)
		if table.View && (table.Class != RowSecurityOpen || class == "asker") {
			want = "asker"
		}
		switch {
		case !ruled:
			t.Errorf("table_classes.txt states %s as %s, and RowSecurityClasses has no entry for it", name, class)
		case !listed:
			t.Errorf("RowSecurityClasses has %s as %s, and table_classes.txt has no line for it", name, want)
		case class != want:
			t.Errorf("table_classes.txt states %s as %s, and RowSecurityClasses says %s", name, class, want)
		}
	}
}
