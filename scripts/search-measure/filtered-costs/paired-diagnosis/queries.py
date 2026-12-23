"""Render the approved fixed query matrix from the preserved S3 statements."""

import hashlib
import importlib
import pathlib
import sys

sys.dont_write_bytecode = True
ROOT = pathlib.Path(__file__).resolve().parent
SOURCE = ROOT.parent / "corrected-10x"
sys.path.insert(0, str(SOURCE))
S = importlib.import_module("statements")

A27_COMMIT = "b64d1a76665c37ce5dd4fe10aaecf8c35deb84ff"
A27_PATH = "packages/envoy/internal/dispatch/api/search_meaning_vectors.go"
KEYED_DOCUMENT_READS = f"""
    join lateral (select * from artifacts a where a.id = {S.canonical_uuid('v.owner_id')} limit 1) a on true
    left join lateral (select * from issues i where i.key = a.issue_key limit 1) i on true
    join lateral (select * from projects p where p.key = a.project_key limit 1) p on true
    join lateral (select ds.created_at from document_search ds where ds.artifact_id = a.id limit 1) ds on true"""
KEYED_COMMENT_READS = f"""
    join lateral (select * from comments c where c.id = {S.canonical_uuid('v.owner_id')} limit 1) c on true
    left join lateral (select * from issues i where i.key = c.issue_key limit 1) i on true
    left join lateral (select * from artifacts a where a.id = c.artifact_id limit 1) a on true
    left join lateral (select * from projects p where p.key = a.project_key limit 1) p on true"""
EXPLAIN = "EXPLAIN (ANALYZE, BUFFERS, SETTINGS, TIMING ON, VERBOSE, FORMAT JSON) "
RUNS = 10


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def groups():
    documents = [(f"document-random-{n}", "document", "random", n, "author", "1%", 1000)
                 for n in (1, 2, 3)]
    documents.append(("document-center-1", "document", "center", 1, "correlated", "correlated", 1000))
    paired = [(case, (("original", 1000), ("keyed", 1000))) for case in documents]
    costs = [(case, (("keyed", 100), ("keyed", 400))) for case in documents]
    comment = ("comment-random-1", "comment", "random", 1, "author", "1%", 3000)
    return paired + costs + [(comment, (("original", 1000), ("keyed", 1000)))]


def settings(ef):
    return (f"set hnsw.ef_search = {ef}; set hnsw.iterative_scan = relaxed_order;"
            " set hnsw.max_scan_tuples = 1; set hnsw.scan_mem_multiplier = 1; set enable_sort = off;")


def render(inputs):
    bits = {(q["qset"], q["n"]): q["bits"] for q in inputs["queries"]}
    filters = {(f["kind"], f["filter"], f["share"]): f for f in inputs["filters"]}
    statements = []
    schedule = []
    for case, arms in groups():
        name, kind, qset, n, filter_name, share, limit = case
        f = filters[(kind, filter_name, share)]
        values = dict(status=f["status"], author=f["author"], since=f["since"])
        pair = []
        for form, ef in arms:
            sql = S.walk(kind, values, limit, bits[(qset, n)]) + "\n"
            if form == "keyed":
                original = S.DOCUMENT_READS if kind == "document" else S.COMMENT_READS
                keyed = KEYED_DOCUMENT_READS if kind == "document" else KEYED_COMMENT_READS
                if sql.count(original) != 1:
                    raise ValueError("the preserved walk no longer contains exactly one owner-read fragment")
                sql = sql.replace(original, keyed, 1)
            identity = f"{name}-{form}-ef{ef}"
            statements.append(dict(id=identity, case=name, kind=kind, qset=qset, n=n,
                                   filter=filter_name, share=share, limit=limit, form=form,
                                   ef_search=ef, settings=settings(ef), sql=sql,
                                   sql_sha256=sha256(sql.encode()),
                                   settings_sha256=sha256((settings(ef) + "\n").encode()),
                                   graph=f"meaning_vectors_p_{S.PROJECT.lower()}_{S.KIND[kind]['window']}_hnsw"))
            pair.append(identity)
        schedule.append(pair)
    return statements, schedule


def plain_order(schedule):
    for pair in schedule:
        for run in range(1, RUNS + 1):
            order = pair if run % 2 else list(reversed(pair))
            for identity in order:
                yield identity, run
