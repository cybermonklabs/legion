import json, re, subprocess, sys, time
M = 'packages/envoy/internal/dispatch/store/migrations/'
R = 'packages/envoy/internal/dispatch/refs/'
S = 'packages/envoy/internal/dispatch/store/'
L = M + '20270101220000_text_links.up.sql'
E = M + '20270101220100_text_editions.up.sql'
REFS = ('./internal/dispatch/refs', 'Edition|TextLink|TextCop|TableCop|StepOf|Commit|Transaction')
STORE = ('./internal/dispatch/store', 'TableCop|Edition')
F = {t: M + f'2027010122000{n}_text_links_follow_{t}.up.sql' for n, t in enumerate(['refs', 'block_refs', 'comment_block_refs', 'ask_block_refs', 'message_block_refs'], 1)}
Q = "concat(current_setting('dispatch.text_links_queued', true))"
muts = [
 ('a call does not take its text off the list', L, """    perform set_config('dispatch.text_links_queued',
      replace(current_setting('dispatch.text_links_queued', true), ',' || of_text || ',', ''), true);
""", '', 1, REFS),
 ('an update of refs forgets the new text', F['refs'], f"\n      or strpos({Q}, ',' || new.from_kind || ' ' || new.from_id || ',') = 0", '', 1, REFS),
 ('an update of refs forgets the old text', F['refs'], f"strpos({Q}, ',' || old.from_kind || ' ' || old.from_id || ',') = 0\n      or ", '', 1, REFS),
 ('an update of comment_block_refs forgets the new text', F['comment_block_refs'], f"\n      or strpos({Q}, ',comment ' || new.comment_id || ',') = 0", '', 1, REFS),
 ('an update of block_refs forgets the old text', F['block_refs'], f"strpos({Q}, ',artifact ' || old.artifact_id || ',') = 0\n      or ", '', 1, REFS),
 ('no delete trigger on refs', F['refs'], 'enable always trigger text_links_follow_delete', 'disable trigger text_links_follow_delete', 1, REFS),
 ('no delete trigger on message_block_refs', F['message_block_refs'], 'enable always trigger text_links_follow_delete', 'disable trigger text_links_follow_delete', 1, REFS),
 ('no update trigger on ask_block_refs', F['ask_block_refs'], 'enable always trigger text_links_follow_update', 'disable trigger text_links_follow_update', 1, REFS),
 ('the name of a text can end another name', F['refs'], f"strpos({Q}, ',' || new.from_kind || ' ' || new.from_id || ',') = 0\n    then", f"strpos({Q}, new.from_kind || ' ' || new.from_id || ',') = 0\n    then", 0, REFS),
 ('each row queues a call', F['block_refs'], f"strpos({Q}, ',artifact ' || new.artifact_id || ',') = 0\n    then", "true\n    then", 0, REFS),
 ('the list of names has no limit', F['refs'], 'true), 1000)', 'true), 100000000)', 0, REFS),
 ('the triggers of refs are not enabled always', F['refs'], 'enable always', 'enable', 0, REFS),
 ('a link follow hides a lock error', L, "if left(sqlstate, 2) in ('40', '53', '55', '57', '58', 'XX') then", 'if false then', 1, REFS),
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
