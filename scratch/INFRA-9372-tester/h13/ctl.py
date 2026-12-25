#!/usr/bin/env python3
"""Tester's throwaway: run negative-control mutations on a remote build Job.

ctl.py stage BATCH ID...   build one patch per spec entry against the head tree, stage a tarball, print the run command
ctl.py run BATCH           run the staged batch on a build Job (blocks)
ctl.py judge BATCH         read the batch log and judge each control
Spec entries come from muts/*.json (ids unique across files).
"""
import difflib, hashlib, io, json, os, pathlib, re, subprocess, sys, tarfile, time

T = pathlib.Path(os.environ.get("TMPDIR", "/tmp")) / "t9372" / "h13"
REPO = pathlib.Path("/legion/workspaces/cybermonklabs/legion/infra-9372")
HEAD = os.environ["CTL_HEAD"]
RUNNER = os.environ.get("LEGION_REMOTE_TEST", "/opt/legion-remote-test/legion-remote-test.sh")


def specs():
    out = {}
    for path in sorted((T / "muts").glob("*.json")):
        for entry in json.loads(path.read_text()):
            if entry["id"] in out:
                raise SystemExit(f"duplicate id {entry['id']} in {path}")
            entry["_file"] = path.name
            out[entry["id"]] = entry
    return out


def head_text(rel):
    return subprocess.run(["git", "-C", str(REPO), "show", f"{HEAD}:{rel}"], check=True, capture_output=True, text=True).stdout


def patch_of(entry):
    texts = {}
    for edit in entry["edits"]:
        rel = edit["file"]
        text = texts[rel] if rel in texts else head_text(rel)
        if text.count(edit["old"]) != 1:
            raise SystemExit(f"{entry['id']}: {rel}: anchor occurs {text.count(edit['old'])} times")
        texts[rel] = text.replace(edit["old"], edit["new"], 1)
    out = []
    for rel, text in texts.items():
        out += difflib.unified_diff(head_text(rel).splitlines(True), text.splitlines(True), "a/" + rel, "b/" + rel)
    body = "".join(out)
    if not body:
        raise SystemExit(f"{entry['id']}: empty patch")
    return body


REMOTE = r'''set -u
mkdir -p /tmp/ctl && tar -xf "$RT_INPUTS/batch.tar" -C /tmp/ctl
root="$PWD"; printf "\nCTL HEAD "; git rev-parse HEAD
while IFS=$'\t' read -r id pkg run timeout; do
  printf "\n=== CONTROL %s BEGIN pkg=%s run=%s\n" "$id" "$pkg" "$run"
  if ! git apply "/tmp/ctl/$id.patch"; then printf "=== CONTROL %s APPLY_FAILED\n" "$id"; continue; fi
  git diff --stat
  (cd "$root/packages/envoy" && go test -count=1 -v -timeout "${timeout:-25m}" -run "$run" "$pkg"); code=$?
  printf "=== CONTROL %s EXIT=%s\n" "$id" "$code"
  if ! git apply -R "/tmp/ctl/$id.patch"; then printf "=== CONTROL %s REVERSE_FAILED\n" "$id"; exit 3; fi
  if [ -n "$(git status --porcelain --untracked-files=no)" ]; then printf "=== TREE NOT CLEAN after %s\n" "$id"; exit 3; fi
done < /tmp/ctl/manifest.tsv
printf "\n=== BATCH DONE\n"
'''

SLOW = {}


