-- The revision changes with an issue's delivery-rank inputs, not every issue event.
set local lock_timeout = '500ms';
alter table issues add column rank_revision bigint not null default 0;
