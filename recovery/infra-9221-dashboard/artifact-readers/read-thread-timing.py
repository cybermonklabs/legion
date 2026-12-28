from io import BytesIO
import json
import re
import sys
import tarfile
import zipfile

MATCH = re.compile(r'^(Before Hooks|After Hooks|Fixture |Create context|(?:Close|Dispose) context|Launch browser|Expect .*?(attribute|visible|URL))', re.IGNORECASE)

with tarfile.open(sys.argv[1], 'r:gz') as archive:
    traces = [entry for entry in archive.getmembers() if entry.name.endswith('trace.zip') and '2060' in entry.name and 'link-opens-the-thread' in entry.name]
    if not traces:
        raise SystemExit('UNKNOWN: no retained shard 2060 trace for the named browser case')
    for entry in traces:
        stream = archive.extractfile(entry)
        assert stream is not None
        with zipfile.ZipFile(BytesIO(stream.read())) as bundle:
            names = [name for name in bundle.namelist() if name == 'test.trace']
            if not names:
                raise SystemExit('UNKNOWN: no test.trace member')
            for name in names:
                rows = [json.loads(line) for line in bundle.read(name).splitlines()]
                by_id = {row.get('callId'): row for row in rows if row.get('type') == 'after'}
                timed = [row for row in rows if row.get('type') == 'before' and 'startTime' in row]
                if not timed:
                    raise SystemExit('UNKNOWN: no timed Playwright test steps')
                first = min(row['startTime'] for row in timed)
                print(entry.name)
                matched = 0
                for row in timed:
                    title = row.get('title', '')
                    if "does not open the thread's record" in title:
                        title = "Expect attribute"
                    label = MATCH.search(title)
                    if not label:
                        continue
                    if label.group(2):
                        title = "Expect " + label.group(2).lower()
                    elif title.startswith("Fixture "):
                        title = re.match(r'Fixture "[A-Za-z]+"', title).group(0)
                    else:
                        title = label.group(0)
                    end = by_id.get(row.get('callId'), {})
                    start = (row['startTime'] - first) / 1000
                    duration = (end['endTime'] - row['startTime']) / 1000 if 'endTime' in end else None
                    tag = 'error' if 'error' in end else 'completed' if end else 'unknown'
                    elapsed = f"{duration:.3f}s" if duration is not None else "unknown"
                    print(f'{start:8.3f}s  {elapsed:>8}  {tag:<9} {title}')
                    matched += 1
                if not matched:
                    raise SystemExit('UNKNOWN: no selected step names matched')
