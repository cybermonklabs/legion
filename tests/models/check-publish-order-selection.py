import argparse
from pathlib import Path


def missing_targets(expected, selected):
    return sorted(expected - selected)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("expected", type=Path)
    parser.add_argument("selected", type=Path)
    args = parser.parse_args()
    rows = args.expected.read_text().splitlines()
    expected = set(rows)
    if len(expected) != 17 or len(rows) != len(expected) or any(not row.startswith("//") for row in rows):
        parser.error("the fixed inventory must name the 17 distinct required targets")
    selected = set(args.selected.read_text().splitlines())
    missing = missing_targets(expected, selected)
    if missing:
        parser.exit(1, "publish-order selection omits required targets:\n" + "\n".join(missing) + "\n")
    for target in sorted(expected):
        missing = missing_targets(expected, selected - {target})
        if missing != [target]:
            parser.exit(1, "the selection checker accepted the removal of " + target + "\n")
    print("all 17 required targets selected; each removal control rejected")


if __name__ == "__main__":
    main()
