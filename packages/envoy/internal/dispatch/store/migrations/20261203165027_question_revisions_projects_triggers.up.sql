-- replaces: 20261203165027_question_revisions_projects_triggers.up.sql sha256:a3f8044a091803d251f8d153a17f83d110d489ccf053b774d46370a7a118c4d2
-- replaces: 20261203165027_question_revisions_projects_triggers.up.sql sha256:13e0484ddb87fd014d79e4da337353a618dd924e6ad40a4f934723b9ff952d1b
-- replaces: 20261203165027_question_revisions_projects_triggers.up.sql sha256:529d0cefcf4d3c036a62dd50b6c802285204ceebde2cacbdfd9cec2a17675a48
set local lock_timeout = '500ms';

create or replace trigger projects_question_revisions_changed after update on projects
  for each row when (old.owner is distinct from new.owner or old.visibility is distinct from new.visibility)
  execute function projects_question_revisions();
