-- 20261227063659_check_states_attribution_publication.down.sql

drop trigger check_states_owe_attribution_publication on check_state_serials;
drop function check_states_owe_attribution_publication();
alter table check_state_serials drop column attribution_serial;

delete from schema_migrations where version = 20261227063659;
