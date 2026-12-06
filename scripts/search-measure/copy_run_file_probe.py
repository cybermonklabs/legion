#!/usr/bin/env python3
"""Print how many lines the file an environment variable names holds, never its text."""

import argparse
import json
import os
import sys
from pathlib import Path


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--variable", required=True, help="the environment variable that names the file")
    args = parser.parse_args(argv)

    # Each message names only the variable, so neither the path nor the file's text reaches the log.
    path = os.environ.get(args.variable)
    if not path:
        print(f"{args.variable} is unset or empty", file=sys.stderr)
        return 2
    try:
        data = Path(path).read_bytes()
    except OSError:
        print(f"the file {args.variable} names cannot be read", file=sys.stderr)
        return 2
    lines = data.count(b"\n") + (bool(data) and not data.endswith(b"\n"))
    print(json.dumps({"variable": args.variable, "lines": lines}), flush=True)
    return 0


if __name__ == "__main__":
    sys.exit(main())
