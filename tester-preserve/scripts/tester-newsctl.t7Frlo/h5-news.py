import os as _os
_os.set_blocking(1,True)
_os.set_blocking(2,True)
import base64, hashlib, json, os, pathlib, re, subprocess, sys
HEAD = "c09dfdc72731ac9431de041f5418f21f690e8895"
TREE = "f3c1b52724d23148444d7ff390439f51082c2600"
PATCH_SHA = "e90db756d1a12f386987328b781c1d596b467a61510473085fb1644d10b17bc5"
MOVE = "TestAnAgentThatMovesToAnotherTaskBeforeItsNewsIsToldItThere"
RETURN = "TestAnAgentThatComesBackToItsTaskIsToldWhatItNeverTook"
TARGETS = {
    MOVE: (241, "q's start at task a carries"),
    RETURN + "/two_tasks": (279, "q's start back at b carries"),
    RETURN + "/one_task": (317, "the implementer's start back at implementing carries"),
}
FILES = [
    "packages/daemon/internal/record/design_news_store.go",
    "packages/daemon/internal/workflow/steps.go",
    "packages/daemon/internal/store/migrations/20261210084214_legacy_reviewer_runs.up.sql",
]

def judge(text, rc):
    if rc != 1:
        raise ValueError("control must exit 1, got " + str(rc))
    events = []
    for line in text.splitlines():
        if line.startswith("{"):
            events.append(json.loads(line))
    if not events:
        raise ValueError("empty output: no test events")
    if any(e.get("Action") in ("skip", "build-fail") for e in events):
        raise ValueError("skipped test or failed build")
    output = "".join(e.get("Output", "") for e in events)
    if re.search(r"(^|\n)panic:|\[build failed\]|\[setup failed\]|no test files", output):
        raise ValueError("panic, build/setup failure, or no tests")
    unexpected = {e.get("Test") for e in events if e.get("Action") == "fail" and e.get("Test") not in {*TARGETS, RETURN, None}}
    if unexpected:
        raise ValueError("unexpected failed test: " + repr(unexpected))
    results = {}
    for name, (line, fragment) in TARGETS.items():
        runs = sum(e.get("Test") == name and e.get("Action") == "run" for e in events)
        failures = sum(e.get("Test") == name and e.get("Action") == "fail" for e in events)
        said = "".join(e.get("Output", "") for e in events if e.get("Test") == name)
        if runs != 1 or failures != 1:
            raise ValueError(name + ": expected exactly one run and failure")
        expected = "design_news_agents_moves_test.go:" + str(line) + ": " + fragment
        if expected not in said:
            raise ValueError(name + ": missing prescribed assertion " + expected)
        results[name] = {"runs": runs, "failures": failures, "assertion": expected}
    return results

def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()

def sha_files():
    return {f: hashlib.sha256(pathlib.Path(f).read_bytes()).hexdigest() for f in FILES}

