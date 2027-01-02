"""compare.py <before> <after>: whether the tests sent the same requests before and after a change.
compare.py <before>... -- <after>...: the same with several runs on each side.

Each argument is a list of requests that same-requests.sh recorded. A run makes up ids, times and keys, and the tokens
over them. HIDDEN names each such value and makes it equal. Every other part of a request has to match.

A refusal is a line of its own, with its status and its code. So a request that is refused in another way differs too.

The output says for each test that differs how it differs. A test polls where every run sent the same distinct requests
and only the number of its GET requests is another: it asks until an answer changes. That counts as the same requests.
Everything else is a difference: a request that only some runs sent, a write that was sent another number of times, or
a refusal that is another."""
import base64, collections, json, re, sys
LINE = 300
WORN_CLAIMS = ("exp", "iat", "nbf", "jti", "auth_time")
def signed_token(found):
    """The claims of a signed token without its times, its own id and its signature."""
    payload = found[1]
    claims = json.loads(base64.urlsafe_b64decode(payload + "=" * (-len(payload) % 4)))
    kept = json.dumps({name: value for name, value in claims.items() if name not in WORN_CLAIMS}, sort_keys=True)
    return "<signed token " + kept.replace('"', "'") + ">"
def random_name(found):
    """The length of a long random name. A long text of few different characters is no random name and stays."""
    return f"<random name of {len(found[0])} characters>" if len(set(found[0])) > 11 else found[0]
def file_text(found):
    """A file sent as base64, as the text it holds."""
    try:
        return f'"file":{json.dumps(base64.b64decode(found[1], validate=True).decode())}'
    except ValueError:
        return found[0]
def page_token(found):
    """The offset in a list's page token, without the hash and the time around it."""
    token = base64.urlsafe_b64decode(found[1] + "=")
    return f"page_token=<page from {int.from_bytes(token[17:21], 'big')}>"
HIDDEN = [
    (re.compile(r'"file": ?"([A-Za-z0-9+/]+=*)"'), file_text),
    (re.compile(r"(\w)\1{999,}"), lambda found: f"<{len(found[0])} times {found[1]}>"),
    (re.compile(r"\beyJ[\w-]+\.(eyJ[\w-]+)\.[\w-]+"), signed_token),
    (re.compile(r"(dsession=\d+\.[\w-]+\.\d+)\.\d{13}\.[0-9a-f]{64}"), r"\1.<time>.<signature>"),
    (re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}", re.I), "<id>"),
    (re.compile(r"(?<![0-9a-f])(?:[0-9a-f]{32}|(?:[0-9a-f]{4}-){7}[0-9a-f]{4})(?![0-9a-f])", re.I), "<id in another spelling>"),
    (re.compile(r"\d{4}-\d\d-\d\dT\d\d(:|%3A)\d\d(:|%3A)\d\d(\.\d+)?(Z|(\+|%2B|-)\d\d(:|%3A)\d\d)?"), "<time>"),
    (re.compile(r"(\br\d+(?::|%3A)\d+)(?:\.\d{16}\b)+"), r"\1.<time of the cursor>"),
    (re.compile(r"\bpage_token=([\w-]{39})(?![\w-])"), page_token),
    (re.compile(r"\b[0-9a-f]{60}\b"), "<boundary>"),
    (re.compile(r"(?<![0-9a-z])[0-9a-z]{65,}(?![0-9a-z])"), random_name),
    (re.compile(r"(?<=[-/=])[0-9a-f]{8}(?!\w|-(?!md\b))"), "<start of an id>"),
    (re.compile(r"(?<=/)[0-9a-f]{8}(?=-0000-4000-8000-0\b)"), "<start of an id>"),
    (re.compile(r"( |%20)[0-9a-f]{8}(?=\.md\b)"), r"\1<start of an id>"),
    (re.compile(r"\bNR[0-9A-F]{6}\b"), "NR<start of an id>"),
    (re.compile(r'(\\"\d+-)[0-9a-f]{64}(?=\\")'), r"\1<hash of a comment and its ids>"),
    (re.compile(r'("document": ?"sha256:)[0-9a-f]{64}'), r"\1<hash of a document with made-up block ids>"),
    (re.compile(r"((?:SEEN|HIDDEN|ZNOPE|READ|session-of-nobody)-)\d+"), r"\1<number>"),
    (re.compile(r"\bplanted\d+"), "planted<number>"),
    (re.compile(r"(/unsubscribe-requests/dispatch-)\d+"), r"\1<number>"),
    (re.compile(r'("answer_event_id": ?)\d+'), r"\1<number>"),
    (re.compile(r"\bcaller-token-[0-9a-f]{24}\b"), "caller-token-<made up>"),
    (re.compile(r"(127\.0\.0\.1|localhost|\[::1\])(:|%3A)\d{2,5}\b"), r"\1\2<port>"),
]
MADE_UP_HEADERS = ("Dpop", "If-None-Match", "Sec-Websocket-Key")
def hide(text):
    for pattern, word in HIDDEN:
        text = pattern.sub(word, text)
    return text
