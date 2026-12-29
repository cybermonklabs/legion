-- replaces: 20261203075924_applied_deliveries.up.sql sha256:122e566b73da957245b56bba79871bfee8ddca403dfa79912597468704b4f6fb
-- replaces: 20261203075924_applied_deliveries.up.sql sha256:512a25fc8a5afd10248b081105a4a0118119970cabb85b45a52f40bbdd88ea66
-- The way back is an image rollback alone. By hand, with no process of this release serving:
--
-- drop table applied_deliveries;
-- delete from schema_migrations where version = 20261203075924;
create table applied_deliveries (
    delivery_id text not null,
    effect text not null,
    applied_at timestamptz not null default now(),
    primary key (delivery_id, effect)
);
create index applied_deliveries_applied_at on applied_deliveries (applied_at);
