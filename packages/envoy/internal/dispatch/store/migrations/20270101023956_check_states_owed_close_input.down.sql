-- Drops the close-inputs marks and their column. Run it only once no process serves a build that writes close_input.
alter table check_states_owed drop column close_input;
