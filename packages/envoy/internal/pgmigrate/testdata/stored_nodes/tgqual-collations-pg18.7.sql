begin;
select version() as version, pg_encoding_to_char(encoding) as encoding, current_setting('standard_conforming_strings') as scs from pg_database where datname = current_database();
create function pg_temp.cap_body() returns trigger language plpgsql as $$ begin return null; end $$;
create temp table cap (id integer, kind text, c_kind text collate "C", n integer, v varchar(5));
create trigger t_c_eq after insert on cap for each row when (new.c_kind = 'x') execute function pg_temp.cap_body();
create trigger t_c_in after insert on cap for each row when (new.c_kind in ('x', 'y')) execute function pg_temp.cap_body();
create trigger t_text_cast after insert on cap for each row when (new.kind = 'x'::text) execute function pg_temp.cap_body();
create trigger t_varchar_cast after insert on cap for each row when (new.kind = 'x'::varchar) execute function pg_temp.cap_body();
create trigger t_in_one after insert on cap for each row when (new.kind in ('x')) execute function pg_temp.cap_body();
create trigger t_any_one after insert on cap for each row when (new.kind = any (array['x'])) execute function pg_temp.cap_body();
create trigger t_int after insert on cap for each row when (new.n = 1) execute function pg_temp.cap_body();
create trigger t_varchar_col after insert on cap for each row when (new.v = 'x') execute function pg_temp.cap_body();
create trigger t_before before insert on cap for each row when (new.kind is distinct from 'x') execute function pg_temp.cap_body();
create constraint trigger t_constraint after insert on cap for each row when (new.kind = 'x') execute function pg_temp.cap_body();
create trigger t_nested after insert on cap for each row when (not (new.kind = 'x' and (new.kind is null or new.kind not in ('y', null)))) execute function pg_temp.cap_body();
\pset format unaligned
\pset fieldsep ' ||| '
select attnum, attname, atttypid, atttypmod, attcollation from pg_attribute where attrelid = 'cap'::regclass and attnum > 0 order by attnum;
select tgname, tgtype, tgconstraint <> 0 as constraint_trigger, tgqual::text from pg_trigger where tgrelid = 'cap'::regclass and not tgisinternal order by tgname;
rollback;
