-- replaces: 20261206233626_project_rank_orders_carry.up.sql sha256:2158f67adcc9834bae7a1d3bb68bdddf7a623dac68f8583e3f0c44f7d80b7b04
-- replaces: 20261206233626_project_rank_orders_carry.up.sql sha256:9f960868d19e786c5a939983ac5e9d10c01d855b8096d28dd9f097ce12c8d123
create table if not exists project_rank_orders (
  project_key text primary key,
  rank_order text check (rank_order in ('priority_first', 'board_rank_alone'))
);

insert into project_rank_orders (project_key, rank_order)
select p.key, to_jsonb(p)->>'rank_order'
from projects p
where (select to_jsonb(x) ? 'rank_order' from projects x limit 1)
  and to_jsonb(p)->>'rank_order' is not null
on conflict (project_key) do nothing;
