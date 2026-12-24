package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// searchBM25Compaction reads each bm25 index of search_items by name with the compaction option its
// reloptions hold, "" where they hold none (pg_textsearch's default, inline).
func searchBM25Compaction(t *testing.T, ctx context.Context, s *Store) map[string]string {
	t.Helper()
	rows, err := s.Pool.Query(ctx, `
		select c.relname,
		       coalesce((select split_part(o, '=', 2) from unnest(c.reloptions) o where o like 'compaction=%'), '')
		  from pg_index i
		  join pg_class c on c.oid = i.indexrelid
		  join pg_am a on a.oid = c.relam
		 where i.indrelid = 'search_items'::regclass and a.amname = 'bm25'`)
	if err != nil {
		t.Fatalf("read the bm25 indexes' options: %v", err)
	}
	options := map[string]string{}
	for rows.Next() {
		var index, compaction string
		if err := rows.Scan(&index, &compaction); err != nil {
			t.Fatalf("read the bm25 indexes' options: %v", err)
		}
		options[index] = compaction
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the bm25 indexes' options: %v", err)
	}
	return options
}

// searchBM25IndexNames is the name of each bm25 index searchIndexes builds, in its order: the nine.
func searchBM25IndexNames() []string {
	var names []string
	for _, index := range searchIndexes {
		if strings.Contains(index.Statement, searchBM25ConfigMarker) {
			names = append(names, index.Name)
		}
	}
	return names
}

// levelsOf is index's level counts as store.SearchIndexLevels reads them, and whether it owes a pass.
func levelsOf(t *testing.T, ctx context.Context, s *Store, index string) SearchIndexLevels {
	t.Helper()
	levels, err := s.SearchIndexLevels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(levels, func(l SearchIndexLevels) bool { return l.Index == index })
	if at < 0 {
		t.Fatalf("SearchIndexLevels read no %s among %+v", index, levels)
	}
	return levels[at]
}

// insertSearchItemQuery writes one comment row of search_items, $1 its id and $2 its text.
const insertSearchItemQuery = `
	insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
	values ('comment', $1, now(), 'comment', $1, $2, to_tsvector('english', $2))`

// writeSearchItem writes one comment row of search_items on conn in a transaction of its own that
// takes the search items lock first, as every writer of the table does (lockSearchItemsQuery).
func writeSearchItem(ctx context.Context, conn *pgx.Conn, n int) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, insertSearchItemQuery, fmt.Sprintf("compaction-probe-%d", n),
			fmt.Sprintf("compaction probe %d alpha beta gamma", n))
		return err
	})
}

// spillSearchItems writes n comment rows of search_items, numbered from from, each as a writer
// does (writeSearchItem), and after each spills the memtables of search_items_bm25 and
// search_items_bm25_comment (bm25_spill_index), so each index gains a level-0 segment a row where
// nothing compacts it. It fails t unless search_items_bm25 then owes a pass: nine segments at level
// 0 are past pg_textsearch.segments_per_level, 8.
func spillSearchItems(t *testing.T, ctx context.Context, s *Store, from, n int) {
	t.Helper()
	conn := connectForTest(t, ctx, s)
	for i := from; i < from+n; i++ {
		if err := writeSearchItem(ctx, conn, i); err != nil {
			t.Fatalf("write search item %d: %v", i, err)
		}
		if _, err := conn.Exec(ctx, `select bm25_spill_index('search_items_bm25'), bm25_spill_index('search_items_bm25_comment')`); err != nil {
			t.Fatalf("spill after search item %d: %v", i, err)
		}
	}
	if levels := levelsOf(t, ctx, s, "search_items_bm25"); !levels.Owing || levels.L0() < int32(n) {
		t.Fatalf("after %d spills search_items_bm25 reads %+v; want %d or more segments at level 0 and a pass owed", n, levels, n)
	}
}

// The store's fixed advisory keys are distinct, so no two of the steps that take them wait on each
// other or pass for each other: the migration runner's, the ClickHouse runner's, the search index
// build's, the index retirement's and the search index compactor's. The compactor's is "SRCHCMPT".
func TestTheStoresFixedAdvisoryKeysAreDistinct(t *testing.T) {
	t.Parallel()
	keys := []struct {
		name string
		key  int64
	}{
		{"migrationLockKey", migrationLockKey},
		{"clickHouseMigrationLockKey", clickHouseMigrationLockKey},
		{"SearchIndexLockKey", SearchIndexLockKey},
		{"IndexRetirementLockKey", IndexRetirementLockKey},
		{"SearchIndexCompactionKey", SearchIndexCompactionKey},
	}
	seen := map[int64]string{}
	for _, k := range keys {
		if other, taken := seen[k.key]; taken {
			t.Errorf("%s and %s are both %#x", k.name, other, k.key)
		}
		seen[k.key] = k.name
	}
	var spelled []byte
	for shift := 56; shift >= 0; shift -= 8 {
		spelled = append(spelled, byte(SearchIndexCompactionKey>>shift))
	}
	if string(spelled) != "SRCHCMPT" {
		t.Errorf("SearchIndexCompactionKey spells %q; want SRCHCMPT", spelled)
	}
}

