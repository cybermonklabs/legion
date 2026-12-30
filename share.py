"""share.py <ages.txt> < rows of share.sql: the share of the issue versions holding at each past time that carry a mark, and the same over all reads, each age as often as it was read."""
import sys
often = dict(tuple(map(int, l.split())) for l in open(sys.argv[1]) if l.strip()); rows = {int(r[0]): list(map(int, r[1:])) for r in (l.split('|') for l in sys.stdin if '|' in l)}
for a, (issues, since, marked, size) in sorted(rows.items()): print(f"SHARE age {a:>10} s, read {often[a]:>2} times: {issues} issues hold, {since} replaced since ({since / issues:.1%}), {marked} marked version ({marked / issues:.1%}), {size / 1e6:.1f} MB of them")
reads = sum(often[a] for a in rows); s = [sum(often[a] * rows[a][i] for a in rows) / reads for i in range(4)]
print(f"SHARE over {reads} reads of {sum(often.values())}, ages with no issue {sorted(set(often) - set(rows))}: on average {s[0]:.0f} issues hold, {s[1]:.0f} replaced since ({s[1] / s[0]:.1%}), {s[2]:.0f} marked version ({s[2] / s[0]:.1%}), {s[3] / 1e6:.1f} MB of them")
