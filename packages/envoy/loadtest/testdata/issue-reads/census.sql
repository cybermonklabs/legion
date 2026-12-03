-- census.sql: the sizes of production's issues and documents that the INFRA-7290 load test seeds
-- (plan task 6 step 1, decision P2). Read-only SQL for psql; it names no production key: every
-- key, project, session, slug, filename and artifact id is a psql variable.
--
-- One run answers one part, chosen by -v part=..., in one read-only transaction whose one
-- statement of the part runs under statement_timeout 30s and lock_timeout 1s. Each answer is
-- one JSON object per line (psql -At). census.sh runs every part batch by batch and is the way
-- to run it; a single part by hand:
--
--   psql "$DSN" -X -q -At -v ON_ERROR_STOP=1 -v part=issues -v keys='["KEY-1","KEY-2"]' -f census.sql
--
-- part=issues     -v keys='<JSON array of issue keys>'                         one line per key
-- part=artifacts  -v targets='<JSON array of targets>'                         one line per target
--                 a target is {"owner_kind":"issue"|"project"|"session","owner":"<key or session id>",
--                 "ref":"<slug or filename as the line spelled it>","versions":[<numbers>]}
--                 or {"id":"<artifact uuid>","versions":[<numbers>]}
-- part=project    -v project='<key>' -v after_created_at='' -v after_id='' -v page=500
--                 one line per page of the project's membership, with the cursor of the next
-- part=session    -v session='<session id>' -v after_created_at='' -v after_id='' -v page=500
-- part=bytes      -v ids='<JSON array of artifact uuids>'                      one line per batch
-- part=largest    -v after= -v batch=500   (after is empty for the first batch, else the previous
--                 line's last_key) one line per batch of issues in key order, with its largest
--                 of each dimension
--
-- Batching (each batch is one statement, so each is under the login's 30 s on its own): issues
-- by keys, 10 a statement; artifact targets 100 a statement; a project's or a session's
-- membership by pages of 500 artifacts in (created_at, id) order; bytes by 200 artifact ids; the
-- largest issues by 500 issues in key order. Every read of artifact_versions (about 45 GiB in
-- production) is keyed on one artifact id through artifact_versions_artifact_id_number_key,
-- under an artifact the batch itself names: reached through an index of artifacts, but for a
-- project's membership, which reads artifacts (not artifact_versions) by the server's own filter,
-- project_key, that no index of artifacts holds for an issue's artifact. So a statement's work
-- is the batch's own versions and never the table's; census.sh halves a batch whose statement
-- fails (the timeout among the causes) and runs the halves.
--
-- Sizes read no stored bytes: octet_length of a text or bytea column is its untoasted length,
-- which Postgres reads from the value's header (toast_raw_datum_size) without fetching the value
-- from the TOAST table. A version's served size is what getArtifactVersion serves
-- (serveArtifactVersion, D/api/artifacts.go): a document's version that stores Markdown is served
-- as that Markdown, its octet_length; any other version is served as bytes by serveFileVersion
-- (D/api/artifact_files.go): the row's content where it holds one (its length is the
-- Content-Length), else the object named by sha256, whose Content-Length is the row's size.
--
-- The production login cannot read agent_tokens.token_hash or people.refresh_token; no part
-- reads either table.

\if :{?part}
\else
\warn 'census.sql: set -v part=issues|artifacts|project|session|bytes|largest and that part''s variables (see the header)'
\quit
\endif

begin;
set transaction read only;
set local statement_timeout = '30s';
set local lock_timeout = '1s';
set local jit = off;

select :'part' = 'issues' as census_issues,
       :'part' = 'artifacts' as census_artifacts,
       :'part' = 'project' as census_project,
       :'part' = 'session' as census_session,
       :'part' = 'bytes' as census_bytes,
       :'part' = 'largest' as census_largest
\gset
-- Every line carries the settings its statement ran under, so an answer shows it was read in a
-- read-only transaction under the login's timeouts.
\set census_transaction 'jsonb_build_object(''read_only'', current_setting(''transaction_read_only''), ''statement_timeout'', current_setting(''statement_timeout''), ''lock_timeout'', current_setting(''lock_timeout''))'

\if :census_issues
-- Part 1: one line per issue key. Mirrors, field by field:
--   documents, files, images: the issue's artifacts by kind (artifacts_issue_key), as the v1
--     issue read lists them (readIssueParts' artifacts, D/api/issue_queries.go);
--   versions, sizes: each artifact's versions by artifact_versions_artifact_id_number_key, each
--     version's served size as the header says (serveArtifactVersion, serveFileVersion);
--   children, subtree: issueChildrenStatement (D/api/issue_queries.go), the child_of link
--     issues.parent_key walked to parentDepthCap (refs.IssueDepthCap, 32);
--   asks by state: askNodeStateOf (D/api/ask_rows.go), the state listIssueAsksQueryOpen and its
--     siblings pick by (D/api/asks.go);
--   comments: issueCommentCountStatement (D/api/issue_queries.go);
--   blocks: issueBlocksStatement (D/api/issue_queries.go);
--   claim: issueClaimColumns read by claimScan.resolve (D/api/issue_queries.go), session or not
--     as issueClaimSession (D/api/issue_claim.go) tells them apart;
--   routed: read.Route, issues.route not null (getIssue, D/api/issue_queries.go);
--   backlinks: the arms of backlinkCountSQL for toKind issue (D/refs/backlink_counts.go), each
--     arm apart, with no visibility predicate (an all-seeing reader), and the arms the shape of
--     seed-issue-shape (Shape, D/cmd/seed-issue-shape/seed_test.go) holds, as
--     c-cause-infra-481.json holds them; see the backlink_arms comment below.
with recursive
target as (
	select k.ord, k.key
	from jsonb_array_elements_text(:'keys'::jsonb) with ordinality as k (key, ord)
),
issue as (
	select t.ord, t.key, i.key is not null as found, i.created_at, i.route is not null as routed,
	       case when i.claimed_by is null or i.claimed_at is null then 'none'
	            when i.claimed_by->>'kind' = 'session' then 'session'
	            else 'person' end as claim_kind,
	       case when i.claimed_by is not null and i.claimed_at is not null then i.claimed_by->>'kind' end as claim_actor_kind
	from target t
	-- Every read keyed on the batch's own keys is a lateral that ends in offset 0, which keeps
	-- the planner from merging it into a join it could answer with a scan of the whole table: it
	-- runs once for each key (or artifact) through that key's index.
	left join lateral (select i.* from issues i where i.key = t.key offset 0) i on true
),
-- Each artifact the issue owns and its versions: one probe of artifacts_issue_key, then one
-- read of artifact_versions_artifact_id_number_key per artifact.
artifact as (
	select i.key as issue_key, a.id, a.kind, s.versions, s.md_versions, s.md_bytes, s.bin_versions, s.bin_bytes
	from issue i
	cross join lateral (select a.id, a.kind from artifacts a where a.issue_key = i.key offset 0) a
	cross join lateral (
		select count(*) as versions,
		       count(*) filter (where vv.md) as md_versions,
		       coalesce(sum(vv.bytes) filter (where vv.md), 0) as md_bytes,
		       count(*) filter (where not vv.md) as bin_versions,
		       coalesce(sum(vv.bytes) filter (where not vv.md), 0) as bin_bytes
		from (
			select a.kind = 'doc' and v.markdown is not null as md,
			       (case when a.kind = 'doc' and v.markdown is not null then octet_length(v.markdown)
			             when v.content is not null then octet_length(v.content)
			             else v.size end)::bigint as bytes
			from artifact_versions v
			where v.artifact_id = a.id
		) vv
	) s
),
-- issueChildrenStatement's walk: the children by issues_parent_key, their children, to depth 32.
walk (root, key, depth) as (
	select i.key, c.key, 1
	from issue i cross join lateral (select c.key from issues c where c.parent_key = i.key offset 0) c
	union
	select w.root, c.key, w.depth + 1
	from walk w cross join lateral (select c.key from issues c where c.parent_key = w.key offset 0) c
	where w.depth < 32
),
-- askNodeStateOf: the row's state where the row names no node, else the newest answer_state
-- tuple of the ask's node while it asserts, else open.
ask_state as (
	select i.key, st.state, count(*) as asks
	from issue i
	cross join lateral (select a.id, a.state, a.node_kind from asks a where a.issue_key = i.key offset 0) a
	cross join lateral (
		select case when a.node_kind is null then a.state else coalesce((
			select f.to_id from (
				select distinct on (gt.kind) gt.to_id, gt.asserted
				from graph_tuples gt
				where gt.from_kind = 'ask' and gt.from_id = a.id::text and gt.kind = 'answer_state' and gt.to_kind = 'value'
				order by gt.kind, gt.seq desc
			) f where f.asserted offset 0), 'open') end as state
	) st
	group by i.key, st.state
)
select jsonb_build_object(
	'part', 'issue',
	'transaction', :census_transaction,
	'key', i.key,
	'found', i.found,
	'created_at', i.created_at,
	-- Shape's own fields (seed_test.go), so a line's shape is a shape file of today's seed.
	'shape', jsonb_build_object(
		'source', 'census.sql at ' || now()::text,
		'docs', arts.docs, 'files', arts.files, 'images', arts.images,
		'versions', arts.versions,
		'largest_versions', coalesce(arts.largest_versions, '[]'::jsonb),
		'version_bytes', coalesce(round(arts.doc_md_bytes::numeric / nullif(arts.doc_md_versions, 0)), 0),
		'children', i_children.children,
		'blocked_issues', i_blocks.blocks,
		'open_asks', coalesce(asked.open, 0),
		'citing_documents', tuples.citing_documents,
		'block_relations', tuples.block_relations,
		'current_relations', relations.current_relations,
		'tuple_rows', tuples.tuple_rows,
		'document_mentions', mentions.document_mentions,
		'comments', jsonb_build_object('items', mentions.comment_items, 'links', links.comment_links),
		'messages', jsonb_build_object('items', mentions.message_items, 'links', links.message_links),
		'asks', jsonb_build_object('items', mentions.ask_items, 'links', links.ask_links)
	),
	'documents', jsonb_build_object(
		'count', arts.docs, 'versions', arts.doc_versions,
		'markdown_versions', arts.doc_md_versions,
		'mean_markdown_version_bytes', round(arts.doc_md_bytes::numeric / nullif(arts.doc_md_versions, 0)),
		-- a document's versions that store bytes (a file an upload made a document of), served as files
		'bytes_versions', arts.doc_bin_versions,
		'mean_bytes_version_bytes', round(arts.doc_bin_bytes::numeric / nullif(arts.doc_bin_versions, 0)),
		'without_versions', arts.docs_without_versions),
	'files', jsonb_build_object(
		'count', arts.files, 'versions', arts.file_versions,
		'mean_version_bytes', round(arts.file_bytes::numeric / nullif(arts.file_versions, 0)),
		'without_versions', arts.files_without_versions),
	'images', jsonb_build_object(
		'count', arts.images, 'versions', arts.image_versions,
		'mean_version_bytes', round(arts.image_bytes::numeric / nullif(arts.image_versions, 0)),
		'without_versions', arts.images_without_versions),
	'versions', arts.versions,
	'largest_versions', coalesce(arts.largest_versions, '[]'::jsonb),
	'version_bytes_total', arts.total_bytes,
	'children', i_children.children,
	'subtree', jsonb_build_object('depth', coalesce(sub.depth, 0), 'size', sub.size),
	'asks', jsonb_build_object(
		'open', coalesce(asked.open, 0), 'answered', coalesce(asked.answered, 0), 'resolved', coalesce(asked.resolved, 0),
		'all', coalesce(asked.all_asks, 0), 'by_state', coalesce(asked.by_state, '{}'::jsonb)),
	'comments', own.comments,
	'blocks', i_blocks.blocks,
	'claim', i.claim_kind,
	'claim_actor_kind', i.claim_actor_kind,
	'routed', i.routed,
	-- Every arm of backlinkCountSQL for an issue, counted as an all-seeing reader counts it:
	--   unheld_mentions   heldMentionsArm: refs into the issue from a kind of nodeKinds
	--                     (D/refs/visibility.go) that no block of the citing item holds
	--                     (heldByABlock, D/refs/graph.go);
	--   unnoded_block_refs the block_refs arm: block_refs rows that name no node, while
	--                     block_ref_listed holds;
	--   block_tuples      blockTupleArm: block relations into the issue whose newest tuple
	--                     asserts (currentRelations), listed, carried by their block_refs row
	--                     (blockRefCarries) and from a block node not gone (liveVisibleNode);
	--   comment_links, message_links, ask_links  the item arms: <kind>_block_refs rows at a
	--                     current block (itemBlockLinks, itemBlockCurrent);
	--   child_of, blocked_by, attached_to  the structural arms of backlinkArms["issue"].
	-- total is their sum: the issue read's referenced_by_count for a reader who sees every source.
	'backlink_arms', jsonb_build_object(
		'unheld_mentions', mentions.unheld_mentions,
		'unnoded_block_refs', unnoded.block_refs,
		'block_tuples', relations.counted_relations,
		'comment_links', links.comment_links,
		'message_links', links.message_links,
		'ask_links', links.ask_links,
		'child_of', i_children.children,
		'blocked_by', i_blocks.blocks,
		'attached_to', arts.artifacts,
		'total', mentions.unheld_mentions + unnoded.block_refs + relations.counted_relations
		         + links.comment_links + links.message_links + links.ask_links
		         + i_children.children + i_blocks.blocks + arts.artifacts),
	'artifact_ids', coalesce(arts.ids, '[]'::jsonb),
	'statement_ms', round(extract(epoch from clock_timestamp() - statement_timestamp()) * 1000)
)::text
from issue i
cross join lateral (
	select count(*) as artifacts,
	       count(*) filter (where a.kind = 'doc') as docs,
	       count(*) filter (where a.kind = 'file') as files,
	       count(*) filter (where a.kind = 'image') as images,
	       count(*) filter (where a.kind = 'doc' and a.versions = 0) as docs_without_versions,
	       count(*) filter (where a.kind = 'file' and a.versions = 0) as files_without_versions,
	       count(*) filter (where a.kind = 'image' and a.versions = 0) as images_without_versions,
	       coalesce(sum(a.versions), 0) as versions,
	       coalesce(sum(a.versions) filter (where a.kind = 'doc'), 0) as doc_versions,
	       coalesce(sum(a.md_versions) filter (where a.kind = 'doc'), 0) as doc_md_versions,
	       coalesce(sum(a.md_bytes) filter (where a.kind = 'doc'), 0) as doc_md_bytes,
	       coalesce(sum(a.bin_versions) filter (where a.kind = 'doc'), 0) as doc_bin_versions,
	       coalesce(sum(a.bin_bytes) filter (where a.kind = 'doc'), 0) as doc_bin_bytes,
	       coalesce(sum(a.versions) filter (where a.kind = 'file'), 0) as file_versions,
	       coalesce(sum(a.bin_bytes) filter (where a.kind = 'file'), 0) as file_bytes,
	       coalesce(sum(a.versions) filter (where a.kind = 'image'), 0) as image_versions,
	       coalesce(sum(a.bin_bytes) filter (where a.kind = 'image'), 0) as image_bytes,
	       coalesce(sum(a.md_bytes + a.bin_bytes), 0) as total_bytes,
	       (select jsonb_agg(d.versions order by d.versions desc)
	        from (select x.versions from artifact x where x.issue_key = i.key and x.kind = 'doc' and x.versions > 0
	              order by x.versions desc limit 5) d) as largest_versions,
	       jsonb_agg(a.id order by a.id) as ids
	from artifact a
	where a.issue_key = i.key
) arts
cross join lateral (select count(*) as children from issues c where c.parent_key = i.key) i_children
cross join lateral (select max(w.depth) as depth, count(distinct w.key) as size from walk w where w.root = i.key) sub
cross join lateral (select count(*) as blocks from issue_links l where l.target_key = i.key and l.kind = 'blocked_by') i_blocks
cross join lateral (select count(*) as comments from comments c where c.issue_key = i.key) own
left join lateral (
	select sum(s.asks) filter (where s.state = 'open') as open,
	       sum(s.asks) filter (where s.state = 'answered') as answered,
	       sum(s.asks) filter (where s.state = 'resolved') as resolved,
	       sum(s.asks) as all_asks,
	       jsonb_object_agg(coalesce(s.state, 'null'), s.asks) as by_state
	from ask_state s where s.key = i.key
) asked on true
-- Every tuple of a document block's relation into the issue (graph_tuples_as_of_in): the
-- relations, their tuples, and the documents whose blocks state them, a block's node id being
-- its document's ref_key, '#', its block id (D/refs/blocks.go).
cross join lateral (
	select count(*) as tuple_rows,
	       count(distinct (g.from_id, g.kind)) as block_relations,
	       count(distinct regexp_replace(g.from_id, '#[^#]*$', '')) as citing_documents
	from graph_tuples g
	where g.to_kind = 'issue' and g.to_id = i.key and g.from_kind = 'block'
	  and g.kind <> 'in_document' and g.kind <> 'part_of'
) tuples
-- blockTupleArm's read: the newest tuple of each relation (currentRelations), current where it
-- asserts, and counted where the arm's three tests hold of it too.
cross join lateral (
	select count(*) filter (where c.asserted) as current_relations,
	       count(*) filter (where c.asserted
	           and (c.kind = 'mentions' or block_ref_listed(block_pointer_targets(c.from_id, c.kind), c.to_id))
	           and exists (select 1 from block_refs projected
	                       where projected.node_kind = 'block' and projected.node_address = c.from_id
	                         and projected.kind = c.kind and projected.to_kind = c.to_kind and projected.to_id = c.to_id)
	           and exists (select 1 from graph_nodes live
	                       where live.kind = 'block' and live.id = c.from_id and live.state <> 'gone')) as counted_relations
	from (
		select distinct on (gt.to_id collate "C", gt.kind collate "C", gt.from_kind collate "C", gt.from_id collate "C")
		       gt.from_id, gt.kind, gt.to_kind, gt.to_id, gt.asserted
		from graph_tuples gt
		where gt.to_kind = 'issue' and gt.to_id = i.key and gt.from_kind = 'block'
		  and gt.kind <> 'in_document' and gt.kind <> 'part_of'
		order by gt.to_id collate "C", gt.kind collate "C", gt.from_kind collate "C", gt.from_id collate "C", gt.seq desc
	) c
) relations
-- The refs into the issue (refs_to), each held or not by a block of its item (heldByABlock):
-- the shape's document_mentions and items are the held ones, the count's mention arm the rest.
cross join lateral (
	select count(*) filter (where r.from_kind = 'artifact' and h.held) as document_mentions,
	       count(*) filter (where r.from_kind = 'comment' and h.held) as comment_items,
	       count(*) filter (where r.from_kind = 'message' and h.held) as message_items,
	       count(*) filter (where r.from_kind = 'ask' and h.held) as ask_items,
	       count(*) filter (where not h.held and r.from_kind = any (array['ask', 'ask_block', 'artifact', 'block', 'comment',
	           'comment_block', 'component', 'issue', 'message', 'message_block', 'page', 'person', 'role', 'session'])) as unheld_mentions
	from refs r
	cross join lateral (
		select r.kind = 'mentions' and (
			(r.from_kind = 'artifact' and exists (select 1 from block_refs b
				where b.to_kind = r.to_kind and b.to_id = r.to_id and b.artifact_id::text = r.from_id))
			or (r.from_kind = 'comment' and exists (select 1 from comment_block_refs b
				where b.to_kind = r.to_kind and b.to_id = r.to_id and b.comment_id::text = r.from_id))
			or (r.from_kind = 'message' and exists (select 1 from message_block_refs b
				where b.to_kind = r.to_kind and b.to_id = r.to_id and b.message_id::text = r.from_id))
			or (r.from_kind = 'ask' and exists (select 1 from ask_block_refs b
				where b.to_kind = r.to_kind and b.to_id = r.to_id and b.ask_id::text = r.from_id))) as held
	) h
	where r.to_kind = 'issue' and r.to_id = i.key
) mentions
cross join lateral (
	select count(*) as block_refs from block_refs r
	where r.to_kind = 'issue' and r.to_id = i.key
	  and (r.to_types is null or block_ref_listed(r.to_types, r.to_id)) and r.node_kind is null
) unnoded
cross join lateral (
	select (select count(*) from comment_block_refs r join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
	        where r.to_kind = 'issue' and r.to_id = i.key and b.position is not null) as comment_links,
	       (select count(*) from message_block_refs r join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
	        where r.to_kind = 'issue' and r.to_id = i.key and b.position is not null) as message_links,
	       (select count(*) from ask_block_refs r join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
	        where r.to_kind = 'issue' and r.to_id = i.key and b.position is not null) as ask_links
) links
order by i.ord;

\elif :census_artifacts
-- Part 2: one line per artifact target. Resolution mirrors the routes':
--   an issue's or a project's document: resolveDocumentReference (D/api/artifacts.go), the
--     artifact whose ref_key is <owner>/<ref> (loadArtifactByRefKey; refPrefix: the issue key or
--     the project key), else the one document (kind doc) of the owner whose filename is ref
--     (loadDocumentReferences: an issue's by issue_key, a project's by project_key with no
--     issue), two or more being refused as ambiguous;
--   a session's file: loadAgentArtifact (D/api/agent_artifacts.go), by ref_key
--     agent/<session>/<ref> alone, no filename;
--   an artifact id: loadArtifact by id (GET /api/v{1,2}/artifacts/{id}...).
-- Each version in the target's list and the newest: getArtifactVersion and serveArtifactVersion
-- (D/api/artifacts.go): Markdown where the artifact is a document and the version stores
-- Markdown, else bytes served by serveFileVersion (D/api/artifact_files.go) from the row's
-- content, or from the object its sha256 names where the row holds none; the mime is the row's,
-- application/octet-stream where it holds none (cmp.Or in serveFileVersion).
with target as (
	select e.ord, e.t as spec,
	       e.t->>'owner_kind' as owner_kind, e.t->>'owner' as owner, e.t->>'ref' as ref,
	       case when e.t ? 'id' and e.t->>'id' ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
	            then (e.t->>'id')::uuid end as id,
	       array(select n::int from jsonb_array_elements_text(coalesce(e.t->'versions', '[]'::jsonb)) n) as numbers
	from jsonb_array_elements(:'targets'::jsonb) with ordinality as e (t, ord)
),
by_slug as (
	select t.ord, a.id
	from target t
	join artifacts a on a.ref_key = (case t.owner_kind when 'session' then 'agent/' || t.owner else t.owner end) || '/' || t.ref
	where t.owner_kind in ('issue', 'project', 'session')
),
by_name as (
	select t.ord, array_agg(a.id order by a.created_at, a.id) as ids
	from target t
	join artifacts a on a.issue_key = t.owner and a.kind = 'doc' and a.name = t.ref
	where t.owner_kind = 'issue' and not exists (select 1 from by_slug s where s.ord = t.ord)
	group by t.ord
	union all
	select t.ord, array_agg(a.id order by a.created_at, a.id)
	from target t
	join artifacts a on a.project_key = t.owner and a.issue_key is null and a.session_id is null and a.kind = 'doc' and a.name = t.ref
	where t.owner_kind = 'project' and not exists (select 1 from by_slug s where s.ord = t.ord)
	group by t.ord
),
resolved as (
	select t.ord, t.spec, t.numbers, cardinality(n.ids) as filename_matches,
	       case when t.spec ? 'id' then 'id' when s.id is not null then 'slug' when cardinality(n.ids) = 1 then 'filename' end as resolved_by,
	       case when t.spec ? 'id' then t.id when s.id is not null then s.id when cardinality(n.ids) = 1 then n.ids[1] end as id
	from target t
	left join by_slug s on s.ord = t.ord
	left join by_name n on n.ord = t.ord
)
select jsonb_build_object(
	'part', 'artifact',
	'transaction', :census_transaction,
	'target', r.spec,
	'resolved_by', case when a.id is not null then r.resolved_by end,
	'miss', case when a.id is not null then null
	             when r.filename_matches > 1 then 'ambiguous: ' || r.filename_matches || ' documents have that filename'
	             else 'not found' end,
	'artifact', case when a.id is not null then jsonb_build_object(
		'id', a.id,
		'owner_kind', case when a.session_id is not null then 'session' when a.issue_key is not null then 'issue' else 'project' end,
		'owner_key', coalesce(a.session_id, a.issue_key, a.project_key),
		'project_key', a.project_key,
		'kind', a.kind, 'slug', a.slug, 'filename', a.name, 'is_primary', a.is_primary, 'role', a.role,
		'created_at', a.created_at,
		'versions', s.versions,
		'mean_version_bytes', round(s.bytes::numeric / nullif(s.versions, 0)),
		'version_bytes_total', s.bytes,
		'newest', s.newest) end,
	'version_reads', case when a.id is not null then (
		select coalesce(jsonb_agg(jsonb_build_object(
			'number', ns.number,
			'newest', ns.number = s.newest,
			'exists', v.id is not null,
			'representation', case when v.id is null then null
			                       when a.kind = 'doc' and v.markdown is not null then 'markdown' else 'bytes' end,
			'mime', case when v.id is null then null
			             when a.kind = 'doc' and v.markdown is not null then 'text/markdown'
			             else coalesce(nullif(v.mime, ''), 'application/octet-stream') end,
			'bytes', case when a.kind = 'doc' and v.markdown is not null then octet_length(v.markdown)
			              when v.content is not null then octet_length(v.content) else v.size end,
			'source', case when v.id is null then null
			               when a.kind = 'doc' and v.markdown is not null then 'row'
			               when v.content is not null then 'row'
			               when v.sha256 is not null then 'object' else 'none' end,
			'created_at', v.created_at) order by ns.number), '[]'::jsonb)
		from (select distinct x.number from unnest(r.numbers || s.newest) as x (number) where x.number is not null) ns
		left join artifact_versions v on v.artifact_id = a.id and v.number = ns.number) end,
	'statement_ms', round(extract(epoch from clock_timestamp() - statement_timestamp()) * 1000)
)::text
from resolved r
left join artifacts a on a.id = r.id
left join lateral (
	select count(*) as versions, max(v.number) as newest,
	       coalesce(sum(case when a.kind = 'doc' and v.markdown is not null then octet_length(v.markdown)
	                         when v.content is not null then octet_length(v.content) else v.size end), 0) as bytes
	from artifact_versions v where v.artifact_id = a.id
) s on a.id is not null
order by r.ord;

\elif :census_project
-- Part 3: a page of a project's membership as GET /api/v1/projects/{key}/artifacts answers it
-- (listProjectArtifacts, D/api/project_artifacts.go): every non-primary artifact whose
-- project_key is the project, whatever owns it, in (created_at, id) order. That filter is the
-- server's own; artifacts (not artifact_versions) is what it reads. Each member's versions by
-- artifact_versions_artifact_id_number_key. next is the cursor of the following page, null after
-- the last; members_total counts the whole membership on every page.
with page as (
	select a.*
	from artifacts a
	where a.project_key = :'project' and not a.is_primary
	  and (a.created_at, a.id) > (coalesce(nullif(:'after_created_at', '')::timestamptz, '-infinity'::timestamptz),
	                              coalesce(nullif(:'after_id', '')::uuid, '00000000-0000-0000-0000-000000000000'::uuid))
	order by a.created_at, a.id
	limit :page
),
member as (
	select p.*, s.versions, s.bytes, s.newest
	from page p
	cross join lateral (
		select count(*) as versions, max(v.number) as newest,
		       coalesce(sum(case when p.kind = 'doc' and v.markdown is not null then octet_length(v.markdown)
		                         when v.content is not null then octet_length(v.content) else v.size end), 0) as bytes
		from artifact_versions v where v.artifact_id = p.id
	) s
)
select jsonb_build_object(
	'part', 'project',
	'transaction', :census_transaction,
	'project', :'project',
	'found', exists (select 1 from projects pr where pr.key = :'project'),
	'after', case when :'after_id' <> '' then jsonb_build_object('created_at', :'after_created_at', 'id', :'after_id') end,
	'members_total', (select count(*) from artifacts a where a.project_key = :'project' and not a.is_primary),
	'members', coalesce((select jsonb_agg(jsonb_build_object(
		'id', m.id,
		'owner_kind', case when m.session_id is not null then 'session' when m.issue_key is not null then 'issue' else 'project' end,
		'owner_key', coalesce(m.session_id, m.issue_key, m.project_key),
		'kind', m.kind, 'slug', m.slug, 'filename', m.name, 'created_at', m.created_at,
		'versions', m.versions, 'mean_version_bytes', round(m.bytes::numeric / nullif(m.versions, 0)),
		'version_bytes_total', m.bytes, 'newest', m.newest) order by m.created_at, m.id) from member m), '[]'::jsonb),
	'next', (select case when count(*) = :page then jsonb_build_object('created_at', max(m.created_at), 'id',
	             (select m2.id from member m2 order by m2.created_at desc, m2.id desc limit 1)) end from member m),
	'statement_ms', round(extract(epoch from clock_timestamp() - statement_timestamp()) * 1000)
)::text;

\elif :census_session
-- Part 4: a page of a session's files and images, every one it owns, in created_at order
-- (artifacts_session_id, keyed (session_id, created_at)): the v2 list counts them all
-- (listAgentArtifactsV2) and the v1 list answers the newest agentArtifactsListMax (100) of them
-- with their versions (agentArtifactsSQL, order by created_at desc, id desc; D/api/
-- agent_artifacts.go): v1_rank is a member's place in that order, so v1_rank <= 100 is the v1
-- list. Each member's every version, with its served size, mime and source of bytes.
with page as (
	select a.*
	from artifacts a
	where a.session_id = :'session'
	  and (a.created_at, a.id) > (coalesce(nullif(:'after_created_at', '')::timestamptz, '-infinity'::timestamptz),
	                              coalesce(nullif(:'after_id', '')::uuid, '00000000-0000-0000-0000-000000000000'::uuid))
	order by a.created_at, a.id
	limit :page
),
member as (
	select p.*,
	       (select count(*) + 1 from artifacts n
	        where n.session_id = p.session_id and (n.created_at, n.id) > (p.created_at, p.id)) as v1_rank,
	       s.versions
	from page p
	cross join lateral (
		select coalesce(jsonb_agg(jsonb_build_object(
			'number', v.number,
			'representation', case when p.kind = 'doc' and v.markdown is not null then 'markdown' else 'bytes' end,
			'mime', case when p.kind = 'doc' and v.markdown is not null then 'text/markdown'
			             else coalesce(nullif(v.mime, ''), 'application/octet-stream') end,
			'bytes', case when p.kind = 'doc' and v.markdown is not null then octet_length(v.markdown)
			              when v.content is not null then octet_length(v.content) else v.size end,
			'source', case when p.kind = 'doc' and v.markdown is not null then 'row' when v.content is not null then 'row'
			               when v.sha256 is not null then 'object' else 'none' end) order by v.number), '[]'::jsonb) as versions
		from artifact_versions v where v.artifact_id = p.id
	) s
)
select jsonb_build_object(
	'part', 'session',
	'transaction', :census_transaction,
	'session', :'session',
	'after', case when :'after_id' <> '' then jsonb_build_object('created_at', :'after_created_at', 'id', :'after_id') end,
	'members_total', (select count(*) from artifacts a where a.session_id = :'session'),
	'members', coalesce((select jsonb_agg(jsonb_build_object(
		'id', m.id, 'kind', m.kind, 'slug', m.slug, 'filename', m.name, 'created_at', m.created_at,
		'v1_rank', m.v1_rank, 'versions', m.versions) order by m.created_at, m.id) from member m), '[]'::jsonb),
	'next', (select case when count(*) = :page then jsonb_build_object('created_at', max(m.created_at), 'id',
	             (select m2.id from member m2 order by m2.created_at desc, m2.id desc limit 1)) end from member m),
	'statement_ms', round(extract(epoch from clock_timestamp() - statement_timestamp()) * 1000)
)::text;

\elif :census_bytes
-- Part 5: the bytes of every version of a batch of artifacts, each version at its served size
-- (header), by representation and source. census.sh gives it every artifact the seed writes
-- for the targets (each issue's artifacts, each targeted artifact, each targeted project's and
-- session's membership), each id once, so the sum over its batches is the seed's bytes.
with target as (
	select distinct (x)::uuid as id from jsonb_array_elements_text(:'ids'::jsonb) x
),
version as (
	select (a.kind = 'doc' and v.markdown is not null) as md, v.content is not null as in_row,
	       (case when a.kind = 'doc' and v.markdown is not null then octet_length(v.markdown)
	             when v.content is not null then octet_length(v.content) else v.size end)::bigint as bytes
	from target t
	join artifacts a on a.id = t.id
	cross join lateral (select v.markdown, v.content, v.size from artifact_versions v where v.artifact_id = a.id offset 0) v
)
select jsonb_build_object(
	'part', 'bytes',
	'transaction', :census_transaction,
	'ids', (select count(*) from target),
	'artifacts_found', (select count(*) from target t join artifacts a on a.id = t.id),
	'versions', count(*),
	'bytes', coalesce(sum(bytes), 0),
	'markdown', jsonb_build_object('versions', count(*) filter (where md), 'bytes', coalesce(sum(bytes) filter (where md), 0)),
	'bytes_in_row', jsonb_build_object('versions', count(*) filter (where not md and in_row),
	                                   'bytes', coalesce(sum(bytes) filter (where not md and in_row), 0)),
	'bytes_in_object', jsonb_build_object('versions', count(*) filter (where not md and not in_row),
	                                      'bytes', coalesce(sum(bytes) filter (where not md and not in_row), 0)),
	'statement_ms', round(extract(epoch from clock_timestamp() - statement_timestamp()) * 1000)
)::text
from version;

\elif :census_largest
-- Part 6: one batch of issues in key order (issues_pkey, keys after :after), each counted on
-- R1's six dimensions, and the batch's three largest issues of each: documents (its artifacts
-- of kind doc, artifacts_issue_key; artifacts counts every kind), versions (one count of
-- artifact_versions_artifact_id_number_key per artifact), own comments
-- (issueCommentCountStatement), asks in all states (asks_issue_key), children (issues_parent_key)
-- and backlinks: the exact sum of part 1's backlink_arms (backlinkCountSQL's arms for an issue,
-- no visibility predicate), each arm keyed on the issue. census.sh runs the batches in order
-- with after the previous batch's last_key, and keeps the largest over all of them.
with batch as (
	select i.key from issues i where i.key > :'after' order by i.key limit :batch
),
counted as materialized (
	select b.key, d.documents, d.artifacts, ver.versions, own.comments, asked.asks, kids.children,
	       arms.unheld_mentions + arms.unnoded_block_refs + arms.block_tuples + arms.comment_links + arms.message_links
	       + arms.ask_links + kids.children + arms.blocked_by + d.artifacts as backlinks
	from batch b
	cross join lateral (select count(*) filter (where a.kind = 'doc') as documents, count(*) as artifacts
	                    from artifacts a where a.issue_key = b.key) d
	cross join lateral (select coalesce(sum(n.versions), 0) as versions
	                    from artifacts a
	                    cross join lateral (select count(*) as versions from artifact_versions v where v.artifact_id = a.id) n
	                    where a.issue_key = b.key) ver
	cross join lateral (select count(*) as comments from comments c where c.issue_key = b.key) own
	cross join lateral (select count(*) as asks from asks k where k.issue_key = b.key) asked
	cross join lateral (select count(*) as children from issues c where c.parent_key = b.key) kids
	cross join lateral (
		select
			(select count(*) from refs r
			 where r.to_kind = 'issue' and r.to_id = b.key
			   and r.from_kind = any (array['ask', 'ask_block', 'artifact', 'block', 'comment', 'comment_block', 'component',
			                                'issue', 'message', 'message_block', 'page', 'person', 'role', 'session'])
			   and not (r.kind = 'mentions' and (
			       (r.from_kind = 'artifact' and exists (select 1 from block_refs h
			           where h.to_kind = r.to_kind and h.to_id = r.to_id and h.artifact_id::text = r.from_id))
			       or (r.from_kind = 'comment' and exists (select 1 from comment_block_refs h
			           where h.to_kind = r.to_kind and h.to_id = r.to_id and h.comment_id::text = r.from_id))
			       or (r.from_kind = 'message' and exists (select 1 from message_block_refs h
			           where h.to_kind = r.to_kind and h.to_id = r.to_id and h.message_id::text = r.from_id))
			       or (r.from_kind = 'ask' and exists (select 1 from ask_block_refs h
			           where h.to_kind = r.to_kind and h.to_id = r.to_id and h.ask_id::text = r.from_id))))) as unheld_mentions,
			(select count(*) from block_refs r
			 where r.to_kind = 'issue' and r.to_id = b.key
			   and (r.to_types is null or block_ref_listed(r.to_types, r.to_id)) and r.node_kind is null) as unnoded_block_refs,
			(select count(*) from (
				select distinct on (gt.to_id collate "C", gt.kind collate "C", gt.from_kind collate "C", gt.from_id collate "C")
				       gt.from_id, gt.kind, gt.to_kind, gt.to_id, gt.asserted
				from graph_tuples gt
				where gt.to_kind = 'issue' and gt.to_id = b.key and gt.from_kind = 'block'
				  and gt.kind <> 'in_document' and gt.kind <> 'part_of'
				order by gt.to_id collate "C", gt.kind collate "C", gt.from_kind collate "C", gt.from_id collate "C", gt.seq desc
			) c
			 where c.asserted
			   and (c.kind = 'mentions' or block_ref_listed(block_pointer_targets(c.from_id, c.kind), c.to_id))
			   and exists (select 1 from block_refs projected
			               where projected.node_kind = 'block' and projected.node_address = c.from_id
			                 and projected.kind = c.kind and projected.to_kind = c.to_kind and projected.to_id = c.to_id)
			   and exists (select 1 from graph_nodes live
			               where live.kind = 'block' and live.id = c.from_id and live.state <> 'gone')) as block_tuples,
			(select count(*) from comment_block_refs r join comment_blocks cb on cb.comment_id = r.comment_id and cb.block_id = r.block_id
			 where r.to_kind = 'issue' and r.to_id = b.key and cb.position is not null) as comment_links,
			(select count(*) from message_block_refs r join message_blocks mb on mb.message_id = r.message_id and mb.block_id = r.block_id
			 where r.to_kind = 'issue' and r.to_id = b.key and mb.position is not null) as message_links,
			(select count(*) from ask_block_refs r join ask_blocks ab on ab.ask_id = r.ask_id and ab.block_id = r.block_id
			 where r.to_kind = 'issue' and r.to_id = b.key and ab.position is not null) as ask_links,
			(select count(*) from issue_links l where l.target_key = b.key and l.kind = 'blocked_by') as blocked_by
	) arms
)
select jsonb_build_object(
	'part', 'largest',
	'transaction', :census_transaction,
	'after', :'after',
	'issues', (select count(*) from counted),
	'last_key', (select c.key from counted c order by c.key desc limit 1),
	'documents', (select jsonb_agg(jsonb_build_object('key', x.key, 'count', x.documents) order by x.documents desc, x.key)
	              from (select c.key, c.documents from counted c order by c.documents desc, c.key limit 3) x),
	'artifacts', (select jsonb_agg(jsonb_build_object('key', x.key, 'count', x.artifacts) order by x.artifacts desc, x.key)
	              from (select c.key, c.artifacts from counted c order by c.artifacts desc, c.key limit 3) x),
	'versions', (select jsonb_agg(jsonb_build_object('key', x.key, 'count', x.versions) order by x.versions desc, x.key)
	             from (select c.key, c.versions from counted c order by c.versions desc, c.key limit 3) x),
	'comments', (select jsonb_agg(jsonb_build_object('key', x.key, 'count', x.comments) order by x.comments desc, x.key)
	             from (select c.key, c.comments from counted c order by c.comments desc, c.key limit 3) x),
	'asks', (select jsonb_agg(jsonb_build_object('key', x.key, 'count', x.asks) order by x.asks desc, x.key)
	         from (select c.key, c.asks from counted c order by c.asks desc, c.key limit 3) x),
	'children', (select jsonb_agg(jsonb_build_object('key', x.key, 'count', x.children) order by x.children desc, x.key)
	             from (select c.key, c.children from counted c order by c.children desc, c.key limit 3) x),
	'backlinks', (select jsonb_agg(jsonb_build_object('key', x.key, 'count', x.backlinks) order by x.backlinks desc, x.key)
	              from (select c.key, c.backlinks from counted c order by c.backlinks desc, c.key limit 3) x),
	'statement_ms', round(extract(epoch from clock_timestamp() - statement_timestamp()) * 1000)
)::text;

\else
\warn 'census.sql: part must be one of issues, artifacts, project, session, bytes, largest'
do $$ begin raise exception 'census.sql: unknown part'; end $$;
\endif

commit;
