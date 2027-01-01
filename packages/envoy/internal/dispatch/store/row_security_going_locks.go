//go:build testhooks

package store

import "fmt"

func rowSecurityGoingLocksSQL(classes RowSecurityList) (string, error) {
	return rowSecurityGoingLocks(classes, true)
}

func rowSecurityGoingLocks(classes RowSecurityList, guarded bool) (string, error) {
	posts := `select input_request_id as request_id, post.id as comment_id from unnest(comment_ids || message_ids) as post(id)`
	if classes["going_request_posts"].readsMessage() {
		posts = `select input_request_id as request_id, post.id as comment_id, null::uuid as message_id
from unnest(comment_ids) as post(id)
union all
select input_request_id, null::uuid, post.id from unnest(message_ids) as post(id)`
	}
	body, err := rowSecurityLockBody(classes, []RowSecurityLockInput{
		{
			Table: "going_request_sources",
			Rows: `select input_request_id as request_id, source.kind, source.item_id
from unnest(source_kinds, source_ids) as source(kind, item_id)`,
		},
		{
			Table: "going_request_posts",
			Rows:  posts,
		},
	}, guarded)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`create or replace function public.dispatch_lock_going_inputs(
  input_request_id uuid, source_kinds text[], source_ids text[], comment_ids uuid[], message_ids uuid[])
returns void
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $going_inputs$
%s$going_inputs$;
revoke all on function public.dispatch_lock_going_inputs(uuid, text[], text[], uuid[], uuid[]) from public, dispatch_row_limited;
grant execute on function public.dispatch_lock_going_inputs(uuid, text[], text[], uuid[], uuid[]) to dispatch_app;
do $reader$
begin
  if exists (select from pg_roles where rolname = 'dispatch_reader') then
    revoke all on function public.dispatch_lock_going_inputs(uuid, text[], text[], uuid[], uuid[]) from dispatch_reader;
  end if;
end
$reader$;
`, body), nil
}
