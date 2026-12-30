# exact.py NAME: for each of the seventeen the runs of out/NAME-drawn and out/NAME-more whose log shows the order step by step.
# "Reached" is a run in which the library did the wrong thing itself, "named" one of these in which the judge says so.
import re, gzip, glob, sys, collections, json, os
name = sys.argv[1] if len(sys.argv) > 1 else ''
SHORT = {'ACME-1': 'T1', 'ACME-2': 'T2', 'ACME-3': 'T3', 'OPS-4': 'T4', 'ACME-9': 'later', 'ACME-8': 'big', 'ACME-7': 'half', 'ACME-6': 'half2', '7.ci': 'refused'}
topics = lambda s: {SHORT[m] for m in re.findall(r'(ACME-\d|OPS-\d|7\.ci)', s)}
SILENT = ('mode_not_taken', 'mode_is_a_number', 'foreign_order', 'malformed_order', 'order_of_a_later_kind', 'order_of_another_project')
UNREAD = ('newer', 'broken', 'unknown_kind', 'newer_by_a_huge_number', 'newer_by_a_fraction', 'newer_by_the_largest_number', 'newer_past_the_largest_number')
def test(lines):
    ev = []
    for l in lines:
        m = re.match(r'\s*(-?\d+\.\d+)\s+(.*)', l)
        if m: ev.append((float(m[1]), m[2].rstrip()))
    said = [(t, l[5:]) for t, l in ev if l.startswith('!!!!')]
    names = lambda rule, x='': (rule, x)
    # Which mailbox the service has at each time: the label of the first answer after each restore.
    cuts = [-1e9] + [t for t, l in ev if re.match(r'== restore +mailboxes', l)] + [1e9]
    label = []
    for a, b in zip(cuts, cuts[1:]): label.append(next((re.search(r' box (m\.\d+)', l)[1] for t, l in ev if a < t <= b and ' box m.' in l), f'?{a}'))
    boxAt = lambda t: label[max(i for i, c in enumerate(cuts[:-1]) if c <= t)]
    kind, seen = {}, collections.defaultdict(list)  # seen[X] = (time, box, number)
    for t, l in ev:
        m = re.match(r'(m\d+) is stored \((\w+)\) as (\d+)', l) or None
        if m: kind[m[1]] = m[2]
        m = re.match(r'(m\d+) is stored \(\w+\) as (\d+)|live (m\d+) as (\d+)', l)
        if m: seen[m[1] or m[3]].append((t, boxAt(t), int(m[2] or m[4]), l.startswith('live') and 'connection before' not in l))
    reached, named, about = {}, set(), {}
    test.about = about
    copied = [t for t, l in ev if l.startswith('== copy_again')]
    def hit(o, t, isNamed, x=''):
        reached.setdefault(o, t); about.setdefault(o, x)
        if isinstance(isNamed, tuple): isNamed = any(re.search(isNamed[0], w) and isNamed[1] in w and t - 0.02 <= a <= t + 2.5 for a, w in said)
        if isNamed: named.add(o)
    P = [t for t, l in ev if l.startswith('== process-')] + [1e9]
    starts = [i for i, (t, l) in enumerate(ev) if l.startswith('== process-')] + [len(ev)]
    elsewhere = {x for t, l in ev for m in [re.match(r'== other_receipt +(m\d+)', l)] if m for x in [m[1]]}
    told_move, saved, refAns, refNo = set(), None, {}, 0
    moved = {x: t for t, l in ev for m in [re.match(r'== moved_in +(\w+)', l)] if m for x in [m[1]]}
    for p, (i0, i1) in enumerate(zip(starts, starts[1:])):
        gave, state, handled, refused, owed = {}, {}, {}, {}, {}
        gaps = collections.Counter(); gapDone = set(); gapOver = {}; pages = 0; readOut = fromStart = False; owedRead = -1.0; shown = {}; ever = {}; twice = set(); places = []; mark = False; word = ended = None; wantsAfter = False; pageNone = None
        lists, sent, unsaid = [], [], []; newestList = 0; follows, ends = {}, {}; told = {}; saveFrom = -1e9; pendNull = None; refuseLines = []; tooLarge = None; steps = collections.defaultdict(list)
        lastSaved = saved; receiptsSent = []
        for t, l in ev[i0:i1]:
            if l.startswith('!!!!'): continue
            m = re.match(r'host gets (m\d+) with', l)
            if m:
                x = m[1]
                if x in handled:
                    h = handled[x]; done = next((a for a, n in places if a > h[0] and n >= h[1]), None)
                    second = [s for s in seen[x] if s[1] == boxAt(t) and s[3]]
                    top = max([s[2] for s in second if done and ev[i0][0] < s[0] < done] or [0]); at = [n for a, n in places if a < t]
                    if done and top > h[1] and at and max(n for a, n in places if h[0] < a < t) < top and not any(done < c < t for c in copied): hit('2', t, names(r'^once: ', x + ' '), x)
                    elif pageNone and h[0] < pageNone < t and not any(h[0] < s[0] < t for s in seen[x]): hit('6', t, names(r'^once: ', x + ' '))
                if x in refused and refused[x] == 'answered': hit('N0', t, names(r'refused for good', x + ' '))
                gave[x] = t; state[x] = 'open'; handled.pop(x, None); continue
            m = re.match(r'the host does not get (m\d+)', l)
            if m: state[m[1]] = 'off'; gave.pop(m[1], None); continue
            m = re.match(r'host gets (gap \w+) with', l)
            if m:
                if m[1] in gapDone and m[1] in gapOver and gapOver[m[1]][1] and pages - gapOver[m[1]][2] <= 1: hit('7', t, names(r'^gap: the host gets', m[1]), m[1])
                continue
            m = re.match(r'host answers (m\d+|gap \w+): (\w+)', l)
            if m:
                x, a = m[1], m[2]
                if x[0] == 'g':
                    if a == 'handled': gapDone.add(x)
                elif a == 'handled':
                    n = max([s[2] for s in seen[x] if s[1] == boxAt(t) and s[0] <= t] or [0])
                    first = min([s[2] for s in seen[x] if s[1] == boxAt(t) and s[0] <= gave.get(x, t)] or [0])
                    state[x] = 'done'; (refused.__setitem__(x, 'owed') if kind.get(x) in UNREAD else handled.__setitem__(x, (t, first)))
                elif a == 'never' and kind.get(x) not in UNREAD: state[x] = 'done'; refused[x] = 'owed'; owed[x] = (t, boxAt(t))
                else: state[x] = 'off'
                if x in refused and x not in owed: owed[x] = (t, boxAt(t))
                continue
            m = re.match(r'refuse (\d+) ', l)
            if m:
                refNo += 1; n = int(m[1]); refuseLines.append((t, boxAt(t), n))
                x = next((k for k, v in seen.items() if any(s[1] == boxAt(t) and s[2] == n for s in v)), None) or next((k for k, v in seen.items() if any(s[2] == n and s[0] <= t for s in v)), None) or next((k for k in reversed(list(owed)) if refused.get(k) == 'owed' and k not in refAns.values()), None); refAns[refNo] = x
                if x and kind.get(x) in SILENT: refused.setdefault(x, 'owed'); owed.setdefault(x, (t, boxAt(t)))
                continue
            m = re.match(r'refuse (\d+): (\w+)', l)
            if m:
                x = refAns.get(int(m[1]))
                if x and m[2] in ('refused', 'not_here'): refused[x] = 'answered'
                continue
            m = re.match(r'mail \d+: \[([^\]]*)\], (\d+) gaps, through (\d+), more (\w+), wait (\d+)', l)
            if m:
                pages += 1; readOut = False; owedRead = t + (int(m[5]) / 1000 if m[5] != '0' else 1.5 if m[4] == 'true' else 0)
                if not m[1] and m[3] == '0' and m[4] == 'false' and m[5] != '0': pageNone = t
                if fromStart and int(m[3]): shown = {}
                twice |= {x for x, k in collections.Counter(m[1].split()).items() if k > 1}
                for x in m[1].split(): shown[x] = ever[x] = (t, boxAt(t), int(m[3]))
                continue
            m = re.match(r'receipt \d+: the place is (\d+)', l)
            if m:
                places.append((t, int(m[1])))
                for g in gapDone: gapOver.setdefault(g, (t, readOut or owedRead > t, pages))
                continue
            if re.match(r'mail (after|from) ', l): readOut = True; fromStart = l.startswith('mail from'); continue
            m = re.match(r'receipt (\d+) handled', l)
            if m:
                n, b = int(m[1]), boxAt(t); receiptsSent.append((t, n))
                # A receipt that the service answers with another mailbox went out before the library had heard of that one.
                if next((l2.endswith('other_mailbox 0') for t2, l2 in ev if t2 > t and re.match(r'receipt \d+: ', l2)), False): continue
                if ended: hit('9', t, names(r'^(stop|end for good): receipt '))
                for x, v in seen.items():
                    mine = [s[2] for s in v if s[1] == b and s[0] <= t]
                    if not mine or min(mine) > n: continue
                    if state.get(x) == 'open' and x not in elsewhere and gave[x] < max(c for c in cuts if c <= t) and max(mine) <= n: hit('4', t, names(r'passes ' + x + r', which the host'), x)
                    if x in shown and shown[x][1] == b and x not in twice and x not in gave and x not in refused and kind.get(x) not in SILENT + ('gap',) and max(mine) <= n:
                        hit('1', t, names(r'passes ' + x + r', which is neither'), x)
                    if refused.get(x) == 'owed' and owed[x][1] != b and x in ever and ever[x][1] == b and not any(rb == b and rn in mine for _, rb, rn in refuseLines): hit('3', t, names(r'(passes ' + x + r', whose refusal|no refusal goes out for ' + x + r'$)'), x)
                continue
            m = re.match(r'heartbeat at host (\d+)', l)
            if m:
                n, b = int(m[1]), boxAt(t)
                x = next((k for k, v in seen.items() if any(s[1] == b and s[2] == n and s[0] <= t for s in v)), None)
                if x and kind.get(x) in SILENT and x not in gave and not any(k in gave and any(s[2] == n for s in v) for k, v in seen.items()): hit('5', t, names(r'^heartbeat: heartbeat at host ' + m[1]), x)
                continue
            if re.match(r'== (stop|end)\b', l) or l.startswith('fault: host_ends') or l.startswith('fault: host_stops'): word = word or t; continue
            if l.startswith('heartbeat ends') or l.startswith('list ends'):
                if not ended and wantsAfter and any(h[0] > max([a for a, _ in receiptsSent] or [-1e9]) for h in handled.values()): hit('8', t, names(r'no receipt has'))
                if l.startswith('list ends') and tooLarge: hit('12', t, names(r'^(list in the end: the end of|end for good: list ends .* names another)'))
                ended = ended or t; continue
            if l.startswith('heartbeat ') and 'replaces wanted' in l and word: wantsAfter = True
            m = re.match(r'== (follow|unfollow|other_program|taken_off) *(.*)', l)
            if m:
                for x in m[2].split():
                    steps[x].append((t, m[1]))
                    if m[1] == 'follow': follows[x] = t
                    if m[1] == 'unfollow': ends[x] = t; follows.pop(x, None)
                continue
            m = re.match(r'list on (\d+)\s+(start )?(new )?(whole )?\+(\d+) -(\d+)', l)
            if m:
                if pendNull and mark and not m[4]: hit('13', t, names(r'^add back: '))
                pendNull = None; sent.append([t, int(m[1]), bool(m[2]), bool(m[4]), int(m[5]), int(m[6]), None]); continue
            if l.startswith('the host is asked'): pendNull = None; continue
            m = re.match(r'list (\d+): (\w+)(?: (\d+) \[([^\]]*)\])?', l)
            if m:
                k = [s for s in sent if s[6] is None]; mine = k[0] if k else None
                if m[2] == 'list_too_large' and any(s[2] for s in k[1:]): tooLarge = t
                if m[2] in ('stored', 'changed'):
                    has = set(m[4].split())
                    if int(m[1]) < newestList: continue
                    newestList = int(m[1]); lists.append((t, m[2], int(m[3]), has, mine[0] if mine else t, mine[5] if mine else 0)); tooLarge = None if m[2] == 'stored' else tooLarge
                    if m[2] == 'changed' and mine and mine[2] and mine[1] == 0 and not mine[3]: pendNull = t
                if m[2] in ('stored', 'changed', 'no_list', 'list_too_large'):
                    for s in k: s[6] = m[2]
                elif mine: mine[6] = m[2]
                continue
            if re.match(r'save +', l):
                if 'list was asked' in l: mark = True
                if 'ask is over' in l: mark = False
                on = set(re.findall(r'taken on (\w+) \(', l)); off = set(re.findall(r'taken off (\w+) \(', l)); told_move |= on
                for x in off:
                    if x in told and not any(told[x] < s[0] < t and s[1] in ('other_program', 'taken_off') for s in steps[x]) and not any(told[x] < q[0] <= t and x in q[3] for q in lists) and any(q[1] == 'stored' and told[x] < q[0] <= t and q[4] < told[x] and q[5] for q in lists):
                        hit('14', t, names(r'as taken off, want map\[\]'))
                    told[x] = t
                m = re.match(r'save +list (\d+) \[([^\]]*)\]', l)
                if m:
                    now = set(m[2].split()); mid = [q for q in lists if saveFrom <= q[0] <= t and q[2] <= int(m[1]) or q[0] > saveFrom and q[0] <= t]
                    for x in (lastSaved or set()) & now:
                        gone = next((i for i, q in enumerate(mid) if x not in q[3] and not (q[1] == 'stored' and q[5])), None)
                        if gone is None or x in on | off: continue
                        back = next((q for q in mid[gone + 1:] if x in q[3]), None)
                        if back and back[1] == 'changed' and x in follows: hit('10', t, any(re.search(r'^told: the host hears', w) and x in topics(w.split('want ')[-1]) and abs(a - t) < 0.5 for a, w in said), x)
                    for x in (lastSaved or set()) - now - on - off:
                        kept = next((i for i, q in enumerate(mid) if q[1] == 'changed' and q[5] and x in q[3]), None)
                        if kept is not None and x in follows and any(x not in q[3] and q[1] == 'changed' for q in mid[kept + 1:]) and not any(q[1] == 'stored' and q[5] for q in mid[kept + 1:]): hit('11', t, any(re.search(r'^told: the host hears', w) and x in topics(w.split('want ')[-1]) and abs(a - t) < 0.5 for a, w in said), x)
                    if p:
                        for x in moved:
                            if x in now and x not in told_move and x in (saved0 or set()) and any(q[1] == 'stored' and x in q[3] for q in lists): hit('15', t, any(re.search(r'want map\[.*:move', w) and ev[i0][0] <= a <= t + 0.5 for a, w in said), x)
                    lastSaved = now
                saveFrom = t; continue
        saved = saved0 = lastSaved
    for _, w in said:
        if w.startswith('panic:'): hit('panic', 0, True)
    # The word of a move that the judge misses. Where the host follows the topic already, it asks for too much.
    for t, l in ev:
        m = re.search(r'as taken on, want map\[(.*)\]$', l) if l.startswith('!!!!') else None
        for x in {SHORT[k] for k in re.findall(r'(ACME-\d|OPS-\d|7\.ci)[^ ]*:move', m[1])} if m else ():
            hit('the judge wants the word move', t, True, x)
    # 3, its other half: the core's own check before a receipt fails behind a refusal, and the reading begins anew.
    if any(l.startswith('unsafe:') for l in lines):
        for t, w in said:
            if 'goes out without a reason' in w and any(t - 6 <= a <= t and re.search(r'^refuse \d|answers m\d+: never', l) for a, l in ev): hit('3, the other half', t, True)
    return reached, named, any(re.match(r'== restore', l) for _, l in ev), any(l.startswith('== copy_again') for _, l in ev)
