"""The statements of scratch runs S1, S2, S3 and S5 (INFRA-7302).

The reads and tests mirror the document and comment arms as #9339 writes them (d1c6e72b
api/search_meaning_vectors.go: meaningVectorDocumentReads, meaningVectorCommentReads,
meaningVectorDocumentLive, meaningVectorCommentLive, meaningVectorSourceRead; api/search.go:
searchRowFilters, searchJoinedReadable, searchOwnedReadable, blocksSeen; access/items.go
OwnedRowClause; store/canonical_uuid.go CanonicalUUID; refs/visibility.go visibleWhere), with
Part II's 1-bit codes in place of the prefix (doc-comment note a.3), the design of
dispatch://INFRA-7302/comment/3f01ead1-247a-48cb-81bc-5e1d91c1ec66 and the count pass of spec v33
(v33-review-record-md@v1, G.1 to G.6, H.2, J.2, L.1):
  S1  the exact read of one slice: the passing items found as the pass finds them, then each of
      their windows' stored code read by the owner index and compared, the nearest L kept;
  S2  the pass, one a search and kind: the search_items rows that pass the filter, read through an
      index that leads with project_key (for status: the project's issues with the status, then
      their items by issue_key), each tested live; the live ones' windows reached through
      meaning_vectors_owner_idx and counted by project. Its item read alone is timed beside it,
      which parts the cost of a live row read from that of a window kept;
  S3  the walk of the slice's bit graph with every owner test inside it, under hnsw.max_scan_tuples;
  S5  the keyed rerank of D = 3,000 walked windows by their full vector, the nearest 1,000 kept and
      their owners read (B'4 note section 2.7).
The pass and the exact read write only the filters given, in the form the index serves; the walk
keeps the arm's q form, whose constants a custom plan folds.
"""

PROJECT = "INFRA"
PROJECTS = ("INFRA", "LINUX", "BET", "OSSV", "VLX", "REST")
MODEL = "m-1"
VIEWER = '{"all": false, "sees": [' + ", ".join(f'"{p}"' for p in PROJECTS) + ']}'
CREDENTIAL = "reader-1"

KIND = {
    "document": {"window": "document_block", "bits": "document_bits", "item": "document"},
    "comment": {"window": "comment_block", "bits": "comment_bits", "item": "comment"},
}

# The pass's indexes (v33-review-record-md@v1 G.1, lines 91-95; H.1, line 113): on search_items,
# project, kind and the author's id inside author; project, kind and written_at; project, kind and
# issue_key; and on issues, project and status. The names stand in for the plan's.
PASS_INDEXES = (
    ("search_items_pass_author", "search_items (project_key, kind, (author->>'id'))"),
    ("search_items_pass_written", "search_items (project_key, kind, written_at)"),
    ("search_items_pass_issue", "search_items (project_key, kind, issue_key)"),
    ("issues_project_status", "issues (project_key, status)"),
)

# The indexes the item read of each cell filter must take (items_cte: status drives, else the
# author, else the written time; the correlated set names the asker as author).
PASS_INDEXES_OF = {
    "status": {"issues_project_status", "search_items_pass_issue"},
    "author": {"search_items_pass_author"},
    "written": {"search_items_pass_written"},
    "correlated": {"search_items_pass_author"},
}


def lit(value):
    return "null" if value is None else "'" + str(value).replace("'", "''") + "'"


def projects_array(projects):
    return "array[" + ", ".join(lit(p) for p in projects) + "]::text[]"


def canonical_uuid(text):
    """store.CanonicalUUID at d1c6e72b: the text as a uuid where it is one in canonical form."""
    return f"(case when {text} ~ '^[0-9a-f]{{8}}-[0-9a-f]{{4}}-[0-9a-f]{{4}}-[0-9a-f]{{4}}-[0-9a-f]{{12}}$' then ({text})::uuid end)"


def neutral(test):
    return f"(nullif({test}, false) is not null)"


def visible(kind, address):
    return (f"coalesce((select visible_node.visibility <> 'author' or visible_node.made_by->>'id' = {lit(CREDENTIAL)}"
            f" from graph_nodes visible_node where visible_node.kind = '{kind}' and visible_node.id = {address}), true)")


