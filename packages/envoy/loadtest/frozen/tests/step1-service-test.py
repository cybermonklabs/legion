import base64
import importlib.util
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("kept_compat", tools / "step1/kept-compat.py")
compat = importlib.util.module_from_spec(spec)
spec.loader.exec_module(compat)
original = (tools / "inputs/step1-m9/kept-nv/combined-job.sh").read_text()
changed = compat.adapt(original)


def payload(script, name):
    match, = re.findall(r"^printf '%s' '([^']*)' \| base64 -d > \"\$src/" + re.escape(name) + r'" \|\| exit 3$', script, re.M)
    return base64.b64decode(match, validate=True)


for name in ("judge.py", "ckept.re"):
    assert payload(changed, name) == payload(original, name), name
try:
    compat.adapt(original.replace('base64 -d > "$src/nv-case.sh"', 'base64 -d > "$src/other.sh"'))
except ValueError:
    pass
else:
    raise AssertionError("an unrecognized embedded command was accepted")

with tempfile.TemporaryDirectory() as directory:
    root = Path(directory)
    repo = root / "repo"
    (repo / ".github/scripts").mkdir(parents=True)
    (repo / ".bazelversion").write_text("8.9.0\n")
    clients = root / "clients"
    clients.mkdir()
    fake = root / "bazel-source"
    fake.write_text('''#!/usr/bin/env bash
case " $* " in
  *' shutdown '*) exit 0 ;;
  *' test '*)
    [ "${NO_CHILD:-0}" != 1 ] || exit 3
    DISPATCH_TEST_DATABASE_URL='postgres://postgres:ci@127.0.0.1:15432/postgres?sslmode=disable' \\
    BROKER_TEST_DATABASE_URL='postgres://postgres:ci@127.0.0.1:15432/postgres?sslmode=disable' \\
    LEGION_TEST_PG_DSN='postgres://postgres:ci@127.0.0.1:15432/postgres?sslmode=disable' \\
    PGBIN="$FAKE_CLIENTS" bash frozen-step1-service/run.sh
    code=$?
    [ "$code" = 0 ] || exit 3
    ;;
  *) exit 2 ;;
esac
''')
    fake.chmod(0o755)
    (repo / ".github/scripts/ci-tools.sh").write_text('ci_tools_field() { echo 8.9.0; }\nci_tools_fetch() { cp "$FAKE_BAZEL" "$2"; }\n')
    environment = {**os.environ, "TMPDIR": str(root), "FAKE_BAZEL": str(fake), "FAKE_CLIENTS": str(clients)}
    for label, child, no_child, wanted in (("pass", 0, 0, 0), ("failure", 7, 0, 7), ("absent", 0, 1, 3)):
        setup = root / label
        setup.mkdir()
        (setup / "job.sh").write_text('printf "URL=%s CLIENT=%s\\n" "$DISPATCH_TEST_DATABASE_URL" "${PATH%%:*}"\nexit ' + str(child) + '\n')
        command = 'setup=' + str(setup) + '\nservice=postgres\n' + (tools / "step1/service-job.sh").read_text()
        result = subprocess.run(["bash", "-c", command], cwd=repo, env={**environment, "NO_CHILD": str(no_child)}, text=True, capture_output=True)
        assert result.returncode == wanted, (label, result.returncode, result.stdout, result.stderr)
        if not no_child:
            assert f"URL=postgres://postgres:ci@127.0.0.1:15432/postgres?sslmode=disable CLIENT={clients}" in result.stdout, result.stdout
        package = repo / "frozen-step1-service"
        for path in package.iterdir():
            path.unlink()
        package.rmdir()

    psql = clients / "psql"
    psql.write_text('#!/usr/bin/env bash\nprintf "PSQL=%s\\n" "$*"\n')
    psql.chmod(0o755)
    visibility = payload(changed, "nv-case.sh").decode()
    functions = '\n'.join(line for line in visibility.splitlines() if line.startswith(("q()", "dburl()")))
    result = subprocess.run(["bash", "-c", functions + '\nq nv_probe "select 1"\n'], env={**environment, "PATH": str(clients) + ":" + os.environ["PATH"], "DISPATCH_TEST_DATABASE_URL": "postgres://postgres:ci@127.0.0.1:15432/postgres?sslmode=disable"}, text=True, capture_output=True)
    assert result.returncode == 0, result.stderr
    assert "postgres://postgres:ci@127.0.0.1:15432/nv_probe?sslmode=disable" in result.stdout, result.stdout

print("PASS step1-service-test: service URL and client path retained, child failure preserved, absent child refused, judge/selector unchanged, visibility uses assigned port")
