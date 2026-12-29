-- replaces: 0091_artifacts_project_documents.up.sql sha256:c76fbf221bc7b5c7defc0a0dd553212f33161f75cb375898bd03209475f3c469
-- replaces: 0091_artifacts_project_documents.up.sql sha256:a8ed1837342302711ffed52bdf6220a26aed8e1fc3c912b392d905dfc366a7a0
-- replaces: 0091_artifacts_project_documents.up.sql sha256:cfbc359b53e06cae8c3a12d19e4bd1714f3bc28a18e1b8b2a763578f99a31e19
create index artifacts_project_documents
  on artifacts (project_key)
  where issue_key is null and session_id is null;