def blocks_seen(owner_address):
    return (f"not exists (select from unnest(e.covers) covered(block_id) where ("
            + visible("block", f"{owner_address} || '#' || covered.block_id") + ") is not true)")


def project_clause(project, viewer):
    """access.ProjectClause: the viewer sees every project, or this one."""
    return f"coalesce((coalesce(({viewer}->>'all')::boolean, false) or ({viewer}->'sees') ? ({project})), false)"


def readable(project, viewer="q.viewer"):
    """searchJoinedReadable: the project clause, written plan-neutral."""
    return "/* access test */ " + neutral(project_clause(project, viewer))


def owned_readable(project, session, viewer="q.viewer"):
    """searchOwnedReadable (access.OwnedRowClause): a row of a project passes by its project; a row
    of none by the conversation its file's session holds, which no fixture row reaches."""
    party = f"coalesce(('session:' || ({viewer}->>'session')) = ('session:' || ({session})), false)"
    return ("/* access test */ " + neutral(f"coalesce((case when ({project}) is not null then {project_clause(project, viewer)}"
                                           f" else {party} end), false)"))


def source_read(window_kind):
    return f"""
    join lateral (select e.id, e.covers from embeddings e
                   where e.kind = '{window_kind}' and e.id = v.id and e.embedding is not null and e.model = '{MODEL}'
                     and {neutral("e.embedded_hash = e.content_hash")}
                   limit 1) e on true"""


def not_deleted(artifact):
    return neutral(f"not exists (select 1 from artifact_deletions ad where ad.artifact_id = {artifact} and ad.deleted_at is not null)")


# ---- the count pass and the exact read: S2 and S1 ----

def items_cte(kind, f, projects):
    """The search_items rows that pass the filter, read through the pass's project-led index of the
    first filter given (status, else author, else written), so every row read is a searched
    project's. live is the arm's liveness test of the row; keep adds visibility, readability and the
    other filters given. For status the issues read are a CTE of their own, so R can count them."""
    status, author, since = f.get("status") or "", f.get("author") or "", f.get("since")
    within, item = projects_array(projects), KIND[kind]["item"]
    viewer = lit(VIEWER) + "::jsonb"
    issues = "issues_read as materialized (select null::text as key where false),\n"
    where = ""
    if status:
        issues = (f"issues_read as materialized (select i.key, i.project_key from issues i"
                  f" where i.project_key = any({within}) and i.status = {lit(status)}),\n")
        # Each issue's items by its key (offset 0 keeps the read a probe an issue): as a plain join
        # the planner hashed every project's items of the kind, read by the primary key.
        source = (f"issues_read i cross join lateral (select si.id, si.project_key, si.node_id, si.author, si.written_at"
                  f" from search_items si where si.project_key = i.project_key and si.kind = '{item}' and si.issue_key = i.key"
                  f" offset 0) si")
    else:
        source = "search_items si"
        test = f"(si.author->>'id') = {lit(author)}" if author else f"si.written_at >= {lit(since)}"
        where = f"\n   where si.project_key = any({within}) and si.kind = '{item}' and {test}"
    if kind == "document":
        live = not_deleted(canonical_uuid("si.id"))
        address = "si.node_id"
    else:
        # The comment arm inner-joins its comment (d1c6e72b api/search_meaning_vectors.go:336), so a
        # comment whose row is gone is not live, as a deleted one is not.
        live = f"exists (select 1 from comments c where c.id = {canonical_uuid('si.id')} and c.deleted_at is null)"
        address = "'comment/' || si.id"
    tests = ["l.live", visible("artifact" if kind == "document" else "comment", "si.node_id"), readable("si.project_key", viewer)]
    if status and author:
        tests.append(f"(si.author->>'id') = {lit(author)}")
    if (status or author) and since:
        tests.append(f"si.written_at >= {lit(since)}")
    # offset 0 keeps the liveness probe one read a row, where a pulled-up subquery would repeat it
    # in live and in keep.
    return (issues + f"items as materialized (\n  select si.id, si.project_key as project, {address} as address, l.live,\n         "
            + "\n     and ".join(tests) + f" as keep\n    from {source}\n    cross join lateral (select {live} as live offset 0) l{where}\n)")


