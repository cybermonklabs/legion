-- replaces: 20261130131130_pull_request_reads_owed_refusal.up.sql sha256:a39e371fedfb6609daa6ed8a9d15a64c2f5ee1b25332ed6e8c4ed932295f497b
-- replaces: 20261130131130_pull_request_reads_owed_refusal.up.sql sha256:8e5952b701297ac9b5eef096fd742fc235fd9d0d0819932537a34233f2a46c21
alter table pull_request_reads_owed add column refused_as text;
alter table pull_request_reads_owed add column refused_since timestamptz;

create index pull_request_reads_owed_repo_number on pull_request_reads_owed (lower(repo), number)
  where octet_length(repo) <= 1024;
create index pull_request_texts_messages_not_read on pull_request_texts (lower(repo))
  where commit_messages is null;
