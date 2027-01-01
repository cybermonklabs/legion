create function public.waits_in_a_statement() returns trigger language plpgsql as $$ begin perform pg_sleep(0.01); return null; end $$;
create constraint trigger waits_in_a_statement after insert on public.comments deferrable initially deferred for each row execute function public.waits_in_a_statement();
create function public.waits_unseen() returns trigger language plpgsql as $$ declare waited text; begin waited := pg_sleep(0.01); return null; end $$;
create constraint trigger waits_unseen after insert on public.asks deferrable initially deferred for each row execute function public.waits_unseen();
