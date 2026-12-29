-- replaces: 20261217070053_check_states_unpublished.up.sql sha256:6ad6de30dff4ee5ff11c492cdc17afdeb9956cce7fc58158d9c8a8392d7b710d
-- replaces: 20261217070053_check_states_unpublished.up.sql sha256:363ade1282004e069238e957bbe80fa1a3378147c593a3b28c769791bb7651cf
-- squawk-ignore require-concurrent-index-creation
create index check_states_unpublished on check_states (issue_key) where event_seq = 0;
