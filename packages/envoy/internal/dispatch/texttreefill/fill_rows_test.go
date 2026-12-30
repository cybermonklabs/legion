package texttreefill

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestFillRowsStoresTheTextsThatThePassWouldTake: a caller that cuts the rows into shards itself
// stores the trees of the texts of the last thirty days that its condition selects, of every kind,
// and none of a text that is older or that was written after it began.
func TestFillRowsStoresTheTextsThatThePassWouldTake(t *testing.T) {
	ctx := t.Context()
	database, fill := openFill(t)
	texts := seedOneOfEveryKind(t, database)
	for _, text := range seedNodeModelTexts(t, database) {
		texts = append(texts, text.text)
	}
	if err := PrepareRows(ctx, fill); err != nil {
		t.Fatal(err)
	}
	version := pmdoc.DisplayTreeVersionNow()
	for _, c := range []struct {
		name     string
		days     int
		selected bool
		want     int
	}{
		{"texts of 31 days", 31, true, 0},
		{"texts written a day from now", -1, true, 0},
		{"texts of 29 days that the condition leaves out", 29, false, 0},
		{"texts of 29 days", 29, true, len(texts)},
	} {
		ageEveryText(t, database, c.days)
		read := 0
		for _, kind := range Kinds() {
			n, err := FillRows(ctx, fill, kind.Name, "$2::boolean", c.selected)
			if err != nil {
				t.Errorf("%s, kind %s: %v", c.name, kind.Name, err)
			}
			read += n
		}
		if stored := versionCounts(t, database)[version]; read != c.want || (stored == 0) != (c.want == 0) {
			t.Errorf("%s: read %d texts and %d trees are stored, want %d texts", c.name, read, stored, c.want)
		}
	}
	for _, text := range texts {
		mode := pmdoc.DisplayLatest
		if slices.Contains(seededBodies, text) {
			mode = pmdoc.DisplayBody
		}
		if _, held := storedTreeOf(t, fill, mode, text); !held {
			t.Errorf("%q has no stored tree", text)
		}
	}
}
