#!/usr/bin/env python3
"""c-packages of INFRA-6331's Verification v112: the static reader and its controls.

Usage: python3 -I c-packages.py <checkout of HEAD> <out dir>

Reads the manifests of packages/pi-legion and packages/claude-envoy and the root bun.lock at the
checkout. For each community package (a dependency that is not a workspace package and not from
the npm registry): checks that it is pinned to a release tag or a commit, downloads its archive,
compares the archive's digest with the lockfile's, compares each archive file with the same file at
the pinned commit (by Git blob id), and searches the checkout's tracked files for copies of each
SKILL.md and agent definition the package ships. Then runs the negative controls in memory: a
version range, a branch, a changed archive member, a changed lock digest and a superpowers
SKILL.md copied into skills/, and a package file above the exact-search floor copied into the tree.
The launch part of the check (the agents and skills each role is offered, and the session with
pi-legion removed) is read from the tmux proof's evidence by read-skills-and-tools.py.

The exact-copy search skips package files under MIN_EXACT_BYTES bytes: at a55149ac the search
without a floor matched 7,522 files under 50 bytes (empty files, one-line exit codes) that are
not package copies. The report lists each skipped match's size and digest, and a control plants a
package file just above the floor to show the exact search still sees it.

Exit 0 when the reading passes and every control fails as it must; 1 otherwise.
"""

import base64
import hashlib
import io
import json
import os
import re
import subprocess
import sys
import tarfile
import tempfile
import urllib.request
from pathlib import Path

MANIFESTS = ["packages/pi-legion/package.json", "packages/claude-envoy/package.json"]
PIN = re.compile(r"^https://codeload\.github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/legacy\.tar\.gz/([0-9a-f]{40})$")


def git(repo, *args, text=True):
    return subprocess.run(["git", "-C", str(repo), *args], check=True, capture_output=True, text=text).stdout


def community(manifest):
    out = {}
    for key in ("dependencies", "devDependencies", "optionalDependencies", "peerDependencies"):
        for name, spec in manifest.get(key, {}).items():
            if spec.startswith("workspace:") or re.match(r"^[\^~<>=]*[0-9]", spec) or spec == "latest":
                continue
            out[name] = spec
    return out


def lock_entries(lock_text):
    entries = {}
    for m in re.finditer(r'\n\s*"([^"/]+)"\s*:\s*\["([^"]+)",\s*(\{.*?\})?,?\s*"(sha512-[A-Za-z0-9+/=]+)"\]', lock_text):
        entries[m.group(1)] = (m.group(2), m.group(4))
    return entries


def pin_failures(name, spec, tags):
    """A pin is a codeload archive at a 40-hex object that is a release tag object or a commit."""
    m = PIN.match(spec)
    if not m:
        return [f"{name}: '{spec}' names no archive at a full commit or tag object (a range, a branch or a short ref)"]
    # A full object name: a release tag object or a commit (commit_tree fetches it and peels it to its
    # commit, so a name that exists nowhere fails there).
    return []


def blob_id(data):
    return hashlib.sha1(b"blob %d\0" % len(data) + data).hexdigest()


def archive_files(data):
    files = {}
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as tar:
        for member in tar.getmembers():
            parts = member.name.split("/", 1)
            if len(parts) < 2 or not parts[1]:
                continue
            path = parts[1]
            if member.isfile():
                files[path] = tar.extractfile(member).read()
            elif member.issym():
                files[path] = member.linkname.encode()
    return files


def integrity(data):
    return "sha512-" + base64.b64encode(hashlib.sha512(data).digest()).decode()


def archive_failures(name, files, tree, data, lock_digest):
    failures = []
    if integrity(data) != lock_digest:
        failures.append(f"{name}: the archive's digest {integrity(data)[:30]}... differs from the lock's {lock_digest[:30]}...")
    for path, content in sorted(files.items()):
        want = tree.get(path)
        if want is None:
            failures.append(f"{name}: {path} is in the archive and not at the pinned commit")
        elif blob_id(content) != want:
            failures.append(f"{name}: {path} differs from the pinned commit")
    return failures


def commit_tree(url_owner, url_repo, obj, work):
    repo = work / f"{url_owner}-{url_repo}.git"
    if not repo.exists():
        subprocess.run(["git", "init", "-q", "--bare", str(repo)], check=True)
    subprocess.run(["git", "-C", str(repo), "fetch", "-q", "--depth", "1", "--filter=blob:none",
                    f"https://github.com/{url_owner}/{url_repo}", obj], check=True)
    commit = git(repo, "rev-parse", "FETCH_HEAD^{commit}").strip()
    tree = {}
    for line in git(repo, "ls-tree", "-r", "--full-tree", commit).splitlines():
        meta, path = line.split("\t", 1)
        mode, kind, oid = meta.split()
        if kind == "blob":
            tree[path] = oid
    return commit, tree


def tags_of(owner, repo):
    out = subprocess.run(["git", "ls-remote", "--tags", f"https://github.com/{owner}/{repo}"], check=True,
                         capture_output=True, text=True).stdout
    tags = {}
    for line in out.splitlines():
        oid, ref = line.split("\t")
        tags[oid] = ref
    return tags


