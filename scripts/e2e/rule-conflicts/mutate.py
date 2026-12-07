"""The mutation of rule-conflicts.sh's ablated-checkers control, applied to a scratch copy.

usage: python3 mutate.py <copy> ablated-checkers

It takes out of each of the two rebuilt checker definitions (spec-reviewer and plan-reviewer,
packages/pi-legion/profiles/rebuilt/agents/) the numbered item on rules that together make the work
impossible, and every later line of the definition that names such rules, and prints the diff. It
exits 1 where a definition holds no such item, so a control whose mutation no longer applies fails
rather than run the head unchanged.
"""
import difflib
import pathlib
import re
import sys

AGENTS = "packages/pi-legion/profiles/rebuilt/agents"
ITEM = re.compile(r"^\d+\. \*\*Rules that together make the work impossible\.\*\*")


def ablate(text):
    lines = text.splitlines(keepends=True)
    kept, dropped = [], 0
    for line in lines:
        if ITEM.match(line):
            dropped += 1
            continue
        kept.append(line)
    if not dropped:
        return None
    # The counts the definitions give of their own items ("these thirteen things") stay: a reader
    # finds one item fewer, which changes nothing the control reads.
    return "".join(kept)


def main():
    copy, arm = pathlib.Path(sys.argv[1]), sys.argv[2]
    if arm != "ablated-checkers":
        sys.exit(f"mutate.py: no mutation is named {arm}")
    for name in ("spec-reviewer.md", "plan-reviewer.md"):
        path = copy / AGENTS / name
        before = path.read_text()
        after = ablate(before)
        if after is None:
            sys.exit(f"mutate.py: {path} holds no item on rules that together make the work impossible")
        path.write_text(after)
        sys.stdout.writelines(difflib.unified_diff(before.splitlines(keepends=True), after.splitlines(keepends=True),
                                                   f"a/{AGENTS}/{name}", f"b/{AGENTS}/{name}"))


if __name__ == "__main__":
    main()
