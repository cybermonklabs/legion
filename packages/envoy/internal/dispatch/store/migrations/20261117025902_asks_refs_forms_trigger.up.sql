-- replaces: 20261117025902_asks_refs_forms_trigger.up.sql sha256:36f5a6665018459e49ccb41670cf84b3693a43d10e1929d5eef61c52fc9b965b
-- replaces: 20261117025902_asks_refs_forms_trigger.up.sql sha256:79c8b2ebfce67136eade6c2da29ae9928ce49ad82d9287af912a4a63055e59bb
-- replaces: 20261117025902_asks_refs_forms_trigger.up.sql sha256:d396dc1c42a8a12957140f17ba301e754c17ccbf0a480dff998a9827111a0718
create trigger asks_refs_forms_owed_insert after insert on asks
  for each row execute function refs_forms_owe('ask');
create trigger asks_refs_forms_owed_update
  after update of question, options, answer, anchor, block_artifact_id, artifact_id, issue_key on asks
  for each row when (old.question is distinct from new.question
                     or old.options is distinct from new.options
                     or old.answer is distinct from new.answer
                     or old.anchor->>'artifact_id' is distinct from new.anchor->>'artifact_id'
                     or old.block_artifact_id is distinct from new.block_artifact_id
                     or old.artifact_id is distinct from new.artifact_id
                     or old.issue_key is distinct from new.issue_key)
  execute function refs_forms_owe('ask');
