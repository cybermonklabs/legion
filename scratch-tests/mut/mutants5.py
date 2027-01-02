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
muts = [
 ('a part without words in a lost edition counts as unknown', B, "stood && !part.hasTextSince(edition) ||", "stood && edition >= 0 ||", 1, REFS),
 ('the last edition without the words counts, not the first', B, "e.number is not null order by e.number desc`", "e.number is not null order by e.number`", 1, REFS),
 ('no part that stood without words counts as unknown', B, "stood && !part.hasTextSince(edition) || part.cameWithoutText", "stood && false && edition > 0 || part.cameWithoutText", 1, REFS),
 ('a part with words from a later edition only counts as known', B, "p.revisions[0] <= edition", "p.revisions[0] <= edition+1", 1, REFS),
 ('the queue of a document runs before its limit', K, """		batch = batch[:1]
""", """		batch = batch[:1]
		if err := oweGoneBlocks(ctx, tx, batch[0].ID); err != nil {
			return at, 0, err
		}
""", 1, REFS),
 ('the limit of a document begins again after its queue', K, """	if err := limitStatements(ctx, tx, deadline); err != nil {
		return err
	}
	if _, err := followTextLinks(ctx, tx, []linkedText{document}, false)""", """	if _, err := limitHold(ctx, tx, c.hold); err != nil || deadline.IsZero() {
		return err
	}
	if _, err := followTextLinks(ctx, tx, []linkedText{document}, false)""", 1, REFS),
 ('a text without an owner has a limit for each statement', C, "deadline = deadline.Add(atMost)", "deadline = deadline.Add(time.Hour)", 1, REFS),
 ('the limit stays short after the copy of a document', K, """	return limitEachStatement(ctx, tx, c.hold)
}

func oweGoneBlocks""", """	return nil
}

func oweGoneBlocks""", 1, REFS),
 ('no gone block of a document is queued', K, """	if err := oweGoneBlocks(ctx, tx, document.ID); err != nil {
		return err
	}
""", "", 1, REFS),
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
for where, pattern in (REFS,):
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
