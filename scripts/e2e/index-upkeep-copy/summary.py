"""Summary statistics of the copy: what the generator draws for a starting state, what a built copy
holds, and the comparison of the two.

  summary.py expect LIVE [SETUP_JSON]         the generator's statistics for setup.py at LIVE rows
  summary.py read DSN SETUP_JSON              the same statistics read from a built copy
  summary.py compare EXPECTED_JSON READ_JSON  one JSON verdict; exit 1 when they differ

The expectation reads the same draws load.py writes (load.owner_rows and load.reembed_picks), with
corpus.FITTED and corpus.SEED: rows and vectors by kind, the rows deleted and re-embedded, and text
bytes at p10, p50 and p90 by kind.  A built copy must hold exactly those, with its option off and
exactly the schema's indexes, all valid.  The copy's dead line pointers, HNSW index pages and vector
geometry are recorded beside them, with no bound: they depend on PostgreSQL's pruning and the graph
build, not on the generator alone.
"""
import json
import sys

import numpy as np

import corpus
import load
import setup

HNSW = ["embeddings_cosine", "embeddings_cosine_issue", "embeddings_cosine_ask_part", "embeddings_cosine_message_block"]
BTREE = ["embeddings_pkey", "embeddings_pending", "embeddings_window_owner", "embeddings_kind_project",
         "embeddings_window_unembedded_since", "embeddings_window_embedded_since", "embeddings_vector_model",
         "embeddings_dead_model"]
PCT = [10, 50, 90]


def expect(live, setup_json=None):
    """The statistics of a copy at live rows. A copy built in a migrated table (setup.py's
    SETUP_TABLE=migrated) is expected to hold the indexes its migrations made, which setup.json
    records before the load; a copy setup.py made from schema.sql, the schema's own."""
    hnsw, btree = sorted(HNSW), sorted(BTREE)
    if setup_json is not None:
        recorded = json.load(open(setup_json)).get("migrated_indexes")
        if recorded is not None:
            hnsw = sorted(n for n, am, _, _ in recorded if am == "hnsw")
            btree = sorted(n for n, am, _, _ in recorded if am == "btree")
    model = corpus.Model(corpus.Params(**corpus.FITTED), seed=corpus.SEED)
    dele = int(live * setup.DELETE_SHARE)
    owners = corpus.Owners(live, dele, seed=corpus.SEED)
    rows = {k: 0 for k in corpus.KINDS}
    texts = {k: [] for k in corpus.KINDS}
    deleted = reembedded = 0
    for kind, o, nb, to_delete in owners.iter_owners(0, 1):
        for _, txt, _, _, _, _ in load.owner_rows(model, kind, o, nb, to_delete, vectors=False):
            if not to_delete:
                texts[kind].append(len(txt))
        if to_delete:
            deleted += nb
            continue
        rows[kind] += nb
        reembedded += int(load.reembed_picks(model, kind, o, nb, setup.REEMBED_FRACTION)[1].sum())
    live_rows = sum(rows.values())
    return {"live_rows_target": live, "rows_by_kind": rows, "vectors_by_kind": dict(rows),
            "live_rows": live_rows, "deleted_rows": deleted, "reembedded_rows": reembedded,
            "loaded_rows": live_rows + deleted, "zzdel_remaining": 0,
            "text_bytes": {k: [float(x) for x in np.percentile(v, PCT)] for k, v in texts.items() if v},
            "vacuum_index_cleanup": "off", "hnsw_indexes": hnsw, "btree_indexes": btree}


def setup_steps(setup_json):
    steps = {}
    for s in json.load(open(setup_json))["steps"]:
        steps.setdefault(s["step"], s)
    return steps


