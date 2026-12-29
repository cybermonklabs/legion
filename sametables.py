"""sametables.py <old.txt> <new.txt>: the tables of two databases of one generator and seed, each line of tables.sql against its other: rows, whole rows, and by name the columns that differ."""
import sys
def held(p): return {(l[0], l[1]): (int(l[2]), l[3], dict(x.rsplit('=', 1) for x in l[4:])) for l in (l.split() for l in open(p)) if len(l) > 4}
old, new = map(held, sys.argv[1:3]); own = ('corpus.touched', 'corpus.adds', 'corpus.branches', 'corpus.spans', 'corpus.fixture'); bad = same = 0
# what a running server or a migration writes by its own clock: named where it differs, and no gate
server = {'public.' + t for t in ('embeddings_rate_limit', 'meaning_vectors_fill', 'people', 'podview_metric_refreshes', 'schema_migrations', 'search_coverage_deltas', 'search_coverage_issues', 'search_items_bm25_terms_fill', 'search_records', 'search_text_versions_fill',
    'search_vectors', 'search_vectors_fill')} # the last two are the second head's own, made by its migration before the comparison: the old database cannot have them
for key in sorted(set(old) | set(new)):
    if key[0] in own: continue
    a, b = old.get(key), new.get(key)
    if a == b: same += 1; continue
    bad += key[0] not in server; print(f"{'NO GATE ' if key[0] in server else ''}TABLE {key[0]} {key[1]}: " + (f"only in the {'old' if a else 'new'} one, {(a or b)[0]} rows" if not a or not b else f"rows {a[0]} and {b[0]}, whole rows {'alike' if a[1] == b[1] else 'differ'}, columns that differ: {[c for c in sorted(set(a[2]) | set(b[2])) if a[2].get(c) != b[2].get(c)]}"))
print(f"TABLES: {same} parts alike, {bad} not"); sys.exit(3 if bad else 0)