def shipped_texts(files):
    """The SKILL.md files and agent definitions a package ships."""
    return {p: c for p, c in files.items()
            if p.endswith("SKILL.md") or re.search(r"(^|/)agents/[^/]+\.md$", p)}


def lines_of(data):
    text = data.decode("utf-8", "replace")
    return {re.sub(r"\s+", " ", line).strip() for line in text.splitlines() if len(line.strip()) >= 40}


MIN_EXACT_BYTES = 200


def small_exact_matches(tracked, packages):
    """Exact matches that copy_hits skips because the package file is under MIN_EXACT_BYTES."""
    by_blob = {}
    for path, (oid, _) in tracked.items():
        by_blob.setdefault(oid, []).append(path)
    skipped = {}
    for name, files in packages.items():
        for path, content in files.items():
            if len(content) < MIN_EXACT_BYTES:
                copies = by_blob.get(blob_id(content), [])
                if copies:
                    key = (len(content), hashlib.sha256(content).hexdigest()[:16], content[:40].decode("utf-8", "replace"))
                    entry = skipped.setdefault(key, {"package_files": 0, "tree_copies": len(copies)})
                    entry["package_files"] += 1
    return skipped


def copy_hits(tracked, packages):
    """tracked: path -> (blob id, bytes or None). packages: name -> archive files."""
    hits = []
    by_blob = {}
    for path, (oid, _) in tracked.items():
        by_blob.setdefault(oid, []).append(path)
    shipped = {}
    for name, files in packages.items():
        for path, content in files.items():
            if len(content) < MIN_EXACT_BYTES:
                continue
            for copy in by_blob.get(blob_id(content), []):
                hits.append(("exact", name, path, copy, 1))
        for path, content in shipped_texts(files).items():
            shipped[(name, path)] = lines_of(content)
    for copy, (oid, data) in tracked.items():
        if data is None or not copy.endswith(".md"):
            continue
        have = lines_of(data)
        if not have:
            continue
        for (name, path), want in shipped.items():
            if not want:
                continue
            common = want & have
            if len(common) >= 5 or len(common) / len(want) >= 0.3:
                hits.append(("lines", name, path, copy, len(common)))
    return hits


def permitted(hit):
    kind, name, path, copy, count = hit
    return os.path.basename(copy).upper().startswith("LICENSE") and os.path.basename(path).upper().startswith("LICENSE")


def tracked_files(repo):
    tracked = {}
    for line in git(repo, "ls-files", "-s", "-z").split("\0"):
        if not line:
            continue
        meta, path = line.split("\t", 1)
        mode, oid, _ = meta.split()
        data = None
        if path.endswith(".md") or os.path.basename(path).upper().startswith("LICENSE"):
            try:
                data = (Path(repo) / path).read_bytes()
            except OSError:
                data = None
        tracked[path] = (oid, data)
    return tracked


