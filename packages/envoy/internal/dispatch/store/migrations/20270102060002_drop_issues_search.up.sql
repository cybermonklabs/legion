-- 20270102060002_drop_issues_search.up.sql: issues loses its column of search words, which no request reads.
--
-- Search reads search_items, which its worker fills from the text. In the releases from the rollback floor on, only the refresh
-- of the older word counts reads the column. It asks the catalog first, and where the column is gone it does nothing.
-- So the function issues_search_term_queue() loses its trigger and stays, unused, beside the tables of those counts.
--
-- issues_search() stays for title_lexemes: a write that looks for issues with a near title must find a title that
-- committed just before it, and search_items gets that title only later.
--
-- The first statement takes the strongest lock of the file, so no later one waits while it holds the table. The queue's trigger
-- names the column, so PostgreSQL refuses to drop the column while that trigger stands, and a write between two
-- transactions would leave its issue out of the queue. So one transaction makes the trigger again and drops the column. It
-- rewrites no row.
--
-- No .down.sql: no release at or above the rollback floor needs the column.
set local lock_timeout = '1s';

drop trigger issues_search_term_queue on public.issues;

drop trigger issues_search_items_queue on public.issues;
create trigger issues_search_items_queue
  after insert or delete or update of title, project_key on public.issues
  for each row execute function public.issues_search_items_queue();

create or replace function public.issues_search() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  new.title_lexemes := title_lexemes(new.title);
  return new;
end $$;

-- squawk-ignore ban-drop-function
drop function public.dispatch_issue_search_keys(tsquery, text, bigint);

alter table public.issues
  -- legion-envoy-v62.3.0 stopped using issues.search in its requests.
  -- squawk-ignore ban-drop-column
  drop column search;
