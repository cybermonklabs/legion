"""Check the finder's JSON shape, full timestamps and newest-first order on stdin."""

import datetime
from fractions import Fraction
import json
import re
import sys

FIELDS = {"kind", "link", "date", "quotes", "same_question", "context"}
TIMESTAMP = re.compile(
    r"(\d{4}-\d{2}-\d{2})[Tt]([0-2]\d:[0-5]\d:[0-5]\d)(\.\d+)?([Zz]|[+-](?:[01]\d|2[0-3]):[0-5]\d)",
    re.ASCII,
)


def instant(value):
    match = TIMESTAMP.fullmatch(value)
    if not match:
        raise ValueError("date must include the date, seconds and a timezone (RFC 3339)")
    day, clock, fraction, zone = match.groups()
    zone = "+00:00" if zone.upper() == "Z" else zone
    parsed = datetime.datetime.fromisoformat(day + "T" + clock + zone)
    epoch = datetime.datetime(1970, 1, 1, tzinfo=datetime.timezone.utc)
    delta = parsed - epoch
    return delta.days * 86400 + delta.seconds + Fraction(fraction or "0")


def validate(items):
    if not isinstance(items, list):
        raise ValueError("return only a JSON list")
    previous = None
    for index, item in enumerate(items):
        prefix = f"item {index}: "
        if not isinstance(item, dict) or set(item) != FIELDS:
            raise ValueError(prefix + "fields must be kind, link, date, quotes, same_question, context")
        if item["kind"] not in ("answer", "review", "principle"):
            raise ValueError(prefix + "unknown kind")
        for field in ("link", "date", "context"):
            if not isinstance(item[field], str) or not item[field].strip():
                raise ValueError(prefix + field + " must be a nonempty string")
        if type(item["same_question"]) is not bool:
            raise ValueError(prefix + "same_question must be a boolean")
        if item["kind"] == "principle" and item["same_question"]:
            raise ValueError(prefix + "a principle is not a previous answer")
        quotes = item["quotes"]
        if not isinstance(quotes, list) or not quotes or any(not isinstance(q, str) or not q.strip() for q in quotes):
            raise ValueError(prefix + "quotes must contain nonempty strings")
        try:
            current = instant(item["date"])
        except ValueError as error:
            raise ValueError(prefix + str(error)) from error
        if previous is not None and current > previous:
            raise ValueError(prefix + "list is not newest first")
        previous = current


def main():
    try:
        validate(json.load(sys.stdin))
    except (ValueError, TypeError) as error:
        print(str(error), file=sys.stderr)
        return 1
    print("Valid JSON list; full timestamps; newest first.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
