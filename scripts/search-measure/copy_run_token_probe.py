#!/usr/bin/env python3
"""Read the gateway token file each minute without printing the token."""

import argparse
import json
import sys
import time
from pathlib import Path

from copy_token import InvalidToken, token_expiry


def main(argv=None, *, clock=time):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--file", required=True, type=Path)
    parser.add_argument("--minutes", required=True, type=int, help="minutes from the first read to the last")
    args = parser.parse_args(argv)
    if args.minutes < 0:
        parser.error("--minutes cannot be negative")

    start = clock.time()
    failed = False
    for minute in range(args.minutes + 1):
        if minute:
            clock.sleep(max(0, start + 60 * minute - clock.time()))
        at = clock.time()
        try:
            exp = token_expiry(args.file.read_text(encoding="ascii").strip())
        except (OSError, UnicodeError, InvalidToken) as error:
            # An unreadable file cannot prove that the token stayed unexpired.
            record = {"at": at, "error": type(error).__name__}
            failed = True
        else:
            left = exp - at
            record = {"at": at, "exp": exp, "seconds_left": left, "expired": left <= 0}
            failed |= record["expired"]
        print(json.dumps(record), flush=True)
    return int(failed)


if __name__ == "__main__":
    sys.exit(main())
