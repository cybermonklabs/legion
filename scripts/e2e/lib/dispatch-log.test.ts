import { expect } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

// lib/rig.sh's dispatch_log_lines and dispatch_log_level_lines, which envoy-session-states.sh reads
// its held event's lines through, over the outbox's held-event lines as logging.NewCloudHandler
// writes them (the writer's message and attributes, internal/dispatch/outbox's waitForHolders and
// backOffAttempt) among a server's own lines. A host without bash or jq skips the rows by name
// outside CI and fails them under GITHUB_ACTIONS.
const host = hostGate({ programs: ["bash", "jq"] });

const root = join(import.meta.dir, "..", "..", "..");
const heldEvent = join(import.meta.dir, "testdata", "dispatch-log", "held-event.stderr");
const logs = temporaryDirectories("dispatch-log");

const waits = "dispatch outbox: event waits for its role's holder";
const holder = "holder=01b2c3d4-e5f6-7a8b-9c0d-1e2f3a4b5c6d";

/** The rig as a drive sources it, with the note and the fail every drive defines; $1 is the
 *  checkout, $2 the function and the rest its arguments. */
const rig = `set -euo pipefail
note() { :; }
fail() { echo "$*" >&2; exit 1; }
root=$1
evidence=''
work=''
timeout_hook=''
. "$root/scripts/e2e/lib/rig.sh"
"\${@:2}"
`;

/** The lines the function printed, as JSON objects. */
function printed(...argv: string[]): Record<string, unknown>[] {
  const run = Bun.spawnSync(["bash", "-c", rig, "rig", root, ...argv], {
    stderr: "pipe",
    stdout: "pipe",
  });
  expect({ code: run.exitCode, stderr: run.stderr.toString() }).toEqual({ code: 0, stderr: "" });
  return run.stdout
    .toString()
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line));
}

const linesOf = (log: string) =>
  readFileSync(log, "utf8")
    .split("\n")
    .filter((line) => line !== "");

host.test("dispatch_log_lines selects a JSON line by its message and fields", () => {
  const held = printed(
    "dispatch_log_lines",
    heldEvent,
    waits,
    "event_id=4207",
    holder,
    "holder_state=unresponsive"
  );
  expect(held).toEqual(
    linesOf(heldEvent)
      .map((line) => JSON.parse(line))
      .filter((line) => line.message === waits)
  );
  expect(held.map((line) => [line.severity, line.event_id, line.holder_state])).toEqual([
    ["INFO", 4207, "unresponsive"],
    ["INFO", 4207, "unresponsive"],
    ["INFO", 4207, "unresponsive"],
  ]);
});

host.test("dispatch_log_lines passes over another event, another state and another message", () => {
  expect(printed("dispatch_log_lines", heldEvent, waits, "event_id=4208", holder)).toEqual([]);
  expect(
    printed("dispatch_log_lines", heldEvent, waits, "event_id=4207", "holder_state=live")
  ).toEqual([]);
  const log = join(logs(), "near-miss.log");
  const held = linesOf(heldEvent).filter((line) => line.includes(waits));
  writeFileSync(
    log,
    [
      ...held.map((line) => line.replace(waits, `${waits} again`)),
      `time=2026-12-18T18:16:32.661Z level=INFO msg="${waits}" event_id=4207 ${holder} holder_state=unresponsive`,
      "",
    ].join("\n")
  );
  expect(printed("dispatch_log_lines", log, waits, "event_id=4207")).toEqual([]);
});

host.test("dispatch_log_level_lines selects a JSON line by its severity and fields", () => {
  const errors = printed("dispatch_log_level_lines", heldEvent, "ERROR");
  expect(errors.map((line) => [line.message, line.event_id])).toEqual([
    ["dispatch outbox: event reached dead-letter threshold", 4199],
  ]);
  expect(printed("dispatch_log_level_lines", heldEvent, "ERROR", "event_id=4207")).toEqual([]);
  expect(printed("dispatch_log_level_lines", heldEvent, "INFO", "event_id=4207")).toHaveLength(3);
});
