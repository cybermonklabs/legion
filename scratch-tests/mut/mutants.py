import json, re, subprocess, sys, time
M = 'packages/envoy/internal/dispatch/store/migrations/'
R = 'packages/envoy/internal/dispatch/refs/'
S = 'packages/envoy/internal/dispatch/store/'
L = M + '20270101220000_text_links.up.sql'
E = M + '20270101220100_text_editions.up.sql'
REFS = ('./internal/dispatch/refs', 'Edition|TextLink|TextCop|TableCop|StepOf')
STORE = ('./internal/dispatch/store', 'TableCop|Edition')
muts = [
 ('the two tables count the time of a commit apart', L, 'dispatch.table_copies_spent', 'dispatch.text_links_spent', 0, REFS),
 ('no trigger on a new source_seq of refs', M+'20270101220001_text_links_follow_refs.up.sql', 'to_id, created_at, source_seq', 'to_id, created_at', 0, REFS),
 ('no trigger on a new node_address of block_refs', M+'20270101220002_text_links_follow_block_refs.up.sql', ', node_kind,\n    node_address', ', node_kind', 0, REFS),
 ('the follow changes no source_event', L, 'source_seq = d.source_seq, source_event = d.source_event\n    from differ', 'source_seq = d.source_seq\n    from differ', 1, REFS),
 ('the comparison skips source_event', R+'text_links_compare.go', "case when due.source_event is distinct from t.source_event then 'source_event' end", 'null::text', 1, REFS),
 ('the comparison skips created_version', R+'text_links_compare.go', "case when due.created_version is distinct from t.created_version then 'created_version' end", 'null::text', 1, REFS),
 ('the comparison skips replaced_at', R+'text_editions_compare.go', 't.check(row.ReplacedAt != nil && row.ReplacedAt.Equal(correction.EditedAt), "replaced_at")', 't.check(true, "replaced_at")', 1, REFS),
 ('the comparison skips part_changed', R+'text_editions_compare.go', 't.check(row.PartChanged[index] == changed && (!present || block.ChangedRevision == changed), "part_changed")', '_, _ = changed, present', 1, REFS),
 ('a copy has no time limit', R+'text_copies.go', 'fmt.Sprintf("%dms", atMost.Milliseconds())', 'fmt.Sprintf("%dms", 100*atMost.Milliseconds())', 1, REFS),
 ('a link follow takes a difference away', L, "and o.id = of_id::text and o.why <> 'differs'", 'and o.id = of_id::text', 1, REFS),
 ('the triggers of refs are not enabled always', M+'20270101220001_text_links_follow_refs.up.sql', 'enable always', 'enable', 0, REFS),
 ('the editions of a deleted text stay', E, 'delete from public.text_editions e where e.comment_id = of_comment;\n    return', 'return', 1, REFS),
 ('an edition forgets when a part changed', E, 'parts.ids, parts.types, parts.made, parts.changed, parts.places_from', 'parts.ids, parts.types, parts.made, parts.made, parts.places_from', 1, REFS),
 ('a link follow lets each error through', L, "if left(sqlstate, 2) in ('40', '53', '55', '57', '58', 'XX') then", 'if true then', 1, REFS),
 ('a link follow hides a lock error', L, "if left(sqlstate, 2) in ('40', '53', '55', '57', '58', 'XX') then", 'if false then', 1, REFS),
 ('a step locks more than one owner', S+'table_copy_job.go', 'OneOwner: true,', '', 1, STORE),
]
only = sys.argv[1:] 
def run(where, pattern):
    began = time.time()
    p = subprocess.run(['go', '-C', 'packages/envoy', 'test', '-tags', 'testhooks', '-count=1', '-timeout', '900s', '-json', '-run', pattern, where], capture_output=True, text=True)
    failed, passed, out = set(), set(), []
    for line in p.stdout.splitlines():
        try: e = json.loads(line)
        except ValueError: out.append(line); continue
        t = e.get('Test', '')
        if t and '/' not in t and e['Action'] == 'fail': failed.add(t)
        if t and '/' not in t and e['Action'] == 'pass': passed.add(t)
        if e['Action'] in ('output', 'build-output') and not t: out.append(e.get('Output', '').strip())
    return p.returncode, failed, passed, ' | '.join(o for o in out if o)[-600:] + p.stderr[-600:], time.time() - began
for where, pattern in (REFS, STORE):
    code, failed, passed, out, took = run(where, pattern)
    print(f'CLEAN {where}: exit {code}, {len(passed)} pass, {sorted(failed)} fail, {took:.0f} s {out if code else ""}', flush=True)
for name, path, old, new, count, (where, pattern) in muts:
    if only and not any(o in name for o in only): continue
    text = open(path).read()
    found = text.count(old)
    if found == 0 or (count and found != count):
        print(f'SKIP {name}: {found} places in {path}', flush=True); continue
    open(path, 'w').write(text.replace(old, new))
    code, failed, passed, out, took = run(where, pattern)
    open(path, 'w').write(text)
    verdict = 'CAUGHT' if failed else ('BUILD' if code else 'SURVIVED')
    print(f'{verdict} {name}: {len(passed)} pass, {len(failed)} fail {sorted(failed)[:8]}, {took:.0f} s {out if verdict == "BUILD" else ""}', flush=True)
