import hashlib
import json
from pathlib import Path
import sys

file = Path(sys.argv[1])
labels = sys.argv[2:]
found = {label: [] for label in labels}
for row in file.read_text().splitlines():
    event = json.loads(row)
    label = event.get('id', {}).get('testSummary', {}).get('label')
    if label in found:
        found[label].append(event['testSummary'])
for label in labels:
    summaries = found[label]
    assert len(summaries) == 1, (label, summaries)
    assert summaries[0]['overallStatus'] == 'PASSED', (label, summaries)
    print('TARGET', label, summaries[0]['overallStatus'], summaries[0].get('totalRunCount'))
print('BEP_SHA256', hashlib.sha256(file.read_bytes()).hexdigest())
