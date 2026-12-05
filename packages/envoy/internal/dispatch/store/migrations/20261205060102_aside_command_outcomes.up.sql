-- Keep the original migration's identity: a database may already have applied it.
-- Expand its check for accepted Asides without scanning or rewriting existing rows.
alter table message_deliveries
  drop constraint message_deliveries_command_outcome_check,
  add constraint message_deliveries_command_outcome_check
    check ((command_outcome is null and command_outcome_at is null) or
           (command_outcome is not null and command_outcome in ('ran', 'refused', 'not_sent') and
            command_outcome_at is not null and accepted_at is not null and
            delivery in ('steer', 'aside'))) not valid;
