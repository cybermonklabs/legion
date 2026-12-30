-- replaces: 20261128161114_check_results_no_role.up.sql sha256:ab3543891b62dc087f77a1c1d36dd21a31db5e667d94120948043aadfffb8dba
-- replaces: 20261128161114_check_results_no_role.up.sql sha256:cf5dbd8c4487f1d6ae21e83beb68db8965616e75a77d608730c6711edf68e09d
-- replaces: 20261128161114_check_results_no_role.up.sql sha256:db775c53ac2effd8e3ac29ccb3412f9665cda388f93a44b098f0700d04ab0bd8
-- Rolling back past this migration is an image rollback alone while no row carries the role '';
-- once one does, an earlier build reads such a row and prints its role as empty, and the check has
-- to stay as this migration leaves it: putting the narrower one back refuses those rows.
alter table check_results
  drop constraint check_results_role_check,
  add constraint check_results_role_check
    check (role = '' or role ~ '^[a-z-]{1,32}$') not valid;
