//go:build testhooks

package docs

import (
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestZZTheRepairLosesNoTextOfADocument(t *testing.T) {
	database, service := activeMembershipService(t)
	paragraph := func(name string) string {
		words := make([]string, 0, 24)
		for n := range 24 {
			words = append(words, fmt.Sprintf("%s%d", name, n))
		}
		return strings.Join(words, " ") + "."
	}
	join := func(names ...string) string {
		parts := make([]string, 0, len(names))
		for _, name := range names {
			parts = append(parts, paragraph(name))
		}
		return strings.Join(parts, "\n\n") + "\n"
	}
	first := join("amber", "birch", "cedar", "dune")
	edits := []struct{ name, text string }{
		{"same text", first},
		{"a paragraph added at the end", join("amber", "birch", "cedar", "dune", "ember")},
		{"a paragraph added in the middle", join("amber", "birch", "ember", "cedar", "dune")},
		{"a paragraph changed whole", join("amber", "ember", "cedar", "dune")},
		{"a paragraph removed", join("amber", "cedar", "dune")},
		{"two paragraphs swapped", join("amber", "cedar", "birch", "dune")},
		{"a paragraph written twice", join("amber", "birch", "birch", "cedar", "dune")},
		{"a paragraph cut in two", strings.Replace(first, "birch12", "\n\nbirch12", 1)},
		{"every paragraph changed", join("ember", "frost", "grove")},
	}
	type shape struct {
		retired           bool
		live, index, edit string
		text              string
		before, rest      map[string]twentyWindow
	}
	shapes := map[string]*shape{}
	lives, indexes := []string{"readable", "no state", "unloadable"}, []string{"current", "older", "unfinished", "without a row"}
	for _, retired := range []bool{true, false} {
		for _, live := range lives {
			for _, index := range indexes {
				for _, edit := range edits {
					slug := fmt.Sprintf("lost-%d", len(shapes))
					id := createOwedDocument(t, database, service, "CORE-1", "", slug, first, "")
					settle(t, database, id)
					shapes[id] = &shape{retired: retired, live: live, index: index, edit: edit.name, text: edit.text}
				}
			}
		}
	}
	for range len(shapes)/2 + 12 {
		reconcileBlockIndex(t, service, "")
	}
	for id, s := range shapes {
		if at := blockIndexAt(t, database, id); at == nil {
			t.Fatalf("the document %+v has no index", s)
		}
		s.before = twentyWindows(t, database, id)
		if lost, _ := twentyLostText(first, s.before); len(lost) != 0 || len(s.before) == 0 {
			t.Fatalf("before any change the windows of %s lack %q", id, lost)
		}
		if s.index == "older" {
			membershipExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, $2, '[]')`, id, s.text)
		} else {
			membershipExec(t, database, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`, id, s.text)
		}
		membershipUnreadableSource(t, database, service, id, s.live)
		if s.retired {
			retireCommitted(t, database, id)
		}
		switch s.index {
		case "current":
			membershipExec(t, database, `update document_block_versions set version = 1 where artifact_id = $1`, id)
		case "older":
			membershipExec(t, database, `update document_block_versions set version = 1 where artifact_id = $1`, id)
		case "unfinished":
			membershipExec(t, database, `update document_block_versions set version = null where artifact_id = $1`, id)
		case "without a row":
			membershipExec(t, database, `delete from document_block_versions where artifact_id = $1`, id)
		}
	}
	cursors := BlockIndexCursors{}
	ordinary := func() BlockIndexTick {
		t.Helper()
		tick, err := service.ReconcileBlockIndex(t.Context(), cursors, liveAheadDocuments{})
		if err != nil {
			t.Fatal(err)
		}
		cursors = tick.Cursor
		return tick
	}
	resting := 0
	for passes := 0; resting < 6 && passes < 400; passes++ {
		tick := ordinary()
		if tick.Documents+tick.ItemBlocks+tick.Windows+tick.Items+tick.Texts == 0 {
			resting++
		} else {
			resting = 0
		}
	}
	for id, s := range shapes {
		s.rest = twentyWindows(t, database, id)
	}
	membershipExec(t, database, `update embeddings set covers = array['obsolete'] where kind = 'document_block'`)
	membershipExec(t, database, `update embedding_queue set covers = array['obsolete'] where kind = 'document_block'`)

	var repair WindowMembershipRepair
	complete, passes, begun := false, 0, time.Now()
	for ; !complete && time.Since(begun) < 4*time.Minute && os.Getenv("LOST_ORDINARY_ONLY") == ""; passes++ {
		ordinary()
		if _, err := service.ReconcileWindowMembership(t.Context(), &repair); err != nil {
			t.Fatal(err)
		}
		if err := database.Pool.QueryRow(t.Context(), `select completed_at is not null from embedding_window_membership_repair where id`).Scan(&complete); err != nil {
			t.Fatal(err)
		}
	}
	reasons := membershipReasons(t, database)
	groups, total := map[string][]string{}, map[string]int{}
	judged, wrong := map[string]int{}, 0
	for id, s := range shapes {
		reason, listed := reasons[id]
		after := twentyWindows(t, database, id)
		lostBefore, _ := twentyLostText(s.text, s.before)
		lostRest, _ := twentyLostText(s.text, s.rest)
		lostAfter, _ := twentyLostText(s.text, after)
		hadAndLost := func(from, to []string) (n int) {
			for _, part := range to {
				if !slices.Contains(from, part) {
					n++
				}
			}
			return n
		}
		obsolete := 0
		for _, window := range after {
			if window.covers == "obsolete" {
				obsolete++
			}
		}
		tree := &realDoc{ID: id}
		tree.read(t, database)
		state := "every live block has its own ID"
		if tree.Unreadable {
			state = "live state not readable"
		} else if !tree.healthy() {
			state = "a live block lacks an ID or shares one"
		}
		outcome := "settled"
		if listed {
			if outcome = reason; reason == "" {
				outcome = "WAITS"
			}
			if tree.healthy() && (reason == refusedUnnamed.Error() || reason == "") {
				wrong++
			}
		}
		judged[state+" | "+outcome]++
		end := "repaired"
		if listed {
			end = "listed: " + reason
			if reason == "" {
				end = "OPEN"
			}
		}
		verdict := "sound"
		switch {
		case hadAndLost(lostRest, lostAfter) > 0:
			verdict = "A text that had a window lost it during the repair"
		case !listed && len(lostAfter) > 0 && hadAndLost(lostBefore, lostRest) > 0:
			verdict = "the ordinary pass alone had removed a window, and the repair counts it as repaired"
		case !listed && len(lostAfter) > 0:
			verdict = "stored text never had a window, and it counts as repaired"
		case !listed && obsolete > 0:
			verdict = "counts as repaired with old block IDs"
		case listed && hadAndLost(lostBefore, lostRest) > 0:
			verdict = "the ordinary pass alone had removed a window"
		}
		if end == "OPEN" {
			verdict = "open without a reason"
		}
		total[verdict]++
		if end == "OPEN" {
			var row string
			if err := database.Pool.QueryRow(t.Context(), `select coalesce((select to_jsonb(v)::text from document_block_versions v where v.artifact_id = $1), 'no row') || ' ' || coalesce((select to_jsonb(o)::text from embedding_window_membership_owed o where o.kind = 'document' and o.id = $1::text), 'not owed')`, id).Scan(&row); err != nil {
				t.Fatal(err)
			}
			t.Logf("LOSTOPEN %s: retired %t, live %s, index %s, %s: %s", id, s.retired, s.live, s.index, s.edit, row)
		}
		key := fmt.Sprintf("%s | retired %t, live %s, index %s | %s", verdict, s.retired, s.live, s.index, end)
		groups[key] = append(groups[key], fmt.Sprintf("%s (%d>%d>%d)", s.edit, len(s.before), len(s.rest), len(after)))
	}
	for key, n := range judged {
		t.Logf("LOSTJUDGED %4d %s", n, key)
	}
	if wrong != 0 {
		t.Errorf("LOSTJUDGED %d documents whose live blocks all have their own ID were refused for a missing ID, or wait", wrong)
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		sort.Strings(groups[key])
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		t.Logf("LOSTTEXT %s: %d: %s", key, len(groups[key]), strings.Join(groups[key], ", "))
	}
	t.Logf("LOSTTEXT complete %t after %d passes in %s; %d documents: %v", complete, passes, time.Since(begun).Round(time.Second), len(shapes), total)
	if right := total["sound"] + total["the ordinary pass alone had removed a window"]; right != len(shapes) || !complete {
		t.Errorf("LOSTTEXT %d of %d documents are neither sound nor listed after a loss of the ordinary pass alone", len(shapes)-right, len(shapes))
	}
}
