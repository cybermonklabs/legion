import os
from pathlib import Path
import runpy


judge = runpy.run_path(str(Path(__file__).with_name('role-receipt.py')))
output = Path(os.environ['ROLE_CONTROL_OUTPUT'])
written = judge['read'](output / 'harness-write.json')
view = judge['read'](output / 'harness-results.json')
head = os.environ['ROLE_CONTROL_HEAD']
issue = written['result']['issue_key']
judge['reject_harness_result'](written, view, issue, head)
