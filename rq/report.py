import json
d="/legion/scratch/tmp/rq/"
print(json.dumps({"head": open(d+"head").read().strip(), "note": open(d+"note.txt").read().strip()}))
