-- replaces: 0132_component_facts.up.sql sha256:b3e2392f533a719db440f2f0c505038fc8fab05f89ce9d9087fff8943dc9aff2
-- replaces: 0132_component_facts.up.sql sha256:7c6c326746cca2de08fd2fd77fface21f84eae48fc8bab30c6c78f9aee4126b7
-- replaces: 0132_component_facts.up.sql sha256:912d827f2956537b96dc4eaac51e63fdee95c4dcd9e80aa7cb524a0484844595
create table component_facts (
  project_key text not null references projects (key) on delete cascade,
  id text not null,
  made_at timestamptz,
  changed_at timestamptz,
  digest text,
  primary key (project_key, id)
);

insert into component_facts (project_key, id) select project_key, id from components;
