-- 20270101150300_asks_state_compared.up.sql - each question is in the state that the graph gives.
--
-- pgmigrate:statement-timeout 3h
--
-- From the commit of 20270101150200 on, the guard refuses each new difference, and that file got its locks only when no
-- write was open. So this comparison holds no lock against writes, and it is a file of its own because the locks of that
-- one last until its end. It reads every question, which can outlast the limit of a statement.
--
-- It repairs nothing. It stops and lists each question whose state differs.
do $$
declare
  differs text;
begin
  select string_agg('question ' || asked.id || ' differs from the graph: state', '; ' order by asked.id) into differs
  from public.asks asked
  left join lateral public.ask_copies(asked.id) copies on true
  where asked.state is distinct from copies.state;
  if differs is not null then
    raise exception 'items_follow_graph: %', differs using errcode = 'check_violation';
  end if;
end
$$;
