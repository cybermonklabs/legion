import re
import subprocess
import sys

MAIN = "0b8d586f9ea30a216ca00f29d2a7c1418cae5e60"
HEAD = "4bbc5275c7426978e952901132bf7b9b1c4303de"
BASE = "packages/daemon/internal/"
TABLE = BASE + "daemon/texts_golden_facts_test.go"


def show(rev, path):
    result = subprocess.run(["git", "show", f"{rev}:{path}"], capture_output=True, text=True)
    return result.stdout if result.returncode == 0 else None


def defined(source, name):
    if source is None:
        return False
    if "." in name:
        receiver, method = name.split(".", 1)
        pattern = rf"^func \(\w+ \*?{re.escape(receiver)}(\[[^\]]*\])?\) {re.escape(method)}\("
        return re.search(pattern, source, re.M) is not None
    patterns = [
        rf"^func (\([^)]*\) )?{re.escape(name)}\b",
        rf"^(var|const|type) {re.escape(name)}\b",
        rf"^\t{re.escape(name)}\s",
    ]
    return any(re.search(pattern, source, re.M) for pattern in patterns)


table = show(HEAD, TABLE)
start = table.index("var goldenMainFacts")
end = table.index("\n}\n", start)
body = table[start:end]
rows = []
for match in re.finditer(r'from:\s*((?:"(?:[^"\\]|\\.)*"\s*\+?\s*)+)', body):
    text = "".join(re.findall(r'"((?:[^"\\]|\\.)*)"', match.group(1)))
    line = table[: start + match.start()].count("\n") + 1
    rows.append((line, text))

missing = []
cache = {}
for line, text in rows:
    without_notes = re.sub(r"\([^()]*\)", "", text)
    for segment in without_notes.split(";"):
        segment = segment.strip()
        if ":" not in segment:
            continue
        path, names = segment.split(":", 1)
        path = path.strip()
        for name in [part.strip() for part in names.split(",")]:
            name = re.sub(r"[^A-Za-z0-9_.].*$", "", name)
            if not name:
                continue
            key = (path, name)
            if key not in cache:
                source = show(MAIN, BASE + path)
                cache[key] = defined(source, name)
            if not cache[key]:
                missing.append((line, path, name))

for line, path, name in missing:
    print(f"{line}\t{path}\t{name}")
print(f"rows={len(rows)} missing={len(missing)}", file=sys.stderr)