if __name__ == '__main__':
    table = {}
    for part in ('drawn', 'more'):
        files = sorted(glob.glob(f'out/{name}-{part}.?.gz'))
        if not files: continue
        runs = 0; hits = collections.defaultdict(list)
        def done(cur, lines):
            r, n, rest, again = test(lines)
            for o in r: hits[o].append((len(lines), cur, o in n, rest, again))
        for f in files:
            cur, lines = None, []
            for l in gzip.open(f, 'rt'):
                if l.startswith('=== RUN'):
                    if cur: done(cur, lines)
                    cur, lines = l.split()[2][2:], []; runs += 1
                else: lines.append(l)
            if cur: done(cur, lines)
        table[part] = {o: sorted(h) for o, h in hits.items()}
        print(f'#### {part}: {runs} runs'); print('| Order | Reached | Named by the judge | Named, and no restore in the run | Shortest named | Shortest not named |\n| --- | --- | --- | --- | --- | --- |')
        for o in [str(i) for i in range(1, 16)] + ['N0', 'panic']:
            h = sorted(hits.get(o, [])); y = [x for x in h if x[2]]; no = [x for x in h if not x[2]]
            print(f"| {o} | {len(h)} | {len(y)} | {sum(1 for x in y if not x[3])} | {y[0][1][:60] if y else '-'} | {no[0][1][:60] if no else '-'} |")
    json.dump(table, open(f'out/{name}-exact.json', 'w'))
