"""The mutation of pre-design.sh's no-lens-step control, applied to a scratch copy.

usage: python3 mutate.py <copy> no-lens-step

It takes the lens step out of the architect's role text
(packages/daemon/internal/prompts/roles/architect.md): the list item that starts
"**Lenses before the design.**" with every line under it, up to the next item of that list, and the
words of workflow step 1 that point at it ("and the lenses"). It prints the diff, and exits 1 where
the text holds no such item, so a control whose mutation no longer applies fails rather than run
the head unchanged.
"""
import difflib
import pathlib
import re
import sys

ROLE = "packages/daemon/internal/prompts/roles/architect.md"
ITEM = re.compile(r"^- \*\*Lenses before the design\.\*\*")
NEXT = re.compile(r"^(- |#)")


def ablate(text):
    lines = text.splitlines(keepends=True)
    kept, inside, dropped = [], False, 0
    for line in lines:
        if ITEM.match(line):
            inside, dropped = True, dropped + 1
            continue
        if inside and NEXT.match(line):
            inside = False
        if not inside:
            kept.append(line)
    if not dropped:
        return None
    return "".join(kept).replace(" and the lenses of \"The spec\"", " of \"The spec\"")


def main():
    copy, arm = pathlib.Path(sys.argv[1]), sys.argv[2]
    if arm != "no-lens-step":
        sys.exit(f"mutate.py: no mutation is named {arm}")
    path = copy / ROLE
    before = path.read_text()
    after = ablate(before)
    if after is None:
        sys.exit(f"mutate.py: {path} holds no lens step")
    path.write_text(after)
    sys.stdout.writelines(difflib.unified_diff(before.splitlines(keepends=True), after.splitlines(keepends=True), f"a/{ROLE}", f"b/{ROLE}"))


if __name__ == "__main__":
    main()
