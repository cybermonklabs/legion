set local lock_timeout = '500ms';

create or replace trigger delivery_rank_finalization_inputs after insert on events
  for each row when (new.type = 'pull_request.finalized' and new.payload @> '{"protected":true}')
  execute function delivery_rank_queue_inputs();