def windows_of_items(kind, select, project="o.project"):
    """Each kept item's windows, read by the owner index of its own project's partition (offset 0
    keeps the lateral a probe an item, where the planner would hash every window of the slice),
    with the window tests."""
    k = KIND[kind]
    return f"""select {select}
    from items o
    join lateral (select v.id, v.owner_id, v.project_key, v.{k['bits']} from meaning_vectors v
                   where v.project_key = {project} and v.kind = '{k['window']}' and v.owner_id = o.id
                     and v.model = '{MODEL}' and v.{k['bits']} is not null
                  offset 0) v on true{source_read(k['window'])}
   where o.keep and {blocks_seen('o.address')}"""


def exact(kind, f, limit, bits):
    """S1: the exact read of the slice's passing windows' codes, the nearest `limit` kept."""
    k = KIND[kind]
    return (f"/* s1 exact {kind} */\nwith {items_cte(kind, f, [PROJECT])}\n"
            f"select count(*) as kept, min(d) from (\n  "
            + windows_of_items(kind, f"v.id, v.{k['bits']} <~> '{bits}'::bit(1024) as d", lit(PROJECT))
            + f"\n   order by d\n   limit {limit}\n) t;")


def pass_items(kind, f, projects):
    """S2's item read alone: the issue rows, the search_items rows, the live ones and the kept ones."""
    return (f"/* s2 items {kind} */\nwith {items_cte(kind, f, projects)}\n"
            f"select (select count(*) from issues_read) || '|' || count(*) || '|' || count(*) filter (where live)"
            f" || '|' || count(*) filter (where keep) from items;")


def pass_count(kind, f, projects):
    """S2: the pass, its kept windows counted by project; answers the projects and the windows."""
    return (f"/* s2 pass {kind} */\nwith {items_cte(kind, f, projects)}\n"
            f"select count(*) || '|' || coalesce(sum(n), 0) from (\n  "
            + windows_of_items(kind, "v.project_key, count(*) as n") + "\n   group by v.project_key\n) s;")


def keep_pass_rows(kind, f, projects):
    """The windows the pass keeps, held in the session's temp table pass_kept (untimed), as the
    pass holds the rows it counted (spec v33 "A short walk")."""
    return (f"set temp_buffers = '1GB';\ncreate temp table pass_kept as\nwith {items_cte(kind, f, projects)}\n"
            + windows_of_items(kind, "v.id") + ";\nanalyze pass_kept;")


def code_read(kind, bits, limit):
    """The exact read as spec v33 "At or below T" writes it: starting from the rows the pass found
    (pass_kept), each row's code read by the partition's primary key (offset 0 keeps the probe) and
    compared, the nearest `limit` kept; it reads only code rows."""
    k = KIND[kind]
    return (f"/* s1 code read {kind} */\nselect count(*) as kept, min(d) from (\n"
            f"  select k.id, v.{k['bits']} <~> '{bits}'::bit(1024) as d\n    from pass_kept k\n"
            f"    cross join lateral (select v.{k['bits']} from meaning_vectors v\n"
            f"                         where v.project_key = '{PROJECT}' and v.kind = '{k['window']}' and v.id = k.id\n"
            f"                        offset 0) v\n   order by d\n   limit {limit}\n) t;")


# ---- the walk: S3 ----

def q_cte(status="", author="", since=None):
    return (f"q as not materialized (select {lit(status)}::text as status_filter, {lit(author)}::text as author_filter,"
            f" {lit(since)}::timestamptz as updated_since, {lit(VIEWER)}::jsonb as viewer)")


def filters(status, author, written):
    return (f"\n     and (q.status_filter = '' or {status} = q.status_filter)"
            f"\n     and (q.author_filter = '' or {author}->>'id' = q.author_filter)"
            f"\n     and (q.updated_since is null or {written} >= q.updated_since)")


DOCUMENT_READS = f"""
    join lateral (select * from artifacts a where a.id = {canonical_uuid('v.owner_id')} limit 1) a on true
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
    join lateral (select ds.created_at from document_search ds where ds.artifact_id = a.id limit 1) ds on true"""

COMMENT_READS = f"""
    join lateral (select * from comments c where c.id = {canonical_uuid('v.owner_id')} limit 1) c on true
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key"""

COMMENT_PROJECT = "coalesce(i.project_key, p.key)"