def stage(batch, ids):
    all_specs = specs()
    bdir = T / "batches" / batch
    bdir.mkdir(parents=True, exist_ok=True)
    buf = io.BytesIO()
    manifest = []
    with tarfile.open(fileobj=buf, mode="w") as tar:
        for cid in ids:
            entry = all_specs[cid]
            body = patch_of(entry).encode()
            (bdir / f"{cid}.patch").write_bytes(body)
            info = tarfile.TarInfo(f"{cid}.patch"); info.size = len(body); info.mtime = 0
            tar.addfile(info, io.BytesIO(body))
            timeout = entry.get("timeout") or SLOW.get(cid, "10m")
            manifest.append(f"{cid}\t{entry['pkg']}\t{entry['run']}\t{timeout}\n")
        data = "".join(manifest).encode()
        info = tarfile.TarInfo("manifest.tsv"); info.size = len(data); info.mtime = 0
        tar.addfile(info, io.BytesIO(data))
    blob = buf.getvalue()
    (bdir / "batch.tar").write_bytes(blob)
    obj = f"legion-tester9372/h13-{batch}-{time.time_ns()}.tar"
    uri = "gs://" + os.environ["CTL_BUCKET"] + "/in/" + obj
    subprocess.run(["gcloud", "storage", "cp", "-q", "--if-generation-match=0", str(bdir / "batch.tar"), uri], check=True, capture_output=True)
    gen = subprocess.run(["gcloud", "storage", "objects", "describe", uri, "--format=value(generation)"], check=True, capture_output=True, text=True).stdout.strip()
    pin = f"batch.tar={obj}#{gen}@{hashlib.sha256(blob).hexdigest()}"
    (bdir / "pin").write_text(pin + "\n")
    (bdir / "ids").write_text("\n".join(ids) + "\n")
    print(batch, "staged", len(ids), pin)


def run(batch):
    bdir = T / "batches" / batch
    pin = (bdir / "pin").read_text().strip()
    cmd = [RUNNER, "--ref", HEAD, "--owner", "engineering", "--project", "infra", "--title", f"infra9372-ctl-{batch}",
           "--mem", "12Gi", "--out", str(bdir / "run.log"), "--input", pin, "--sh", REMOTE]
    with (bdir / "runner.out").open("w") as out:
        code = subprocess.run(cmd, stdout=out, stderr=subprocess.STDOUT).returncode
    print(batch, "runner exit", code)


FAILURE = re.compile(r"^\s+\S+_test\.go:\d+: |^--- FAIL|^FAIL|cannot use|undefined:|declared and not used|imported and not used|\[build failed\]|\[setup failed\]|panic:")


def judge(batch):
    all_specs = specs()
    bdir = T / "batches" / batch
    log = (bdir / "run.log").read_text(errors="replace")
    head = re.search(r"^CTL HEAD ([0-9a-f]{40})$", log, re.M)
    print("head:", head.group(1) if head else "NONE", "| batch done:", bool(re.search(r"^=== BATCH DONE$", log, re.M)))
    for cid in (bdir / "ids").read_text().split():
        entry = all_specs[cid]
        m = re.search(r"=== CONTROL %s BEGIN.*?(?:=== CONTROL %s (?:EXIT=(\d+)|APPLY_FAILED))" % (re.escape(cid), re.escape(cid)), log, re.S)
        if not m:
            print(f"{cid}: NOT RUN"); continue
        section, code = m.group(0), m.group(1)
        built_badly = re.search(r"\[build failed\]|\[setup failed\]|declared and not used|imported and not used|undefined:|cannot use", section)
        hits = {e: (e in section) for e in entry.get("expect", [])}
        fails = [l for l in section.splitlines() if re.match(r"^\s+\S+_test\.go:\d+: ", l) and "storetest:" not in l]
        verdict = "QUALIFIES" if code not in (None, "0") and not built_badly and hits and all(hits.values()) else "CHECK"
        print(f"\n{cid} [{entry['check']}] exit={code} build_error={bool(built_badly)} {verdict}")
        for e, ok in hits.items():
            print(f"   expect {'OK ' if ok else 'MISSING'}: {e[:140]}")
        for l in fails[:6]:
            print("   fail:", l.strip()[:260])
        if len(fails) > 6:
            print(f"   ... {len(fails) - 6} more failure lines")
        (bdir / f"{cid}.section.log").write_text(section)


if __name__ == "__main__":
    verb, batch = sys.argv[1], sys.argv[2]
    {"stage": lambda: stage(batch, sys.argv[3:]), "run": lambda: run(batch), "judge": lambda: judge(batch)}[verb]()
