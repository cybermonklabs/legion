//go:build testhooks

package docs

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type realDoc struct {
	ID         string         `json:"id"`
	Of24       bool           `json:"of24,omitempty"`
	Retired    bool           `json:"retired,omitempty"`
	Settling   bool           `json:"settling,omitempty"`
	Unreadable bool           `json:"unreadable,omitempty"`
	Types      map[string]int `json:"types"`
	Empty      map[string]int `json:"empty,omitempty"`
	Missing    int            `json:"missing"`
	Shared     int            `json:"shared"`
	Counted    int            `json:"counted"`
	Windows    int            `json:"windows"`
	First      string         `json:"first"`
	Outcome    string         `json:"outcome"`
	Obsolete   int            `json:"obsolete"`
	NotLive    int            `json:"coversNotLive"`
	Runs       int            `json:"runs"`
	LostBefore int            `json:"lostBefore"`
	LostAfter  int            `json:"lostAfter"`
	NewlyLost  int            `json:"newlyLost"`
	Same       bool           `json:"liveEqualsStored"`
	ids        map[string]int
}

func (d *realDoc) healthy() bool { return !d.Unreadable && d.Missing == 0 && d.Shared == 0 }

var realNotWord = regexp.MustCompile(`[^\p{L}\p{N}]+`)

func realWords(s string) string { return realNotWord.ReplaceAllString(s, " ") }

func realHasContent(node *pmdoc.Node) bool {
	if node.Type == "text" {
		return strings.TrimSpace(node.Text) != ""
	}
	switch node.Type {
	case "image", "html", "footnote_reference":
		return true
	}
	for _, child := range node.Children {
		if realHasContent(child) {
			return true
		}
	}
	return false
}

