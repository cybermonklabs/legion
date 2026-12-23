-- 0132_component_facts.up.sql
-- replaces: 0132_component_facts.up.sql sha256:b3e2392f533a719db440f2f0c505038fc8fab05f89ce9d9087fff8943dc9aff2
--
-- When a component was made and last changed (its graph node's made_at and changed_at). Every
-- import deletes a source's components and inserts them again (architecture/importer.go), so no
-- components row keeps a time; component_facts does, keyed as components are. digest is the SHA-256
-- of the component's own fields at its last recorded change, which tells the importer whether an
-- import changed it.
--
-- No foreign key reaches components: its rows are deleted and inserted again on every import,
-- which a cascade would carry into these rows. A component that no source projects any more loses
-- its row to architecture.DeleteOrphanComponentFacts instead, which every import and every delete
-- of a source runs. The key to projects cascades as components' own does, so the rows go
-- with their project.
--
-- Every component already stored gets a row with all three null: when it was made or last changed
-- was never recorded. Reads components (ACCESS SHARE) and writes only the table it creates; the key
-- to projects takes SHARE ROW EXCLUSIVE on projects for the catalog change.
--
-- `component_facts` is keyed on `(project_key, id)`; `refs.loadComponentNodes` reads the recorded
-- times. It refuses and rewrites no existing row.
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
