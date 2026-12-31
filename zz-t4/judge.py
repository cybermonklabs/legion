"""Judges the timed edits: `enough` exits 0 once each of the first five edits has three counted runs, `all` prints each row."""
import glob, re, statistics, sys
where, mode = sys.argv[1:3]
LINE = re.compile(r'^EDIT shape=(\S+) operation=change guard=yes situation=(\S+) run=1 edit=(\d+) .*?hold=([\d.]+) .*?request=([\d.]+) .*?on-its-connection=(\d+) .*?counts=(yes|no)')
rows, seen = {}, 0
for path in glob.glob(where + '/turn-*-*-*.log'):
    _, turn, build, _ = path.rsplit('/', 1)[1][:-4].split('-')
    for line in open(path, errors='replace'):
        seen += line.startswith('EDIT ')
        if m := LINE.match(line):
            shape, situation, edit, hold, request, nth, counts = m.groups()
            rows.setdefault((build, shape, situation, int(edit)), []).append((int(turn), float(hold), float(request), counts == 'yes', int(nth)))
read = sum(map(len, rows.values()))
if read != seen or not rows:
    print(f'BAD: {seen} EDIT lines, {read} read'); sys.exit(2)
few = {k: v for k, v in rows.items() if k[0] != 'base' and k[3] <= 5 and sum(r[3] for r in v) < 3}
if mode == 'enough':
    print(f'ENOUGH: {len(few)} of {len(rows)} rows have fewer than three counted runs'); sys.exit(1 if few else 0)
over = {}
for key in sorted(rows):
    build, shape, situation, edit = key
    tries = sorted(rows[key])
    counted = [r for r in tries if r[3]][:3]
    hold_max, request_max = (1.5, 3.3) if situation == 'silent' else (1.0, 1.8)
    def median(of, at): return statistics.median(r[at] for r in of) if of else float('nan')
    h, q, ha, qa = median(counted, 1), median(counted, 2), median(tries, 1), median(tries, 2)
    verdict = 'NOT-JUDGED' if len(counted) < 3 else 'OVER' if h > hold_max or q > request_max else 'within'
    group = over.setdefault((build, shape.split('-')[0], situation, 'first five' if edit <= 5 else 'six to eight'), [0, 0, 0, 0.0, 0.0, 9.0])
    group[0] += 1; group[1] += verdict == 'OVER'; group[2] += verdict == 'NOT-JUDGED'
    group[3], group[4], group[5] = max(group[3], ha), max(group[4], qa), min(group[5], ha)
    shown = ' '.join(f'{r[0]}:{r[1]:.3f}/{r[2]:.3f}{"" if r[3] else "x"}#{r[4]}' for r in tries)
    print(f'ROW {build} {shape} {situation} edit={edit} counted={len(counted)} hold={h:.3f} request={q:.3f} | all {len(tries)}: hold={ha:.3f} request={qa:.3f} | {verdict} | {shown}')
for key, (n, o, u, h, q, low) in sorted(over.items()):
    print(f'SUM {" ".join(key)}: rows={n} over={o} not-judged={u} medians of all tries: hold {low:.3f} to {h:.3f}, request up to {q:.3f}')
