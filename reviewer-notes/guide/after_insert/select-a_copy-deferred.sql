drop schema if exists t cascade; create schema t; set search_path=t;
create table old_t(id int primary key, words text, filled int); create table new_t(id int primary key, words text, filled int);
create function f() returns trigger language plpgsql as $$ begin update old_t set filled=7 where id=new.id and filled is null; return null; end $$;
create constraint trigger mirror after insert on old_t deferrable initially deferred for each row execute function f();
create function to_new() returns trigger language plpgsql as $$ begin if current_setting('merge.quiet',true)='on' then return null; end if;
 if tg_op='DELETE' then delete from new_t where id=old.id; return null; end if;
 if exists(select from new_t where id=new.id and (words,filled) is not distinct from (new.words,new.filled)) then return null; end if;
 update new_t set words=new.words,filled=new.filled where id=new.id;
 if not found then insert into new_t values(new.id,new.words,new.filled); end if; return null; end $$;
create trigger a_copy after insert or update of words,filled or delete on old_t for each row execute function to_new();
create function to_old() returns trigger language plpgsql as $$ begin 
 if tg_op='DELETE' then delete from old_t where id=old.id; return null; end if;
 if exists(select from old_t where id=new.id and (words,filled) is not distinct from (new.words,new.filled)) then return null; end if;
 update old_t set words=new.words,filled=new.filled where id=new.id;
 if not found then insert into old_t values(new.id,new.words,new.filled); end if; return null; end $$;
create trigger a_copy after insert or update of words,filled or delete on new_t for each row execute function to_old();
create function first_old() returns trigger language plpgsql as $$ declare made old_t; begin
 perform set_config('merge.quiet','on',true);
 for i in 1..100 loop
  perform from old_t where id=new.id for update; exit when found;
  insert into old_t values(new.id,new.words,new.filled) on conflict(id) do nothing; if found then select * into made from old_t where id=new.id; new.filled:=made.filled; exit; end if;
 end loop; perform set_config('merge.quiet','off',true); return new; end $$;
create trigger s5 before insert on new_t for each row execute function first_old();
insert into old_t(id,words) values(1,'older build');
insert into new_t(id,words) values(2,'newer build') on conflict(id) do update set words=excluded.words;
update old_t set words=words||', again' where id=1; update new_t set words=words||', again' where id=2;
select 'old',* from old_t order by id; select 'new',* from new_t order by id;
