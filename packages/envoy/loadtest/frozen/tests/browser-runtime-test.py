import os
from pathlib import Path
import subprocess
import sys
import tempfile


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
helper = tools / "runtime/browser-provider.sh"
with tempfile.TemporaryDirectory() as directory:
    work = Path(directory)
    repo = work / "repo"
    (repo / ".github/scripts").mkdir(parents=True)
    (repo / ".bazelversion").write_text("8.9.0\n")
    (repo / ".github/ci-tools.yaml").write_text("fixture\n")
    (repo / ".github/scripts/ci-tools.sh").write_text('''ci_tools_field() { printf '%s\\n' "${FAKE_VERSION:-8.9.0}"; }
ci_tools_fetch() { cp "$FAKE_BAZEL" "$2"; }
''')
    execution = work / "execution"
    execution.mkdir()
    paths = {
        "//bazel/postgres:bin_postgres": "postgres/bin/postgres",
        "@postgresql//:psql": "client/psql",
        "//bazel/tools:node": "node/bin/node",
        "@playwright_chromium_linux_amd64//:fonts.conf": "chromium/fonts.conf",
        "@playwright_firefox_linux_amd64//:fonts.conf": "firefox/fonts.conf",
        "@playwright_webkit_linux_amd64//:fonts.conf": "webkit/fonts.conf",
    }
    for relative in list(paths.values()) + ["postgres/bin/initdb", "postgres/bin/pg_ctl"]:
        path = execution / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("#!/bin/sh\nexit 0\n")
        path.chmod(0o755)
    fake = work / "bazel-source"
    cases = "\n".join(f"    '{label}') echo '{path}' ;;" for label, path in paths.items())
    fake.write_text('''#!/usr/bin/env bash
printf '%s\\n' "$*" >> "$FAKE_CALLS"
case " $* " in
  *' build '*) exit "${FAKE_BUILD_EXIT:-0}" ;;
  *' shutdown '*) exit 0 ;;
  *' info '*execution_root*) echo "$FAKE_EXECUTION" ;;
  *' cquery '*)
    label=${!#}
    if [[ $label == "${FAKE_MISSING:-}" ]]; then exit 7; fi
    if [[ $label == "${FAKE_MULTIPLE:-}" ]]; then printf 'one\\ntwo\\n'; exit; fi
    case $label in
''' + cases + '''
      *) exit 9 ;;
    esac
    ;;
  *) exit 8 ;;
esac
''')
    fake.chmod(0o755)
    environment = {
        **os.environ,
        "FAKE_BAZEL": str(fake),
        "FAKE_EXECUTION": str(execution),
        "PLAYWRIGHT_BROWSERS_PATH": "/ambient/browser",
        "PGHOSTADDR": "192.0.2.1",
        "PGSERVICE": "ambient",
    }
    command = '''source "$1"
frozen_browser_runtime "$2" "$3" || exit 3
printf 'PGBIN=%s\nCLIENT=%s\nNODE=%s\nCHROMIUM=%s\nFIREFOX=%s\nWEBKIT=%s\nBROWSERS=%s\nPGHOSTADDR=%s\nPGSERVICE=%s\n' "$PGBIN" "$(command -v psql)" "$(command -v node)" "$PLAYWRIGHT_CHROMIUM_DIR" "$PLAYWRIGHT_FIREFOX_DIR" "$PLAYWRIGHT_WEBKIT_DIR" "${PLAYWRIGHT_BROWSERS_PATH-unset}" "${PGHOSTADDR-unset}" "${PGSERVICE-unset}"
'''
    for name, extra, wanted in (
        ("complete", {}, 0),
        ("missing", {"FAKE_MISSING": "//bazel/tools:node"}, 3),
        ("multiple", {"FAKE_MULTIPLE": "//bazel/postgres:bin_postgres"}, 3),
        ("build-failed", {"FAKE_BUILD_EXIT": "7"}, 3),
        ("wrong-pin", {"FAKE_VERSION": "0.0.0"}, 3),
    ):
        setup = work / name
        calls = work / (name + ".calls")
        result = subprocess.run(
            ["bash", "-c", command, "_", str(helper), str(repo), str(setup)],
            env={**environment, "FAKE_CALLS": str(calls), **extra},
            text=True, capture_output=True,
        )
        assert result.returncode == wanted, (name, result.returncode, result.stdout, result.stderr)
        if wanted:
            assert "PGBIN=" not in result.stdout, (name, result.stdout)
            continue
        observed = dict(line.split("=", 1) for line in result.stdout.splitlines() if "=" in line)
        assert observed == {
            "PGBIN": str(execution / "postgres/bin"),
            "CLIENT": str(execution / "client/psql"),
            "NODE": str(execution / "node/bin/node"),
            "CHROMIUM": str(execution / "chromium"),
            "FIREFOX": str(execution / "firefox"),
            "WEBKIT": str(execution / "webkit"),
            "BROWSERS": "unset", "PGHOSTADDR": "unset", "PGSERVICE": "unset",
        }, observed
        built = next(line for line in calls.read_text().splitlines() if " build " in line)
        for label in (
            "//bazel/postgres:postgres", "//bazel/postgres:bin_postgres", "@postgresql//:psql",
            "//bazel/tools:node", "//bazel/tools:node_row", "//bazel/tools:node_tree",
            "@playwright_chromium_linux_amd64//:browsers",
            "@playwright_firefox_linux_amd64//:browsers", "@playwright_webkit_linux_amd64//:browsers",
        ):
            assert label in built.split(), (label, built)
        assert "//packages/dispatch:web_dist" not in built and "dispatch_e2e_binaries" not in built, built

    wrapper = repo / "packages/dispatch/e2e/run-browser-shard.sh"
    wrapper.parent.mkdir(parents=True)
    wrapper.write_text('#!/usr/bin/env bash\n[[ -d $TEST_TMPDIR && $TEST_TMPDIR == "$TMPDIR/test" && $RUNNER_TEMP == "$TEST_TMPDIR" ]] || exit 9\nexec "$@"\n')
    setup = work / "run"
    setup.mkdir()
    command = '''source "$1"
export FROZEN_BROWSER_ROOT=$2 FROZEN_BROWSER_SETUP=$3
frozen_browser_run env CHOSEN=base bash -c 'printf "SELECTED=%s\\n" "$CHOSEN"; exit "$1"' _ "$4"
'''
    for code in (0, 7):
        result = subprocess.run(["bash", "-c", command, "_", str(helper), str(repo), str(setup), str(code)],
                                env=environment, text=True, capture_output=True)
        assert result.returncode == code and result.stdout == "SELECTED=base\n", (result.stdout, result.stderr)

print("PASS browser-runtime-test: declared paths exported, ambient browser/database selectors removed, missing/multiple/build/pin failures refused")