// What the change is for: a write that spills a bm25 index's memtable leaves its new segment at
// level 0 and runs no compaction pass inside its own transaction, which holds the search items
// lock. The writer's session spills at each commit (pg_textsearch.bulk_load_threshold 1) and would
// compact at two segments a level (segments_per_level 2), so with pg_textsearch's default, inline,
// its second write would already merge level 0 into level 1 before it commits. Each write must
// raise level 0 of search_items_bm25 and of search_items_bm25_comment by one, and move no other
// level: the rise shows the write spilled, so the check cannot pass on writes that spilled nothing.
func TestAWriteThatSpillsCompactsNothingInsideTheWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	requireSuperuser(t, s)
	writer := connectForTest(t, ctx, s)
	if _, err := writer.Exec(ctx, `select set_config('pg_textsearch.bulk_load_threshold', '1', false), set_config('pg_textsearch.segments_per_level', '2', false)`); err != nil {
		t.Fatalf("make the writer's session spill at each commit: %v", err)
	}
	for n := range 6 {
		before := map[string]SearchIndexLevels{}
		for _, index := range []string{"search_items_bm25", "search_items_bm25_comment"} {
			before[index] = levelsOf(t, ctx, s, index)
		}
		if err := writeSearchItem(ctx, writer, n); err != nil {
			t.Fatalf("write %d: %v", n, err)
		}
		for index, was := range before {
			now := levelsOf(t, ctx, s, index)
			if now.L0() != was.L0()+1 || !slices.Equal(now.Levels[1:], was.Levels[1:]) {
				t.Fatalf("write %d moved %s from %v to %v; want one more segment at level 0 and no other level moved: the writer spilled and compacted nothing", n, index, was.Levels, now.Levels)
			}
		}
	}
	t.Logf("after six spilling writes search_items_bm25 reads %v", levelsOf(t, ctx, s, "search_items_bm25").Levels)
}

// Every bm25 index of search_items is built with compaction = 'manual', and so is one built again
// from searchIndexes: a rebuild keeps the option, where a rebuild from a statement without it would
// put the index back on the default, inline.
func TestEveryBM25IndexOfSearchItemsIsBuiltWithManualCompaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	names := searchBM25IndexNames()
	if len(names) != 9 {
		t.Fatalf("searchIndexes holds %d bm25 indexes, %v; want the nine", len(names), names)
	}
	requireManual := func(when string) {
		t.Helper()
		options := searchBM25Compaction(t, ctx, s)
		for _, name := range names {
			if compaction, built := options[name]; !built || compaction != "manual" {
				t.Errorf("%s: %s reads compaction %q (built: %t); want manual", when, name, compaction, built)
			}
		}
	}
	requireManual("as built")
	for _, name := range []string{"search_items_bm25", "search_items_name_bm25_issue"} {
		if _, err := s.Pool.Exec(ctx, "drop index "+name); err != nil {
			t.Fatalf("drop %s: %v", name, err)
		}
	}
	built, err := s.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("build the search indexes again: %v", err)
	}
	if !slices.Equal(built, []SearchIndexBuildResult{{Name: "search_items_name_bm25_issue", Outcome: SearchIndexBuilt}, {Name: "search_items_bm25", Outcome: SearchIndexBuilt}}) {
		t.Fatalf("the build built %v; want the two dropped", built)
	}
	requireManual("built again")
}

// heldAdvisoryKeys reads the advisory locks the backend pid holds, each as its 64-bit key for a
// one-key lock (objsubid 1) and as hashtext-key/second-key for a two-key lock (objsubid 2).
func heldAdvisoryKeys(ctx context.Context, conn *pgx.Conn, pid uint32) (oneKey []int64, twoKey [][2]int64, err error) {
	rows, err := conn.Query(ctx, `
		select objsubid, (classid::bigint << 32) | objid::bigint, classid::bigint, objid::bigint
		  from pg_locks
		 where locktype = 'advisory' and granted and pid = $1
		   and database = (select oid from pg_database where datname = current_database())`, int32(pid))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var subid int16
		var key, classid, objid int64
		if err := rows.Scan(&subid, &key, &classid, &objid); err != nil {
			return nil, nil, err
		}
		if subid == 1 {
			oneKey = append(oneKey, key)
		} else {
			twoKey = append(twoKey, [2]int64{classid, objid})
		}
	}
	return oneKey, twoKey, rows.Err()
}

