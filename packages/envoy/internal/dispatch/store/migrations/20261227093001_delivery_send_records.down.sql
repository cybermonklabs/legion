do $$
begin
    drop table public.outbox_role_comment_sends;
    drop table public.kept_delivery_copy_expiries;
    delete from public.schema_migrations where version = 20261227093001;
end $$;
