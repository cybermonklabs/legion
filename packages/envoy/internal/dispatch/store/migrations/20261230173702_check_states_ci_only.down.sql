-- Run after every settler that reads ci_only has stopped.
alter table check_states_owed drop column ci_only;
