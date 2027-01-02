import { expect, test } from "bun:test";
import { mkdirSync } from "node:fs";
import path from "node:path";
import {
  namesCallAndBound,
  type Ran,
  refused,
  rigAssignment,
  rigFunctions,
  run,
  scenes,
} from "./rig-docker-harness";
import { shellQuote } from "./script-functions";

// refuse_leftovers (leftovers.sh) under the run's backend choice and the fake docker client of
// rig-docker-harness.ts.

const scene = scenes("leftovers");

const leftovers = path.join(import.meta.dir, "leftovers.sh");

// A leftover listing: the fake daemon lists one container of an earlier run whose driver is gone
// (a pid no process has), then answers its inspect as `inspect` says. The rigs run
// refuse_leftovers bare under `set -euo pipefail`, so the harness does too. BOUND is
// rig_docker_wait: rows whose daemon answers keep it far above a loaded host's process start, and
// rows with a silent call set it to what the row waits for.
function leftoverRun(
  backend: string | undefined,
  listing: "silent" | "none" | "one",
  inspect: "created" | "silent" | "gone" | "partial" | "killed" | "exit137" | "warns",
  bound = "10"
) {
  const inspected = {
    created: "echo 2020-01-01T00:00:00Z",
    silent: "exec sleep 600",
    gone: "echo 'Error: No such object: legion-e2etest-pg-4194304' >&2; exit 1",
    partial: "echo 'Error: No such object: legion-e2etest-pg-4194304' >&2; exec sleep 600",
    killed: "echo 'Error: No such object: legion-e2etest-pg-4194304' >&2; (kill -KILL \"$$\")",
    exit137: "echo 'Error: No such object: legion-e2etest-pg-4194304' >&2; exit 137",
    warns:
      "echo 'WARNING: Error parsing config file (/home/x/.docker/config.json)' >&2; echo 2020-01-01T00:00:00Z",
  }[inspect];
  const dir = scene(`case $1 in
  ps) ${listing === "silent" ? "exec sleep 600" : listing === "one" ? "echo legion-e2etest-pg-4194304" : "exit 0"} ;;
  inspect) ${inspected} ;;
esac`);
  mkdirSync(path.join(dir, "proc/1"), { recursive: true });
  return run(
    dir,
    `set -euo pipefail
${rigAssignment("rig_docker_wait")}
rig_docker_wait=${bound}
${backend === undefined ? "rig_backend=" : `rig_backend=${backend}`}
work=${shellQuote(path.join(dir, "work"))}
proc_root=${shellQuote(path.join(dir, "proc"))}
fail() { printf 'fail: %s\\n' "$*" >>"$LOG"; }
${rigFunctions("rig_docker")}
. ${shellQuote(leftovers)}
trap 'echo "refuse_leftovers $?" >>"$LOG"' EXIT
refuse_leftovers legion-e2etest`,
    { TMPDIR: dir }
  );
}

test("refuse_leftovers lists no container where the run chose host services", () => {
  const ran = leftoverRun("host", "one", "created");
  expect({ lines: ran.lines, stderr: ran.stderr }).toEqual({
    lines: ["refuse_leftovers 0"],
    stderr: "",
  });
});

// A run killed at SPAWN_LIMIT_MS writes no last line, so "refuse_leftovers 2" is the bound at work.
const refusalNames = (ran: Ran, call: string, bound: string) =>
  namesCallAndBound(ran.lines.filter((line) => line.startsWith("fail:")).join("\n"), call, bound);

test("refuse_leftovers refuses, within its bound, a daemon that does not list the containers", () => {
  const ran = leftoverRun("docker", "silent", "created", "1");
  expect({
    refused: refused(ran),
    namesTheBound: refusalNames(ran, "docker ps", "1"),
    last: ran.lines.at(-1),
  }).toEqual({
    refused: 1,
    namesTheBound: true,
    last: "refuse_leftovers 2",
  });
});

test("refuse_leftovers refuses a run that chose no backend, and asks docker nothing", () => {
  const ran = leftoverRun(undefined, "one", "created");
  expect({
    asked: ran.lines.filter((line) => line.startsWith("docker ")),
    namesTheChoice: ran.lines.some(
      (line) => line.startsWith("fail:") && line.includes("choose_rig_backend")
    ),
    last: ran.lines.at(-1),
  }).toEqual({ asked: [], namesTheChoice: true, last: "refuse_leftovers 2" });
});

// The listing must answer first, so this row's bound leaves the loaded host's process start room.
test("refuse_leftovers refuses, within its bound, a listed container whose inspect does not answer", () => {
  const ran = leftoverRun("docker", "one", "silent", "5");
  expect({
    refused: refused(ran),
    namesTheBound: refusalNames(ran, "docker inspect", "5"),
    last: ran.lines.at(-1),
  }).toEqual({
    refused: 1,
    namesTheBound: true,
    last: "refuse_leftovers 2",
  });
});

test("refuse_leftovers does not skip a container when inspect prints missing-object text and stalls", () => {
  const ran = leftoverRun("docker", "one", "partial", "3");
  expect({
    inspected: ran.lines.some((line) => line.startsWith("docker inspect ")),
    refused: refused(ran),
    namesTheBound: refusalNames(ran, "docker inspect", "3"),
    last: ran.lines.at(-1),
  }).toEqual({ inspected: true, refused: 1, namesTheBound: true, last: "refuse_leftovers 2" });
});

for (const [inspect, how] of [
  ["killed", "signal"],
  ["exit137", "exit"],
] as const) {
  test(`missing-object text and status 137 from ${how} do not skip a leftover`, () => {
    const ran = leftoverRun("docker", "one", inspect);
    expect(ran.lines.some((line) => line.startsWith("docker inspect "))).toBe(true);
    expect(ran.lines.at(-1)).toBe("refuse_leftovers 2");
    expect(ran.lines.find((line) => line.startsWith("fail:"))).toContain(`137 (${how},`);
  });
}

test("refuse_leftovers passes a listed container that went away before its inspect", () => {
  const ran = leftoverRun("docker", "one", "gone");
  expect({ refused: refused(ran), last: ran.lines.at(-1) }).toEqual({
    refused: 0,
    last: "refuse_leftovers 0",
  });
});

test("refuse_leftovers names a listed container of an earlier run whose driver is gone", () => {
  const ran = leftoverRun("docker", "one", "created");
  expect({
    namesIt: ran.lines.some(
      (line) => line.startsWith("fail:") && line.includes("legion-e2etest-pg-4194304")
    ),
  }).toEqual({ namesIt: true });
});

test("refuse_leftovers reads the inspect's answer, not its warnings, when docker warns and answers", () => {
  const ran = leftoverRun("docker", "one", "warns");
  expect({
    namesIt: ran.lines.some(
      (line) => line.startsWith("fail:") && line.includes("legion-e2etest-pg-4194304")
    ),
    last: ran.lines.at(-1),
  }).toEqual({ namesIt: true, last: "refuse_leftovers 0" });
});

test("refuse_leftovers passes a daemon that lists no container", () => {
  const ran = leftoverRun("docker", "none", "created");
  expect(ran.lines).toEqual([
    "docker ps -a --filter name=^legion-e2etest- --format {{.Names}}",
    "refuse_leftovers 0",
  ]);
});