func (d *realDoc) read(t *testing.T, database *store.Store) {
	d.Types, d.Empty, d.ids = map[string]int{}, map[string]int{}, map[string]int{}
	tree, err := StoredTreeForTest(t.Context(), database, d.ID)
	if err != nil || tree == nil {
		d.Unreadable = true
		return
	}
	d.Counted = pmdoc.BlockIDRepairCount(tree)
	var visit func(node *pmdoc.Node)
	visit = func(node *pmdoc.Node) {
		switch node.Type {
		case "text", "hardbreak", "image", "html", "footnote_reference":
			return
		case "doc":
		default:
			d.Types[node.Type]++
			if !realHasContent(node) {
				d.Empty[node.Type]++
			}
			if id := node.ID(); id == "" {
				d.Missing++
			} else {
				d.ids[id]++
			}
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(tree)
	for _, n := range d.ids {
		if n > 1 {
			d.Shared += n
		}
	}
}

func realWindows(t *testing.T, database *store.Store, id string) (parts map[string]bool, covers []string, windows, obsolete int) {
	rows, err := database.Pool.Query(t.Context(), `select coalesce(q.text_snapshot, e.text_snapshot), coalesce(q.covers, e.covers)
		from embeddings e left join embedding_queue q using (kind, id) where e.kind = 'document_block' and split_part(e.id, '#', 1) = $1
		union all select q.text_snapshot, q.covers from embedding_queue q
		where q.kind = 'document_block' and split_part(q.id, '#', 1) = $1 and not exists (select from embeddings e where e.kind = q.kind and e.id = q.id)`, id)
	if err != nil {
		t.Error(err)
		return nil, nil, 0, 0
	}
	parts = map[string]bool{}
	var text string
	var over []string
	if _, err := pgx.ForEachRow(rows, []any{&text, &over}, func() error {
		windows++
		if len(over) == 1 && over[0] == "obsolete" {
			obsolete++
		}
		covers = append(covers, over...)
		words := strings.Fields(realWords(text))
		for at := range words {
			for n := 1; n <= 5 && at+n <= len(words); n++ {
				parts[strings.Join(words[at:at+n], " ")] = true
			}
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
	return parts, covers, windows, obsolete
}

func realLost(stored string, parts map[string]bool) (lost map[string]bool, runs int) {
	lost = map[string]bool{}
	for _, paragraph := range strings.Split(stored, "\n\n") {
		words := strings.Fields(realWords(paragraph))
		for at := 0; at < len(words); at += 5 {
			runs++
			if part := strings.Join(words[at:min(at+5, len(words))], " "); !parts[part] {
				lost[part] = true
			}
		}
	}
	return lost, runs
}

func TestTheRepairOverRealDocuments(t *testing.T) {
	dir := os.Getenv("REAL_ROWS")
	if dir == "" {
		t.Fatal("REAL_ROWS names no directory")
	}
	ctx := t.Context()
	columns := map[string]string{}
	raw, err := os.ReadFile(os.Getenv("REAL_COLS"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if table, list, ok := strings.Cut(line, "|"); ok {
			columns[table] = list
		}
	}
	of24 := map[string]bool{}
	if raw, err := os.ReadFile(os.Getenv("REAL_24")); err == nil {
		for _, id := range strings.Fields(string(raw)) {
			of24[id] = true
		}
	}
	database, service := activeMembershipService(t)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%.120s: %v", sql, err)
		}
	}
	exec(`set statement_timeout = 0`)
	exec(`set session_replication_role = replica`)
	started := time.Now()
	for _, table := range []string{"projects", "issues", "artifacts", "artifact_versions", "artifact_version_forms", "artifact_retirements", "doc_updates",
		"doc_settlements_pending", "document_blocks", "document_block_versions", "embedding_window_states", "embeddings"} {
		files, _ := filepath.Glob(filepath.Join(dir, table+".*.bin"))
		if len(files) == 0 {
			t.Fatalf("no rows of %s", table)
		}
		list := columns[table]
		exec(fmt.Sprintf(`create temp table loaded as select %s from %s limit 0`, list, table))
		for _, path := range files {
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			_, err = conn.Conn().PgConn().CopyFrom(ctx, bufio.NewReaderSize(file, 1<<20), fmt.Sprintf(`copy loaded (%s) from stdin with (format binary)`, list))
			file.Close()
			if err != nil {
				t.Fatalf("%s: %v", filepath.Base(path), err)
			}
		}
		exec(fmt.Sprintf(`insert into %s (%s) select %s from loaded on conflict do nothing`, table, list, list))
		exec(`drop table loaded`)
	}
	exec(`update embeddings set covers = array['obsolete'] where kind = 'document_block'`)
	exec(`alter table block_refs drop constraint block_refs_node`)
	exec(`set session_replication_role = origin`)
	exec(`analyze`)
	conn.Release()
	t.Logf("REAL loaded in %s", time.Since(started).Round(time.Second))

	var docs []*realDoc
	rows, err := database.Pool.Query(ctx, `select a.id::text, exists (select from artifact_retirements r where r.artifact_id = a.id),
		exists (select from doc_settlements_pending p where p.artifact_id = a.id) from artifacts a order by a.id`)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	var retired, settling bool
	if _, err := pgx.ForEachRow(rows, []any{&id, &retired, &settling}, func() error {
		docs = append(docs, &realDoc{ID: id, Of24: of24[id], Retired: retired, Settling: settling})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	lostBefore := make([]map[string]bool, len(docs))
	each := func(work func(at int, d *realDoc)) {
		next := make(chan int)
		var group sync.WaitGroup
		for range 4 {
			group.Go(func() {
				for at := range next {
					work(at, docs[at])
				}
			})
		}
		for at := range docs {
			next <- at
		}
		close(next)
		group.Wait()
	}
	stored := func(d *realDoc) (text string) {
		if err := database.Pool.QueryRow(ctx, `select coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number desc limit 1`, d.ID).Scan(&text); err != nil {
			t.Errorf("%s: %v", d.ID, err)
		}
		return text
	}
	each(func(at int, d *realDoc) {
		d.read(t, database)
		parts, _, windows, _ := realWindows(t, database, d.ID)
		d.Windows = windows
		latest := stored(d)
		live, _, err := service.TextWithBlocks(ctx, d.ID)
		d.Same = err == nil && live == latest
		lostBefore[at], d.Runs = realLost(latest, parts)
		d.LostBefore = len(lostBefore[at])
	})
	t.Logf("REAL %d documents read after %s", len(docs), time.Since(started).Round(time.Second))

	var repair WindowMembershipRepair
	outcomes := func() map[string]string {
		reasons := membershipReasons(t, database)
		for id, reason := range reasons {
			if reason == "" {
				reasons[id] = "WAITS"
			}
		}
		return reasons
	}
	complete := func() (done bool) {
		if err := database.Pool.QueryRow(ctx, `select completed_at is not null from embedding_window_membership_repair where id`).Scan(&done); err != nil {
			t.Fatal(err)
		}
		return done
	}
	idle, steps := 0, 0
	for idle < 6 && !complete() {
		more, err := service.ReconcileWindowMembership(ctx, &repair)
		if err != nil {
			t.Fatal(err)
		}
		steps++
		if idle++; more || !repair.seeded {
			idle = 0
		}
		if !repair.seeded {
			time.Sleep(20 * time.Millisecond)
		}
	}
	first := outcomes()
	t.Logf("REAL the repair alone: %d steps, complete %t, %d left, after %s", steps, complete(), len(first), time.Since(started).Round(time.Second))
	ticks := 0
	for before := -1; ticks < 120 && !complete(); ticks++ {
		reconcileBlockIndex(t, service, "")
		if _, err := service.ReconcileWindowMembership(ctx, &repair); err != nil {
			t.Fatal(err)
		}
		if ticks%30 == 29 {
			left := len(outcomes())
			if left == before {
				break
			}
			before = left
		}
	}
	last := outcomes()
	t.Logf("REAL with the ordinary passes: %d ticks, complete %t, %d left, after %s", ticks, complete(), len(last), time.Since(started).Round(time.Second))
	each(func(at int, d *realDoc) {
		d.First, d.Outcome = "settled", "settled"
		if reason, left := first[d.ID]; left {
			d.First = reason
		}
		if reason, left := last[d.ID]; left {
			d.Outcome = reason
		}
		parts, covers, _, obsolete := realWindows(t, database, d.ID)
		d.Obsolete = obsolete
		for _, cover := range covers {
			if d.ids[cover] == 0 && cover != "obsolete" {
				d.NotLive++
			}
		}
		lost, _ := realLost(stored(d), parts)
		d.LostAfter = len(lost)
		for part := range lost {
			if !lostBefore[at][part] {
				d.NewlyLost++
			}
		}
	})
	out, err := os.OpenFile(os.Getenv("REAL_OUT"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	encoder := json.NewEncoder(out)
	counts, wrong := map[string]int{}, 0
	for _, d := range docs {
		if err := encoder.Encode(d); err != nil {
			t.Fatal(err)
		}
		state := "every live block has its own ID"
		switch {
		case d.Unreadable:
			state = "live state not readable"
		case !d.healthy():
			state = "a live block lacks an ID or shares one"
		}
		counts[fmt.Sprintf("24=%t | %s | %s", d.Of24, state, d.Outcome)]++
		if d.Outcome != "settled" || d.First != "settled" {
			t.Logf("REAL left %s: %s, live text equals the stored text %t, empty blocks %v, 24 %t: first %q, at the end %q", d.ID, state, d.Same, d.Empty, d.Of24, d.First, d.Outcome)
			if d.healthy() && d.Same && d.Outcome != "settled" {
				wrong++
			}
		}
	}
	named := strings.Fields(os.Getenv("REAL_NAMED"))
	for _, id := range named {
		found := false
		for _, d := range docs {
			if d.ID == id {
				found = true
				t.Logf("REAL named %s: live text equals the stored text %t, empty blocks %v, at the end %q", id, d.Same, d.Empty, d.Outcome)
				if d.Outcome != "settled" {
					t.Errorf("%s is not settled", id)
				}
			}
		}
		if !found {
			t.Errorf("%s is not in the set", id)
		}
	}
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		t.Logf("REAL %6d  %s", counts[key], key)
	}
	if wrong != 0 {
		t.Errorf("%d documents whose live blocks all have their own ID, and whose live text is the latest version, were refused or wait", wrong)
	}
}
