import concurrent.futures
import os
import subprocess
import time
import urllib.error
import urllib.parse
import urllib.request

OLD = "f752c1ed86948d1f1aa0edb3ac1d4fbfb4119456"
NEW = "096df1fd85775588ff1ec06fcfc07384b0d52f8a"
UPSTREAM = "https://raw.githubusercontent.com/cybermonklabs/legion"
ENV = {**os.environ, "GIT_NO_LAZY_FETCH": "1"}


def git(*args, data=None):
    return subprocess.check_output(["git", *args], input=data, env=ENV)


changed = git("diff-tree", "-r", "--no-renames", "--name-only", "-z", OLD, NEW).split(b"\0")[:-1]
assert changed
objects = {}
for ref in (OLD, NEW):
    for row in git("ls-tree", "-r", "-z", ref, "--", *[os.fsdecode(p) for p in changed]).split(b"\0")[:-1]:
        meta, path = row.split(b"\t", 1)
        _, kind, oid = meta.split()
        if kind == b"blob":
            objects[oid] = (ref, path)
assert objects
requested = b"\n".join(objects) + b"\n"
observed = git("cat-file", "--batch-check", data=requested).splitlines()
assert len(observed) == len(objects)
missing = [row.split()[0] for row in observed if row.endswith(b" missing")]
print(f"{len(changed)} changed paths, {len(objects)} object IDs, {len(missing)} missing", flush=True)


def hydrate(oid):
    ref, path = objects[oid]
    urls = (
        f"{UPSTREAM}/{ref}/{urllib.parse.quote_from_bytes(path)}",
        f"https://raw.githubusercontent.com/cybermonklabs/legion/{ref}/{urllib.parse.quote_from_bytes(path)}?raw=1",
        f"{UPSTREAM}/{ref}/{urllib.parse.quote_from_bytes(path)}",
    )
    for attempt, url in enumerate(urls):
        try:
            with urllib.request.urlopen(url, timeout=22) as response:
                data = response.read()
            break
        except urllib.error.HTTPError as err:
            if err.code not in (429, 502, 503, 504) or attempt == len(urls) - 1:
                raise RuntimeError(f"fetching {os.fsdecode(path)} at {ref}: {err}") from err
            time.sleep(attempt + 1)
    assert git("hash-object", "--stdin", data=data).strip() == oid, (ref, path, oid)
    assert git("hash-object", "-w", "--stdin", data=data).strip() == oid
    return len(data)


with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
    print("hydrated bytes", sum(pool.map(hydrate, missing)), flush=True)
observed = git("cat-file", "--batch-check", data=requested).splitlines()
assert len(observed) == len(objects) and all(b" blob " in row for row in observed)
