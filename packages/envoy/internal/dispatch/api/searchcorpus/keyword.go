package searchcorpus

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/speedcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// settleVacuums bounds the vacuums SettleKeywordTable runs.
const settleVacuums = 100

// SettleKeywordTable vacuums search_text_versions until an index-only count of it reads no row
// from its heap, so every page of it is all-visible and the bound's reads are of its blocks alone.
// It answers the vacuums it ran.
func SettleKeywordTable(ctx context.Context, database *store.Store) (int, error) {
	for vacuums := 0; vacuums <= settleVacuums; vacuums++ {
		fetches, err := keywordHeapFetches(ctx, database)
		if err != nil || fetches == 0 {
			return vacuums, err
		}
		if vacuums == settleVacuums {
			return vacuums, fmt.Errorf("an index-only count of search_text_versions still read %.0f rows from its heap after %d vacuums", fetches, vacuums)
		}
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum (index_cleanup on, disable_page_skipping on) public.search_text_versions"); err != nil {
			return vacuums, fmt.Errorf("vacuum search_text_versions again: %w", err)
		}
	}
	panic("unreachable")
}

// keywordHeapFetches counts the rows of search_text_versions by an index-only scan
// (speedcorpus.HeapFetches) and answers the rows the scan read from the heap. It fails where the
// count reads the table some other way, since only an index-only scan says whether its pages are
// all-visible.
func keywordHeapFetches(ctx context.Context, database *store.Store) (float64, error) {
	scan, fetches, err := speedcorpus.HeapFetches(ctx, database, "public.search_text_versions")
	if err != nil {
		return 0, err
	}
	if scan != "Index Only Scan" {
		return 0, fmt.Errorf("a count of every row of search_text_versions reads it by a %s, so no index-only scan says whether its pages are all-visible", scan)
	}
	return fetches, nil
}

// Relation is one relation of the keyword table: the table, its TOAST table or one of their
// indexes, named by the table they serve, since their own names hold an object id two databases need
// not share. Blocks is its main fork's size in blocks, and AllVisible the pages its last vacuum found
// all-visible (pg_class.relallvisible).
type Relation struct {
	Name       string `json:"name"`
	Blocks     int64  `json:"blocks"`
	AllVisible int64  `json:"all_visible"`
}

// keywordRelationsQuery reads search_text_versions's relations, as Relation.
const keywordRelationsQuery = `
	with own as (select oid, reltoastrelid from pg_class where oid = 'public.search_text_versions'::regclass),
	relations (oid, name) as (
	  select oid, 'search_text_versions' from own
	  union all select i.indexrelid, 'search_text_versions index ' || c.relname from own
	    join pg_index i on i.indrelid = own.oid join pg_class c on c.oid = i.indexrelid
	  union all select reltoastrelid, 'search_text_versions TOAST' from own where reltoastrelid <> 0
	  union all select i.indexrelid, 'search_text_versions TOAST index' from own
	    join pg_index i on i.indrelid = own.reltoastrelid
	)
	select r.name, pg_relation_size(r.oid) / current_setting('block_size')::bigint, c.relallvisible
	  from relations r join pg_class c on c.oid = r.oid
	 order by r.name`

// keywordRelations reads the keyword table's relations.
func keywordRelations(ctx context.Context, database *store.Store) ([]Relation, error) {
	rows, err := database.Pool.Query(ctx, keywordRelationsQuery)
	if err != nil {
		return nil, fmt.Errorf("read the keyword table's relations: %w", err)
	}
	relations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Relation, error) {
		var relation Relation
		err := row.Scan(&relation.Name, &relation.Blocks, &relation.AllVisible)
		return relation, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the keyword table's relations: %w", err)
	}
	return relations, nil
}

// CheckRestored fails unless database, a copy of a corpus's template, holds the keyword table the
// write settled: each relation of the census's Relations with the same blocks and all-visible pages,
// and no row an index-only count of the table reads from its heap. A copy that lost the visibility
// map, or a table some write changed after the census, would read other blocks than the bound was
// written for.
func CheckRestored(ctx context.Context, database *store.Store, census []Relation) error {
	if len(census) == 0 {
		return fmt.Errorf("the census names no relation of the keyword table, so nothing says the copy is the corpus")
	}
	restored, err := keywordRelations(ctx, database)
	if err != nil {
		return err
	}
	if !slices.Equal(restored, census) {
		return fmt.Errorf("the keyword table's relations differ from the census's:\n  census:   %s\n  restored: %s", relationList(census), relationList(restored))
	}
	fetches, err := keywordHeapFetches(ctx, database)
	if err != nil {
		return err
	}
	if fetches != 0 {
		return fmt.Errorf("an index-only count of the restored search_text_versions read %.0f rows from its heap; the write left none", fetches)
	}
	return nil
}

func relationList(relations []Relation) string {
	parts := make([]string, 0, len(relations))
	for _, relation := range relations {
		parts = append(parts, fmt.Sprintf("%s %d blocks, %d all-visible", relation.Name, relation.Blocks, relation.AllVisible))
	}
	return strings.Join(parts, "; ")
}
