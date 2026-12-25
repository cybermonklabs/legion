alter table public.projects add column supersede_old_note text;
update public.projects set supersede_old_note = 'seed';
alter table public.projects alter column supersede_old_note set not null;
