import pathlib
import re
import sys

metadata = pathlib.Path('.git')
original = 'bcba0cb075ff26b6df2b0906d8777c59999e84fa'
latest = sys.argv[1]
if not re.fullmatch('[0-9a-f]{40}', latest) or latest == original:
    raise SystemExit('Expected a distinct full current-main commit')
worker = 'w4-native-worker.sh'
launch = 'w4-native-submit.sh'
worker_latest = f'w4-native-worker-{latest[:12]}.sh'
for before, after in [(worker, worker_latest), (launch, f'w4-native-submit-{latest[:12]}.sh')]:
    text = (metadata / before).read_text()
    if text.count(original) != 1:
        raise SystemExit(f'Expected one base pin in {before}')
    updated = text.replace(original, latest)
    if before == launch:
        if updated.count(worker) != 1:
            raise SystemExit(f'Expected one worker path in {before}')
        updated = updated.replace(worker, worker_latest)
    destination = metadata / after
    with destination.open('x') as stream:
        stream.write(updated)
    print(destination)
