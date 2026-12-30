# exact14.py NAME: the fourteen orders of 883cfe51 in out/NAME-drawn and out/NAME-more, each by the wrong act that the log shows.
# "Reached" is a run in which the library did it, "named" one of these in which the judge says so at that time.
import re, gzip, glob, sys, collections, json, multiprocessing
def test(lines):
    ev = []
    for l in lines:
        m = re.match(r'\s*(-?\d+\.\d+)\s+(.*)', l)
        if m: ev.append((float(m[1]), m[2].rstrip()))
    ev = [e for i, e in enumerate(ev)]
    said = [(t, l[5:]) for t, l in ev if l.startswith('!!!!')]
    reached, named, about = {}, set(), {}; test.about = about
    def hit(o, t, rule, x='', late=2.5):
        reached.setdefault(o, t); about.setdefault(o, x)
        if any(re.search(rule, w) and t - 0.02 <= a <= t + late for a, w in said): named.add(o)
    starts = [i for i, (t, l) in enumerate(ev) if l.startswith('== process-')] + [len(ev)]
    saved = set(); mark = False
    rights = [(-1e9, 'full')] + [(t, l.split()[-1]) for t, l in ev if l.startswith('== the rights are')]
    for i0, i1 in zip(starts, starts[1:]):
        mark = mark or any(l.startswith('== host_has') for t, l in ev[max(0, i0 - 8):i0])
        asked = None; since = [saved]; lacks = low = False; last = None; failed = False; failLog = None; before = (saved, since); gone = None; heard = set(); laters = {}; follows = {}; sentAt = None
        moves = {}; rightsAt = -9; seen = collections.defaultdict(dict); firstPage = {}; handled = {}; places = []; copied = -9; empty = 0; emptyAt = -9; lastRead = ['', '']; refusedAt = {}; refNumbers = set(); box = None; newest = 0; lastNumber = {}
        paged = {}
        for t, l in ev[i0:i1]:
            for x, (a, b) in list(refusedAt.items()):
                if t > a + 10: refusedAt.pop(x); hit('8', a, r'(no refusal goes out for ' + x + r'$|^place: (no receipt names|receipt .* names an older))', x, 12)
            if l.startswith('!!!!'): continue
            if re.match(r'== (the process ends|the rights are|connection \d+ (breaks|stands)|stop|end)', l):
                asked = None; refusedAt = {}; empty = 0
                if 'rights are' in l: rightsAt = t
            if l.startswith('== copy_again'): copied = t
            if l.startswith('the host is asked'): asked = t; failLog = None; continue
            if l.startswith('the host names'): asked = None; continue
            m = re.match(r'== (follow|unfollow) +(.*)', l)
            if m:
                for x in m[2].split():
                    if m[1] == 'follow': follows.setdefault(x, []).append(t)
                    else: follows.pop(x, None)
                continue
            m = re.match(r'list on (\d+)\s+(start )?(new )?(whole )?\+(\d+) -(\d+)', l)
            if m:
                change, whole = int(m[5]) + int(m[6]), bool(m[4])
                if asked is not None and not whole: hit('1', t, r'^add back: .* before the host has named|^sign-in: .* has the base')
                if lacks and change and not m[2]: hit('3', t, r'^sign-in: .* carries a change over a list with other rights')
                if failLog and not whole: hit('4', t, r'^add back: ')
                failLog = None
                for x, (a, again) in list(laters.items()):
                    if a <= t < a + 0.9 and int(m[5]) and not any(k != x and any(f > (sentAt or 0) - 1e-6 for f in v) for k, v in follows.items()):
                        hit('6b' if again else '6a', t, r'^waits: list .* names ' + x, x)
                    laters.pop(x)
                if low and not change and not m[2] and not re.search(r'saved [1-9]', l): hit('6c', t, r'^sign-in: list .* carries nothing')
                sentAt = t; lacks = low = False; continue
            m = re.match(r'list (\d+): (\w+)(?: (\d+) \[([^\]]*)\])?(?: in (l\.\d+))?', l)
            if m:
                if int(m[1]) < newest: continue
                newest = int(m[1])
                if m[2] in ('stored', 'changed'):
                    has, n, log = set(m[4].split()), int(m[3]), m[5]; since.append(has); heard.add(n)
                    lacks = m[2] == 'changed' and ' lacks ' in l and [r for a, r in rights if a <= t][-1] == 'full'
                    if failed and mark and last and log != last[1] and m[2] == 'changed': failLog = t
                    low = m[2] == 'changed' and bool(last) and log == last[1] and n < last[0] and not lacks
                    last = (n, log)
                    w = re.search(r' later \[([^\]]*)\]', l)
                    if w:
                        for x in w[1].split(): laters[x] = (t, any(sentAt < f <= t for f in follows.get(x, [])))
                continue
            if l.startswith('the host cannot save it'): failed = True; saved, since = before; continue
            if l.startswith('it is saved'): failed = False; continue
            if re.match(r'save +', l):
                before = (saved, since)
                if 'list was asked' in l: mark = True
                if 'ask is over' in l: mark = False
                if 'follows gone' in l: gone = t; heard = set(); saved = set(); since = [saved]
                off = set(re.findall(r'taken off (\S+) \(changed_elsewhere\)', l)); on = set(re.findall(r'taken on (\S+) \(', l)); offAll = set(re.findall(r'taken off (\S+) \(', l))
                for x in re.findall(r'taken on (\S+) \(move\)', l):
                    if x in moves and not any(moves[x] < a < t and b.startswith('the host cannot save') for a, b in ev[i0:i1]): hit('7b', t, r'^told: .*:move\] as taken on, want map\[\]', x)
                    moves[x] = t
                for x in off:
                    if not any(x in s for s in since): hit('7a' if x == 'child' else '2', t, r'^told: .* as taken off, want map\[\]|^save: the host strikes', x)
                m = re.match(r'save +list (\d+) \[([^\]]*)\]', l)
                if m:
                    if gone is not None and int(m[1]) not in heard: hit('5', t, r'^save: the host saves the list \d+, which the library has not taken in')
                    now = set(m[2].split())
                    for x in saved & now - on - offAll:
                        i = next((i for i, s in enumerate(since) if x not in s), None)
                        if i is not None and any(x in s for s in since[i + 1:]) and x not in follows_ended(ev[i0:i1], x, t): hit('neighbour', t, r'^told: the host hears of .* as taken on, want map\[.+\]', x)
                    saved = now; since = [saved]
                continue
            m = re.match(r'live (m\d+) as (\d+) behind', l)
            if m and 'connection before' not in l: seen[m[1]].setdefault(int(m[2]), t); continue
            m = re.match(r'mail \d+: \[([^\]]*)\], (\d+) gaps, through (\d+), more (\w+), wait (\d+) box (\S+)', l)
            if m:
                for x in m[1].split(): firstPage.setdefault(x, t)
                paged = set(m[1].split())
                if box and m[6] != box: handled = {}; places = []
                box = m[6]
            if re.match(r'mail \d+: ', l):
                bare = 'it cannot be read' in l or m and not m[1] and m[2] == '0' and m[4] == 'true'
                empty, emptyAt = (empty + 1 if bare else 0), t; continue
            if re.match(r'mail (after|from) ', l):
                if empty >= 2 and t - emptyAt < 1 and l == lastRead[0] == lastRead[1]: hit('11', t, r'^waits: mail ')
                lastRead = [l, lastRead[0]]
                continue
            m = re.match(r'host gets (m\d+) with', l)
            if m:
                x = m[1]; h = handled.get(x); done = next((a for a, n in places if h and a > h), None)
                if done:
                    known = {n: a for n, a in seen[x].items() if a < done}; at = max(n for a, n in places if h < a < t)
                    if known and max(known) > at and copied < done and known[max(known)] < firstPage.get(x, 1e9): hit('9', t, r'^once: the host gets ' + x + ' again', x)
                handled.pop(x, None); continue
            m = re.match(r'host answers (m\d+): (\w+)', l)
            if m:
                if m[2] == 'handled': handled[m[1]] = t
                if m[2] == 'never' and m[1] in seen and m[1] not in paged and seen[m[1]]: refusedAt[m[1]] = (t, box)
                continue
            m = re.match(r'refuse (\d+) ', l)
            if m:
                for x in list(refusedAt):
                    if int(m[1]) in seen[x] or len(refusedAt) == 1: refusedAt.pop(x)
                continue
            m = re.match(r'receipt \d+: the place is (\d+)', l)
            if m: places.append((t, int(m[1])))
    for a, w in said:
        if re.search(r'^handled: the host hears that m\d+ was handled last, and no page said so', w): reached.setdefault('10', a); named.add('10')
        if w.startswith('panic:'): reached['panic'] = a; named.add('panic')
    return reached, named, any(re.match(r'== restore', l) for _, l in ev), about
