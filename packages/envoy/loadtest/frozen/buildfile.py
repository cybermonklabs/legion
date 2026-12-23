"""The bracket structure of a BUILD.bazel file's lines, for resolve-build-list.py and skip-append.py.

scan() keeps a stack of the brackets open after each line, outside strings and comments. Each entry
is (bracket, name): for a ( the name it calls (go_test, glob, anchored), for a [ the keyword whose
direct value it is (deps = [), else None, so a list inside an expression has no name."""
import re

CALL = re.compile(r"(\w+)\s*$")
KEYWORD = re.compile(r"(?:^|[\s,(])(\w+)\s*=\s*$")
ELEMENT = re.compile(r"""\s*("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'),\s*(#.*)?\n?""")


def scan(line, stack):
    """Pushes and pops the brackets of one line; False when a bracket closes one it did not open."""
    quote = None
    i = 0
    while i < len(line):
        ch = line[i]
        if quote:
            if ch == "\\":
                i += 1
            elif line.startswith(quote, i):
                i += len(quote) - 1
                quote = None
        elif ch == "#":
            break
        elif ch in "\"'":
            quote = ch * 3 if line.startswith(ch * 3, i) else ch
            i += len(quote) - 1
        elif ch in "([{":
            m = (CALL if ch == "(" else KEYWORD if ch == "[" else None)
            m = m.search(line[:i]) if m else None
            stack.append((ch, m.group(1) if m else None))
        elif ch in ")]}":
            if not stack or "([{"[")]}".index(ch)] != stack[-1][0]:
                return False
            stack.pop()
        i += 1
    return True


def element(line):
    """Whether a line is one whole list element: a string literal and its comma, maybe a comment."""
    return ELEMENT.fullmatch(line) is not None
