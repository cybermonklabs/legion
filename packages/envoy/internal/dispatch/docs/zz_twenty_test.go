//go:build testhooks

package docs

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func twentyText(value any) (string, bool) {
	fields, ok := value.(map[string]any)
	if !ok {
		return "", false
	}
	for _, name := range []string{"markdown", "text", "content"} {
		if s, ok := fields[name].(string); ok {
			return s, true
		}
	}
	for _, inner := range fields {
		if s, ok := twentyText(inner); ok {
			return s, true
		}
	}
	return "", false
}

var twentyServes = regexp.MustCompile(` (serves|about|blocks|for)="dispatch://[^"]*"`)

func twentyPointers(s string) string {
	if os.Getenv("TWENTY_EXACT") != "" {
		return s
	}
	return strings.ReplaceAll(twentyServes.ReplaceAllString(s, ""), "dispatch://", "https://example.test/")
}

var twentyNotWord = regexp.MustCompile(`[^\p{L}\p{N}]+`)

func twentyWords(s string) string {
	return " " + strings.TrimSpace(twentyNotWord.ReplaceAllString(s, " ")) + " "
}

type twentyShape struct {
	name       string
	renderer   *int
	unfinished bool
}

type twentyWindow struct {
	text   string
	covers string
}

func twentyWindows(t *testing.T, database *store.Store, id string) map[string]twentyWindow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select e.id, coalesce(q.text_snapshot, e.text_snapshot), array_to_string(coalesce(q.covers, e.covers), ',')
		from embeddings e left join embedding_queue q using (kind, id) where e.kind = 'document_block' and split_part(e.id, '#', 1) = $1
		union all select q.id, q.text_snapshot, array_to_string(q.covers, ',') from embedding_queue q
		where q.kind = 'document_block' and split_part(q.id, '#', 1) = $1 and not exists (select from embeddings e where e.kind = q.kind and e.id = q.id)`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	windows := map[string]twentyWindow{}
	for rows.Next() {
		var window, text, covers string
		if err := rows.Scan(&window, &text, &covers); err != nil {
			t.Fatal(err)
		}
		_, suffix, _ := strings.Cut(window, "#")
		windows[suffix] = twentyWindow{twentyWords(text), covers}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return windows
}

func twentyDump(t *testing.T, database *store.Store, set, name, id string) {
	t.Helper()
	path := os.Getenv("TWENTY_DUMP")
	if path == "" {
		return
	}
	var lines []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(json_build_object('set', $2::text, 'doc', $3::text, 'text', w.text, 'covers', w.covers,
			'place', (select 1 + count(*) from document_blocks o where o.artifact_id = $1::uuid and (o.position, o.block_id) < (select b.position, b.block_id from document_blocks b where b.artifact_id = $1::uuid and b.block_id = split_part(w.suffix, '/', 1)))::text
				|| coalesce('/' || nullif(split_part(w.suffix, '/', 2), ''), ''))::text), '{}')
		from (select split_part(e.id, '#', 2) as suffix, e.text_snapshot as text, (select array_agg(p.place order by p.place) from unnest(e.covers) c cross join lateral
				(select 1 + count(*) as place from document_blocks o where o.artifact_id = $1::uuid and (o.position, o.block_id) < (select b.position, b.block_id from document_blocks b where b.artifact_id = $1::uuid and b.block_id = c)) p) as covers
			from embeddings e where e.kind = 'document_block' and split_part(e.id, '#', 1) = $1::text) w`, id, set, name).Scan(&lines); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, line := range lines {
		if _, err := fmt.Fprintln(file, line); err != nil {
			t.Fatal(err)
		}
	}
}

func twentyLostText(stored string, windows map[string]twentyWindow) (lost []string, runs int) {
	for _, paragraph := range strings.Split(stored, "\n\n") {
		words := strings.Fields(twentyWords(paragraph))
		const run = 5
		for at := 0; at < len(words); at += run {
			runs++
			part := " " + strings.Join(words[at:min(at+run, len(words))], " ") + " "
			held := false
			for _, window := range windows {
				held = held || strings.Contains(window.text, part)
			}
			if !held {
				lost = append(lost, strings.TrimSpace(part))
			}
		}
	}
	return lost, runs
}

