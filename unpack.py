"""unpack.py <log of the Job> <file name>: writes one file that the Job printed, byte for byte, into this directory. It writes nothing and ends 1 unless each piece is there once, in one print, up to the last line that names their number."""
import base64, gzip, pathlib, re, sys
name = sys.argv[2]; parts, ends = {}, []
for line in open(sys.argv[1], errors='replace'):
    if m := re.match(rf'DATA {re.escape(name)} (?:(\d+) (\S+)|end (\d+))\s*$', line):
        if m[3]: ends.append(int(m[3])); continue
        if parts.setdefault(int(m[1]), m[2]) != m[2]: sys.exit(f'{name}: piece {m[1]} is in the log with two texts, so it was printed by two tries')
if len(set(ends)) != 1: sys.exit(f'{name}: {len(ends)} last lines in the log, {sorted(set(ends))}')
if sorted(parts) != list(range(1, ends[0] + 1)): sys.exit(f'{name}: {len(parts)} of {ends[0]} pieces are in the log')
data = gzip.decompress(base64.b64decode(''.join(parts[i] for i in sorted(parts)), validate=True)); pathlib.Path(name).write_bytes(data); print(f'{name}: {len(data)} bytes, {data.count(b"\n")} lines, from {ends[0]} pieces')
