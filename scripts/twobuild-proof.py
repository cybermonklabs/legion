#!/usr/bin/env python3
"""Run the previous-release schema label on isolated migration controls."""

import argparse
import json
import os
from pathlib import Path
import shlex
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time


PIN = "5d31354332e46caf706d01c6787d93132781d175"
TAG = "legion-envoy-v45.0.3"
LABEL = "//packages/envoy/cmd/dispatch:dispatch_previous_schema_test"
VERSION_LABEL = "//packages/envoy:edited_migrations"
TEST = "TestThePreviousReleaseServesTheSchemaOfThisTree"
MIGRATIONS = Path("packages/envoy/internal/dispatch/store/migrations")
PROOF = Path("packages/envoy/cmd/dispatch/twobuild_previous_schema_test.go")
COLUMN = "twobuild_proof_optional"
BASE_NAME = "20261230000000_twobuild_proof_optional.up.sql"

WRITER_ENTRY = '''\t"writing_check_events": previousProofWritingCheckEvent,
'''
WRITER = r'''
func previousProofWritingCheckEvent(t *testing.T, previous *dispatchProcess, project string) {
	t.Helper()
	t.Log("writing_check_events real API write case")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, previous.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	count := func() int {
		var n int
		if err := conn.QueryRow(ctx, `select count(*) from writing_check_events
			where project = $1 and outcome = 'rewrite_requested'`, project).Scan(&n); err != nil {
			t.Fatalf("read the previous release API write to writing_check_events: %v; process output:\n%s", err, previous.Output.String())
		}
		return n
	}
	before := count()
	issue, _ := previous.createIssueIn(t, project, "A telemetry write", "A question to rewrite.")
	body := previous.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		`{"question":"Which deployment should serve this?"}`, http.StatusCreated)
	var ask struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &ask); err != nil || ask.ID == "" {
		t.Fatalf("create the previous release's ask: %v: %s", err, body)
	}
	body = previous.call(t, http.MethodPost, "/api/v1/asks/"+ask.ID+"/rewrites", "", http.StatusServiceUnavailable)
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &refusal); err != nil || refusal.Code != "REWRITE_NO_MODEL" {
		t.Fatalf("rewrite without a configured model: %v: %s", err, body)
	}
	if after := count(); after != before+1 {
		t.Fatalf("previous release API write to writing_check_events stored %d rows, want %d; process output:\n%s",
			after-before, 1, previous.Output.String())
	}
	t.Log("previous release API wrote one durable writing_check_events row")
}
'''

CASES = [
    {
        "name": "01-previous-read",
        "migration": "20261230000001_twobuild_proof_drop_fill.up.sql",
        "owner": "agents",
        "sql": "drop table session_titles_backfill;\n",
        "writer": False,
        "expected_exit": 3,
        "required_messages": ["this tree's schema is there", "session_titles_backfill", "42P01"],
        "forbidden_messages": ["previousSchemaWrites holds no write", "read contracted tables:"],
    },
    {
        "name": "02-previous-write-only",
        "migration": "20261230000002_twobuild_proof_drop_written_detail.up.sql",
        "owner": "platform",
        "sql": "alter table writing_check_events drop column detail;\n",
        "writer": True,
        "expected_exit": 3,
        "required_messages": [
            "contracted staying tables: writing_check_events",
            "writing_check_events real API write case",
            "previous release API write to writing_check_events stored 0 rows, want 1",
            "record writing check event", "detail", "42703",
        ],
        "forbidden_messages": ["previousSchemaWrites holds no write", "read contracted tables:"],
    },
    {
        "name": "03-missing-write-case",
        "migration": "20261230000003_twobuild_proof_missing_write.up.sql",
        "owner": "platform",
        "sql": f"alter table writing_check_events drop column {COLUMN};\n",
        "writer": False,
        "expected_exit": 3,
        "required_messages": [
            "contracted staying tables: writing_check_events",
            "an added migration contracts the table writing_check_events, and previousSchemaWrites holds no write",
        ],
        "forbidden_messages": ["read contracted tables:", "writing_check_events real API write case"],
    },
    {
        "name": "04-scratch-column-compatible",
        "migration": "20261230000005_twobuild_proof_compatible.up.sql",
        "expansion": "20261230000004_twobuild_proof_expand.up.sql",
        "owner": "platform",
        "sql": "alter table writing_check_events drop column twobuild_proof_transient;\n",
        "writer": True,
        "expected_exit": 0,
        "required_messages": [
            "contracted staying tables: writing_check_events",
            "writing_check_events real API write case",
            "previous release API wrote one durable writing_check_events row",
            "wrote the contracted table writing_check_events",
            "the reads and the writes are done",
        ],
        "forbidden_messages": ["read contracted tables:", "previousSchemaWrites holds no write"],
    },
]


