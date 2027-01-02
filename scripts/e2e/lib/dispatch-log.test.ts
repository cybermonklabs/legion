import { expect } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-gate";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { dispatchJsonLogLine } from "./dispatch-log-line";

const host = hostGate({ programs: ["bash", "jq"] });

const root = join(import.meta.dir, "..", "..", "..");
const testdata = join(import.meta.dir, "testdata", "dispatch-log");
const heldEvent = join(testdata, "held-event.stderr");
const heldEventText = join(testdata, "held-event-text.stderr");
const logs = temporaryDirectories("dispatch-log");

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
    .map((line) => {
      const read = dispatchJsonLogLine(line);
      if (read === undefined) throw new Error(`Not a Dispatch log line: ${line}`);
      return { ...read.fields, message: read.message, severity: read.severity };
    });
}

host.test("dispatch_log_level_lines prints no line of slog's text or of slog's JSON", () => {
  const heldEventSlogJson = join(logs(), "held-event-slog-json.log");
  writeFileSync(
    heldEventSlogJson,
    readFileSync(heldEvent, "utf8")
      .replaceAll('"severity":', '"level":')
      .replaceAll('"message":', '"msg":')
  );
  for (const log of [heldEventText, heldEventSlogJson]) {
    expect(printed("dispatch_log_level_lines", log, "ERROR")).toEqual([]);
  }
});

host.test("dispatch_log_level_lines selects a line by its severity", () => {
  const errors = printed("dispatch_log_level_lines", heldEvent, "ERROR");
  expect(errors.map((line) => [line.message, line.event_id])).toEqual([
    ["dispatch outbox: event reached dead-letter threshold", 4199],
  ]);
  expect(printed("dispatch_log_level_lines", heldEvent, "ERROR", "event_id=4207")).toEqual([]);
  const held = ["INFO", "event_id=4207"];
  expect(
    printed("dispatch_log_level_lines", heldEvent, ...held, "holder_state=unresponsive")
  ).toHaveLength(3);
  expect(printed("dispatch_log_level_lines", heldEvent, ...held, "holder_state=live")).toEqual([]);
});
