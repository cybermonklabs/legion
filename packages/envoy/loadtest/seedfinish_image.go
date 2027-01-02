package main

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/bootwork"
)

//go:embed cluster/readiness-graphs.sql
var imageGraphsSQL string

//go:embed cluster/readiness-owed-indexes.sql
var owedIndexesSQL string

//go:embed cluster/readiness-residency.sql
var imageResidencySQL string

//go:embed cluster/readiness-search.sql
var imageSearchSQL string

//go:embed cluster/readiness-retirement.sql
var imageRetirementSQL string

type imageSeedWork struct {
	name   string
	tables []string
	sql    string
}

// owedIndexesWork is the indexes that a release declared and left to a server's job. It stands before the meaning graphs,
// whose build waits for that job. The catalog says what is built: a declaration's row stays once its index stands.
var owedIndexesWork = imageSeedWork{"owed_indexes", []string{"index_build_declarations"}, owedIndexesSQL}

// tableCopiesWork is the copies of old tables into new ones that a release's migrations declared and left to a server's
// job (graphstore.CopyStores is one). A copy is over once its proof stands: the job compares the two tables before it
// stores that, at the cost of a read of both.
var tableCopiesWork = imageSeedWork{"table_copies", []string{"table_copies"}, `select case when count(*) = 0 then 'ready' else 'pending:no proof stands of the copy of ' || string_agg(copy || ', which is at ' || coalesce(nullif(place->>'phase', ''), 'its start'), '; ' order by copy) end from public.table_copies where proved_at is null`}

var imageSeedWorks = []imageSeedWork{
	{"meaning_vectors_fill", []string{"meaning_vectors_fill"}, `select case when coalesce(bool_and(done and not paused), false) then 'ready' else 'pending:meaning_vectors_fill is unfinished or paused' end from public.meaning_vectors_fill where singleton`},
	owedIndexesWork,
	{"meaning_vectors", []string{"meaning_vectors", "projects"}, imageGraphsSQL},
	{"meaning_vectors_residency", []string{"meaning_vectors_residency", "meaning_vectors_residency_epochs"}, imageResidencySQL},
	{"search_indexes", []string{"search_items"}, imageSearchSQL},
	{"index_retirement", []string{"schema_migrations"}, imageRetirementSQL},
	{"search_word_counts", []string{"search_word_projects"}, `select case when count(*) = 0 then 'ready' else 'pending:dispatch: the search word counts walk finished is still owed for ' || string_agg(project_key, ', ' order by project_key) end from public.search_word_projects where listed`},
	{"search_items_bm25_terms_fill", []string{"search_items_bm25_terms_fill"}, `select case when coalesce(bool_and(done), false) then 'ready' else 'pending:dispatch: BM25 count fill finished is still owed' end from public.search_items_bm25_terms_fill`},
	tableCopiesWork,
}

func imageReplacesBootWork(name string) bool {
	return name == "meaning_vectors" || name == "search_indexes" || name == "index_retirement" || name == "search_items_bm25_terms_fill"
}

func (f seedFinisher) imageWorkOwed(ctx context.Context, db pgSession, work imageSeedWork) (string, error) {
	for _, table := range work.tables {
		var present bool
		if err := db.QueryRow(ctx, "select to_regclass('public."+table+"') is not null").Scan(&present); err != nil {
			return "", fmt.Errorf("%s: read whether public.%s exists: %w", work.name, table, err)
		}
		if !present {
			f.lg.Printf("%s is absent: no public.%s; no wait is available", work.name, table)
			return "", nil
		}
	}
	var answer string
	if err := db.QueryRow(ctx, work.sql).Scan(&answer); err != nil {
		return "", fmt.Errorf("%s: read live schema work: %w", work.name, err)
	}
	if answer == "ready" {
		f.lg.Printf("%s settled", work.name)
		return "", nil
	}
	if pending, ok := strings.CutPrefix(answer, "pending:"); ok && pending != "" {
		return pending, nil
	}
	return "", fmt.Errorf("%s: unknown readiness answer %q", work.name, answer)
}

func (f seedFinisher) waitImageWork(ctx context.Context, db pgSession, work imageSeedWork) error {
	var owed string
	f.lg.Printf("waiting for Dispatch's %s: live-schema readiness", work.name)
	return f.waitOwed(ctx, func(ctx context.Context) (int64, error) {
		var err error
		owed, err = f.imageWorkOwed(ctx, db, work)
		if err != nil {
			return 0, err
		}
		if owed == "" {
			return 0, nil
		}
		return 1, nil
	}, func(int64) string { return fmt.Sprintf("Dispatch still owes %s: %s", work.name, owed) })
}

func (f seedFinisher) waitImageServerWork(ctx context.Context, db pgSession, meaningOnly bool) error {
	for _, work := range imageSeedWorks {
		if f.only == "" && work.name == "meaning_vectors_residency" {
			continue
		}
		if meaningOnly && work.name != "meaning_vectors_fill" && work.name != owedIndexesWork.name && work.name != "meaning_vectors" && work.name != "meaning_vectors_residency" {
			continue
		}
		if err := f.waitImageWork(ctx, db, work); err != nil {
			return err
		}
	}
	return nil
}

func (f seedFinisher) waitImageBootWork(ctx context.Context, db pgSession) error {
	for _, work := range bootwork.Works {
		if imageReplacesBootWork(work.Name) {
			continue
		}
		present, err := work.Present(ctx, db)
		if err != nil {
			return err
		}
		if !present {
			f.lg.Printf("%s is absent: the live schema lacks its tables or columns; no wait is available", work.Name)
			continue
		}
		f.lg.Printf("waiting for Dispatch's %s: %s", work.Name, work.What)
		if err := f.waitWork(ctx, db, work); err != nil {
			return err
		}
	}
	if err := f.waitImageServerWork(ctx, db, false); err != nil {
		return err
	}
	var owed []string
	var unindexed bool
	if err := f.waitOwed(ctx, func(ctx context.Context) (int64, error) {
		owed, unindexed = owed[:0], false
		for _, work := range bootwork.Works {
			if imageReplacesBootWork(work.Name) {
				continue
			}
			n, err := work.Owed(ctx, db)
			if err != nil {
				return 0, err
			}
			if n > f.never(work.Name) {
				owed, unindexed = append(owed, fmt.Sprintf("%s: %d", work.Name, n)), unindexed || neverSettles(work.Name)
			}
		}
		for _, work := range imageSeedWorks {
			if work.name == "meaning_vectors_residency" {
				continue
			}
			pending, err := f.imageWorkOwed(ctx, db, work)
			if err != nil {
				return 0, err
			}
			if pending != "" {
				owed = append(owed, work.name+": "+pending)
			}
		}
		return int64(len(owed)), nil
	}, func(int64) string { return "Dispatch owes live boot work again: " + strings.Join(owed, "; ") }); err != nil {
		if unindexed {
			return f.nameUnindexed(ctx, db, err)
		}
		return err
	}
	return f.checkImageDisplayTrees(ctx, db)
}
