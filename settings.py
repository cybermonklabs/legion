"""settings.py <production.tsv> <here.tsv>: every setting of production's database that this server does not share."""
import sys
read = lambda p: {l.split('\t')[0]: l.rstrip('\n').split('\t')[1:] for l in open(p) if l.count('\t') == 2}
production, here = read(sys.argv[1]), read(sys.argv[2]); unlike = [n for n in sorted(production) if here.get(n, ['-'])[0] != production[n][0]]
for n in unlike: print(f"SETTING {n}: here {here.get(n, ['none'])[0]}, production {production[n][0]} {production[n][1].strip()}".rstrip())
print(f'SETTINGS {len(production) - len(unlike)} of {len(production)} as in production, {len(unlike)} not')
KNOWN = {'huge_pages_status': 'a container has no huge pages', 'jit': 'not available in production, off here', 'track_lockwait_timing': 'a setting of 18.7 alone'}
rest = [n for n in unlike if n not in KNOWN]; print('SETTINGS that differ and are known:', {n: KNOWN[n] for n in unlike if n in KNOWN}); print('SETTINGS GATE', 'open' if not rest else f'shut: {rest}'); sys.exit(1 if rest else 0)
