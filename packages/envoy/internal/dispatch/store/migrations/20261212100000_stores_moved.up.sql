-- The boot moves the priority and workflow stores after migrations and before listening.
-- This migration creates its empty progress table and the three supertags with their attributes.
--
-- One. The move's record, `stores_moved_seqs`: one row for each tuple the move has copied into
-- graph_tuples, named by the store it came from (`priority` or `workflow`) and the seq it held
-- there. A batch of the move writes its tuples and their rows here in one transaction, so a move
-- that stops after any batch leaves no tuple a later move copies again. The table is created
-- empty, and the move drops it once the store holds every row. It is created `if not exists`
-- only because cmd/dispatch's TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt runs each
-- type migration a second time over the store the first run left (runTypeMigrationsAgain); the
-- runner applies a version once.
--
-- Two. The type nodes of the three kinds the move brings into the store: the supertag nodes
-- `priority`, `step` and `plan`, and an attribute node for each attribute the kind's writer
-- states that is no base attribute (graphstore.IsBaseAttribute: visibility, state, project and
-- parties), each tied to its supertag by an `attribute_of` tuple. None of the three declares a
-- block type: no document holds a block of one, so the block schema the server installs reads
-- past them and its version does not move. Each attribute node carries what a type migration gives
-- an attribute of a type that declares no block type, as 20261116123354 gives a lens's: its kind,
-- its name, its store name, which is its own name since none is a base attribute, and its
-- position among its type's attributes. The kind is that of the value the node row holds: `string`
-- and `timestamp` as the lens catalogue's, `integer` for a whole number the row holds as a JSON
-- number, and `json` for a plan's tasks, a JSON list the row holds as itself and its value tuple
-- as that JSON's text.
--
--   - A priority (internal/dispatch/prioritystore, its four attributes a person writes): title,
--     description, owner and rank, each text.
--   - A run of a step (internal/dispatch/workflowstore, workflowstore.go and write.go): the
--     seventeen attributes beside its project, in the order the package declares them - issue,
--     generation, task, step (its place), kind, role, type, agent, session, model, started_at,
--     ended_at, result, returned_to, report, and a retro's rating and rating_reason.
--   - A plan (workflowstore, plans.go): the six beside its project - issue, generation, source,
--     artifact_id, version and tasks.
--
-- Each statement writes fewer than 1,000 literal rows. No source row is copied by a migration.
-- Every type row has a fixed stamp and a system writer; no event is recorded.
--
-- It writes the graph as a graph-writing migration above the transaction protocol's foundation
-- (20261210183000_graph_transaction_protocol) writes it, and only so. Its first statement names its
-- own file, and its second opens its one graph transaction, with the writer of kind `migration`
-- and service `migration:20261212100000_stores_moved.up.sql`, no document, and every node it writes
-- or appends from declared: the 37 nodes below, whose heads the open holds. The node rows are
-- literal rows. Every tuple is appended by graph_tx_append_tuples, one call for each node, 244 in
-- all. The file ends by sealing the transaction and firing its close. Both budgets, 37 heads and
-- 244 tuples, are within the protocol's 1,000 each.
--
-- graph_tx_append_tuples dates each tuple at the moment of its append (clock_timestamp()) and signs
-- it with this migration's writer, {"kind": "migration", "id":
-- "migration:20261212100000_stores_moved.up.sql"}, under source_event 0. So a node's tuples are
-- dated at the migration's run and signed by the migration, not at its row's made_at by its
-- made_by.
--
-- The insert into graph_nodes takes `on conflict do nothing`, untargeted, the one conflict clause
-- the migration reader admits, so a database that already holds one of the three supertags, or one
-- of their attribute nodes, takes the migration and keeps the row it holds. The runner applies each
-- version once and records it, so nothing else here guards a second run: the tuples carry the
-- sentinel, which no repeat key of graph_tuples drops. The triggers of 20261109051232 announce the
-- supertag and attribute rows once, at commit, and the server installs the block schema those nodes
-- build, which is the one it installed before.

select set_config('dispatch.migration_file', '20261212100000_stores_moved.up.sql', true);

