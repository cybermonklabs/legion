import concurrent.futures
from pathlib import Path
import subprocess
import sys

root = Path(__file__).resolve().parent
expected = set(sys.argv[1:]) or {'round4-final-2', 'round4-final-3', 'round4-race', 'round4-p1a', 'round4-p1b'}
received = set()


def collect(event):
    completed = subprocess.run([sys.executable, '-I', str(root / 'collect.py'), *event],
                               cwd='/work/src/legion', capture_output=True, text=True)
    (root / f'{event[0]}.collector.txt').write_text(completed.stdout + completed.stderr)
    print(f'{event[0]} {event[1]} collector exit={completed.returncode}', flush=True)
    print(completed.stdout, completed.stderr, flush=True)
    return completed.returncode


with concurrent.futures.ThreadPoolExecutor(max_workers=3) as executor:
    tasks = []
    print('Waiting for GitHub completion events', flush=True)
    for line in sys.stdin:
        event = line.split()
        if len(event) != 4 or event[0] not in expected or event[0] in received:
            raise ValueError(f'Unexpected or duplicate event: {event}')
        received.add(event[0])
        tasks.append(executor.submit(collect, event))
        if received == expected:
            break
    if received != expected:
        raise RuntimeError(f'Received {len(received)} of {len(expected)} completion events')
    sys.exit(int(any(task.result() for task in tasks)))
