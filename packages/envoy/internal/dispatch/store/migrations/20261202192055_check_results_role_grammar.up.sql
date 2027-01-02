-- replaces: 20261202192055_check_results_role_grammar.up.sql sha256:95d87f5fa83077cfb92c29667f34b69cf99f49c3ac999791f067668645c43d65
-- replaces: 20261202192055_check_results_role_grammar.up.sql sha256:dc6e16efa1a95d93b24d72574308ca212f5535c76e8cc77a796436c2326aa17f
alter table check_results
  drop constraint check_results_role_check,
  add constraint check_results_role_check
    check (role = '' or (role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'controller')) not valid;
