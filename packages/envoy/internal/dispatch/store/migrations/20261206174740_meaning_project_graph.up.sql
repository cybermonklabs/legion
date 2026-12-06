-- 20261206174740_meaning_project_graph.up.sql — one HNSW graph per project and meaning kind, in a
-- table partitioned by project: the storage of INFRA-7302's meaning candidate 2, a measurement
-- candidate (dispatch://INFRA-7302/artifact/spec@v12, Design, "The meaning list under R2").
--
-- Why. R2: a row a reader may not read changes no result, count or order of that reader's search.
-- An HNSW walk is approximate, and where it reaches depends on every vector of its graph, so a
-- graph a reader walks may hold only rows that reader may read. meaning_project_graph holds the
-- vectors of the project-visible rows of embeddings, each in its own project's partition, and each
-- partition holds one HNSW index per meaning kind, partial on that kind, so a walk is of one
-- project's one kind. Every reader that walks a partition may read every row of it. Author-only
-- rows and rows of no project (an agent conversation's comments and asks) are in no partition: the
-- arms read them exactly (api/search.go, searchMeaningGraphCut).
--
-- The rows. One row per embeddings row of the five kinds the present meaning arms read (issue,
-- document_block, comment_block, ask_part, message_block) that holds a vector and whose owner
-- resolves to a project through embeddings_owner_project_key(kind, id). The embedding's project
-- label does not decide admission. Its node must not be reserved for its author
-- (graph_nodes.visibility, as refs.VisibleKind reads it). meaning_exact_rows holds the keys of
-- project-visible vectors whose owner resolves to no project. Author-only vectors are in neither
-- table and are read exactly for their author. The upkeep and fill are 20261206174741's.
--
-- The partitions. A project's partition is meaning_project_graph_<the key in lower case> (a key is
-- `^[A-Z][A-Z0-9]{1,9}$`, 0001_init.up.sql, so the name is a plain identifier of at most 32
-- characters), and its indexes are <partition>_<kind>, HNSW over vector_cosine_ops with
-- embeddings_cosine's build parameters, each partial on `kind = '<kind>'`, which every arm writes
-- as a literal so the planner proves it. meaning_project_graph_partition makes them: the table and
-- its five indexes apart, while it is empty, then attached to the parent, which takes SHARE UPDATE
-- EXCLUSIVE on the parent (a CREATE TABLE ... PARTITION OF would take ACCESS EXCLUSIVE, which every
-- search's read of the parent waits behind). It is idempotent: a partition that exists is left as
-- it is. A project's partition exists before the project's first row can arrive: the trigger on
-- projects makes it in the transaction that makes the project, and this migration makes one for
-- every project that exists, after the trigger, so no project made while it runs is missed (the
-- trigger's SHARE ROW EXCLUSIVE lock on projects holds every insert into projects until this
-- transaction commits).
--
-- What it locks. `create trigger` takes SHARE ROW EXCLUSIVE on projects, a small table, for the
-- catalog write. The partitions it makes for the existing projects lock only the new tables. It
-- reads no row of embeddings or graph_nodes and fills nothing: the rows already stored are
-- 20261206174741's fill function's, which no migration calls.
create table public.meaning_project_graph (
  project_key text not null,
  kind text not null check (kind in ('issue', 'document_block', 'comment_block', 'ask_part', 'message_block')),
  id text not null,
  model text,
  embedding vector(1536) not null,
  covers text[],
  primary key (kind, id, project_key)
) partition by list (project_key);

-- Ownerless vectors need an exact read, but finding them must not scan embeddings on every search.
create table public.meaning_exact_rows (
  kind text not null,
  id text not null,
  primary key (kind, id)
);

-- The fill commits bounded batches so its per-item advisory locks do not fill the shared lock table.
create table public.meaning_project_graph_fill_state (
  singleton boolean primary key default true check (singleton),
  last_kind text,
  last_id text,
  done boolean not null default false
);

-- meaning_project_graph_partition makes the partition of project p_project and its five HNSW
-- indexes, unless the partition exists, and answers it.
create function public.meaning_project_graph_partition(p_project text) returns regclass
language plpgsql as $$
declare
  v_partition text := 'meaning_project_graph_' || lower(p_project);
  v_kind text;
begin
  if to_regclass(format('public.%I', v_partition)) is not null then
    return to_regclass(format('public.%I', v_partition));
  end if;
  execute format('create table public.%I (like public.meaning_project_graph including defaults including constraints)', v_partition);
  foreach v_kind in array array['issue', 'document_block', 'comment_block', 'ask_part', 'message_block'] loop
    execute format('create index %I on public.%I using hnsw (embedding vector_cosine_ops) where kind = %L',
      v_partition || '_' || v_kind, v_partition, v_kind);
  end loop;
  execute format('alter table public.meaning_project_graph attach partition public.%I for values in (%L)', v_partition, p_project);
  return to_regclass(format('public.%I', v_partition));
end;
$$;

-- meaning_project_graph_project_made makes a new project's partition in the transaction that
-- makes the project.
create function public.meaning_project_graph_project_made() returns trigger
language plpgsql as $$
begin
  perform public.meaning_project_graph_partition(new.key);
  return null;
end;
$$;

create trigger meaning_project_graph_project_made after insert on public.projects
  for each row execute function public.meaning_project_graph_project_made();

select public.meaning_project_graph_partition(p.key) from public.projects p order by p.key;