def run(command, *, env=None, check=True):
    result = subprocess.run([str(word) for word in command], env=env, text=True,
                            stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if check and result.returncode:
        raise RuntimeError(f"{shlex.join(map(str, command))}: exit {result.returncode}\n{result.stdout}{result.stderr}")
    return result


def capture(command, destination, env=None):
    began = time.monotonic()
    with destination.open("w") as log:
        log.write("$ " + shlex.join(map(str, command)) + "\n")
        log.flush()
        result = subprocess.run([str(word) for word in command], env=env, stdout=log, stderr=subprocess.STDOUT)
    return result.returncode, round(time.monotonic() - began, 3)


def write_json(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")


def with_writer(original):
    marker = 'var previousSchemaWrites = map[string]func(t *testing.T, previous *dispatchProcess, project string){\n'
    if original.count(marker) != 1 or '"writing_check_events":' in original:
        raise RuntimeError("the scratch writer requires one original previousSchemaWrites map without writing_check_events")
    changed = original.replace('import (\n', 'import (\n\t"context"\n', 1)
    changed = changed.replace('\n\t"github.com/sjawhar/envoy/internal/dispatch/store/storetest"',
                              '\n\t"github.com/jackc/pgx/v5"\n\n\t"github.com/sjawhar/envoy/internal/dispatch/store/storetest"', 1)
    return changed.replace(marker, marker + WRITER_ENTRY, 1) + WRITER


def fixture_commit(root, scratch, parent, files, message):
    index = scratch / (message + ".index")
    env = os.environ.copy()
    env.update(GIT_INDEX_FILE=str(index), GIT_AUTHOR_NAME="schema-proof",
               GIT_AUTHOR_EMAIL="schema-proof@example.invalid", GIT_COMMITTER_NAME="schema-proof",
               GIT_COMMITTER_EMAIL="schema-proof@example.invalid")
    run(["git", "read-tree", parent], env=env)
    run(["git", "add", "--", *files], env=env)
    tree = run(["git", "write-tree"], env=env).stdout.strip()
    commit = run(["git", "commit-tree", tree, "-p", parent, "-m", message], env=env).stdout.strip()
    for file in files:
        recorded = run(["git", "show", f"{commit}:{file}"]).stdout
        if recorded != (root / file).read_text():
            raise RuntimeError(f"fixture commit does not hold the working bytes of {file}")
    return commit


def collect_events(bep, destination):
    events = [json.loads(line) for line in bep.read_text().splitlines() if line.strip()]
    results = [event for event in events if "testResult" in event]
    summaries = [event for event in events if "testSummary" in event]
    logs = []
    for index, event in enumerate(results):
        for output in event["testResult"].get("testActionOutput", []):
            uri = output.get("uri", "")
            if output.get("name") == "test.log" and uri.startswith("file://"):
                source = Path(uri.removeprefix("file://"))
                copied = destination / f"test-{index}.log"
                shutil.copyfile(source, copied)
                logs.append(copied)
    write_json(destination / "test-results.json", {"results": results, "summaries": summaries})
    return results, summaries, "\n".join(path.read_text(errors="replace") for path in logs)


def label_run(bazel, args, label, case_dir, expected_exit, required, forbidden):
    case_dir.mkdir()
    bep = case_dir / "bep.json"
    command = [str(word) for word in [
        *bazel, "test", *args, "--nocache_test_results", "--test_output=all",
        "--nobuild_event_json_file_path_conversion", f"--build_event_json_file={bep}", label]]
    code, seconds = capture(command, case_dir / "bazel.log")
    errors = []
    if code != expected_exit:
        errors.append(f"Bazel exited {code}, expected {expected_exit}")
    if not bep.exists():
        results, summaries, text = [], [], ""
        errors.append("Bazel produced no build events")
    else:
        results, summaries, text = collect_events(bep, case_dir)
    if not results or not summaries or not text:
        errors.append("the actual label produced no complete test result and local test.log")
    for message in required:
        if message not in text:
            errors.append(f"test.log lacks {message!r}")
    for message in forbidden:
        if message in text:
            errors.append(f"test.log unexpectedly holds {message!r}")
    if expected_exit == 0:
        if not summaries or any(event["testSummary"].get("overallStatus") != "PASSED" for event in summaries):
            errors.append("the actual label did not report PASSED")
    elif "--- FAIL: " + TEST not in text:
        errors.append("the named Go scenario did not fail; a setup or build failure is not evidence")
    result = {"label": label, "command": command, "expected_exit": expected_exit, "actual_exit": code,
              "seconds": seconds, "required_messages": required, "forbidden_messages": forbidden,
              "errors": errors, "matched": not errors}
    write_json(case_dir / "result.json", result)
    print(json.dumps({"label": label, "directory": str(case_dir), **result}), flush=True)
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bazel", required=True, type=Path)
    parser.add_argument("--out", required=True, type=Path)
    options = parser.parse_args()
    root = Path(run(["git", "rev-parse", "--show-toplevel"]).stdout.strip()).resolve()
    if not root.is_relative_to("/work") or options.out != Path("/work/twobuild-proof"):
        parser.error("run only in the remote scratch checkout, with --out /work/twobuild-proof")
    os.chdir(root)
    original = PROOF.read_text()
    changed = with_writer(original)
    pins = (root / "packages/envoy/scripts/dispatch-build-pins.txt").read_text()
    if f"PREVIOUS_RELEASE_COMMIT={PIN}\n" not in pins or f"PREVIOUS_RELEASE_TAG={TAG}\n" not in pins:
        raise RuntimeError("the previous release commit and tag differ from this proof's pinned source")
    if run(["git", "status", "--porcelain"]).stdout:
        raise RuntimeError("the remote scratch checkout must be clean before fixtures are made")
    start = run(["git", "rev-parse", "HEAD"]).stdout.strip()
    out = options.out
    summary = {"source_commit": start, "previous_commit": PIN, "previous_tag": TAG,
               "status": "preparing", "cases": []}
    write_json(out / "summary.json", summary)
    scratch = Path(tempfile.mkdtemp(prefix="twobuild-fixtures-", dir="/work/tmp"))
    created = []
    bazel = [options.bazel.resolve(), f"--output_user_root={scratch / 'bazel'}", "--host_jvm_args=-Xmx3072m"]
    try:
        if run(["git", "cat-file", "-e", f"{PIN}^{{commit}}"], check=False).returncode:
            run(["git", "fetch", "--depth=1", "origin", PIN])
        source_files = ["packages/envoy/internal/dispatch/store/writing_check_events.go",
                        "packages/envoy/internal/dispatch/api/ask_rewrite.go",
                        "packages/envoy/internal/dispatch/api/ask_rewrite_request.go"]
        evidence = out / "pinned-source"
        evidence.mkdir()
        for path in source_files:
            (evidence / Path(path).name).write_text(run(["git", "show", f"{PIN}:{path}"]).stdout)
        uses = run(["git", "grep", "-n", "writing_check_events", PIN, "--", "packages/envoy",
                    ":!*_test.go", ":!*/migrations/*", ":!*/testdata/*", ":!*.md", ":!*.txt", ":!*.yaml"], check=False)
        (evidence / "operational-table-references.txt").write_text(uses.stdout + uses.stderr)
        (out / "original-previous-schema-test.go").write_text(original)
        (out / "scratch-previous-schema-test.go").write_text(changed)
        base_file = MIGRATIONS / BASE_NAME
        if base_file.exists() or any((MIGRATIONS / case["migration"]).exists() for case in CASES):
            raise RuntimeError("a proof migration name already exists")
        base_file.write_text(f"-- owner: platform\n-- contract: {TAG}\nalter table writing_check_events add column {COLUMN} text;\n")
        created.append(base_file)
        baseline = fixture_commit(root, scratch, start, [base_file], "twobuild-proof-baseline")
        snapshots = scratch / "snapshots"
        snapshots.mkdir()
        for repository in ["envoy_migrations_base", "dispatch_tables_base"]:
            target = scratch / repository
            code, _ = capture([sys.executable, "bazel/stage-change-base.py", "--fetch-missing-blobs",
                               "--repository", repository, baseline, target], out / f"stage-{repository}.log")
            if code:
                raise RuntimeError(f"staging {repository} failed; read its log")
            shutil.move(str(target / f"{repository}.tar"), snapshots / f"{repository}.tar")
            with tarfile.open(snapshots / f"{repository}.tar") as archive:
                manifest = json.load(archive.extractfile("snapshot.json"))
                if manifest["commit"] != baseline:
                    raise RuntimeError(f"{repository} snapshot is not of the baseline")
                write_json(out / f"{repository}-snapshot.json", manifest)
        common = ["--config=ci", "--jobs=4", "--local_test_jobs=1", "--local_resources=cpu=4",
                  "--local_resources=memory=6144", f"--repo_env=LEGION_BASE_SHA={baseline}",
                  f"--repo_env=LEGION_BASE_SNAPSHOTS={snapshots}", "--repo_env=CI_COMPARISON_KIND",
                  "--repo_env=LEGION_PULL_REQUESTS=", f"--build_metadata=COMMIT_SHA={baseline}"]
        os.environ.pop("CI_COMPARISON_KIND", None)
        declaration = run([*bazel, "query", "--output=build", f"deps({LABEL}, 2)"])
        (out / "declared-inputs.txt").write_text(declaration.stdout + declaration.stderr)
        for name in ["DISPATCH_EDITED_MIGRATIONS", "DISPATCH_MIGRATIONS_BASE", "envoy_migrations_base"]:
            if name not in declaration.stdout:
                raise RuntimeError(f"the two-build label does not declare {name}")
        build_code, build_seconds = capture([*bazel, "build", *common, LABEL, VERSION_LABEL], out / "build.log")
        summary.update(baseline_commit=baseline, baseline_expansion=str(base_file), build_exit=build_code,
                       build_seconds=build_seconds, declared_inputs="declared-inputs.txt", status="running")
        write_json(out / "summary.json", summary)
        if build_code:
            raise RuntimeError("the proof labels did not build; read build.log")
        baseline_result = label_run(bazel, common, LABEL, out / "baseline", 0,
                                    ["the reads and the writes are done"], ["contracted staying tables:"])
        summary["baseline"] = baseline_result
        if not baseline_result["matched"]:
            raise RuntimeError("the scratch baseline did not pass; candidate failures cannot be attributed")
        for case in CASES:
            directory = out / case["name"]
            directory.mkdir()
            expansion = None
            if case.get("expansion"):
                expansion = MIGRATIONS / case["expansion"]
                if expansion.exists():
                    raise RuntimeError(f"proof expansion already exists: {expansion}")
                expansion.write_text(f"-- owner: platform\n-- contract: {TAG}\nalter table writing_check_events add column twobuild_proof_transient text;\n")
                created.append(expansion)
            migration = MIGRATIONS / case["migration"]
            migration.write_text(f"-- owner: {case['owner']}\n-- contract: {TAG}\n{case['sql']}")
            created.append(migration)
            PROOF.write_text(changed if case["writer"] else original)
            files = [base_file, migration, PROOF] + ([expansion] if expansion else [])
            commit = fixture_commit(root, scratch, baseline, files, case["name"])
            if expansion:
                (directory / expansion.name).write_text(expansion.read_text())
            (directory / migration.name).write_text(migration.read_text())
            (directory / "previous-schema-test.go").write_text(PROOF.read_text())
            capture(["git", "diff", "--binary", baseline, commit], directory / "fixture.patch")
            args = [*common, f"--build_metadata=COMMIT_SHA={commit}"]
            version = label_run(bazel, args, VERSION_LABEL, directory / "version", 0,
                                ["edited-migrations: ok"], ["NOT OK", "newer than pinned"])
            schema = label_run(bazel, args, LABEL, directory / "two-build", case["expected_exit"],
                               case["required_messages"], case["forbidden_messages"])
            row = {**case, "commit": commit, "baseline_commit": baseline,
                   "version": version, "two_build": schema, "matched": version["matched"] and schema["matched"]}
            summary["cases"].append(row)
            write_json(directory / "case.json", row)
            write_json(out / "summary.json", summary)
            migration.unlink()
            created.remove(migration)
            if expansion:
                expansion.unlink()
                created.remove(expansion)
            PROOF.write_text(original)
        summary["status"] = "passed" if all(case["matched"] for case in summary["cases"]) else "failed"
        write_json(out / "summary.json", summary)
        print("TWOBUILD_PROOF " + json.dumps(summary, sort_keys=True), flush=True)
        return 0 if summary["status"] == "passed" else 1
    except Exception as error:
        summary.update(status="failed", error=str(error))
        write_json(out / "summary.json", summary)
        raise
    finally:
        PROOF.write_text(original)
        for file in created:
            file.unlink(missing_ok=True)
        capture([*bazel, "shutdown"], out / "shutdown.log")


if __name__ == "__main__":
    sys.exit(main())
