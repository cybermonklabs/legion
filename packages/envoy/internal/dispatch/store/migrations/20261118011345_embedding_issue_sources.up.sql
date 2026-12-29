-- replaces: 20261118011345_embedding_issue_sources.up.sql sha256:a5e1cd09030079711ea32b44dc11aec72f6f8a2810e9d4bc67339b515869b5ff
-- replaces: 20261118011345_embedding_issue_sources.up.sql sha256:d4561f3bbc0ef7b5a922d4c1ddd6f90c1049a53831cc1d86525a7c31b2acaebd
-- replaces: 20261118011345_embedding_issue_sources.up.sql sha256:107526016755d4074da66544cf8fae3e424f43c0d1a2c8833a375fd131f76bbc
create table embedding_issue_sources (
  key text primary key,
  source text not null
);
