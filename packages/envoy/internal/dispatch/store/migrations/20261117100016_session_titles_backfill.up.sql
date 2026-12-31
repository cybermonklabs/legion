-- replaces: 20261117100016_session_titles_backfill.up.sql sha256:d75a88ebe5d7a0fe1affd7e02047696701c72ca592da4e29b5a23141e41444b0
-- replaces: 20261117100016_session_titles_backfill.up.sql sha256:9e706c3e9cbc59224300ee571da2f12cb8e9c0114347523c74cf57100a6cf329
-- replaces: 20261117100016_session_titles_backfill.up.sql sha256:359e4c142db455a1cc4b1fc5879018f6210f68a39c787ac69f424a18687d3fea
-- replaces: 20261117100016_session_titles_backfill.up.sql sha256:107e1c15b5c4ad8dd9ff0a36e3d07948142d5c4459ba0bf1f58c8f5d5c99e7c8
-- replaces: 20261117100016_session_titles_backfill.up.sql sha256:ca5ba8caaa69a3183d2374747b2d4d5254ed28b579a1aae69675cba14a8eb27f
create table session_titles_backfill (
  singleton boolean primary key default true check (singleton),
  session_id text not null default ''
);
insert into session_titles_backfill default values;
