-- An approval can change which check text counts without updating the block index.
create trigger check_states_owe_verification_approval after insert on artifact_reviews
  for each row when (new.state = 'approved')
  execute function check_states_owe_check_block();
