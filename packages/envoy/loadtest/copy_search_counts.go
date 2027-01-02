package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// copyTextFileCounts counts the text files that a server with DISPATCH_FILE_SEARCH=all gives a row of
// search_items, and those of them that have neither the row nor a queued write of it: LeftOut holds the
// ones that the copy recorded as refused by PostgreSQL, Unsearched every other. Pending counts the files
// that still wait for their text.
type copyTextFileCounts struct{ Texts, Unsearched, LeftOut, Pending int64 }

func copyTextFiles(ctx context.Context, pool *store.Pool, leftOut []string) (copyTextFileCounts, error) {
	var out copyTextFileCounts
	if err := pool.QueryRow(ctx, `select count(*),
	 count(*) filter (where s.id is null and q.item_id is null and l.id is null),
	 count(*) filter (where s.id is null and q.item_id is null and l.id is not null),
	 (select count(*) from public.file_text where state='pending')
	 from public.artifacts a join public.projects p on p.key=a.project_key
	 join public.file_text f on f.artifact_id=a.id and f.state='text'
	 join public.artifact_versions v on v.artifact_id=a.id and v.number=f.number
	 left join public.search_items s on s.kind='document' and s.id=a.id::text
	 left join (select distinct item_id from public.search_items_queue where kind='document') q on q.item_id=a.id::text
	 left join unnest($1::text[]) l (id) on l.id=a.id::text
	 where a.kind='file'`, leftOut).Scan(&out.Texts, &out.Unsearched, &out.LeftOut, &out.Pending); err != nil {
		return out, fmt.Errorf("count the text files without a row of search_items: %w", err)
	}
	return out, nil
}

// copySearchExpectedCounts counts the live items by kind, and with files the text files among the
// documents.
func copySearchExpectedCounts(ctx context.Context, pool *store.Pool, files bool) (map[string]int64, error) {
	rows, err := pool.Query(ctx, `select 'issue',count(*) from public.issues
	 union all select 'document',count(*) from public.artifacts a join public.projects p on p.key=a.project_key
	 join public.document_search d on d.artifact_id=a.id join public.artifact_versions v on v.artifact_id=a.id and v.number=d.number where a.kind='doc'
	 union all select 'comment',count(*) from public.comments
	 union all select 'ask',count(*) from public.asks
	 union all select 'message',count(*) from public.messages m join public.issues i on i.key=m.issue_key`)
	if err != nil {
		return nil, err
	}
	counts, err := collectCopySearchCounts(rows)
	if err != nil || !files {
		return counts, err
	}
	texts, err := copyTextFiles(ctx, pool, nil)
	if err != nil {
		return nil, err
	}
	counts["document"] += texts.Texts
	return counts, nil
}

// copySearchProjects counts the rows of search_items by their project, and names none. The scrub leaves a
// private project in the copy under a key that it made up, which no list of public projects holds.
type copySearchProjects struct {
	Outside  int64 `json:"outside_public_projects"`
	Replaced int64 `json:"of_replaced_projects"`
	Without  int64 `json:"without_project"`
}

// countCopySearchProjects takes the keys that are public in production and those that the harness made up.
func countCopySearchProjects(ctx context.Context, pool *store.Pool, public, made []string) (copySearchProjects, error) {
	var out copySearchProjects
	if err := pool.QueryRow(ctx, `select count(*) filter (where project_key <> all(coalesce($1::text[],'{}')) and project_key <> all(coalesce($2::text[],'{}'))),
	 count(*) filter (where project_key = any($2::text[])), count(*) filter (where project_key is null)
	 from public.search_items`, public, made).Scan(&out.Outside, &out.Replaced, &out.Without); err != nil {
		return out, fmt.Errorf("count the rows of search_items by their project: %w", err)
	}
	return out, nil
}

// copySearchBefore is what search_items holds before the multiply, by kind, beside the items that
// ought to have a row and those whose writes are still queued. Rows that lag
// their items refuse nothing, since the copy's search_items is written anew from the items.
type copySearchBefore struct {
	// Uncounted says why nothing was counted, "" where it was.
	Uncounted string           `json:"uncounted,omitempty"`
	Rows      map[string]int64 `json:"rows,omitempty"`
	Eligible  map[string]int64 `json:"eligible,omitempty"`
	Queued    map[string]int64 `json:"queued,omitempty"`
	// Eligible counts no text file, since only a server with DISPATCH_FILE_SEARCH at all gives each one a
	// row. TextFilesUnsearched has neither the row nor a queued write of it.
	TextFiles           int64 `json:"text_files,omitempty"`
	TextFilesUnsearched int64 `json:"text_files_unsearched,omitempty"`
}

func readCopySearchBefore(ctx context.Context, pool *store.Pool) (copySearchBefore, error) {
	var out copySearchBefore
	var table bool
	if err := pool.QueryRow(ctx, `select to_regclass('public.search_items') is not null`).Scan(&table); err != nil {
		return out, err
	}
	if !table {
		out.Uncounted = "the database's server is older than public.search_items"
		return out, nil
	}
	var err error
	if out.Eligible, err = copySearchExpectedCounts(ctx, pool, false); err != nil {
		return out, err
	}
	if out.Rows, err = copySearchActualCounts(ctx, pool); err != nil {
		return out, err
	}
	rows, err := pool.Query(ctx, `select kind,count(distinct item_id) from public.search_items_queue group by kind`)
	if err != nil {
		return out, err
	}
	if out.Queued, err = collectCopySearchCounts(rows); err != nil {
		return out, err
	}
	var files bool
	if err := pool.QueryRow(ctx, copySearchFilesTable).Scan(&files); err != nil || !files {
		return out, err
	}
	texts, err := copyTextFiles(ctx, pool, nil)
	out.TextFiles, out.TextFilesUnsearched = texts.Texts, texts.Unsearched
	return out, err
}

// unfilled names each kind that search_items holds and the copy's fill writes no row of. After the
// multiply nothing can tell: copy-fills counts the kinds that it writes, and passes one that it lacks.
func (b copySearchBefore) unfilled() string {
	filled := map[string]bool{}
	for _, source := range copySearchSources(versions.HeadForm, true) {
		filled[source.kind] = true
	}
	var kinds []string
	for _, kind := range slices.Sorted(maps.Keys(b.Rows)) {
		if !filled[kind] {
			kinds = append(kinds, fmt.Sprintf("%s (%d rows)", kind, b.Rows[kind]))
		}
	}
	return strings.Join(kinds, ", ")
}

func checkCopySearchBefore(ctx context.Context, pool *store.Pool, out io.Writer) error {
	before, err := readCopySearchBefore(ctx, pool)
	if err != nil {
		return fmt.Errorf("count search_items before the multiply: %w", err)
	}
	if err := json.NewEncoder(out).Encode(before); err != nil {
		return err
	}
	if kinds := before.unfilled(); kinds != "" {
		return errors.New("search_items holds a kind that the copy does not fill, so the copy would lack that part of production's search: " + kinds)
	}
	return nil
}

func collectCopySearchCounts(rows pgx.Rows) (map[string]int64, error) {
	defer rows.Close()
	counts := map[string]int64{"issue": 0, "document": 0, "comment": 0, "ask": 0, "message": 0}
	for rows.Next() {
		var kind string
		var count int64
		if err := rows.Scan(&kind, &count); err != nil {
			return nil, err
		}
		counts[kind] = count
	}
	return counts, rows.Err()
}
