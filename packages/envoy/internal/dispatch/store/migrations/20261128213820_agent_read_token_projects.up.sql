alter table agent_read_tokens add column projects text[] not null default '{}' check (cardinality(projects) <= 16);