def owner_tests(kind):
    """The tests of one owner inside the walk, as the arm makes them on each walked window."""
    if kind == "document":
        return (f"a.kind = 'doc' and {neutral('a.project_key = v.project_key')}\n     and {not_deleted('a.id')}"
                f"\n     and {visible('artifact', 'a.ref_key')}\n     and {blocks_seen('a.ref_key')}"
                f"\n     and {readable('case when e.id is not null then p.key end')}"
                + filters("i.status", "a.created_by", "ds.created_at"))
    return (f"c.deleted_at is null and {neutral(COMMENT_PROJECT + ' = v.project_key')}"
            f"\n     and {visible('comment', 'c.id::text')}\n     and {blocks_seen(chr(39) + 'comment/' + chr(39) + ' || c.id')}"
            f"\n     and {owned_readable(COMMENT_PROJECT, 'a.session_id')}"
            + filters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)"))


def walk(kind, f, limit, bits):
    """S3: the filtered walk of the slice's bit graph, every test inside it, the nearest `limit`."""
    k = KIND[kind]
    reads = DOCUMENT_READS if kind == "document" else COMMENT_READS
    distance = f"v.{k['bits']} <~> '{bits}'::bit(1024)"
    return f"""/* s3 walk {kind} */
with {q_cte(**f)}
select count(*) as kept, min(walk_distance) from (
  select v.id, v.owner_id, {distance} as walk_distance
    from meaning_vectors v{reads}{source_read(k['window'])}, q
   where v.project_key = '{PROJECT}' and v.kind = '{k['window']}' and v.model = '{MODEL}'
     and {owner_tests(kind)}
   order by {distance}
   limit {limit}
) w;"""


def walk_settings(limit, cap, multiplier):
    """The walk's settings (B'4 note 2.1 and Part II a.3): ef_search at L up to pgvector's 1,000."""
    return (f"set hnsw.ef_search = {min(limit, 1000)}; set hnsw.iterative_scan = relaxed_order;"
            f" set hnsw.max_scan_tuples = {cap}; set hnsw.scan_mem_multiplier = {multiplier}; set enable_sort = off;")


# ---- the rerank: S5 ----

def candidates(kind, bits, depth):
    """The D walked windows S5 reranks: an unfiltered walk of the slice's graph (not timed)."""
    k = KIND[kind]
    return (f"select string_agg(v.id, ' ' order by v.id) || '|' || string_agg(v.owner_id, ' ' order by v.id) from ("
            f"select v.id, v.owner_id from meaning_vectors v where v.project_key = '{PROJECT}' and v.kind = '{k['window']}'"
            f" order by v.{k['bits']} <~> '{bits}'::bit(1024) limit {depth}) v;")


def rerank(kind, ids, owners, vec, keep=1000):
    """S5: each candidate read by the partition's primary key for its full vector (offset 0 keeps the
    probe), the nearest `keep` by the full distance, and those owners read for the arm's selection."""
    k = KIND[kind]
    array = lambda xs: lit("{" + ",".join('"' + x + '"' for x in xs) + "}") + "::text[]"
    keyed = f"""keyed as (
  select w.id, w.owner_id, m.embedding <=> {lit(vec)}::public.halfvec(1536) as distance
    from unnest({array(ids)}, {array(owners)}) as w(id, owner_id)
    cross join lateral (select m.embedding from meaning_vectors m
                         where m.project_key = '{PROJECT}' and m.kind = '{k['window']}' and m.id = w.id
                        offset 0) m
)"""
    if kind == "document":
        owner = DOCUMENT_READS
        selection = ("a.issue_key, a.id, e.id as window_id, e.covers, i.title, i.status, p.key, a.slug, a.name,"
                     " coalesce(i.updated_at, ds.created_at)")
    else:
        owner = COMMENT_READS
        selection = ("c.issue_key, c.artifact_id, c.id, e.id as window_id, e.covers, i.title, i.status, p.key, a.slug, a.name,"
                     " coalesce(i.updated_at, c.created_at)")
    return (f"/* s5 rerank {kind} */\nwith {keyed}\nselect count(*), min(x.distance) from ("
            f"\n  select v.distance, {selection}\n    from (select * from keyed order by distance limit {keep}) v"
            f"{owner}{source_read(k['window'])}\n) x;")
