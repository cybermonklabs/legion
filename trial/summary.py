"""Print one line per Bazel command of a pass: heap after full collections, wall time, free memory."""
import datetime
import json
import re
import sys
from pathlib import Path

d = Path(sys.argv[1])
MIB = 1 << 20

# <epoch> start <pass> | <epoch> end <phase> | exit <status>
marks = [line.split() for line in (d / 'phases.txt').read_text().splitlines()]
status = [m[1] for m in marks if m[0] == 'exit']
marks = [(float(m[0]), m[1], m[2]) for m in marks if m[0] != 'exit']

full, other = [], []
for log in sorted(d.glob('gc.log*')):
    for line in log.read_text(errors='replace').splitlines():
        m = re.match(r'\[([^\]]+)\]\[[^\]]+\] GC\(\d+\) (Pause .*?) (\d+)M->(\d+)M\((\d+)M\) ([\d.]+)ms', line)
        if not m:
            continue
        when = datetime.datetime.strptime(m[1], '%Y-%m-%dT%H:%M:%S.%f%z').timestamp()
        row = (when, m[2].strip(), int(m[3]), int(m[4]), float(m[6]))
        (full if 'Pause Full' in m[2] else other).append(row)

memory = [tuple(map(float, line.split())) for line in (d / 'memory.txt').read_text().splitlines() if len(line.split()) == 4]
events = {}
for name, phase in (('bep.jsonl', 'test'), ('build.jsonl', 'build')):
    path = d / name
    if path.exists():
        for line in path.read_text().splitlines():
            row = json.loads(line)
            if 'buildMetrics' in row:
                events[phase] = row['buildMetrics']

rows = []
start = marks[0][0]
for end, _, phase in marks[1:]:
    fulls = [r for r in full if start <= r[0] <= end]
    others = [r for r in other if start <= r[0] <= end]
    mem = [m for m in memory if start <= m[0] <= end]
    ev = events.get(phase, {})
    natural = [r for r in fulls if 'Diagnostic' not in r[1] and 'Heap Inspection' not in r[1]]
    rows.append({
        'phase': phase,
        'wall_s': round(end - start),
        'bep_peak_mib': int(ev.get('memoryMetrics', {}).get('peakPostGcHeapSize', 0)) // MIB,
        'max_after_full_mib': max((r[3] for r in fulls), default=None),
        'last_after_full_mib': fulls[-1][3] if fulls else None,
        'full_gcs': len(fulls),
        'unforced_full_gcs': len(natural),
        'gc_pause_s': round(sum(r[4] for r in fulls + others) / 1000),
        'min_free_mib': round(min((m[1] for m in mem), default=0) / 1024),
        'max_server_rss_mib': round(max((m[2] for m in mem), default=0) / 1024),
        'server_cpu_s': round((mem[-1][3] - mem[0][3]) / 100) if mem else None,
        'configured': ev.get('targetMetrics', {}).get('targetsConfigured'),
        'actions': ev.get('actionSummary', {}).get('actionsExecuted'),
        'analysis_s': round(int(ev.get('timingMetrics', {}).get('analysisPhaseTimeInMs', 0)) / 1000),
    })
    start = end
(d / 'summary.json').write_text(json.dumps({'pass': d.name, 'exit': status, 'phases': rows}, indent=1))
for row in rows:
    print('SUMMARY', d.name, json.dumps(row))
print('SUMMARY', d.name, 'exit', *status)
