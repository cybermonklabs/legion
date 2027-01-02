import json, re, subprocess, sys, time
M = 'packages/envoy/internal/dispatch/store/migrations/'
R = 'packages/envoy/internal/dispatch/refs/'
S = 'packages/envoy/internal/dispatch/store/'
L = M + '20270102062000_text_links.up.sql'
E = M + '20270102062100_text_editions.up.sql'
REFS = ('./internal/dispatch/refs', 'Edition|TextLink|TextCop|TableCop|StepOf|Commit|Transaction|Fill|Job|Statements|Walk|Message|Moved|Queue|Limit|Part|Comment')
STORE = ('./internal/dispatch/store', 'TableCop|Edition')
F = {t: M + f'2027010122000{n}_text_links_follow_{t}.up.sql' for n, t in enumerate(['refs', 'block_refs', 'comment_block_refs', 'ask_block_refs', 'message_block_refs'], 1)}
Q = "concat(current_setting('dispatch.text_links_queued', true))"
K = R + 'text_links_fill.go'
B = R + 'text_editions_build.go'
C = R + 'text_copies.go'
DOCS = ('./internal/dispatch/docs', 'TheCopyOfTheMessagesFillsTheNewTables|TheNewTablesFollowEveryMovedMessage')
red = set()
muts = [
 ('the fill queues a document before its limit begins', K, """	deadline, err := limitHold(ctx, tx, c.hold)
	if err != nil {
		return err
	}
	if err := oweGoneBlocks(ctx, tx, document.ID); err != nil {
		return err
	}
""", """	if err := oweGoneBlocks(ctx, tx, document.ID); err != nil {
		return err
	}
	deadline, err := limitHold(ctx, tx, c.hold)
	if err != nil {
		return err
	}
""", 1, REFS),
 ('the limit of a document stays on for the next statement', K, "	return limitEachStatement(ctx, tx, c.hold)\n}\n\nfunc oweGoneBlocks", "	return nil\n}\n\nfunc oweGoneBlocks", 1, REFS),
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
for where, pattern in (REFS, DOCS):
    code, failed, passed, out, took = run(where, pattern)
    red |= failed
    print(f'CLEAN {where}: exit {code}, {len(passed)} pass, {sorted(failed)} fail, {took:.0f} s {out if code else ""}', flush=True)
for name, path, old, new, count, _ in muts:
    if only and not any(o in name for o in only): continue
    text = open(path).read()
    found = text.count(old)
    if found == 0 or (count and found != count):
        print(f'SKIP {name}: {found} places in {path}', flush=True); continue
    open(path, 'w').write(text.replace(old, new))
    code, failed, passed, out, took = run(*REFS)
    more = run(*DOCS)
    code, failed, passed, out, took = code or more[0], failed | more[1], passed | more[2], out + more[3], took + more[4]
    open(path, 'w').write(text)
    failed -= red
    verdict = 'CAUGHT' if failed else ('BUILD' if code and not passed else 'SURVIVED')
    print(f'{verdict} {name}: {len(passed)} pass, {len(failed)} fail {sorted(failed)[:8]}, {took:.0f} s {out if verdict == "BUILD" else ""}', flush=True)
