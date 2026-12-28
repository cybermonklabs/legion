import base64
import copy
import json
import sys
import tarfile
from decimal import Decimal


def attachments(value):
    if isinstance(value, list):
        for item in value:
            yield from attachments(item)
    elif isinstance(value, dict):
        if value.get("name") == "rewrite-samples" and "body" in value:
            yield value["body"]
        for item in value.values():
            yield from attachments(item)


archive, member = sys.argv[1:]
with tarfile.open(archive) as proof:
    source = proof.extractfile(member)
    if source is None:
        sys.exit(f"UNKNOWN: {member} contains no frames")
    recordings = list(attachments(json.load(source)))
if len(recordings) != 1:
    sys.exit(f"UNKNOWN: expected one raw attachment, read {len(recordings)}")
rows = json.loads(base64.b64decode(recordings[0]), parse_float=Decimal)
badge = next(i for i, row in enumerate(rows) if row["badge"] == "Rewrite failed")
handback = next(i for i in range(badge, len(rows)) if rows[i - 1]["original"] and not rows[i]["original"])
fields = ("options", "answer")


def relative(row, field):
    return row[field] + row["scrollY"] + (row["pane"] or 0) - row["question"]


def step(reading, index, field):
    return relative(reading[index], field) - relative(reading[index - 1], field)


def motion(reading):
    steps = [(i, tuple(step(reading, i, field) for field in fields)) for i in range(badge, len(reading))]
    return [(i, distances) for i, distances in steps if any(abs(px) > 1 for px in distances)]


height_delta = rows[handback]["height"] - rows[handback - 1]["height"]
content_delta = rows[handback]["content"] - rows[handback - 1]["content"]
assert height_delta < -1 and content_delta < -1
assert rows[handback]["visible"] == rows[0]["visible"] == rows[-1]["visible"]
assert rows[-1]["height"] == rows[handback]["height"]

control = copy.deepcopy(rows)
for i in range(badge - 1, handback):
    for field in fields:
        control[i][field] += step(rows, handback, field) + 10
planted = motion(control)
assert planted == [(handback, (-10, -10))]
assert all(abs(px - height_delta) > 1 for px in planted[0][1])

measured = motion(rows)
assert [frame for frame, _ in measured] == [handback]
assert all(abs(px - height_delta) <= 1 for px in measured[0][1])
assert all(abs(relative(rows[-1], field) - relative(rows[0], field)) <= 1 for field in fields)
max_gap = max(later["t"] - earlier["t"] for earlier, later in zip(rows, rows[1:]))
assert max_gap <= 50
print(f"Planted {planted} fails against the measured {height_delta} px height change")
print(f"{len(rows)} frames, max gap {max_gap} ms, failed badge {badge}, hand-back {handback}")
print(f"Height {rows[handback - 1]['height']} to {rows[handback]['height']} px, movements {measured}")
print(f"Final controls after hand-back match their initial positions relative to the question")
