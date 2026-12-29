package main

import (
	"context"
	"fmt"
)

const (
	sqlSearchWordsTable  = "select to_regclass('public.search_word_projects') is not null"
	sqlSearchWordsListed = "select count(*) from public.search_word_projects where listed"
	sqlFileTextOwedTable = "select to_regclass('public.file_text') is not null and to_regclass('public.loadtest_copy_progress') is not null"
	sqlFileTextOwedDel   = "delete from public.file_text where state = 'pending'"

	// One simple-protocol string is one transaction, so the server's walk and its worker wait on the
	// search items lock until every listed project has its counts and is off the list.
	sqlFillSearchWords = `
set local statement_timeout = 0;
set local lock_timeout = 0;
set local work_mem = '1GB';
select set_config('max_parallel_workers_per_gather', current_setting('max_parallel_workers'), true);
select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0);
create temp table loadtest_words on commit drop as
  select s.project_key, w.word, count(*)::integer as items
    from public.search_items s cross join lateral unnest(tsvector_to_array(s.search)) as w (word)
   where s.project_key in (select project_key from public.search_word_projects where listed)
   group by 1, 2;
create temp table loadtest_word_items on commit drop as
  select s.project_key, count(*)::integer as items
    from public.search_items s
   where length(s.search) > 0 and s.project_key in (select project_key from public.search_word_projects where listed)
   group by 1;
delete from public.search_word_counts where project_key in (select project_key from public.search_word_projects where listed);
insert into public.search_word_counts (project_key, word, items) select project_key, word, items from loadtest_words order by 1, 2;
update public.search_word_projects p set listed = false, items = coalesce((select i.items from loadtest_word_items i where i.project_key = p.project_key), 0)
 where p.listed;`
)

// fillSearchWords counts the words of every project the server's walk still owes. The walk reads
// search_items one short batch at a time, which takes days on a tenfold copy, so a run would
// measure a server that walks. A copy older than file_text also owes the extractor each of its
// files at once, as production did only while it moved to that table, so those rows go too.
func (f seedFinisher) fillSearchWords(ctx context.Context, db pgSession) error {
	var present bool
	if err := db.QueryRow(ctx, sqlSearchWordsTable).Scan(&present); err != nil {
		return fmt.Errorf("%s: %w", sqlSearchWordsTable, err)
	}
	if present {
		var listed int64
		if err := db.QueryRow(ctx, sqlSearchWordsListed).Scan(&listed); err != nil {
			return fmt.Errorf("%s: %w", sqlSearchWordsListed, err)
		}
		if listed > 0 {
			began := f.now()
			f.lg.Printf("counting the search words of the %d projects the server's walk owes", listed)
			if _, err := db.Exec(ctx, sqlFillSearchWords); err != nil {
				return fmt.Errorf("count the search words: %w", err)
			}
			f.lg.Printf("counted them in %s", f.now().Sub(began))
		}
	}
	if err := db.QueryRow(ctx, sqlFileTextOwedTable).Scan(&present); err != nil {
		return fmt.Errorf("%s: %w", sqlFileTextOwedTable, err)
	}
	if present {
		tag, err := db.Exec(ctx, sqlFileTextOwedDel)
		if err != nil {
			return fmt.Errorf("%s: %w", sqlFileTextOwedDel, err)
		}
		f.lg.Printf("deleted the %d file texts the copy owed the extractor", tag.RowsAffected())
	}
	return nil
}