def read(dsn, setup_json):
    import psycopg2
    steps = setup_steps(setup_json)
    conn = psycopg2.connect(dsn, application_name="copy-summary")
    conn.autocommit = True
    cur = conn.cursor()
    cur.execute("select kind, count(*), count(embedding) from embeddings group by kind")
    by_kind = cur.fetchall()
    cur.execute("select count(*) from embeddings where project_key = 'ZZDEL'")
    zzdel = cur.fetchone()[0]
    cur.execute("select kind, percentile_cont(array[0.1, 0.5, 0.9]) within group (order by octet_length(text_snapshot)) "
                "from embeddings group by kind")
    text = {k: [float(x) for x in v] for k, v in cur.fetchall()}
    # A loaded row's embedded_at is at or before the load's end; a re-embed sets now(), after it.
    cur.execute("select count(*) from embeddings where embedded_at > %s::timestamptz", (steps["load"]["at"],))
    reembedded = cur.fetchone()[0]
    cur.execute("select coalesce((select option_value from pg_options_to_table(reloptions) "
                "where option_name = 'vacuum_index_cleanup'), '') from pg_class where oid = 'embeddings'::regclass")
    option = cur.fetchone()[0]
    cur.execute("select idx.relname, am.amname, i.indisvalid, pg_relation_size(idx.oid) from pg_index i "
                "join pg_class idx on idx.oid = i.indexrelid join pg_am am on am.oid = idx.relam "
                "where i.indrelid = 'embeddings'::regclass")
    indexes = cur.fetchall()
    cur.execute("select count(*) filter (where lp_flags = 3), count(*) filter (where lp_flags = 1) "
                "from generate_series(0, (pg_relation_size('embeddings') / 8192)::int - 1) b, "
                "heap_page_items(get_raw_page('embeddings', b))")
    lp_dead, lp_normal = cur.fetchone()
    cur.execute("""with s as (select row_number() over () rn, (ctid::text::point)[0] blk, embedding from (select ctid, embedding
          from embeddings tablesample system (10) repeatable (8790) where embedding is not null limit 2000) x)
        select jsonb_build_object('n', (select count(*) from s), 'mean_norm', (select vector_norm(avg(embedding)) from s),
         'pair', (select percentile_cont(array[0.01,0.1,0.5,0.9,0.99]) within group (order by 1 - (a.embedding <=> b.embedding))
                  from s a join s b on b.rn = a.rn + 1000),
         'nn', (select percentile_cont(array[0.1,0.5,0.9]) within group (order by nn) from (select a.rn,
                max(1 - (a.embedding <=> b.embedding)) nn from s a join s b on b.blk <> a.blk where a.rn <= 200 group by a.rn) q))""")
    geometry = cur.fetchone()[0]
    cur.execute("select extversion from pg_extension where extname = 'vector'")
    extversion = cur.fetchone()[0]
    conn.close()
    rows = {k: n for k, n, _ in by_kind}
    return {"rows_by_kind": rows, "vectors_by_kind": {k: v for k, _, v in by_kind},
            "live_rows": sum(rows.values()), "zzdel_remaining": zzdel, "reembedded_rows": reembedded,
            "loaded_rows": json.loads(steps["load"]["out"])["rows"],
            "deleted_rows": steps["delete_rows"]["rows"], "reembed_update_rows": steps["reembed_update"]["rows"],
            "pass1_rows": steps["pass1_vector_keeping"]["rows"], "pass2_rows": steps["pass2_vector_keeping"]["rows"],
            "text_bytes": text, "vacuum_index_cleanup": option,
            "hnsw_indexes": sorted(n for n, am, _, _ in indexes if am == "hnsw"),
            "btree_indexes": sorted(n for n, am, _, _ in indexes if am == "btree"),
            "invalid_indexes": sorted(n for n, _, valid, _ in indexes if not valid),
            "recorded": {"lp_dead": lp_dead, "lp_normal": lp_normal, "index_bytes": {n: size for n, _, _, size in indexes},
                         "geometry": geometry, "vector_extversion": extversion}}


def compare(want, got):
    """Each exact statistic of want against got, by name; text percentiles to a relative 1e-9."""
    checks = {}
    exact = {"rows_by_kind": got["rows_by_kind"], "vectors_by_kind": got["vectors_by_kind"],
             "live_rows": got["live_rows"], "zzdel_remaining": got["zzdel_remaining"],
             "reembedded_rows": got["reembedded_rows"], "loaded_rows": got["loaded_rows"],
             "deleted_rows": got["deleted_rows"], "vacuum_index_cleanup": got["vacuum_index_cleanup"],
             "hnsw_indexes": got["hnsw_indexes"], "btree_indexes": got["btree_indexes"]}
    for name, value in exact.items():
        checks[name] = {"want": want[name], "got": value, "pass": want[name] == value}
    for name, value in (("reembed_update_rows", want["reembedded_rows"]), ("pass1_rows", want["loaded_rows"]),
                        ("pass2_rows", want["live_rows"])):
        checks[name] = {"want": value, "got": got[name], "pass": got[name] == value}
    checks["invalid_indexes"] = {"want": [], "got": got["invalid_indexes"], "pass": got["invalid_indexes"] == []}
    text_ok = set(want["text_bytes"]) == set(got["text_bytes"]) and all(
        np.allclose(want["text_bytes"][k], got["text_bytes"][k], rtol=1e-9, atol=0) for k in want["text_bytes"])
    checks["text_bytes"] = {"want": want["text_bytes"], "got": got["text_bytes"], "pass": bool(text_ok)}
    return {"pass": all(c["pass"] for c in checks.values()), "checks": checks, "recorded": got.get("recorded", {})}


if __name__ == "__main__":
    mode = sys.argv[1]
    if mode == "expect":
        print(json.dumps(expect(int(sys.argv[2]), sys.argv[3] if len(sys.argv) > 3 else None), indent=1, sort_keys=True))
    elif mode == "read":
        print(json.dumps(read(sys.argv[2], sys.argv[3]), indent=1, sort_keys=True, default=str))
    elif mode == "compare":
        verdict = compare(json.load(open(sys.argv[2])), json.load(open(sys.argv[3])))
        print(json.dumps(verdict, indent=1, sort_keys=True, default=str))
        sys.exit(0 if verdict["pass"] else 1)
    else:
        sys.exit("usage: summary.py expect LIVE [SETUP_JSON] | read DSN SETUP_JSON | compare EXPECTED_JSON READ_JSON")
