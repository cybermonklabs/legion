import argparse
import json
import sys
from urllib.parse import quote


def forms(value):
    found = {"plain": value}
    for name, safe in (("uri", ""), ("uri-path", "/")):
        escaped = quote(value, safe=safe)
        found[name] = escaped
        found[name + "-lower"] = "".join(
            part if index == 0 else part[:2].lower() + part[2:]
            for index, part in enumerate(escaped.split("%"))
        )
    found["json"] = json.dumps(value)[1:-1]
    distinct = {}
    for name, text in found.items():
        if text and text not in distinct.values():
            distinct[name] = text
    return distinct


def main():
    parser = argparse.ArgumentParser(prog="store-precheck-leaks.py")
    parser.add_argument("--sentinels", required=True)
    parser.add_argument("--record", required=True)
    parser.add_argument("paths", nargs="*")
    args = parser.parse_args()
    with open(args.sentinels, encoding="utf-8") as handle:
        sentinels = json.load(handle)
    needles = []
    for sentinel in sentinels:
        for form, text in forms(sentinel["value"]).items():
            needles.append((sentinel["label"], form, text.encode("utf-8")))
    hits = []
    unread = []
    scanned = 0
    size = 0
    for path in args.paths:
        try:
            with open(path, "rb") as handle:
                data = handle.read()
        except OSError as error:
            unread.append({"path": path, "error": type(error).__name__})
            continue
        scanned += 1
        size += len(data)
        for label, form, needle in needles:
            count = data.count(needle)
            if count:
                hits.append(
                    {"path": path, "label": label, "form": form, "count": count}
                )
    record = {
        "sentinels": [
            {"label": label, "form": form, "length": len(needle)}
            for label, form, needle in needles
        ],
        "files": len(args.paths),
        "scanned": scanned,
        "bytes": size,
        "unread": unread,
        "hits": hits,
    }
    with open(args.record, "w", encoding="utf-8") as handle:
        json.dump(record, handle, indent=2)
        handle.write("\n")
    return 2 if unread else 0


if __name__ == "__main__":
    sys.exit(main())
