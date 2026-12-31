-- Substitute the project key.
update outbox set payload = payload - 'stalledMerges'
  where kind = 'controller_notice' and payload->>'kind' = 'tick'
    and issue = '<PROJECT>' and payload ? 'stalledMerges';
