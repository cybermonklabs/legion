"""What packages/envoy/scripts/lib/dispatch-blocks.sh runs over the JSON answers of Dispatch's text
route (GET /api/v1/artifacts/{id}/text?blocks=true) to cut a document version as the replay's export
(ask-repeat-replay.sh) and the decisions scan (ask-repeat-scan-cost.sh) both cut it: a block's from
and to are byte offsets of the markdown the text route answered.

A block's text travels between the commands as the hex of its bytes, one per line, so a text of any
bytes is one line.
"""

import hashlib
import json
import sys


def blocks_of(path):
    with open(path, encoding="utf-8") as f:
        text = json.load(f)
    return text["markdown"].encode(), [
        (b.get("id") or "", b["type"], b["from"], b["to"]) for b in text.get("blocks") or []
    ]


def states_of(path):
    states = {}
    with open(path, encoding="utf-8") as f:
        for line in f:
            if line.strip():
                block, state = line.rstrip("\n").split("\t")
                states[block] = state
    return states


def lines_of(path):
    with open(path, encoding="utf-8") as f:
        return {line.strip() for line in f if line.strip()}


def level_of(text):
    text = text.strip()
    return len(text) - len(text.lstrip(b"#"))


def print_lines(values):
    for value in sorted(values):
        print(value)


def main(argv):
    command = argv[1]
    if command == "ids":
        # ids TEXT: each established block id of the answer, once.
        _, blocks = blocks_of(argv[2])
        print_lines({b for b, _, _, _ in blocks if b})
    elif command == "texts":
        # texts TEXT IDS: the text of each block of the answer whose established id IDS lists.
        markdown, blocks = blocks_of(argv[2])
        ids = lines_of(argv[3])
        print_lines({markdown[f:t].hex() for b, _, f, t in blocks if b in ids})
    elif command == "wanted":
        # wanted TEXT VISIBLE: the text of each block of the answer with no established id that
        # VISIBLE, the texts of visible established blocks, does not hold.
        markdown, blocks = blocks_of(argv[2])
        visible = lines_of(argv[3])
        print_lines({markdown[f:t].hex() for b, _, f, t in blocks if not b} - visible)
    elif command == "candidates":
        # candidates TEXT WANTED: each established id of the answer whose block's text WANTED lists.
        markdown, blocks = blocks_of(argv[2])
        wanted = lines_of(argv[3])
        print_lines({b for b, _, f, t in blocks if b and markdown[f:t].hex() in wanted})
    elif command == "cut":
        # cut VERSION TEXT STATES VISIBLE OUT: writes the markdown to load to OUT and prints
        # "<stored|cut> <hidden> <unverified> <no established id>". STATES is each established id's
        # state; VISIBLE the texts of the visible established blocks of every version and the live
        # document.
        with open(argv[2], encoding="utf-8") as f:
            stored = json.load(f)["markdown"].encode()
        markdown, blocks = blocks_of(argv[3])
        states = states_of(argv[4])
        visible = lines_of(argv[5])
        counts = {"hidden": 0, "unverified": 0, "none": 0}
        withheld = []
        for block, kind, start, end in blocks:
            if block:
                state = states.get(block)
                if state == "visible":
                    continue
                counts["hidden" if state == "hidden" else "unverified"] += 1
            elif markdown[start:end].hex() in visible:
                continue
            else:
                counts["none"] += 1
            withheld.append((kind, start, end))
        out = stored
        if withheld:
            headings = sorted((f, level_of(markdown[f:t])) for _, kind, f, t in blocks if kind == "heading")
            ranges = []
            for kind, start, end in withheld:
                if kind == "heading":
                    level = level_of(markdown[start:end])
                    end = next((f for f, l in headings if f > start and 0 < l <= level), len(markdown))
                ranges.append((start, end))
            ranges.sort()
            kept, at = [], 0
            for start, end in ranges:
                if start > at:
                    kept.append(markdown[at:start])
                at = max(at, end)
            kept.append(markdown[at:])
            out = b"".join(kept)
        with open(argv[6], "wb") as f:
            f.write(out)
        print("cut" if withheld else "stored", counts["hidden"], counts["unverified"], counts["none"])
    elif command == "sha256":
        # sha256 FILE: the sha256 of the file's bytes.
        with open(argv[2], "rb") as f:
            print(hashlib.sha256(f.read()).hexdigest())
    else:
        sys.exit("dispatch_blocks.py: no command " + repr(command))


if __name__ == "__main__":
    main(sys.argv)
