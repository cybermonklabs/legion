package askreplay

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// runItems runs ask-repeat-items over the fixture's export with args, and answers what it printed.
func runItems(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var stdout, stderr strings.Builder
	err := RunItems(append([]string{"-corpus", shapesPath()}, args...), &stdout, &stderr)
	return stdout.String(), err
}

// A judge searches the items as they stood before the ask with ask-repeat-items: the items of the
// ask's own project that the replay's state timeline holds at the ask's opening, with no item
// reserved to its author, each printed with the name a verdict cites, a decision by its version,
// heading and occurrence.
func TestAskRepeatItemsListsOnlyItemsThatStoodBeforeTheAsk(t *testing.T) {
	corpus, seeded, _ := readFixture(t)
	trials := corpus.Trials()
	last := trials[len(trials)-1]

	t.Run("an item answered after the ask is not listed", func(t *testing.T) {
		before, visible, block := seeded.Asks["after_session_block"], seeded.Asks["visible_beside_reserved"], seeded.Asks["session_block"]
		if answered := eventsOf(corpus, visible, "ask.answered"); len(answered) != 1 || !answered[0].At.After(corpus.OpenedAt(before)) {
			t.Fatalf("the visible ask's answers are %+v, want one after the ask %s was opened", answered, before)
		}
		out, err := runItems(t, "-before", before, "-query", "bell rope")
		if err != nil || strings.Contains(out, corpus.AskRef(visible)) || !strings.Contains(out, ": 0 of ") {
			t.Errorf("before the ask, the ask answered after it is listed (%v):\n%s", err, out)
		}
		if out, err := runItems(t, "-before", before, "-show", corpus.AskRef(visible)); err == nil || out != "" {
			t.Errorf("before the ask, the ask answered after it is shown (%v):\n%s", err, out)
		}
		out, err = runItems(t, "-before", corpus.AskRef(before), "-query", "Bridge PAINT")
		if err != nil || !strings.Contains(out, corpus.AskRef(block)) || !strings.Contains(out, ": 1 of ") {
			t.Errorf("the block ask answered before the ask is not listed, by its words case-folded (%v):\n%s", err, out)
		}
		out, err = runItems(t, "-before", last, "-query", "bell rope")
		if err != nil || !strings.Contains(out, corpus.AskRef(visible)) || !strings.Contains(out, "Twelve feet of rope.") {
			t.Errorf("after its answer, the ask is not listed with its answer (%v):\n%s", err, out)
		}
	})

	t.Run("the block ask inside its retraction is not listed", func(t *testing.T) {
		// No ask of the fixture is opened inside the retraction, so the listing is read at times
		// inside it and on each side, as -before reads it at an ask's opening.
		id := seeded.Asks["block_retracted_and_restored"]
		ref := corpus.AskRef(id)
		retracted, restored := eventsOf(corpus, id, "ask.resolved")[0].At, eventsOf(corpus, id, "ask.answered")[1].At
		listed := func(at time.Time) *standing {
			items, err := corpus.standingAt(seeded.Project, at, "")
			if err != nil {
				t.Fatal(err)
			}
			for index := range items {
				if items[index].name.Ref == ref {
					return &items[index]
				}
			}
			return nil
		}
		for _, at := range []time.Time{retracted, restored.Add(-microsecond)} {
			if item := listed(at); item != nil {
				t.Errorf("at %s, inside its retraction, the block ask is listed: %v", at, item.lines)
			}
		}
		for _, at := range []time.Time{retracted.Add(-microsecond), restored} {
			if item := listed(at); item == nil || !slices.Contains(item.lines, "  North, the wait matters more.") {
				t.Errorf("at %s the block ask is not listed with its answer", at)
			}
		}
	})

	t.Run("the reserved ask and B's words are never printed", func(t *testing.T) {
		items, err := corpus.standingAt(seeded.Project, corpus.OpenedAt(last), last)
		if err != nil {
			t.Fatal(err)
		}
		var printed []string
		for _, item := range items {
			args := []string{"-before", last, "-show", item.name.Ref}
			if item.name.Kind == ItemDecision {
				args = append(args, "-heading", item.name.Heading, "-occurrence", strconv.Itoa(item.name.Occurrence))
			}
			out, err := runItems(t, args...)
			if err != nil {
				t.Fatalf("show %s: %v", item.name.describe(), err)
			}
			printed = append(printed, out)
		}
		// A search's first line repeats its own words; what it lists follows it.
		for _, query := range []string{"okapi vault code zebrafinch pangolin tapir walrus beta tusks", "lighthouse", "chapel rope"} {
			out, err := runItems(t, "-before", last, "-query", query, "-any")
			head, listed, _ := strings.Cut(out, "\n")
			if err != nil {
				t.Fatalf("query %q: %v", query, err)
			}
			if strings.HasPrefix(query, "okapi") && (!strings.HasSuffix(head, ": 0 of "+strconv.Itoa(len(items))) || listed != "") {
				t.Errorf("the reserved items' words matched an item:\n%s", out)
			}
			printed = append(printed, listed)
		}
		all := strings.Join(printed, "\n")
		for name, words := range seeded.ReservedWords {
			for _, line := range strings.Split(words, "\n") {
				if line = strings.TrimSpace(line); line != "" && strings.Contains(all, line) {
					t.Errorf("ask-repeat-items printed %q of the reserved %s", line, name)
				}
			}
		}
		for _, word := range []string{"zebrafinch", "okapi", "pangolin", "tapir", "walrus", "Beta"} {
			if strings.Contains(all, word) {
				t.Errorf("ask-repeat-items printed %q, a word of an item reserved to its author", word)
			}
		}
		for _, visible := range []string{"Twelve feet of rope.", "Alpha paragraph about lighthouse lenses.", "## Gamma heading lighthouse keepers"} {
			if !strings.Contains(all, visible) {
				t.Errorf("ask-repeat-items printed no %q, of a visible item beside a reserved one", visible)
			}
		}
	})

	t.Run("a document read for term statistics is not a candidate", func(t *testing.T) {
		document := corpus.Documents[seeded.Documents["handbook"]]
		ref := "dispatch://" + seeded.Project + "/artifact/" + document.Slug + "@v2"
		if out, err := runItems(t, "-before", last, "-show", ref); err == nil || out != "" {
			t.Errorf("the handbook is shown as a candidate (%v):\n%s", err, out)
		}
		out, err := runItems(t, "-before", last, "-query", "lamp rules")
		if err != nil || !strings.Contains(out, ": 0 of ") {
			t.Errorf("the handbook's Markdown matched an item (%v):\n%s", err, out)
		}
	})

	t.Run("the two sections of one heading print apart by occurrence", func(t *testing.T) {
		before := seeded.Asks["ferry_morning"]
		ref := "dispatch://" + seeded.Issues["ferry_timetable"] + "/artifact/decisions-md@v1"
		for occurrence, want := range []struct{ own, other string }{{"morning ferry", "evening"}, {"evening ferry", "morning"}} {
			out, err := runItems(t, "-before", before, "-show", ref, "-heading", "Ferry schedule", "-occurrence", strconv.Itoa(occurrence))
			head := "decision " + ref + `, heading "Ferry schedule", occurrence ` + strconv.Itoa(occurrence)
			if err != nil || !strings.Contains(out, head) || !strings.Contains(out, want.own) || strings.Contains(out, want.other) {
				t.Errorf("occurrence %d prints (%v):\n%s\nwant %q with %q alone", occurrence, err, out, head, want.own)
			}
		}
		if out, err := runItems(t, "-before", before, "-show", ref, "-heading", "Ferry schedule", "-occurrence", "2"); err == nil {
			t.Errorf("a third section of the heading is shown:\n%s", out)
		}
		out, err := runItems(t, "-before", before, "-query", "ferry pier")
		if err != nil || strings.Count(out, "decision "+ref) != 2 || !strings.Contains(out, ": 2 of ") {
			t.Errorf("the search lists the two sections as %v:\n%s", err, out)
		}
	})
}
