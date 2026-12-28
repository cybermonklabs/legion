package api

// SCRATCH (INFRA-9347 NearestItemsFail): only on a scratch branch; never merged.

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func scratchMark(t testing.TB, what string) {
	t.Logf("SCRATCH MARK %s %s", time.Now().UTC().Format("15:04:05.000000"), what)
}

// scratchGenerateWindows builds every row loadCutReadsWindows sends, from its own copy of the same
// random stream, and throws them away, so the time of the rows alone is read beside the COPY's.
func scratchGenerateWindows(t *testing.T, corpus *asOfSyntheticCorpus, identity string) {
	started := time.Now()
	kinds := corpus.windowKinds()
	random := rand.New(rand.NewPCG(asOfSyntheticSeed, cutReadsWindowStream))
	components := make([]float64, embed.Dimension-1)
	vector := make([]byte, 4+4*embed.Dimension)
	binary.BigEndian.PutUint16(vector, embed.Dimension)
	rows := 0
	var sink int
	for _, of := range kinds {
		for index := range of.count {
			window := of.window(index%of.owners, index/of.owners+1, random)
			similarity := 0.3 + 0.65*random.Float64()
			asOfSyntheticUnit(random, components)
			binary.BigEndian.PutUint32(vector[4:], math.Float32bits(float32(similarity)))
			rest := math.Sqrt(1 - similarity*similarity)
			for component, value := range components {
				binary.BigEndian.PutUint32(vector[8+4*component:], math.Float32bits(float32(rest*value)))
			}
			row := corpus.windowRow(random, of.kind, window, identity, vector)
			sink += len(row)
			rows++
		}
	}
	t.Logf("SCRATCH GEN %d window rows built alone in %v (%d)", rows, time.Since(started).Round(time.Millisecond), sink)
}

type scratchDigest struct {
	rows        int64
	all, steady string
	pages       int64
	tuples      float64
}

