"""compare.py <before.jsonl> <after.jsonl>: whether the tests sent the same requests, each test's as a sorted list.

A run makes up ids, times, upload boundaries, keys and the tokens over them, and a test that ranges over a map gives its
query in another order each time. So these are made equal: every other part of a request has to match."""
import collections, json, re, sys
MADE_UP = [
    (re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}", re.I), "<id>"),
    (re.compile(r"\d{4}-\d\d-\d\dT\d\d(:|%3A)\d\d(:|%3A)\d\d(\.\d+)?(Z|(\+|%2B|-)\d\d(:|%3A)\d\d)?"), "<time>"),
    (re.compile(r"\b[0-9a-f]{60}\b"), "<boundary>"),
]
def read(name):
    requests = collections.Counter()
    for line in open(name):
        held = json.loads(line)
        head, (path, mark, query) = held["head"], held["url"].partition("?")
        for made in ("Dpop", "If-None-Match"):
            if made in head:
                head[made] = ["<made up>"]
        if "Authorization" in head:
            head["Authorization"] = [re.sub(r"[A-Za-z0-9_-]{43}$", "<made up>", value) for value in head["Authorization"]]
        text = lambda value: json.dumps(value, sort_keys=True)
        for pattern, word in MADE_UP:
            query, path = pattern.sub(word, query), pattern.sub(word, path)
        whole = text([held["test"], held["method"], path + mark + "&".join(sorted(query.split("&"))), head, held["body"]])
        for pattern, word in MADE_UP:
            whole = pattern.sub(word, whole)
        requests[whole] += 1
    return requests
before, after = read(sys.argv[1]), read(sys.argv[2])
gone, new = before - after, after - before
print(f"{sum(before.values())} requests before, {sum(after.values())} after; {sum(gone.values())} only before, {sum(new.values())} only after")
for name, some in (("before", gone), ("after", new)):
    for text in sorted(some)[:12]:
        print(f"only {name}: {text[:600]}")
sys.exit(1 if gone or new or not before else 0)