def main():
    repo, out = Path(sys.argv[1]).resolve(), Path(sys.argv[2]).resolve()
    out.mkdir(parents=True, exist_ok=True)
    work = Path(tempfile.mkdtemp(prefix="c-packages."))
    report = {"head": git(repo, "rev-parse", "HEAD").strip(), "packages": {}, "controls": {}}
    log = []

    def say(line):
        print(line)
        log.append(line)

    lock_text = (repo / "bun.lock").read_text()
    lock = lock_entries(lock_text)
    failures = []
    packages = {}
    specs = {}
    for manifest_path in MANIFESTS:
        manifest = json.loads((repo / manifest_path).read_text())
        for name, spec in community(manifest).items():
            say(f"{manifest_path}: {name} = {spec}")
            if name in specs and specs[name] != spec:
                failures.append(f"{name}: the manifests name two sources, {specs[name]} and {spec}")
            specs[name] = spec
    tags = {}
    trees = {}
    archives = {}
    for name, spec in sorted(specs.items()):
        m = PIN.match(spec)
        if not m:
            failures += pin_failures(name, spec, {})
            continue
        owner, reponame, obj = m.groups()
        tags[name] = tags_of(owner, reponame)
        failures += pin_failures(name, spec, tags[name])
        data = urllib.request.urlopen(spec, timeout=120).read()
        archives[name] = data
        (out / f"{name}.tar.gz").write_bytes(data)
        files = archive_files(data)
        packages[name] = files
        commit, tree = commit_tree(owner, reponame, obj, work)
        trees[name] = tree
        locked = lock.get(name)
        if locked is None:
            failures.append(f"{name}: bun.lock holds no entry")
            continue
        if locked[0] != f"{name}@{spec}":
            failures.append(f"{name}: bun.lock resolves {locked[0]}, not {name}@{spec}")
        failures += archive_failures(name, files, tree, data, locked[1])
        missing = sorted(set(tree) - set(files))
        report["packages"][name] = {
            "spec": spec, "object": obj, "tag": tags[name].get(obj), "commit": commit,
            "archive_sha256": hashlib.sha256(data).hexdigest(), "archive_integrity": integrity(data),
            "lock": locked[1], "archive_files": len(files), "commit_files": len(tree),
            "commit_files_not_in_archive": missing, "shipped_texts": sorted(shipped_texts(files)),
        }
        say(f"{name}: {obj} is {tags[name].get(obj, 'no tag')}; commit {commit}; {len(files)} archive files, "
            f"{len(tree)} commit files ({len(missing)} not in the archive); lock digest "
            f"{'matches' if integrity(data) == locked[1] else 'DIFFERS'}; {len(shipped_texts(files))} SKILL.md and agent files")
    tracked = tracked_files(repo)
    hits = copy_hits(tracked, packages)
    prohibited = [h for h in hits if not permitted(h)]
    for hit in hits:
        say(f"copy {'permitted licence notice' if permitted(hit) else 'PROHIBITED'}: {hit}")
    say(f"searched {len(tracked)} tracked files: {len(prohibited)} prohibited copies, {len(hits) - len(prohibited)} permitted")
    skipped = small_exact_matches(tracked, packages)
    for (size, digest, head), entry in sorted(skipped.items()):
        say(f"exact match under {MIN_EXACT_BYTES} bytes, not counted: {size} bytes sha256 {digest} "
            f"({entry['package_files']} package files, {entry['tree_copies']} tree files) starts {head!r}")
    say(f"exact matches under {MIN_EXACT_BYTES} bytes, not counted: {sum(e['package_files'] for e in skipped.values())} "
        f"package files in {len(skipped)} distinct contents")
    failures += [f"copy in the tree: {h}" for h in prohibited]
    report["tracked_files"] = len(tracked)
    report["min_exact_bytes"] = MIN_EXACT_BYTES
    report["copies"] = [list(h) for h in hits]
    report["skipped_small_exact"] = [{"bytes": s, "sha256_16": d, "starts": h, **e} for (s, d, h), e in sorted(skipped.items())]
    report["failures"] = failures
    for f in failures:
        say(f"FAIL {f}")

    # Negative controls, each in memory against the same reader.
    controls = {}
    name = "superpowers"
    m = PIN.match(specs[name])
    owner, reponame, obj = m.groups()
    controls["version-range"] = pin_failures(name, "^7.0.2", tags[name])
    controls["branch"] = pin_failures(name, f"https://codeload.github.com/{owner}/{reponame}/legacy.tar.gz/main", tags[name])
    changed = dict(packages[name])
    first = sorted(p for p in changed if p.endswith("SKILL.md"))[0]
    changed[first] = changed[first] + b"\nchanged by the c-packages control\n"
    controls["changed-archive-member"] = [f for f in archive_failures(name, changed, trees[name], archives[name], lock[name][1])
                                          if "differs from the pinned commit" in f]
    controls["changed-digest"] = [f for f in archive_failures(name, packages[name], trees[name], archives[name],
                                                              "sha512-" + base64.b64encode(b"x" * 64).decode()) if "digest" in f]
    skill = sorted(p for p in packages[name] if p.endswith("SKILL.md") and "brainstorming" in p) or [first]
    planted = dict(tracked)
    content = packages[name][skill[0]]
    planted["skills/brainstorming/SKILL.md"] = (blob_id(content), content)
    controls["planted-skill"] = [h for h in copy_hits(planted, {name: packages[name]})
                                 if h[3] == "skills/brainstorming/SKILL.md"]
    # A package file that is not a SKILL.md or agent text, just above the exact-search floor, copied
    # into the tree: only the exact search can find it (the line search reads .md texts alone).
    above = sorted((len(c), p) for p, c in packages[name].items()
                   if len(c) >= MIN_EXACT_BYTES and not p.endswith(".md"))[0][1]
    plant_path = "packages/pi-legion/scratch-control/" + os.path.basename(above)
    planted_file = dict(tracked)
    planted_file[plant_path] = (blob_id(packages[name][above]), None)
    controls["planted-file-above-floor"] = [h for h in copy_hits(planted_file, {name: packages[name]})
                                            if h[3] == plant_path and h[0] == "exact"]
    say(f"control planted-file-above-floor plants {name}:{above} ({len(packages[name][above])} bytes) at {plant_path}")
    ok_controls = True
    for control, found in controls.items():
        held = bool(found)
        ok_controls &= held
        say(f"control {control}: {'fails as it must' if held else 'DID NOT FAIL'}: {found[:2]}")
    report["controls"] = {k: [str(x) for x in v] for k, v in controls.items()}
    (out / "c-packages.json").write_text(json.dumps(report, indent=2))
    (out / "c-packages.log").write_text("\n".join(log) + "\n")
    verdict = not failures and ok_controls
    say(f"c-packages static reader: {'PASS' if not failures else 'FAIL'}; controls {'all fail as they must' if ok_controls else 'NOT ALL FAILED'}")
    sys.exit(0 if verdict else 1)


if __name__ == "__main__":
    main()
