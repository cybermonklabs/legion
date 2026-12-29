#!/usr/bin/env python3
"""synthetic-corpus.py copies|crowded|refused: a near-copy corpus of invented issues, in the format of packages/envoy/scripts/near-copy-replay.sh.

Its words are syllables from a fixed seed, so it holds no text of Dispatch and is the same on every run. Each word of each title and
spec starts with MARKER, and a leading word of each is MARKER itself, so a line of a run that quotes any of them shows it. copies holds one named
pair, whose query copies its target, so the replay passes. In crowded every fourth create copies an open issue and is not named, so
the replay's false refusals pass their ceiling. In refused the last issue but one has a title over Dispatch's length limit, so its
create is refused and the replay fails there.
"""

import json
import random
import sys

MARKER = "zqxmark"
ISSUES = 80
PROJECT = "SYNTH"


def main():
    if sys.argv[1:] not in (["copies"], ["crowded"], ["refused"]):
        sys.exit(__doc__)
    crowded = sys.argv[1] == "crowded"
    draw = random.Random(7302)
    syllables = [a + b for a in "bdfgklmnprstvz" for b in "aeiou"]
    words = sorted({MARKER + "".join(draw.choices(syllables, k=draw.randint(3, 4))) for _ in range(3000)})

    def text(count):
        return " ".join(draw.sample(words, count))

    def at(number, hour):
        return f"2026-10-{1 + number // 4:02d}T{6 * (number % 4) + hour:02d}:00:00.000000Z"

    filed = {}
    for number in range(1, ISSUES + 1):
        title, spec = MARKER + " " + text(8), "# " + MARKER + " " + text(4) + "\n\n" + "\n\n".join(text(30) for _ in range(3))
        if number == ISSUES or (crowded and number > 8 and number % 4 == 0):
            title, spec = filed[number - 5 if number != ISSUES else 7]
        if sys.argv[1] == "refused" and number == ISSUES - 1:
            title = text(400)
        filed[number] = (title, spec)
        status = [{"at": at(number, 0), "status": "todo"}]
        if number % 10 == 0:
            status.append({"at": at(number, 3), "status": "done"})
        titles = [{"at": at(number, 0), "title": title}]
        versions = [{"number": 1, "created_at": at(number, 0), "markdown": spec}]
        if number % 6 == 0:
            titles.append({"at": at(number, 1), "title": title + " " + text(1)})
            versions.append({"number": 2, "created_at": at(number, 2), "markdown": spec + "\n\n" + MARKER + " " + text(12)})
        parent = f"{PROJECT}-{number - 1}" if number % 9 == 0 else None
        print(json.dumps({
            "record": "issue", "key": f"{PROJECT}-{number}", "created_at": at(number, 0),
            "spec_artifact": f"synthetic-{number}", "status_history": status,
            "parent_history": [{"at": at(number, 0), "parent": parent}], "title_history": titles,
            "ancestors": [parent] if parent else [], "spec_versions": versions}))
    for number in range(9, ISSUES + 1):
        print(json.dumps({"record": "query", "key": f"{PROJECT}-{number}"}))
    print(json.dumps({"record": "pair", "query": f"{PROJECT}-{ISSUES}", "target": f"{PROJECT}-7"}))


main()
