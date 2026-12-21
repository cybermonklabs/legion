#!/usr/bin/env python3
"""Find a race run's unique top-level test declaration without invoking Go.

Only immediate, non-hidden *_test.go files in the selected module package are
read. Comments and string/rune literals do not supply declarations. Declarations
in separate test packages or build-tagged files still make the name ambiguous;
this check fails closed rather than choosing a potentially wrong source file.
"""

import pathlib
import re
import sys


TOKEN = re.compile(
    r"(?P<ignored>//[^\n]*|/\*.*?\*/|\"(?:\\.|[^\"\\])*\"|'(?:\\.|[^'\\])*'|`[^`]*`)"
    r"|[^\W\d]\w*|\S",
    re.DOTALL,
)
BASENAME = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9_.-]*_test\.go")


def declaration_count(source, name):
    tokens = [match.group() for match in TOKEN.finditer(source) if match.lastgroup != "ignored"]
    depth = 0
    count = 0
    for index, token in enumerate(tokens):
        if depth == 0 and token == "func" and tokens[index + 1:index + 3] == [name, "("]:
            count += 1
        if token == "{":
            depth += 1
        elif token == "}":
            depth -= 1
    return count


def main():
    if len(sys.argv) != 5:
        raise ValueError("want module directory, package, top-level test name and optional filename")
    module_arg, package, name, expected = sys.argv[1:]
    if not name.isidentifier() or not name.startswith("Test"):
        raise ValueError("--race needs a top-level test name")
    if expected and not BASENAME.fullmatch(expected):
        raise ValueError("--test-file must be a bare, non-hidden *_test.go filename")
    module = pathlib.Path(module_arg).resolve(strict=True)
    directory = (module / package).resolve(strict=True)
    if not directory.is_relative_to(module) or not directory.is_dir():
        raise ValueError("the selected package must be one directory inside the module")
    matches = []
    for path in sorted(directory.iterdir()):
        if path.name.startswith((".", "_")) or not path.name.endswith("_test.go"):
            continue
        if path.is_symlink() or not path.is_file():
            continue
        count = declaration_count(path.read_text(encoding="utf-8-sig"), name)
        matches.extend([path.name] * count)
    if len(matches) != 1:
        raise ValueError(f"{name} has {len(matches)} top-level declarations in {directory}: {matches}")
    found = matches[0]
    if not BASENAME.fullmatch(found):
        raise ValueError(f"the declaration filename cannot be used for race attribution: {found!r}")
    if expected and expected != found:
        raise ValueError(f"{name} is declared in {found}, not {expected}")
    print(found)


if __name__ == "__main__":
    try:
        main()
    except (OSError, UnicodeError, ValueError) as error:
        print(f"forced-run: exit 2: {error}", file=sys.stderr)
        sys.exit(2)
