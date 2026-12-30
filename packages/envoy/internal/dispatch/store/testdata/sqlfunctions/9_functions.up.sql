create function public.tagged_writer() returns void
language sql as $body$
  insert into things values (1);
$body$;

create function public.atomic_writer() returns void language sql begin atomic
  select case when true then 'a ; DROP FUNCTION fake()' else 'x' end;
  update things set id = 2;
end;

create function public.removed(arg integer) returns void language sql as $$delete from things$$;
create function public.removed(text) returns int language sql as $$select 1$$;
create function replaced(n integer) returns int language sql as $$delete from things returning id$$;

create function overloaded(input int) returns int language sql as $$delete from things returning id$$;
create function overloaded(input text) returns int language sql as $$select 1$$;

create function perform_writer() returns void language plpgsql as $guard$
begin
  if true then
    perform public."tagged_writer"();
  end if;
end;
$guard$;

create function calling_writer() returns void language sql as $$select perform_writer()$$;
create function direct_locker() returns void language sql as $$select pg_advisory_xact_lock(1)$$;
create function transitive_locker() returns void language sql as $identity$select direct_locker()$identity$;
create function write_over_lock() returns void language sql begin atomic
  select transitive_locker();
  select tagged_writer();
end;

create function perform_locker() returns void language plpgsql as $body$
begin
  perform id from things for key share;
end;
$body$;

create function execute_writer() returns void language plpgsql as $$
begin
  execute format('insert into things values (%s)', 1);
end;
$$;

create function cursor_execute_writer() returns void language plpgsql as $$
declare
  c refcursor;
begin
  open c for execute 'delete from things returning id';
end;
$$;

create function quoted_cursor_writer() returns void language plpgsql as $$
declare
  "C" refcursor;
begin
  open "C" for execute 'delete from things returning id';
end;
$$;

create function cursor_insert_writer() returns void language plpgsql as $$
declare
  c refcursor;
begin
  open c for insert into things values (3) returning id;
end;
$$;

create function cursor_row_locker() returns void language plpgsql as $$
declare
  c refcursor;
begin
  open c for select id from things for update;
end;
$$;

create function row_setter() returns trigger language plpgsql as $$
begin
  new.id := 1;
  return new;
end;
$$;

create function cursor_update_writer() returns void language plpgsql as $$
declare
  c refcursor;
begin
  open c for update things set id = 4 returning id;
end;
$$;

create function bound_cursor_writer() returns void language plpgsql as $$
declare
  c cursor (n int) for insert into things values (n) returning id;
begin
  open c(5);
end;
$$;

create function bound_cursor_is_writer() returns void language plpgsql as $$
declare
  c cursor is update things set id = 6 returning id;
begin
  open c;
end;
$$;

create function explain_loop_writer() returns void language plpgsql as $$
declare
  r record;
begin
  for r in explain analyze insert into things values (7) loop
  end loop;
end;
$$;

create function explain_query_writer() returns setof text language plpgsql as $$
begin
  return query explain analyze delete from things;
end;
$$;

create function variable_setter() returns int language plpgsql as $$
declare
  n int;
begin
  select 1 into n;
  select id into strict n from things where id = n;
  return n;
end;
$$;

create function table_maker() returns void language sql as $$
  select 1 as id into made;
$$;

create function renamed(n int) returns int language sql as $$delete from things returning id$$;

create function analyzing_writer() returns void language plpgsql as $$
begin
  if true then
    analyze things;
  end if;
end;
$$;

create function control_flow_reader() returns int language plpgsql as $$
declare
  n int;
  other int := 0;
begin
  set local lock_timeout = '1s';
  <<walk>>
  loop
    n := case when other > 0 then other else n end;
    exit walk when n is null;
  end loop walk;
  return n;
end;
$$;