select graph_tx_open('{"kind":"migration","service":"migration:20261212100000_stores_moved.up.sql"}'::jsonb,
  '{}'::text[], '{}'::text[],
  '{supertag,supertag,supertag,
    attribute,attribute,attribute,attribute,
    attribute,attribute,attribute,attribute,attribute,attribute,attribute,attribute,attribute,
    attribute,attribute,attribute,attribute,attribute,attribute,attribute,attribute,
    attribute,attribute,attribute,attribute,attribute,attribute,
    attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[],
  '{priority,step,plan,
    priority/title,priority/description,priority/owner,priority/rank,
    step/issue,step/generation,step/task,step/step,step/kind,step/role,step/type,step/agent,step/session,
    step/model,step/started_at,step/ended_at,step/result,step/returned_to,step/report,step/rating,step/rating_reason,
    plan/issue,plan/generation,plan/source,plan/artifact_id,plan/version,plan/tasks,
    step/set_model,step/answers,step/experiment,step/variant,step/start_commit,step/end_commit,step/fix_check}'::text[]);

create table if not exists stores_moved_seqs (
  store text not null check (store in ('priority', 'workflow')),
  seq bigint not null,
  primary key (store, seq)
);

-- The nodes: the three supertags, then the attribute nodes of each, in their positions. Every node
-- is project-visible and live, in no project and between no parties.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values
  ('supertag', 'priority', 'supertag', 'project', 'live', '{}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('supertag', 'step', 'supertag', 'project', 'live', '{}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('supertag', 'plan', 'supertag', 'project', 'live', '{}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'priority/title', 'attribute', 'project', 'live', '{"kind": "string", "name": "title", "store_name": "title", "position": 0}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'priority/description', 'attribute', 'project', 'live', '{"kind": "string", "name": "description", "store_name": "description", "position": 1}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'priority/owner', 'attribute', 'project', 'live', '{"kind": "string", "name": "owner", "store_name": "owner", "position": 2}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'priority/rank', 'attribute', 'project', 'live', '{"kind": "string", "name": "rank", "store_name": "rank", "position": 3}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/issue', 'attribute', 'project', 'live', '{"kind": "string", "name": "issue", "store_name": "issue", "position": 0}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/generation', 'attribute', 'project', 'live', '{"kind": "integer", "name": "generation", "store_name": "generation", "position": 1}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/task', 'attribute', 'project', 'live', '{"kind": "string", "name": "task", "store_name": "task", "position": 2}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/step', 'attribute', 'project', 'live', '{"kind": "integer", "name": "step", "store_name": "step", "position": 3}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/kind', 'attribute', 'project', 'live', '{"kind": "string", "name": "kind", "store_name": "kind", "position": 4}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/role', 'attribute', 'project', 'live', '{"kind": "string", "name": "role", "store_name": "role", "position": 5}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/type', 'attribute', 'project', 'live', '{"kind": "string", "name": "type", "store_name": "type", "position": 6}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/agent', 'attribute', 'project', 'live', '{"kind": "string", "name": "agent", "store_name": "agent", "position": 7}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/session', 'attribute', 'project', 'live', '{"kind": "string", "name": "session", "store_name": "session", "position": 8}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/model', 'attribute', 'project', 'live', '{"kind": "string", "name": "model", "store_name": "model", "position": 9}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/started_at', 'attribute', 'project', 'live', '{"kind": "timestamp", "name": "started_at", "store_name": "started_at", "position": 10}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/ended_at', 'attribute', 'project', 'live', '{"kind": "timestamp", "name": "ended_at", "store_name": "ended_at", "position": 11}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/result', 'attribute', 'project', 'live', '{"kind": "string", "name": "result", "store_name": "result", "position": 12}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/returned_to', 'attribute', 'project', 'live', '{"kind": "integer", "name": "returned_to", "store_name": "returned_to", "position": 13}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/report', 'attribute', 'project', 'live', '{"kind": "string", "name": "report", "store_name": "report", "position": 14}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/rating', 'attribute', 'project', 'live', '{"kind": "integer", "name": "rating", "store_name": "rating", "position": 15}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'step/rating_reason', 'attribute', 'project', 'live', '{"kind": "string", "name": "rating_reason", "store_name": "rating_reason", "position": 16}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'plan/issue', 'attribute', 'project', 'live', '{"kind": "string", "name": "issue", "store_name": "issue", "position": 0}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'plan/generation', 'attribute', 'project', 'live', '{"kind": "integer", "name": "generation", "store_name": "generation", "position": 1}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'plan/source', 'attribute', 'project', 'live', '{"kind": "string", "name": "source", "store_name": "source", "position": 2}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'plan/artifact_id', 'attribute', 'project', 'live', '{"kind": "string", "name": "artifact_id", "store_name": "artifact_id", "position": 3}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'plan/version', 'attribute', 'project', 'live', '{"kind": "integer", "name": "version", "store_name": "version", "position": 4}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0),
  ('attribute', 'plan/tasks', 'attribute', 'project', 'live', '{"kind": "json", "name": "tasks", "store_name": "tasks", "position": 5}', '2026-11-23 13:43:18+00', '{"kind": "system", "id": "stores-moved"}', 0)
on conflict do nothing;

-- Each node's tuples, one append for each node: the two base attributes every node carries,
-- visibility and state; then, of an attribute node, its kind, its name and store name as
-- themselves, its position as that number's text, and the attribute_of tuple that ties it to its
-- type. A reader of the schema follows that last tuple, never the spelling of the node's id, so
-- without it a node is no attribute of any type.
select graph_tx_append_tuples('{supertag,supertag}'::text[], '{priority,priority}'::text[],
  '{visibility,state}'::text[], '{value,value}'::text[], '{project,live}'::text[], '{true,true}'::boolean[]);
select graph_tx_append_tuples('{supertag,supertag}'::text[], '{step,step}'::text[],
  '{visibility,state}'::text[], '{value,value}'::text[], '{project,live}'::text[], '{true,true}'::boolean[]);
select graph_tx_append_tuples('{supertag,supertag}'::text[], '{plan,plan}'::text[],
  '{visibility,state}'::text[], '{value,value}'::text[], '{project,live}'::text[], '{true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{priority/title,priority/title,priority/title,priority/title,priority/title,priority/title,priority/title}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,title,title,0,priority}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{priority/description,priority/description,priority/description,priority/description,priority/description,priority/description,priority/description}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,description,description,1,priority}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{priority/owner,priority/owner,priority/owner,priority/owner,priority/owner,priority/owner,priority/owner}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,owner,owner,2,priority}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{priority/rank,priority/rank,priority/rank,priority/rank,priority/rank,priority/rank,priority/rank}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,rank,rank,3,priority}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/issue,step/issue,step/issue,step/issue,step/issue,step/issue,step/issue}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,issue,issue,0,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/generation,step/generation,step/generation,step/generation,step/generation,step/generation,step/generation}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,integer,generation,generation,1,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/task,step/task,step/task,step/task,step/task,step/task,step/task}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,task,task,2,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/step,step/step,step/step,step/step,step/step,step/step,step/step}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,integer,step,step,3,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/kind,step/kind,step/kind,step/kind,step/kind,step/kind,step/kind}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,kind,kind,4,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/role,step/role,step/role,step/role,step/role,step/role,step/role}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,role,role,5,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/type,step/type,step/type,step/type,step/type,step/type,step/type}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,type,type,6,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/agent,step/agent,step/agent,step/agent,step/agent,step/agent,step/agent}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,agent,agent,7,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/session,step/session,step/session,step/session,step/session,step/session,step/session}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,session,session,8,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/model,step/model,step/model,step/model,step/model,step/model,step/model}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,model,model,9,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/started_at,step/started_at,step/started_at,step/started_at,step/started_at,step/started_at,step/started_at}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,timestamp,started_at,started_at,10,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/ended_at,step/ended_at,step/ended_at,step/ended_at,step/ended_at,step/ended_at,step/ended_at}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,timestamp,ended_at,ended_at,11,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/result,step/result,step/result,step/result,step/result,step/result,step/result}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,result,result,12,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/returned_to,step/returned_to,step/returned_to,step/returned_to,step/returned_to,step/returned_to,step/returned_to}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,integer,returned_to,returned_to,13,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/report,step/report,step/report,step/report,step/report,step/report,step/report}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,report,report,14,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/rating,step/rating,step/rating,step/rating,step/rating,step/rating,step/rating}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,integer,rating,rating,15,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/rating_reason,step/rating_reason,step/rating_reason,step/rating_reason,step/rating_reason,step/rating_reason,step/rating_reason}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,rating_reason,rating_reason,16,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{plan/issue,plan/issue,plan/issue,plan/issue,plan/issue,plan/issue,plan/issue}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,issue,issue,0,plan}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{plan/generation,plan/generation,plan/generation,plan/generation,plan/generation,plan/generation,plan/generation}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,integer,generation,generation,1,plan}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{plan/source,plan/source,plan/source,plan/source,plan/source,plan/source,plan/source}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,source,source,2,plan}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{plan/artifact_id,plan/artifact_id,plan/artifact_id,plan/artifact_id,plan/artifact_id,plan/artifact_id,plan/artifact_id}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,artifact_id,artifact_id,3,plan}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{plan/version,plan/version,plan/version,plan/version,plan/version,plan/version,plan/version}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,integer,version,version,4,plan}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{plan/tasks,plan/tasks,plan/tasks,plan/tasks,plan/tasks,plan/tasks,plan/tasks}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,json,tasks,tasks,5,plan}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);

-- Run fields added to the workflow writer since the original type seed.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values
  ('attribute', 'step/set_model', 'attribute', 'project', 'live', '{"kind":"string","name":"set_model","store_name":"set_model","position":17}', '2026-11-23 13:43:18+00', '{"kind":"system","id":"stores-moved"}', 0),
  ('attribute', 'step/answers', 'attribute', 'project', 'live', '{"kind":"json","name":"answers","store_name":"answers","position":18}', '2026-11-23 13:43:18+00', '{"kind":"system","id":"stores-moved"}', 0),
  ('attribute', 'step/experiment', 'attribute', 'project', 'live', '{"kind":"string","name":"experiment","store_name":"experiment","position":19}', '2026-11-23 13:43:18+00', '{"kind":"system","id":"stores-moved"}', 0),
  ('attribute', 'step/variant', 'attribute', 'project', 'live', '{"kind":"string","name":"variant","store_name":"variant","position":20}', '2026-11-23 13:43:18+00', '{"kind":"system","id":"stores-moved"}', 0),
  ('attribute', 'step/start_commit', 'attribute', 'project', 'live', '{"kind":"string","name":"start_commit","store_name":"start_commit","position":21}', '2026-11-23 13:43:18+00', '{"kind":"system","id":"stores-moved"}', 0),
  ('attribute', 'step/end_commit', 'attribute', 'project', 'live', '{"kind":"string","name":"end_commit","store_name":"end_commit","position":22}', '2026-11-23 13:43:18+00', '{"kind":"system","id":"stores-moved"}', 0),
  ('attribute', 'step/fix_check', 'attribute', 'project', 'live', '{"kind":"string","name":"fix_check","store_name":"fix_check","position":23}', '2026-11-23 13:43:18+00', '{"kind":"system","id":"stores-moved"}', 0)
on conflict do nothing;

-- Their tuples, one append for each node, as above.
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/set_model,step/set_model,step/set_model,step/set_model,step/set_model,step/set_model,step/set_model}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,set_model,set_model,17,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/answers,step/answers,step/answers,step/answers,step/answers,step/answers,step/answers}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,json,answers,answers,18,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/experiment,step/experiment,step/experiment,step/experiment,step/experiment,step/experiment,step/experiment}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,experiment,experiment,19,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/variant,step/variant,step/variant,step/variant,step/variant,step/variant,step/variant}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,variant,variant,20,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/start_commit,step/start_commit,step/start_commit,step/start_commit,step/start_commit,step/start_commit,step/start_commit}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,start_commit,start_commit,21,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/end_commit,step/end_commit,step/end_commit,step/end_commit,step/end_commit,step/end_commit,step/end_commit}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,end_commit,end_commit,22,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);
select graph_tx_append_tuples('{attribute,attribute,attribute,attribute,attribute,attribute,attribute}'::text[], '{step/fix_check,step/fix_check,step/fix_check,step/fix_check,step/fix_check,step/fix_check,step/fix_check}'::text[],
  '{visibility,state,kind,name,store_name,position,attribute_of}'::text[], '{value,value,value,value,value,value,supertag}'::text[], '{project,live,string,fix_check,fix_check,23,step}'::text[], '{true,true,true,true,true,true,true}'::boolean[]);

select graph_tx_seal();
set constraints graph_transactions_close immediate;
