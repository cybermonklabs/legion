import os
import re
import subprocess


root = os.environ["W10_CHECKOUT"]
env = dict(os.environ,
           GIT_NO_LAZY_FETCH="1",
           GIT_ALTERNATE_OBJECT_DIRECTORIES=os.environ["W10_GIT_ALTERNATE_OBJECTS"])
commits = {
    "joined W10": "ae824d8718de9ff2759aa4c10f255c82c45629ac",
    "parent main lane": os.environ["W10_MAIN_LANE"],
    "parent access lane": os.environ["W10_ACCESS_LANE"],
    "parent leak lane": os.environ["W10_LEAK_LANE"],
    "access head from coordinator": "eddcdcfcd32235c0deafd302147cc98db56ab1e8",
    "access branch at current read": "9b79388431f8951b42a87f7a585f4ce8e85188b9",
    "pull request 15440": "24cd093236b89ac5e5ee229bf89c826673543123",
}
required = b"TestNoRouteGivesAReaderAPrivateProjectItMayNotSee"
known_mounted = b"TestEveryProjectRouteAnswersAPrivateProjectsObjectAsAMissingOne"


def git(*args: str, data: bytes | None = None) -> bytes:
    result = subprocess.run(["git", *args], cwd=root, env=env, input=data, capture_output=True)
    if result.returncode:
        raise RuntimeError(f"git {args}: exit {result.returncode}: {result.stderr[:2048].decode()}")
    return result.stdout


manifest = {}
for revision in commits.values():
    entries = git("ls-tree", "-rz", revision, "--", "packages/envoy/internal/dispatch/api").split(b"\0")
    files = {}
    for entry in entries:
        if entry.endswith(b"_test.go"):
            metadata, path = entry.split(b"\t", 1)
            _, kind, oid = metadata.split()
            assert kind == b"blob"
            files[path] = oid
    assert files, f"no API tests enumerated at {revision}"
    manifest[revision] = files
    print(revision, len(files), "API test files listed", flush=True)

objects = sorted({oid for files in manifest.values() for oid in files.values()})
missing_control = b"0" * 40
request = b"\n".join([missing_control, *objects]) + b"\n"
rows = git("cat-file", "--batch-check", data=request).splitlines()
assert len(rows) == len(objects) + 1 and rows[0] == missing_control + b" missing"
missing = [row.split()[0] for row in rows[1:] if row.endswith(b" missing")]
print(f"Missing-object control detected. {len(missing)} of {len(objects)} unique objects need recovery.", flush=True)
if missing:
    git("fetch", "--no-tags", "--no-write-fetch-head", "--no-auto-gc", "--recurse-submodules=no",
        "--stdin", "https://github.com/cybermonklabs/legion.git", data=b"\n".join(missing) + b"\n")

patterns = [re.compile(rb"(?m)^func\s+" + name + rb"\(") for name in (known_mounted, required)]
readings = {}
result = git("cat-file", "--batch", data=b"\n".join(objects) + b"\n")
cursor = 0
for oid in objects:
    header_end = result.index(b"\n", cursor)
    ident, kind, size = result[cursor:header_end].split()
    assert ident == oid and kind == b"blob"
    start = header_end + 1
    end = start + int(size)
    assert result[end:end + 1] == b"\n"
    readings[oid] = tuple(bool(pattern.search(result, start, end)) for pattern in patterns)
    cursor = end + 1
assert cursor == len(result)

for owner, revision in commits.items():
    files = manifest[revision]
    mounted = [path.decode() for path, oid in files.items() if readings[oid][0]]
    found = [path.decode() for path, oid in files.items() if readings[oid][1]]
    if owner == "joined W10":
        assert mounted == ["packages/envoy/internal/dispatch/api/private_project_sweep_test.go"]
    print(f"{owner}: {len(files)} read, mounted control={mounted}, required sweep={found}")
