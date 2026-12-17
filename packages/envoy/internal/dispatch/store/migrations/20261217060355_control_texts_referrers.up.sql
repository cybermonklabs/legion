-- Control of slice rm1, never merged: two functions that name pull_request_texts only in their
-- string bodies, one in mixed letter case and one inside dynamic SQL.
create function public.control_counts_texts() returns bigint
language plpgsql
as $$
begin
  return (select count(*) from Pull_Request_Texts);
end
$$;

create function public.control_deletes_texts() returns void
language plpgsql
as $$
begin
  execute 'delete from pull_request_texts';
end
$$;
