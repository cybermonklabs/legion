\set ON_ERROR_STOP 0
\set VERBOSITY terse
\pset format unaligned
\pset tuples_only on
set client_min_messages=warning;
\echo == 1. a view with the old name: an older build that names columns in its on conflict, and one that names the constraint
create table n(id bigserial primary key, box text not null, kind text not null default 'note', name text not null, label text, constraint n_key unique (box, kind, name));
create unique index n_note on n(box, name) where kind = 'note';
create view o with (security_invoker) as select box, name, label from n where kind = 'note';
create table o_was(box text, name text, label text, constraint o_pkey primary key (box, name));
insert into o_was values ('a','x','1') on conflict on constraint o_pkey do update set label = excluded.label;
\echo by the constraint, at the view:
insert into o values ('a','x','1') on conflict on constraint o_pkey do update set label = excluded.label;
\echo == 2. a large old table: batches in the order of a key that an on update cascade changes, and of one that no parent changes
create table p(id text primary key); insert into p values ('b'),('m'),('x');
create table big(id int primary key, box text not null references p on update cascade, name text, unique (box, name));
insert into big values (1,'b','1'),(2,'m','2'),(3,'x','3');
create table new_by_box(id int primary key, box text, name text); create table new_by_id(id int primary key, box text, name text);
insert into new_by_box select * from big where box <= 'm'; insert into new_by_id select * from big where id <= 2;
update p set id = 'a' where id = 'x';
insert into new_by_box select * from big where box > 'm' on conflict do nothing; insert into new_by_id select * from big where id > 2 on conflict do nothing;
select 'by the key that the parent changes: rows never copied', count(*) from big b where not exists (select from new_by_box n where n.id = b.id);
select 'by the key that no parent changes: rows never copied', count(*) from big b where not exists (select from new_by_id n where n.id = b.id);
