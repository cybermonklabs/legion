#!/usr/bin/env python3
"""Write timing-only minima from two JSONL search-record datasets.

Usage: python3 embed-pair-minima.py RECENT.jsonl OLDER.jsonl OUTPUT.txt
Each dataset is paired separately, using successful embed steps and the same
200 ms searched_at window as the analysis. Durations retain integer microseconds.
"""
import json
import sys
from datetime import datetime
from pathlib import Path


def minima(path):
    sequence = []
    with open(path, encoding="utf-8") as records:
        for line in records:
            if not line.strip():
                continue
            record = json.loads(line)
            step = next((s for s in record.get("steps") or [] if s["name"] == "embed"), None)
            if step is not None and step["outcome"] == "ok":
                searched = datetime.fromisoformat(record["searched_at"].replace("Z", "+00:00")).timestamp()
                sequence.append((searched, step["us"]))
    sequence.sort(key=lambda item: item[0])
    result = []
    for i, (start, duration) in enumerate(sequence):
        for later, other in sequence[i + 1:]:
            if later - start > 0.2:
                break
            result.append(min(duration, other))
    return result


if __name__ == "__main__":
    if len(sys.argv) != 4:
        raise SystemExit(__doc__)
    values = minima(sys.argv[1]) + minima(sys.argv[2])
    Path(sys.argv[3]).write_text("".join(f"{value}\n" for value in values), encoding="utf-8")
    print(f"wrote {len(values)} pair minima in microseconds")
