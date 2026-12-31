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

const waits = "dispatch outbox: event waits for its role's holder";
const holder = "holder=01a28b6c-f0c2-7619-8898-6c61e1e644cb";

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

const linesOf = (log: string) =>
  readFileSync(log, "utf8")
    .split("\n")
    .filter((line) => line !== "");

host.test("dispatch_log_lines selects a line by its message and fields", () => {
  const select = [waits, "event_id=4207", holder, "holder_state=unresponsive"];
  const held = printed("dispatch_log_lines", heldEvent, ...select);
  expect(held).toEqual(
    linesOf(heldEvent)
      .map((line) => {
        const read = dispatchJsonLogLine(line);
        if (read === undefined) throw new Error(`Not a Dispatch log line: ${line}`);
        return { ...read.fields, message: read.message, severity: read.severity };
      })
      .filter((line) => line.message === waits)
  );
  expect(held.map((line) => [line.severity, line.event_id, line.holder_state])).toEqual([
    ["INFO", 4207, "unresponsive"],
    ["INFO", 4207, "unresponsive"],
    ["INFO", 4207, "unresponsive"],
  ]);
});

host.test("the log readers print no line of slog's text or of slog's JSON", () => {
  const heldEventSlogJson = join(logs(), "held-event-slog-json.log");
  writeFileSync(
    heldEventSlogJson,
    readFileSync(heldEvent, "utf8")
      .replaceAll('"severity":', '"level":')
      .replaceAll('"message":', '"msg":')
  );
  for (const log of [heldEventText, heldEventSlogJson]) {
    expect(printed("dispatch_log_lines", log, waits)).toEqual([]);
    expect(printed("dispatch_log_level_lines", log, "ERROR")).toEqual([]);
  }
});

host.test("dispatch_log_lines passes over another event, another state and another message", () => {
  expect(printed("dispatch_log_lines", heldEvent, waits, "event_id=4208", holder)).toEqual([]);
  expect(
    printed("dispatch_log_lines", heldEvent, waits, "event_id=4207", "holder_state=live")
  ).toEqual([]);
  const log = join(logs(), "near-miss.log");
  const held = linesOf(heldEvent).filter((line) => line.includes(waits));
  writeFileSync(log, [...held.map((line) => line.replace(waits, `${waits} again`)), ""].join("\n"));
  expect(printed("dispatch_log_lines", log, waits, "event_id=4207")).toEqual([]);
});

host.test("dispatch_log_level_lines selects a line by its severity", () => {
  const errors = printed("dispatch_log_level_lines", heldEvent, "ERROR");
  expect(errors.map((line) => [line.message, line.event_id])).toEqual([
    ["dispatch outbox: event reached dead-letter threshold", 4199],
  ]);
  expect(printed("dispatch_log_level_lines", heldEvent, "ERROR", "event_id=4207")).toEqual([]);
  expect(printed("dispatch_log_level_lines", heldEvent, "INFO", "event_id=4207")).toHaveLength(3);
});
