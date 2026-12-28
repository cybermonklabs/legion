#!/usr/bin/env python3
"""Carries the speed mode's embedding delays into the Job and prints what they are.

A delay file holds one whole number of microseconds, 0 or more, a line, as loadgen stub-embed's
-query-delays reads it (packages/envoy/loadtest/stubembed.go, readStubEmbedQueryDelays): spaces
around a number and blank lines are skipped, and any other line is refused.

  pack PATH SHA256   holds the file to SHA256, and prints "<sha256> <base64 of its gzip>" for the
                     Job's command, with the file's line count, SHA-256, p50, p95 and p99 on stderr
  unpack PATH        writes the text that INFRA7302_SPEED_DELAYS carries to PATH and holds it to
                     INFRA7302_SPEED_DELAYS_SHA256
  show PATH          prints the line count, SHA-256, p50, p95 and p99 of a file

Linux refuses a command whose one argument passes 131,072 bytes, and the Job's command is one
argument. So pack sends a file of more than MOST_LINES times as MOST_LINES of them: the sorted
times at evenly spaced ranks, which moves no quantile by more than half a rank of the sample.
Exit 0, or 2 where a file is refused.
"""

import base64
import gzip
import hashlib
import math
import os
import sys

MOST_LINES = 20_000
MOST_PACKED = 120_000


class Refused(Exception):
    pass


def parse(data, name):
    delays = []
    for number, line in enumerate(data.decode("utf-8", errors="replace").split("\n"), start=1):
        line = line.strip()
        if not line:
            continue
        if not (line.isascii() and line.isdigit()):
            raise Refused(f"{name} line {number}: {line!r} is not a whole number of microseconds, 0 or more")
        delays.append(int(line))
    if not delays:
        raise Refused(f"{name} holds no time")
    return delays


def quantile_ms(delays, share):
    ordered = sorted(delays)
    return ordered[max(1, math.ceil(share * len(ordered))) - 1] / 1000


def described(data, delays):
    quantiles = ", ".join(f"p{round(share * 100)} {quantile_ms(delays, share):.1f} ms" for share in (0.5, 0.95, 0.99))
    return f"{len(delays)} delays, sha256 {hashlib.sha256(data).hexdigest()}, {quantiles}"


def sampled(delays, count):
    ordered = sorted(delays)
    return [ordered[(2 * index + 1) * len(ordered) // (2 * count)] for index in range(count)]


def pack(path, sha256):
    with open(path, "rb") as file:
        data = file.read()
    found = hashlib.sha256(data).hexdigest()
    if found != sha256:
        raise Refused(f"{path} has sha256 {found}, not {sha256}")
    delays = parse(data, path)
    print(f"{path}: {described(data, delays)}", file=sys.stderr)
    if len(delays) > MOST_LINES:
        delays = sampled(delays, MOST_LINES)
        data = "".join(f"{delay}\n" for delay in delays).encode()
        print(f"sent as {MOST_LINES} of its times at evenly spaced ranks: {described(data, delays)}", file=sys.stderr)
    packed = base64.b64encode(gzip.compress(data, 9, mtime=0)).decode()
    if len(packed) > MOST_PACKED:
        raise Refused(f"{path} packs to {len(packed)} bytes, past the {MOST_PACKED} the Job's command can hold")
    return hashlib.sha256(data).hexdigest(), packed


def unpack(path):
    data = gzip.decompress(base64.b64decode(os.environ["INFRA7302_SPEED_DELAYS"], validate=True))
    found, wanted = hashlib.sha256(data).hexdigest(), os.environ["INFRA7302_SPEED_DELAYS_SHA256"]
    if found != wanted:
        raise Refused(f"the command's delays have sha256 {found}, not {wanted}")
    with open(path, "wb") as file:
        file.write(data)
    show(path)


def show(path):
    with open(path, "rb") as file:
        data = file.read()
    print(f"{path}: {described(data, parse(data, path))}")


def main(arguments):
    try:
        if len(arguments) == 3 and arguments[0] == "pack":
            print(*pack(*arguments[1:]))
        elif len(arguments) == 2 and arguments[0] in ("unpack", "show"):
            {"unpack": unpack, "show": show}[arguments[0]](arguments[1])
        else:
            print(__doc__, file=sys.stderr)
            return 64
    except (Refused, OSError, ValueError, KeyError) as error:
        print(f"the embedding delays are refused: {error}", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
