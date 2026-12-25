alter table public.projects add column supersede_old_note text;
create function public.supersede_record_delete() returns trigger language plpgsql as $$ begin insert into public.supersede_delete_audit(id, body) values (old.id, 'deleted'); return old; end $$;
create trigger supersede_record_delete after delete on public.supersede_delete_target for each row execute function public.supersede_record_delete();
