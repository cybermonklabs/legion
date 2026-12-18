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