func TestTheWholeRepairOverTheTwentyRealTexts(t *testing.T) {
	file, err := os.Open(os.Getenv("TWENTY_DOCS"))
	if err != nil {
		t.Skip("no documents given")
	}
	records, err := csv.NewReader(file).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, retired bool, build func(*testing.T, func(slug, live, stored string) string)) {
		database, service := activeMembershipService(t)
		shapes := map[string]twentyShape{}
		for _, r := range records[1:] {
			shape := twentyShape{name: strings.TrimSuffix(r[2], "-md") + ".md"}
			if records[0][2] == "name" {
				shape = twentyShape{name: r[2], unfinished: r[5] == ""}
				if n, err := strconv.Atoi(r[3]); err == nil {
					shape.renderer = &n
				}
			}
			shapes[r[1]] = shape
		}
		names, latest, before := map[string]string{}, map[string]string{}, map[string]map[string]twentyWindow{}
		build(t, func(slug, live, stored string) string {
			id := createOwedDocument(t, database, service, "CORE-1", "", slug, live, "")
			settle(t, database, id)
			if stored != "" {
				membershipExec(t, database, `update artifacts set name = $2 where id = $1`, id, shapes[slug].name)
			}
			for range 6 {
				reconcileBlockIndex(t, service, "")
			}
			if blockIndexAt(t, database, id) == nil {
				t.Fatalf("%s has no index", slug)
			}
			if stored != "" && !retired {
				fresh := createOwedDocument(t, database, service, "CORE-2", "", slug, stored, "")
				settle(t, database, fresh)
				membershipExec(t, database, `update artifacts set name = $2 where id = $1`, fresh, shapes[slug].name)
				for range 6 {
					reconcileBlockIndex(t, service, "")
				}
				if lost, runs := twentyLostText(stored, twentyWindows(t, database, fresh)); len(lost) != 0 {
					t.Logf("FRESH %s: the ordinary pass over the stored text leaves %d of %d word runs in no window: %.300q", slug, len(lost), runs, lost)
				}
				twentyDump(t, database, "ordinary", slug, fresh)
			}
			if stored != "" {
				twentyDump(t, database, "from the live text", slug, id)
				membershipExec(t, database, `update artifact_versions set markdown = $2, renderer_version = $3 where artifact_id = $1 and number = 1`, id, stored, shapes[slug].renderer)
				if shapes[slug].unfinished {
					membershipExec(t, database, `update document_block_versions set version = null where artifact_id = $1`, id)
				}
				membershipExec(t, database, `update document_block_versions set store_owed_at = now(), store_owed_rule = 2 where artifact_id = $1`, id)
			}
			if slug == "row-differs" {
				membershipExec(t, database, `update document_blocks set text_sha256 = repeat('0', 64) where artifact_id = $1 and block_id = (select min(block_id) from document_blocks where artifact_id = $1)`, id)
			}
			membershipExec(t, database, `update embeddings set covers = array['obsolete'] where kind = 'document_block' and split_part(id, '#', 1) = $1`, id)
			if shapes[slug].unfinished {
				membershipExec(t, database, `update embeddings set text_snapshot = text_snapshot || ' onlytheoldwindow' where kind = 'document_block' and split_part(id, '#', 1) = $1`, id)
			}
			if retired {
				retireCommitted(t, database, id)
			}
			names[id], latest[id], before[id] = slug, live, twentyWindows(t, database, id)
			if stored != "" {
				latest[id] = stored
			}
			return id
		})
		var repair WindowMembershipRepair
		complete, passes := false, 0
		for ; passes < 60 && !complete; passes++ {
			reconcileBlockIndex(t, service, "")
			if _, err := service.ReconcileWindowMembership(t.Context(), &repair); err != nil {
				t.Fatal(err)
			}
			if err := database.Pool.QueryRow(t.Context(), `select completed_at is not null from embedding_window_membership_repair where id`).Scan(&complete); err != nil {
				t.Fatal(err)
			}
		}
		for range 6 {
			reconcileBlockIndex(t, service, "")
		}
		reasons := map[string]int{}
		listed := map[string]string{}
		for id, reason := range membershipReasons(t, database) {
			if reason == "" {
				reason = "NO REASON"
			}
			reasons[reason]++
			listed[names[id]] = reason
		}
		t.Logf("WHOLE complete %t after %d passes; %d documents; left by reason %v", complete, passes, len(names), reasons)
		for id, name := range names {
			var obsolete, windows int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where covers = array['obsolete']), count(*) from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1`, id).Scan(&obsolete, &windows); err != nil {
				t.Fatal(err)
			}
			after := twentyWindows(t, database, id)
			twentyDump(t, database, fmt.Sprintf("repaired, retired %t", retired), name, id)
			gone, came := []string{}, 0
			for suffix, window := range before[id] {
				if _, stands := after[suffix]; !stands {
					gone = append(gone, suffix+" "+window.text[:min(len(window.text), 90)])
				}
			}
			for suffix := range after {
				if _, stood := before[id][suffix]; !stood {
					came++
				}
			}
			lostBefore, runs := twentyLostText(latest[id], before[id])
			lostAfter, _ := twentyLostText(latest[id], after)
			index := "none"
			if at := blockIndexAt(t, database, id); at != nil {
				index = fmt.Sprint(*at)
			}
			if shapes[name].unfinished {
				kept := 0
				for _, window := range after {
					if strings.Contains(window.text, "onlytheoldwindow") {
						kept++
					}
				}
				t.Logf("MARK %s: %d of %d windows are the ones that stood before; listed %q", name, kept, len(after), listed[name])
			}
			t.Logf("WHOLE %s: index of version %s; %q; %d of %d windows still wrong; %d windows before, %d after, %d gone, %d new; of %d word runs of the stored text no window held %d before and %d after",
				name, index, listed[name], obsolete, windows, len(before[id]), len(after), len(gone), came, runs, len(lostBefore), len(lostAfter))
			for _, window := range gone {
				t.Logf("GONE %s: %s", name, window)
			}
			for i, part := range lostAfter {
				if !slices.Contains(lostBefore, part) && i < 40 {
					t.Logf("LOST %s: %q", name, part)
				}
			}
		}
		if !complete {
			t.Error("the repair did not complete")
		}
	}
	for _, retired := range []bool{false, true} {
		t.Run(fmt.Sprintf("the twenty and a sound document, retired %t", retired), func(t *testing.T) {
			run(t, retired, func(t *testing.T, add func(slug, live, stored string) string) {
				add("sound", "First paragraph.\n\nSecond paragraph.\n", "")
				for _, r := range records[1:] {
					raw, err := os.ReadFile(filepath.Join(os.Getenv("TWENTY_TEXTS"), r[0]+".json"))
					if err != nil {
						t.Fatal(err)
					}
					var both struct{ Live, Version any }
					if err := json.Unmarshal(raw, &both); err != nil {
						t.Fatal(err)
					}
					live, _ := twentyText(both.Live)
					stored, _ := twentyText(both.Version)
					live, stored = twentyPointers(live), twentyPointers(stored)
					if live == stored {
						t.Fatalf("%s: the texts no longer differ", r[1])
					}
					add(r[1], live, stored)
				}
			})
		})
	}
	t.Run("a sound document whose block row does not match its text", func(t *testing.T) {
		run(t, false, func(t *testing.T, add func(slug, live, stored string) string) {
			add("sound", "First paragraph.\n\nSecond paragraph.\n", "")
			add("row-differs", "Third paragraph.\n\nFourth paragraph.\n", "")
		})
	})
}