// A compaction step holds its own key, SearchIndexCompactionKey, and never the search items lock,
// which every writer of search_items holds to its commit (lockSearchItemsQuery): read in pg_locks
// while the step's transaction is open, after its pass and before its commit, when it still holds
// every lock it took. While it holds them, a writer takes the search items lock, writes a row and
// commits, and a search reads search_items_bm25_comment, each on a session of its own whose lock
// waits end at 2 s, so a step that held what either waits on fails the test. The pass ran and
// brought level 0 of search_items_bm25 down from the nine segments the test spilled.
func TestACompactionStepHoldsItsOwnKeyAndBlocksNoWriteOrSearch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	spillSearchItems(t, ctx, s, 0, 9)
	before := levelsOf(t, ctx, s, "search_items_bm25")
	probe := connectForTest(t, ctx, s)
	if _, err := probe.Exec(ctx, `select set_config('lock_timeout', '2s', false)`); err != nil {
		t.Fatal(err)
	}
	var searchItemsLock int64
	if err := probe.QueryRow(ctx, `select hashtext('dispatch-search-items')::bigint & 4294967295`).Scan(&searchItemsLock); err != nil {
		t.Fatal(err)
	}
	ran := false
	s.afterCompactionStep = func(_ context.Context, tx pgx.Tx) error {
		ran = true
		pid := tx.Conn().PgConn().PID()
		oneKey, twoKey, err := heldAdvisoryKeys(ctx, probe, pid)
		if err != nil {
			return fmt.Errorf("read the step's advisory locks: %w", err)
		}
		if !slices.Equal(oneKey, []int64{SearchIndexCompactionKey}) {
			return fmt.Errorf("the step holds the one-key advisory locks %#x; want SearchIndexCompactionKey %#x alone", oneKey, SearchIndexCompactionKey)
		}
		if slices.Contains(twoKey, [2]int64{searchItemsLock, 0}) || len(twoKey) != 0 {
			return fmt.Errorf("the step holds the two-key advisory locks %v; want none, and never the search items lock (%d, 0)", twoKey, searchItemsLock)
		}
		started := time.Now()
		if err := writeSearchItem(ctx, probe, 100); err != nil {
			return fmt.Errorf("a writer beside the step: %w", err)
		}
		var found string
		if err := probe.QueryRow(ctx, `
			select s.id from search_items s where s.kind = 'comment'
			 order by s.text <@> to_bm25query('alpha', 'search_items_bm25_comment') limit 1`).Scan(&found); err != nil {
			return fmt.Errorf("a search beside the step: %w", err)
		}
		t.Logf("beside the open step the write and the search took %s", time.Since(started).Round(time.Millisecond))
		return nil
	}
	step, err := s.CompactSearchIndex(ctx, "search_items_bm25")
	if err != nil {
		t.Fatalf("the step: %v", err)
	}
	if !ran || !step.Ran || step.L0() >= before.L0() {
		t.Fatalf("the step answered %+v from %v (its hook ran: %t); want a pass that ran and brought level 0 below %d", step, before.Levels, ran, before.L0())
	}
}

// Two processes never compact at once: while one process's step holds SearchIndexCompactionKey,
// another's step tries the key, finds it held and answers ErrSearchIndexCompactionHeld, having run
// no pass: the index's levels read the same before and after it. Once the first step commits, the
// second process's next step takes the key and compacts.
func TestASecondProcessesStepFindsTheKeyHeldAndCompactsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	other, err := Open(ctx, s.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the second process's store: %v", err)
	}
	t.Cleanup(func() { other.Pool.Close() })
	spillSearchItems(t, ctx, s, 0, 9)
	spillSearchItems(t, ctx, s, 9, 9)
	var held error
	var around [2]SearchIndexLevels
	s.afterCompactionStep = func(context.Context, pgx.Tx) error {
		// The hook's context marks the first store's transaction; the second process's calls are
		// its own, on its own pool.
		around[0] = levelsOf(t, context.Background(), other, "search_items_bm25")
		_, held = other.CompactSearchIndex(context.Background(), "search_items_bm25")
		around[1] = levelsOf(t, context.Background(), other, "search_items_bm25")
		return nil
	}
	if _, err := s.CompactSearchIndex(ctx, "search_items_bm25"); err != nil {
		t.Fatalf("the first process's step: %v", err)
	}
	if !errors.Is(held, ErrSearchIndexCompactionHeld) {
		t.Fatalf("the second process's step beside the first answered %v; want ErrSearchIndexCompactionHeld", held)
	}
	if !slices.Equal(around[0].Levels, around[1].Levels) {
		t.Fatalf("the second process's step moved search_items_bm25 from %v to %v while the first held the key; want nothing compacted", around[0].Levels, around[1].Levels)
	}
	if !around[1].Owing {
		t.Fatalf("after the first step search_items_bm25 reads %+v; the test needs a second pass owed", around[1])
	}
	after, err := other.CompactSearchIndex(ctx, "search_items_bm25")
	if err != nil || !after.Ran {
		t.Fatalf("the second process's step once the first committed answered %+v, %v; want a pass", after, err)
	}
}