def main():
    out = pathlib.Path("/work/artifacts/news-task-ledger")
    out.mkdir(parents=True, exist_ok=True)
    if git("rev-parse", "HEAD") != HEAD or git("rev-parse", "HEAD^{tree}") != TREE:
        raise ValueError("wrong immutable source")
    if git("status", "--porcelain"):
        raise ValueError("dirty starting source")
    print("SOURCE", HEAD, "TREE", TREE, flush=True)
    before = sha_files()
    patch = out / "news-task-ledger-control.patch"
    patch.write_bytes(base64.b64decode("ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2RhZW1vbi9pbnRlcm5hbC9yZWNvcmQvZGVzaWduX25ld3Nfc3RvcmUuZ28gYi9wYWNrYWdlcy9kYWVtb24vaW50ZXJuYWwvcmVjb3JkL2Rlc2lnbl9uZXdzX3N0b3JlLmdvCmluZGV4IDU1ZGE5MGEuLjBlNDY4NGYgMTAwNjQ0Ci0tLSBhL3BhY2thZ2VzL2RhZW1vbi9pbnRlcm5hbC9yZWNvcmQvZGVzaWduX25ld3Nfc3RvcmUuZ28KKysrIGIvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL3JlY29yZC9kZXNpZ25fbmV3c19zdG9yZS5nbwpAQCAtNDMsNyArNDMsMjAgQEAgZnVuYyBzY2FuVG9sZChyb3cgc2Nhbm5lcikgKERlc2lnblRvbGQsIGVycm9yKSB7CiAvLyBUcmVlR2VuZXJhdGlvbiksIHNvIGV2ZXJ5IHJlYWRlciBvZiBhIHRvbGQgcm93IOKAlCBPd2VkTmV3cywgdGhlIHJlY29uY2lsZSdzIHNldHRsZW1lbnQgYW5kIHJhaXNlLAogLy8gYSBzdGFydCBhbmQgYSBzZW5kIOKAlCB3ZWlnaHMgdGhlIHNhbWUgYW5zd2VyLCBhbmQgdGhlIGdpdmUtYmFjayBvZiBhIGNyZWRpdCBuZWVkcyBubyB3cml0ZSBoZXJlLgogZnVuYyAocyAqUG9zdGdyZXMpIFRyZWVUb2xkKGN0eCBjb250ZXh0LkNvbnRleHQsIHR4IHBneC5UeCwgdHJlZSBzdHJpbmcpIChbXURlc2lnblRvbGQsIGVycm9yKSB7Ci0Jcm93cywgZXJyIDo9IHR4LlF1ZXJ5KGN0eCwgYHNlbGVjdCBgK3RvbGRDb2x1bW5zK2AgZnJvbSBkZXNpZ25fbmV3c190b2xkX2luKCQxKWAsIHRyZWUpCisJcm93cywgZXJyIDo9IHR4LlF1ZXJ5KGN0eCwgYHdpdGggdG9sZCBhcyAoc2VsZWN0ICogZnJvbSBkZXNpZ25fbmV3c190b2xkX2luKCQxKSksCisJCW5hbWVzIGFzICgKKwkJCXNlbGVjdCBkaXN0aW5jdCBydW4uaXNzdWUsCisJCQkJcmVnZXhwX3JlcGxhY2UocnVuLmNsYWltLCAnXmxlZ2lvbi1bYS16MC05XSstW2Etel1bYS16MC05XSotWzAtOV0rLScsICcnKSBhcyBhZ2VudAorCQkJZnJvbSBzdGVwX3N0YXJ0cyBydW4gam9pbiBpc3N1ZXMgb3duZXIgb24gb3duZXIua2V5ID0gcnVuLmlzc3VlCisJCQl3aGVyZSBvd25lci50cmVlID0gJDEgYW5kIHJ1bi5nZW5lcmF0aW9uID0gb3duZXIuZ2VuZXJhdGlvbgorCQkJCWFuZCBydW4uY2xhaW0gfiAnXmxlZ2lvbi1bYS16MC05XSstW2Etel1bYS16MC05XSotWzAtOV0rLVthLXpdW2EtejAtOS1dezAsMzF9JCcpLAorCQlyZWFkZXJzIGFzICgKKwkJCXNlbGVjdCB0b2xkLmlzc3VlLCB0b2xkLmF1ZGllbmNlLCBuYW1lcy5hZ2VudCwgdG9sZC5zZXNzaW9uLCB0b2xkLnZlcnNpb25zLCB0b2xkLm9wZW5pbmdfb3dlZCwKKwkJCQl0b2xkLm9wZW5pbmdfc2VxLCB0b2xkLm9wZW5pbmdfbWFyaywgdG9sZC50b2xkX2F0CisJCQlmcm9tIG5hbWVzIGpvaW4gdG9sZCBvbiB0b2xkLmlzc3VlID0gbmFtZXMuaXNzdWUgYW5kIHRvbGQuYXVkaWVuY2UgPSAnaG9sZGVyJworCQkJCWFuZCB0b2xkLmFnZW50ID0gZGVzaWduX25ld3NfcmVjaXBpZW50KG5hbWVzLmlzc3VlLCAnaG9sZGVyJywgbmFtZXMuYWdlbnQpCisJCQl1bmlvbiBhbGwgc2VsZWN0IGArdG9sZENvbHVtbnMrYCBmcm9tIHRvbGQpCisJCXNlbGVjdCBgK3RvbGRDb2x1bW5zK2AgZnJvbSByZWFkZXJzYCwgdHJlZSkKIAlpZiBlcnIgIT0gbmlsIHsKIAkJcmV0dXJuIG5pbCwgZm10LkVycm9yZigicmVhZCB3aGF0IHRoZSBob2xkZXJzIG9mIHRyZWUgJXMgdG9vazogJXciLCB0cmVlLCBlcnIpCiAJfQpAQCAtNjIsNiArNzUsNyBAQCBmdW5jIChzICpQb3N0Z3JlcykgVHJlZVRvbGQoY3R4IGNvbnRleHQuQ29udGV4dCwgdHggcGd4LlR4LCB0cmVlIHN0cmluZykgKFtdRGVzaQogLy8gcmVjb3Jkcy4gQSBuaWwgQmVmb3JlT2YgbmFtZXMgbm9uZS4KIHR5cGUgVG9sZEFnZW50IHN0cnVjdCB7CiAJTmFtZSAgICAgY2xhaW0uQWdlbnQKKwlUYXNrICAgICBzdHJpbmcKIAlTZXNzaW9uICBzdHJpbmcKIAlCZWZvcmVPZiBmdW5jKCkgKGNsYWltLkFnZW50LCBlcnJvcikKIH0KQEAgLTEyMiw2ICsxMzYsMjAgQEAgZnVuYyAocyAqUG9zdGdyZXMpIEJhc2VsaW5lVG9sZChjdHggY29udGV4dC5Db250ZXh0LCB0eCBwZ3guVHgsIGlzc3VlLCByb290IHN0cmkKIC8vIHRoZSBjcmVkaXQgYmVjb21lcyBmaW5hbC4gVGhlIGVudHJ5IHdyaXRlcyBubyBvcGVuaW5nIG9mIGl0cyBvd246IGEgcmVjb3JkIHdyaXR0ZW4gZnJvbSB0aGUgZ2F0ZQogLy8gb3dlcyBub25lLCBhdCBtYXJrIDAuCiBmdW5jIChzICpQb3N0Z3JlcykgQmFzZWxpbmVBZ2VudFRvbGQoY3R4IGNvbnRleHQuQ29udGV4dCwgdHggcGd4LlR4LCBpc3N1ZSBzdHJpbmcsIGFnZW50IFRvbGRBZ2VudCwgcm9vdCBzdHJpbmcsIGF0IHRpbWUuVGltZSkgZXJyb3IgeworCS8vIE5lZ2F0aXZlIGNvbnRyb2w6IHN1Y2Nlc3NpdmUgYWdlbnRzIHNoYXJlIHRoZWlyIHRhc2sncyByZWNvcmQuCisJaWYgYWdlbnQuVGFzayAhPSAiIiB7CisJCWFnZW50Lk5hbWUgPSBjbGFpbS5BZ2VudCgidGFzazoiICsgYWdlbnQuVGFzaykKKwl9IGVsc2UgeworCQl2YXIgcmVjaXBpZW50IHN0cmluZworCQlpZiBlcnIgOj0gdHguUXVlcnlSb3coY3R4LCBgc2VsZWN0IGRlc2lnbl9uZXdzX3JlY2lwaWVudCgkMSwgJ2hvbGRlcicsICQyKWAsCisJCQlpc3N1ZSwgc3RyaW5nKGFnZW50Lk5hbWUpKS5TY2FuKCZyZWNpcGllbnQpOyBlcnIgIT0gbmlsIHsKKwkJCXJldHVybiBmbXQuRXJyb3JmKCJyZWFkIHRoZSB0YXNrIHJlY29yZCBvZiAlcydzIGFnZW50ICVzOiAldyIsIGlzc3VlLCBhZ2VudC5OYW1lLCBlcnIpCisJCX0KKwkJYWdlbnQuTmFtZSA9IGNsYWltLkFnZW50KHJlY2lwaWVudCkKKwl9CisJYWdlbnQuU2Vzc2lvbiA9ICIiCisJYWdlbnQuQmVmb3JlT2YgPSBuaWwKKwogCXZhciBzZXNzaW9uIHN0cmluZwogCWVyciA6PSB0eC5RdWVyeVJvdyhjdHgsIGBzZWxlY3Qgc2Vzc2lvbiBmcm9tIGRlc2lnbl9uZXdzX3RvbGQgd2hlcmUgaXNzdWUgPSAkMSBhbmQgYXVkaWVuY2UgPSAnaG9sZGVyJyBhbmQgYWdlbnQgPSAkMiBmb3IgdXBkYXRlYCwKIAkJaXNzdWUsIHN0cmluZyhhZ2VudC5OYW1lKSkuU2Nhbigmc2Vzc2lvbikKZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2RhZW1vbi9pbnRlcm5hbC9zdG9yZS9taWdyYXRpb25zLzIwMjYxMjEwMDg0MjE0X2xlZ2FjeV9yZXZpZXdlcl9ydW5zLnVwLnNxbCBiL3BhY2thZ2VzL2RhZW1vbi9pbnRlcm5hbC9zdG9yZS9taWdyYXRpb25zLzIwMjYxMjEwMDg0MjE0X2xlZ2FjeV9yZXZpZXdlcl9ydW5zLnVwLnNxbAppbmRleCBhM2VhMjUzLi41YWVkMjc1IDEwMDY0NAotLS0gYS9wYWNrYWdlcy9kYWVtb24vaW50ZXJuYWwvc3RvcmUvbWlncmF0aW9ucy8yMDI2MTIxMDA4NDIxNF9sZWdhY3lfcmV2aWV3ZXJfcnVucy51cC5zcWwKKysrIGIvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL3N0b3JlL21pZ3JhdGlvbnMvMjAyNjEyMTAwODQyMTRfbGVnYWN5X3Jldmlld2VyX3J1bnMudXAuc3FsCkBAIC0xMDEsMyArMTAxLDI0IEBAIGluc2VydCBpbnRvIHN0ZXBfc3RhcnRzIChpc3N1ZSwgZ2VuZXJhdGlvbiwgdGFzaywga2luZCwgcGxhY2UsIHN0YXJ0cywgY2xhaW0sIHN0CiBzZWxlY3QgaXNzdWUsIGdlbmVyYXRpb24sIHRhc2ssICdzdGVwJywgcGxhY2UsIHN0YXJ0cywgY2xhaW0sIGVudHJ5X3JhaXNlZF9hdCwgJ2VuZGVkJywgZW50cnksIGVudHJ5X3Rhc2ssIGVudHJ5X2dpdmVuX3Rhc2ssCiAgIGVudHJ5X2Zyb20sIGVudHJ5X21vdmVkX2JhY2ssIHBsYW5fYXJ0aWZhY3QsIHBsYW5fdmVyc2lvbiwgYnJhbmNoLCAncmV2aWV3ZXInCiBmcm9tIGxlZ2FjeTsKKworLS0gTmVnYXRpdmUgY29udHJvbDogdXNlIG9uZSBob2xkZXIgbGVkZ2VyIHBlciB0YXNrLCBub3Qgb25lIHBlciBhZ2VudC4KKy0tIEV4cGxpY2l0IHRhc2sga2V5cyBhbHNvIG9jY3VyIGluIGluaGVyaXRlZCBjcmVkaXRzIGFuZCBvcGVuaW5nIHdyaXRlcy4KK2NyZWF0ZSBvciByZXBsYWNlIGZ1bmN0aW9uIGRlc2lnbl9uZXdzX3JlY2lwaWVudCh0b2xkX2lzc3VlIHRleHQsIHRvbGRfYXVkaWVuY2UgdGV4dCwgdG9sZF9hZ2VudCB0ZXh0KQorICByZXR1cm5zIHRleHQgbGFuZ3VhZ2Ugc3FsIHN0YWJsZSBhcyAkJAorICBzZWxlY3QgY2FzZQorICAgIHdoZW4gdG9sZF9hdWRpZW5jZSA8PiAnaG9sZGVyJyB0aGVuICcnCisgICAgd2hlbiBsZWZ0KHRvbGRfYWdlbnQsIDUpID0gJ3Rhc2s6JyB0aGVuIHRvbGRfYWdlbnQKKyAgICB3aGVuIHRvbGRfYWdlbnQgPSAnJyB0aGVuICcnCisgICAgZWxzZSBjb2FsZXNjZSgoCisgICAgICBzZWxlY3QgJ3Rhc2s6JyB8fCBydW4udGFzaworICAgICAgZnJvbSBzdGVwX3N0YXJ0cyBydW4gam9pbiBpc3N1ZXMgb3duZXIgb24gb3duZXIua2V5ID0gcnVuLmlzc3VlCisgICAgICB3aGVyZSBydW4uaXNzdWUgPSB0b2xkX2lzc3VlIGFuZCBydW4uZ2VuZXJhdGlvbiA9IG93bmVyLmdlbmVyYXRpb24KKyAgICAgICAgYW5kIHJ1bi5jbGFpbSA9ICdsZWdpb24tJyB8fCByZWdleHBfcmVwbGFjZShsb3dlcihvd25lci5wcm9qZWN0KSwgJ1teYS16MC05XScsICcnLCAnZycpCisgICAgICAgICAgfHwgJy0nIHx8IGxvd2VyKG93bmVyLmtleSkgfHwgJy0nIHx8IHRvbGRfYWdlbnQKKyAgICAgIG9yZGVyIGJ5IHJ1bi5ydW4gPSAnb3BlbicgZGVzYywgcnVuLnN0YXJ0ZWRfYXQgZGVzYyBudWxscyBsYXN0LCBydW4uc3RhcnRzIGRlc2MsCisgICAgICAgIHJ1bi50YXNrLCBydW4ua2luZCwgcnVuLnBsYWNlCisgICAgICBsaW1pdCAxCisgICAgKSwgJycpCisgIGVuZAorJCQ7CmRpZmYgLS1naXQgYS9wYWNrYWdlcy9kYWVtb24vaW50ZXJuYWwvd29ya2Zsb3cvc3RlcHMuZ28gYi9wYWNrYWdlcy9kYWVtb24vaW50ZXJuYWwvd29ya2Zsb3cvc3RlcHMuZ28KaW5kZXggNzk3YWVkNi4uMDQyZWNhOSAxMDA2NDQKLS0tIGEvcGFja2FnZXMvZGFlbW9uL2ludGVybmFsL3dvcmtmbG93L3N0ZXBzLmdvCisrKyBiL3BhY2thZ2VzL2RhZW1vbi9pbnRlcm5hbC93b3JrZmxvdy9zdGVwcy5nbwpAQCAtNTkzLDcgKzU5Myw3IEBAIGZ1bmMgb3duZXJzUmV0cm8odyBXYWxrKSBib29sIHsKIC8vIEEgY2xhaW0ncyBzZXNzaW9uIGlzIHJldXNlZCBvbmx5IGZvciB0aGUgc2FtZSBsb2dpY2FsIGFnZW50LgogLy8gVGhlIHByaW9yIGFnZW50IGlzIHJlYWQgZnJvbSB0aGlzIHRhc2sncyBzdG9yZWQgcnVucywgbm90IGFub3RoZXIgdGFzaydzIHBoYXNlIHJvdy4KIGZ1bmMgKGUgKkVuZ2luZSkgYmFzZWxpbmVUb2xkKGN0eCBjb250ZXh0LkNvbnRleHQsIHR4IHBneC5UeCwgaXNzdWUgcmVjb3JkLklzc3VlLCB3IFdhbGssIGFnZW50IGNsYWltLkFnZW50LCBpZCBwbGFuLkFnZW50SUQsIHRva2VuIGNsYWltLlRva2VuKSBlcnJvciB7Ci0JdG9sZCA6PSByZWNvcmQuVG9sZEFnZW50e05hbWU6IGFnZW50fQorCXRvbGQgOj0gcmVjb3JkLlRvbGRBZ2VudHtOYW1lOiBhZ2VudCwgVGFzazogdy5UYXNrfQogCWlmIHRva2VuICE9ICIiICYmIHRvbGQuTmFtZSAhPSAiIiB7CiAJCXNlc3Npb24sIGhlbGQsIGVyciA6PSBlLnN0b3JlLkNsYWltU2Vzc2lvbihjdHgsIHR4LCB0b2tlbikKIAkJaWYgZXJyICE9IG5pbCB7Cg=="))
    if hashlib.sha256(patch.read_bytes()).hexdigest() != PATCH_SHA:
        raise ValueError("patch hash mismatch")
    subprocess.run(["git", "apply", "--check", str(patch)], check=True)
    positive_command = ["go", "test", "-count=1", "-json", "-p=1", "-parallel=1", "-timeout=12m", "-run", "^(" + MOVE + "|" + RETURN + ")$", "./internal/daemon/"]
    positive_log = out / "news-positive-go.jsonl"
    with positive_log.open("w") as stream:
        positive = subprocess.run(positive_command, cwd="packages/daemon", stdout=stream, stderr=subprocess.STDOUT, env={**os.environ, "GOMAXPROCS": "2"})
    positive_text = positive_log.read_text()
    print(positive_text, end="", flush=True)
    if positive.returncode != 0:
        raise ValueError("new-head positive failed: " + str(positive.returncode))
    positive_events = [json.loads(line) for line in positive_text.splitlines() if line.startswith("{")]
    if any(e.get("Action") in ("skip", "fail", "build-fail") for e in positive_events):
        raise ValueError("new-head positive had skip/failure")
    positive_rows = {}
    for name in [MOVE, RETURN, RETURN + "/two_tasks", RETURN + "/one_task"]:
        runs = sum(e.get("Test") == name and e.get("Action") == "run" for e in positive_events)
        passes = sum(e.get("Test") == name and e.get("Action") == "pass" for e in positive_events)
        if (runs, passes) != (1, 1):
            raise ValueError("new-head positive missing or repeated: " + name)
        positive_rows[name] = {"runs": runs, "passes": passes}
    (out / "positive-receipt.json").write_text(json.dumps({"head": HEAD, "tree": TREE, "command": positive_command, "exit": positive.returncode, "rows": positive_rows}, indent=2) + "\n")
    print("NEW-HEAD-POSITIVE-QUALIFIED", HEAD, flush=True)
    applied = False
    result = {"head": HEAD, "tree": TREE, "patch_sha256": PATCH_SHA, "before": before}
    try:
        subprocess.run(["git", "apply", str(patch)], check=True)
        applied = True
        changed = set(git("diff", "--name-only").splitlines())
        if changed != set(FILES):
            raise ValueError("unexpected mutated paths: " + repr(changed))
        result["mutated"] = sha_files()
        (out / "mutation.diff").write_text(git("diff") + "\n")
        try:
            judge("", 1)
        except ValueError as e:
            print("EMPTY-LOG-CONTROL refused:", str(e), flush=True)
        else:
            raise ValueError("reader accepted empty output")
        command = ["go", "test", "-count=1", "-json", "-p=1", "-parallel=1", "-timeout=12m", "-run", "^(" + MOVE + "|" + RETURN + ")$", "./internal/daemon/"]
        result["command"] = command
        print("COMMAND", json.dumps(command), flush=True)
        log = out / "news-control-go.jsonl"
        with log.open("w") as stream:
            process = subprocess.run(command, cwd="packages/daemon", stdout=stream, stderr=subprocess.STDOUT, env={**os.environ, "GOMAXPROCS": "2"})
        result["test_exit"] = process.returncode
        text = log.read_text()
        print(text, end="", flush=True)
        result["rows"] = judge(text, process.returncode)
        print("ALL-THREE-PRESCRIBED-FAILURES caught", flush=True)
    finally:
        if applied:
            subprocess.run(["git", "apply", "-R", str(patch)], check=True)
        result["after"] = sha_files()
        result["restored"] = result["after"] == before and not git("status", "--porcelain")
        (out / "receipt.json").write_text(json.dumps(result, indent=2) + "\n")
        print("RESTORED", result["restored"], flush=True)
        if not result["restored"]:
            raise ValueError("source restoration failed")
    print("NEWS-LEDGER-CONTROL-QUALIFIED", HEAD, flush=True)

if __name__ == "__main__":
    main()