def follows_ended(ev, x, t): return {x} if any(re.match(r'== unfollow .*\b' + x + r'\b', l) and a <= t for a, l in ev) else set()
def one(f):
    hits = collections.defaultdict(list); runs = 0; cur = None; lines = []
    def done():
        r, n, rest, about = test(lines)
        for o in r: hits[o].append((len(lines), cur, o in n, rest, about.get(o, '')))
    for l in gzip.open(f, 'rt'):
        if l.startswith('=== RUN'):
            if cur: done()
            cur, lines = l.split()[2][2:], []; runs += 1
        else: lines.append(l)
    if cur: done()
    return runs, dict(hits)
ORDERS = ['1', '2', '3', '4', '5', '6a', '6b', '6c', '7a', '7b', '8', '9', '10', '11', 'neighbour', 'panic']
if __name__ == '__main__':
    name = sys.argv[1]; table = {}
    for part in ('drawn', 'more'):
        files = sorted(glob.glob(f'out/{name}-{part}.?.gz'))
        if not files: continue
        hits = collections.defaultdict(list); runs = 0
        with multiprocessing.Pool(3) as pool:
            for n, h in pool.imap_unordered(one, files):
                runs += n
                for o, v in h.items(): hits[o] += v
        table[part] = {o: sorted(h) for o, h in hits.items()}
        print(f'#### {part}: {runs} runs'); print('| Order | Reached | Named by the judge | Named, and no restore in the run | Shortest named | Shortest not named |\n| --- | --- | --- | --- | --- | --- |')
        for o in ORDERS:
            h = sorted(hits.get(o, [])); y = [x for x in h if x[2]]; no = [x for x in h if not x[2]]
            print(f"| {o} | {len(h)} | {len(y)} | {sum(1 for x in y if not x[3])} | {y[0][1][:60] if y else '-'} | {no[0][1][:60] if no else '-'} |")
    json.dump(table, open(f'out/{name}-exact14.json', 'w'))