def read(name):
    """How often each request was sent, and how often it was refused and how, by its test, its method and its text."""
    requests = collections.Counter()
    for line in open(name):
        held = json.loads(line)
        head = {key: ["<made up>"] if key in MADE_UP_HEADERS else value for key, value in held["head"].items()}
        if "Authorization" in head:
            head["Authorization"] = [hide(re.sub(r"^((?!.*\beyJ).*?)(?:(?<= )[\w-]{43}\.)?[\w-]{43}$", r"\1<made up>", value)) for value in head["Authorization"]]
        path, mark, query = held["url"].partition("?")
        address = hide(path) + mark + "&".join(sorted(hide(query).split("&")))
        requests[held["test"], held["method"], hide(f'{address} {json.dumps(head, sort_keys=True)} {held["body"]}'), held.get("refused", "")] += 1
    return requests
def only_polls(method, text, test, runs, cut):
    """Whether only the number of a GET is another. Its refusals may change with that number, but not their codes."""
    sent = [run[test, method, text, ""] for run in runs]
    codes = lambda side: {request[3] for run in side for request in run if request[:3] == (test, method, text) and request[3]}
    was, now = codes(runs[:cut]), codes(runs[cut:])
    return method == "GET" and min(sent) > 0 and len(set(sent)) > 1 and not (was - now and now - was)
def differing(before, after):
    """For each test that differs, whether it only polls, and its differing requests with their counts in each run."""
    runs, tests, polling = before + after, collections.defaultdict(list), {}
    for request in sorted(set().union(*runs)):
        counts = [run[request] for run in runs]
        if len(set(counts)) > 1:
            test, method, text, refused = request
            polling.setdefault(request[:3], None)
            tests[test].append((method, f"refused {refused}: {text}" if refused else text, counts[:len(before)], counts[len(before):]))
    for test, method, text in polling:
        polling[test, method, text] = only_polls(method, text, test, runs, len(before))
    return {test: (all(polls for request, polls in polling.items() if request[0] == test), found) for test, found in tests.items()}
def told(test, polls, found):
    yield f"{'polls' if polls else 'DIFFERS'}: {test or '(a request over a connection, which names no test)'}"
    for method, text, was, now in found:
        yield f"  {' '.join(map(str, was))} before, {' '.join(map(str, now))} after: {(method + ' ' + text)[:LINE]}"
def main(names):
    cut = names.index("--") if "--" in names else 1
    before, after = [read(name) for name in names[:cut]], [read(name) for name in names[cut:] if name != "--"]
    tests = differing(before, after)
    other = [test for test, (polls, _) in tests.items() if not polls]
    count = lambda runs: " ".join(str(sum(n for request, n in run.items() if not request[3])) for run in runs)
    print(f"{count(before)} requests before, {count(after)} after; {len(other)} tests differ, {len(tests) - len(other)} only poll")
    for test, (polls, found) in sorted(tests.items(), key=lambda item: (item[1][0], item[0])):
        print("\n".join(told(test, polls, found)))
    return 1 if other or not all(before) else 0
if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
