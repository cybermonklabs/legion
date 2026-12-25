import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
source = "packages/envoy/internal/dispatch/refs/backlink_store.go"
routes = "packages/envoy/internal/dispatch/api/testdata/v1-same-routes.txt"
line = '\t\twhere c.issue_key = $1 and c.definition_id = d.id and c.part = any(` + backlinkKeysFunction.call("$3::jsonb") + `)'
old = line.replace(' + `)', ' + `)[1:2])').replace('any(`', 'any((`')
fresh = '\t\twhere c.issue_key = $1 and c.definition_id = d.id and c.part = any((` + backlinkKeysFunction.call("$3::jsonb") + `)[1:2] || (` + backlinkKeysFunction.call("$3::jsonb") + `)[4:4])'
header = 'package refs\nvar keyPart = "author:"\n' + "\n" * 12
scoped_header = 'package refs\nvar backlinkScopedAuthorPart = "scoped-author:"\n' + "\n" * 12

with tempfile.TemporaryDirectory() as directory:
    root = Path(directory)
    repo = root / "repo"
    repo.mkdir()
    env = {**os.environ, "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com", "GIT_AUTHOR_DATE": "1700000000 +0000", "GIT_COMMITTER_DATE": "1700000000 +0000"}

    def git(*args):
        result = subprocess.run(["/usr/bin/git", "-C", str(repo), *args], env=env, text=True, capture_output=True)
        assert result.returncode == 0, result.stdout + result.stderr
        return result.stdout.strip()

    def put(path, text):
        target = repo / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(text)

    def commit(message):
        git("add", ".")
        git("commit", "-qm", message)
        return git("rev-parse", "HEAD")

    git("init", "-q", "-b", "main")
    put(source, header + line + "\n")
    put(routes, "/api/v1/issues/BRK-1\n")
    base = commit("base fixture")
    git("checkout", "-qb", "harness")
    put("loadtest/tool.txt", "harness fixture\n")
    harness = commit("measure fixture")
    git("checkout", "-q", "main")
    git("merge", "--no-ff", "-qm", "measure merge fixture", harness)
    measure = git("rev-parse", "HEAD")
    git("checkout", "-qb", "page", base)
    put("page.txt", "page fixture\n")
    page = commit("page fixture")
    git("checkout", "-qb", "old-control", base)
    put(source, header + old + "\n")
    previous_control = commit("old credential omission fixture")
    git("checkout", "-qb", "candidate", base)
    put(source, scoped_header + line + "\n")
    candidate = commit("scoped candidate fixture")
    git("checkout", "-qb", "new-control", candidate)
    put(source, scoped_header + fresh + "\n")
    current_control = commit("credential-only omission fixture")
    page_controls = root / "page-controls.txt"
    page_controls.write_text("")
    lag_controls = root / "lag-controls.txt"
    lag_controls.write_text("")
    step_controls = root / "step-controls.txt"
    params = root / "params.conf"
    params.write_text("\n".join((f"BASE={base}", f"CPAGE_HEAD={page}", f"CPAGE_CONTROLS={page_controls}", f"STEP1_CONTROLS={step_controls}", f"CLAG_CONTROLS={lag_controls}", f"LIMITS_MEASURE={measure}", '# EXPECT ' + json.dumps({"control": "step1-ckept-4", "parts": [], "kind": "query", "test": "fixture", "line": "fixture", "from": "synthetic fixture"}))) + "\n")

    def rebuild(label):
        output = root / (label + ".conf")
        result = subprocess.run(["bash", str(tools / "rebuild-on.sh"), str(params), candidate, str(output)], env={**env, "REPO_GIT": str(repo / ".git")}, text=True, capture_output=True)
        return result, output

    step_controls.write_text(f"9 ckept-4 {previous_control}\n")
    result, output = rebuild("old")
    assert result.returncode == 3, result.stdout + result.stderr
    assert "does not preserve the scoped key" in result.stdout, result.stdout
    assert not output.exists(), "an invalid control wrote params"
    step_controls.write_text(f"9 ckept-4 {previous_control}\n9 ckept-4 {current_control}\n")
    result, output = rebuild("fresh")
    assert result.returncode == 0, result.stdout + result.stderr
    controls = output.with_suffix(".step1-controls.txt").read_text().splitlines()
    assert len(controls) == 1 and controls[0].split()[:2] == ["9", "ckept-4"], controls
    rebuilt = controls[0].split()[2]
    assert fresh in git("show", f"{rebuilt}:{source}")
    assert git("rev-parse", f"{rebuilt}^1") == candidate

print("PASS rebuild-controls-kept-test: stale credential omission refused, last-row credential-only replacement rebuilt")
