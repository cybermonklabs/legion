-- replaces: 20261117025901_comments_refs_forms_trigger.up.sql sha256:ec72e64e818c4376f6749e8f88d8491f4f13e8527794ca79698bd385f61bd665
-- replaces: 20261117025901_comments_refs_forms_trigger.up.sql sha256:15d17dcf17a46aaed55a3922f624414ec1b146f96de4b16aeccc4191484a2567
-- replaces: 20261117025901_comments_refs_forms_trigger.up.sql sha256:b6590b1cb68cbf3860a76d5614ca3ef968e93919f0ec75dca9e3eeceb69d7885
-- replaces: 20261117025901_comments_refs_forms_trigger.up.sql sha256:b4f2e5ae23aceee7ea62a17a6f38b0f728c2f101fdd8e2a39b05a31e5e73016c
create trigger comments_refs_forms_owed_insert after insert on comments
  for each row execute function refs_forms_owe('comment');
create trigger comments_refs_forms_owed_update
  after update of body, reply_to, anchor, artifact_id, ask_id, issue_key on comments
  for each row when (old.body is distinct from new.body
                     or old.reply_to is distinct from new.reply_to
                     or old.anchor->>'artifact_id' is distinct from new.anchor->>'artifact_id'
                     or old.artifact_id is distinct from new.artifact_id
                     or old.ask_id is distinct from new.ask_id
                     or old.issue_key is distinct from new.issue_key)
  execute function refs_forms_owe('comment');
