//go:build testhooks

package docs

import (
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestZZAChangeBetweenTheRepairsReadAndItsLock(t *testing.T) {
	ctx := t.Context()
	database, writer := activeMembershipService(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	random := rand.New(rand.NewSource(7301))
	number := func(id string) (n int) {
		if err := database.Pool.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	rest := func() {
		t.Helper()
		cursors, idle := BlockIndexCursors{}, 0
		for ticks := 0; idle < 3; ticks++ {
			tick, err := writer.ReconcileBlockIndex(ctx, cursors, liveAheadDocuments{})
			if err != nil {
				t.Fatal(err)
			}
			cursors = tick.Cursor
			if idle++; tick.Documents+tick.ItemBlocks+tick.Windows+tick.Items+tick.Texts > 0 {
				idle = 0
			}
			if ticks > 500 {
				t.Fatal("GAP the index does not come to rest")
			}
		}
	}
	replace := func(id string, change func(parts []string) []string) {
		t.Helper()
		live, err := writer.Text(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := joinedReplaceText(writer, id, strings.Join(change(strings.Split(strings.TrimSpace(live), "\n\n")), "\n\n")+"\n", alice); err != nil {
			t.Fatal(err)
		}
	}
	add := func(p []string) []string { return append(p, "A person adds this paragraph in the gap.") }
	remove := func(p []string) []string { return slices.Delete(p, 1, 2) }
	first := func(p []string) []string { return append([]string{"A person puts this paragraph first."}, p...) }
	rewrite := func(p []string) []string { p[len(p)-1] = "A person writes the last paragraph anew."; return p }
	swap := func(p []string) []string { p[1], p[len(p)-1] = p[len(p)-1], p[1]; return p }
	type gapCase struct {
		name     string
		versions int
		change   func(id string)
	}
	saved := func(changes ...func([]string) []string) func(string) {
		return func(id string) {
			for _, change := range changes {
				replace(id, change)
				settleCurrentGeneration(t, writer, id)
			}
		}
	}
	cases := []gapCase{
		{"paragraph added", 1, saved(add)},
		{"paragraph removed", 1, saved(remove)},
		{"paragraph put first", 1, saved(first)},
		{"paragraph rewritten", 1, saved(rewrite)},
		{"paragraphs swapped", 1, saved(swap)},
		{"two versions", 2, saved(remove, add)},
		{"edit not yet a version", 0, func(id string) { replace(id, add) }},
		{"new name", 0, func(id string) { membershipExec(t, database, `update artifacts set name = 'renamed-in-the-gap.md' where id = $1`, id) }},
		{"retired", 0, func(id string) { retireCommitted(t, database, id) }},
		{"removed", 0, func(id string) {
			membershipExec(t, database, `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}', 1)`, id)
		}},
		{"nothing", 0, func(string) {}},
	}
	differs := func(got, want map[string]raceWindow) (list []string) {
		for suffix, w := range want {
			switch g, held := got[suffix]; {
			case !held:
				list = append(list, "lost "+suffix)
			case g.text != w.text || g.hash != w.hash:
				list = append(list, "old text "+suffix)
			case g.covers != w.covers:
				list = append(list, "wrong blocks "+suffix)
			}
		}
		for suffix := range got {
			if _, held := want[suffix]; !held {
				list = append(list, "left over "+suffix)
			}
		}
		slices.Sort(list)
		return list
	}
	fresh := func(id string) map[string]raceWindow {
		t.Helper()
		membershipExec(t, database, `delete from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1`, id)
		membershipExec(t, database, `delete from embedding_queue where kind = 'document_block' and split_part(id, '#', 1) = $1`, id)
		if windowed, err := writer.windowDocument(ctx, id); err != nil || !windowed {
			t.Fatalf("GAP the fresh windows of %s: %t, %v", id, windowed, err)
		}
		return raceWindows(t, database, id)
	}
	wrong, stepped, settledFirst := 0, 0, 0
	for _, ordinary := range []bool{true, false} {
		for c, test := range cases {
			for size, blocks := range []int{4, 12, 40} {
				name := fmt.Sprintf("%s, %d blocks, ordinary pass in the gap %t", test.name, blocks, ordinary)
				id := createOwedDocument(t, database, writer, "CORE-1", "", fmt.Sprintf("gap-%d-%d-%t", c, size, ordinary), m2Document(random, 100*c+size, blocks), "")
				settle(t, database, id)
				rest()
				before := number(id)
				membershipExec(t, database, `update embeddings set covers = array['obsolete'] where kind = 'document_block' and split_part(id, '#', 1) = $1`, id)
				membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, id)
				reader := blockIndexProcess(t, database, fmt.Sprintf("gap-reader-%d-%d-%t", c, size, ordinary))
				calls := 0
				var atGap map[string]raceWindow
				gapHook = func(got string) {
					if got != id {
						t.Fatalf("GAP the hook ran for %s", got)
					}
					if calls++; calls > 1 {
						return
					}
					test.change(id)
					if ordinary {
						rest()
					}
					atGap = raceWindows(t, database, id)
				}
				settled, err := reader.repairWindowOwner(ctx, "document", id)
				gapHook = nil
				var refusal lastingRefusal
				if err != nil && !errors.As(err, &refusal) {
					t.Fatalf("GAP %s: %v", name, err)
				}
				if calls != 1 || number(id) != before+test.versions {
					t.Fatalf("GAP %s: the hook ran %d times and the document went from version %d to %d: this case proves nothing", name, calls, before, number(id))
				}
				reason, owed := membershipReasons(t, database)[id]
				got := raceWindows(t, database, id)
				verdict := "settled"
				if settled == owed {
					t.Errorf("GAP %s: the repair answered %t and the document is owed %t (%q)", name, settled, owed, reason)
				}
				if !settled {
					stepped++
					verdict = fmt.Sprintf("stepped back, listed with reason %q", reason)
					if list := differs(got, atGap); len(list) > 0 {
						wrong++
						t.Errorf("GAP %s: the repair stepped back and changed windows: %.200s", name, strings.Join(list, ", "))
					}
					if reason != "" {
						t.Errorf("GAP %s: the document is refused for good: %s", name, reason)
					}
					for turn := 0; owed && reason == "" && turn < 3; turn++ {
						rest()
						if settled, err = reader.repairWindowOwner(ctx, "document", id); err != nil && !errors.As(err, &refusal) {
							t.Fatal(err)
						}
						reason, owed = membershipReasons(t, database)[id]
						verdict += fmt.Sprintf("; turn %d settled %t", turn+2, settled)
					}
					got = raceWindows(t, database, id)
				} else {
					settledFirst++
				}
				list := differs(got, fresh(id))
				if len(list) > 0 || owed {
					wrong++
					t.Errorf("GAP WRONG %s: %s; owed %t %q; %d of %d windows differ: %.160s", name, verdict, owed, reason, len(list), len(got), strings.Join(list, ", "))
				} else {
					t.Logf("GAP right %s: %s; %d windows", name, verdict, len(got))
				}
			}
		}
	}
	t.Logf("GAP %d cases wrong; the first repair stepped back in %d and settled in %d", wrong, stepped, settledFirst)
}
