from collections import Counter
import json
from pathlib import Path
import re
from sys import argv

mode, name = argv[1:]
path = Path(name)
if mode == 'apply':
    source = path.read_text()
    substitutions = (
        ('import { signIn } from "./users";', 'import { signIn } from "./users";\nimport { sessionIds } from "./session-ids";'),
        ('    const reads: string[] = [];', '''    const reads: string[] = [];
    const started = performance.now();
    const elapsed = () => Math.round((performance.now() - started) * 100) / 100;
    const events: { path: string; at: number }[] = [];
    const plannerPath = `/api/v1/agents/states?id=${sessionIds.planner}`;
    const plannerResponses: { status: number; at: number }[] = [];
    page.on("response", (response) => {
      const url = new URL(response.url());
      if (response.request().method() === "GET" && url.pathname + url.search === plannerPath) {
        plannerResponses.push({ status: response.status(), at: elapsed() });
      }
    });'''),
        ('        reads.push(url.pathname + url.search);', '''        reads.push(url.pathname + url.search);
        events.push({ path: url.pathname + url.search, at: elapsed() });'''),
        ('    await visitNavigation(page, "/", width);', '    await visitNavigation(page, "/", width);\n    const navigationReady = elapsed();'),
        ('    const key = `${info.project.name}-${width}`;', '''    const key = `${info.project.name}-${width}`;
    console.log("NAV_TIMING", key, JSON.stringify({ events, plannerPath, plannerResponses, navigationReady, networkIdle: elapsed() }));'''),
    )
    for before, after in substitutions:
        if source.count(before) != 1:
            raise SystemExit(f'Expected one source anchor for {before!r}')
        source = source.replace(before, after)
    path.write_text(source)
    raise SystemExit(0)

if mode != 'verify':
    raise SystemExit('Expected apply or verify')
keys = {'chromium-1440', 'chromium-1024', 'iphone-390'}

def arm(label):
    text = (path / f'{label}.log').read_text()
    rows = {}
    for key, value in re.findall(r'^NAV_TIMING (\S+) (\{[^\n]+\})', text, re.M):
        if key in rows:
            raise SystemExit(f'UNKNOWN: duplicate {label} timing record for {key}')
        rows[key] = json.loads(value)
    if set(rows) != keys:
        raise SystemExit(f'UNKNOWN: {label} timing population is {sorted(rows)}, expected {sorted(keys)}')
    return rows

result = 0
baseline = arm('baseline')
candidate = arm('real')
for key in sorted(keys):
    counts = {}
    for label, table in (('baseline', baseline), ('candidate', candidate)):
        item = table[key]
        events = item['events']
        counts[label] = Counter(event['path'] for event in events)
        milestones = item['navigationReady'], item['networkIdle']
        if not events or not 0 <= milestones[0] <= milestones[1]:
            print(f'UNKNOWN: {label} {key} has no valid event population and milestones')
            result = 1
            continue
        if key == 'iphone-390':
            responses = item['plannerResponses']
            planner = counts[label][item['plannerPath']]
            if planner != 1 or len(responses) != 1 or responses[0]['status'] != 200 or responses[0]['at'] > milestones[0]:
                print(f'FAIL: {label} {key} Planner GET responses {responses}, occurrences {planner}')
                result = 1
        print(f'NAV_TIMING_RESULT {label} {key} events={len(events)} navigation_ready_ms={milestones[0]} network_idle_ms={milestones[1]} planner={item["plannerResponses"]}')
    extra = dict(counts['candidate'] - counts['baseline'])
    missing = dict(counts['baseline'] - counts['candidate'])
    print(f'NAV_TIMING_MULTISET {key} extra={extra} missing={missing}')
    if extra or missing:
        result = 1
raise SystemExit(result)