func scratchTableDigests(t *testing.T, database *store.Store) map[string]scratchDigest {
	t.Helper()
	ctx := t.Context()
	rows, err := database.Pool.Query(ctx, `
		select format('%I.%I', n.nspname, c.relname), c.relpages, c.reltuples,
		       coalesce((select string_agg(format('%I', a.attname), ', ' order by a.attnum) from pg_attribute a
		                  where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		                    and a.atttypid not in ('timestamptz'::regtype, 'timestamp'::regtype, 'xid8'::regtype, 'xid'::regtype)), 'null')
		  from pg_class c join pg_namespace n on n.oid = c.relnamespace
		 where c.relkind in ('r', 'p') and n.nspname not in ('pg_catalog', 'information_schema', 'pg_toast')
		 order by 1`)
	if err != nil {
		t.Fatalf("list the tables: %v", err)
	}
	type table struct {
		name, steady string
		pages        int64
		tuples       float64
	}
	var tables []table
	for rows.Next() {
		var one table
		if err := rows.Scan(&one.name, &one.pages, &one.tuples, &one.steady); err != nil {
			t.Fatalf("scan the tables: %v", err)
		}
		tables = append(tables, one)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	digests := make(map[string]scratchDigest, len(tables))
	for _, one := range tables {
		var d scratchDigest
		if err := database.Pool.QueryRow(ctx, `select count(*), coalesce(md5(string_agg(md5(r::text), '' order by md5(r::text))), ''),
			coalesce(md5(string_agg(md5(row(`+one.steady+`)::text), '' order by md5(row(`+one.steady+`)::text))), '')
			from `+one.name+` r`).Scan(&d.rows, &d.all, &d.steady); err != nil {
			t.Fatalf("digest %s: %v", one.name, err)
		}
		d.pages, d.tuples = one.pages, one.tuples
		digests[one.name] = d
	}
	return digests
}

func scratchCompare(t *testing.T, label string, sequential, own map[string]scratchDigest) (differing []string) {
	t.Helper()
	var same int
	for name, a := range sequential {
		b, found := own[name]
		switch {
		case !found:
			differing = append(differing, name+" (absent in the case's own database)")
		case a.rows != b.rows || a.steady != b.steady:
			differing = append(differing, fmt.Sprintf("%s (rows %d vs %d, content differs beyond timestamps and transaction ids)", name, a.rows, b.rows))
		case a.all != b.all:
			t.Logf("SCRATCH STATE %s: %s holds the same %d rows but for timestamp and transaction id columns", label, name, a.rows)
			same++
		default:
			same++
		}
		if found && (a.pages != b.pages || a.tuples != b.tuples) {
			t.Logf("SCRATCH STATS %s: %s pages %d vs %d, tuples %.0f vs %.0f (sequential vs own)", label, name, a.pages, b.pages, a.tuples, b.tuples)
		}
	}
	t.Logf("SCRATCH STATE %s: %d tables equal, %d differ: %s", label, same, len(differing), strings.Join(differing, "; "))
	return differing
}

func scratchCounts(t *testing.T, database *store.Store) string {
	t.Helper()
	var few, changed int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from graph_nodes where source_event = -7),
		(select count(*) from search_text_versions where body like '% (then)')`).Scan(&few, &changed); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("few-reader nodes %d, changed versions %d", few, changed)
}

// scratchV1Order writes on a copy of the corpus what v1 wrote for case c: the changes up to c's,
// then the nodes of the reader of few.
func scratchV1Order(t *testing.T, c cutReadsCase) *store.Store {
	t.Helper()
	database := newCutReadsCorpus(t, cutReadsCounts, false).database
	for _, change := range cutReadsChangeEveries {
		if change > 0 {
			cutReadsChangeEvery(t, database, change, "")
		}
		if change == c.every {
			break
		}
	}
	cutReadsFewItems(t, database, true)
	return database
}

// TestZZScratchCutReadsCaseStates compares, for each case of a reader of few, the database the case
// reads under v2 (cutReadsCaseOwnChanges on a copy of cutReadsFewFilled) with v1's order (a copy of
// the corpus, the changes, then the reader's nodes), by every row of every table over its columns
// but timestamps and transaction ids. The other cases run as under v1. The controls show the
// comparison catches a difference in the changes and one more bump of the question map's revisions,
// and that v1's order run twice differs in nothing the comparison reads.
func TestZZScratchCutReadsCaseStates(t *testing.T) {
	t.Parallel()
	newCutReadsCorpus(t, cutReadsCounts, false)
	for _, every := range cutReadsChangeEveries {
		c := cutReadsCase{every: every, few: true}
		t.Run(c.name(), func(t *testing.T) {
			t.Parallel()
			own := readCutReadsCorpus(t, storetest.OpenFilled(t, cutReadsFewFilled(t))).database
			cutReadsCaseOwnChanges(t, own, c)
			v1 := scratchV1Order(t, c)
			ownCounts, v1Counts := scratchCounts(t, own), scratchCounts(t, v1)
			t.Logf("SCRATCH COUNTS %s: v1 order %s; v2 %s", c.label(), v1Counts, ownCounts)
			if ownCounts != v1Counts || strings.HasPrefix(ownCounts, "few-reader nodes 0,") {
				t.Errorf("SCRATCH RESULT %s: counts v1 order %s, v2 %s", c.label(), v1Counts, ownCounts)
			}
			if differing := scratchCompare(t, c.label()+" v1 order vs v2", scratchTableDigests(t, v1), scratchTableDigests(t, own)); len(differing) > 0 {
				t.Errorf("SCRATCH RESULT %s: v2's database differs from v1's order (changes, then the nodes) in %v", c.label(), differing)
			} else {
				t.Logf("SCRATCH RESULT %s: v2's database holds what v1's order holds in every table, timestamps and transaction ids aside", c.label())
			}
		})
	}
	t.Run("control_changed_1_in_20_against_1_in_2", func(t *testing.T) {
		t.Parallel()
		twenty := newCutReadsCorpus(t, cutReadsCounts, false).database
		cutReadsCaseOwnChanges(t, twenty, cutReadsCase{every: 20})
		two := newCutReadsCorpus(t, cutReadsCounts, false).database
		cutReadsCaseOwnChanges(t, two, cutReadsCase{every: 2})
		differing := scratchCompare(t, "control changes", scratchTableDigests(t, twenty), scratchTableDigests(t, two))
		if len(differing) == 0 {
			t.Errorf("SCRATCH CONTROL: the comparison found no difference between changed_1_in_20 and changed_1_in_2")
		} else {
			t.Logf("SCRATCH CONTROL: the comparison found %v", differing)
		}
	})
	t.Run("control_v1_order_twice_then_one_more_owner_bump", func(t *testing.T) {
		t.Parallel()
		c := cutReadsCase{every: 0, few: true}
		first, second := scratchV1Order(t, c), scratchV1Order(t, c)
		firstDigests, secondDigests := scratchTableDigests(t, first), scratchTableDigests(t, second)
		for _, name := range []string{"public.question_owner_revisions", "public.question_document_revisions"} {
			a, b := firstDigests[name], secondDigests[name]
			t.Logf("SCRATCH CONTROL v1 order twice: %s rows %d and %d; whole rows equal %v; rows but timestamps and transaction ids equal %v",
				name, a.rows, b.rows, a.all == b.all, a.steady == b.steady)
		}
		if differing := scratchCompare(t, "control v1 order twice", firstDigests, secondDigests); len(differing) > 0 {
			t.Errorf("SCRATCH CONTROL: v1's order run twice differs, timestamps and transaction ids aside, in %v", differing)
		} else {
			t.Logf("SCRATCH CONTROL: v1's order run twice differs in nothing the comparison reads")
		}
		var key string
		if err := second.Pool.QueryRow(t.Context(), `select issue_key from public.question_owner_revisions where issue_key is not null order by issue_key limit 1`).Scan(&key); err != nil {
			t.Fatalf("SCRATCH CONTROL: read an owner to bump: %v", err)
		}
		if _, err := second.Pool.Exec(t.Context(), `select question_owner_bump($1, null)`, key); err != nil {
			t.Fatalf("SCRATCH CONTROL: bump the owner %s: %v", key, err)
		}
		if differing := scratchCompare(t, "control one more bump", firstDigests, scratchTableDigests(t, second)); len(differing) == 0 {
			t.Errorf("SCRATCH CONTROL: the comparison did not catch one more bump of the owner %s", key)
		} else {
			t.Logf("SCRATCH CONTROL: the comparison caught one more bump of the owner %s in %v", key, differing)
		}
	})
}
