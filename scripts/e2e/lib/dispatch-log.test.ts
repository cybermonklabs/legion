import { expect } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { dispatchJsonLogLine } from "./dispatch-log-line";

// lib/rig.sh's dispatch_log_lines and dispatch_log_level_lines, which envoy-session-states.sh reads
// its held event's lines through. testdata/dispatch-log/held-event.stderr holds two lines of a local
// start of a build that logs through logging.NewCloudHandler (its listening line and an access
// line), then the outbox's held event as logging.NewCloudHandler writes it: three attempts of one
// event at internal/dispatch/outbox's waitForHolders, and backOffAttempt's ERROR line of another
// event at the dead-letter threshold, rendered from the writers' own messages and attributes
// through the handler, its holder a session id as a pane mints it and its times in order.
// held-event-text.stderr is the same records through slog's text handler, the form this tree's
// server writes. A host without bash or jq skips the rows by name outside CI and fails them under
// GITHUB_ACTIONS.
const host = hostGate({ programs: ["bash", "jq"] });

const root = join(import.meta.dir, "..", "..", "..");
const testdata = join(import.meta.dir, "testdata", "dispatch-log");
const heldEvent = join(testdata, "held-event.stderr");
const heldEventText = join(testdata, "held-event-text.stderr");
const logs = temporaryDirectories("dispatch-log");

const waits = "dispatch outbox: event waits for its role's holder";
const holder = "holder=01a28b6c-f0c2-7619-8898-6c61e1e644cb";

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

/** The lines the function printed, each as its fields with its message and severity. */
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

host.test("dispatch_log_lines selects a line of either form by its message and fields", () => {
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
  const heldText = printed("dispatch_log_lines", heldEventText, ...select);
  expect(heldText.map((line) => [line.severity, line.event_id, line.holder_state])).toEqual([
    ["INFO", "4207", "unresponsive"],
    ["INFO", "4207", "unresponsive"],
    ["INFO", "4207", "unresponsive"],
  ]);
});

host.test("dispatch_log_lines passes over another event, another state and another message", () => {
  for (const log of [heldEvent, heldEventText]) {
    expect(printed("dispatch_log_lines", log, waits, "event_id=4208", holder)).toEqual([]);
    expect(printed("dispatch_log_lines", log, waits, "event_id=4207", "holder_state=live")).toEqual(
      []
    );
  }
  const log = join(logs(), "near-miss.log");
  const held = [...linesOf(heldEvent), ...linesOf(heldEventText)].filter((line) =>
    line.includes(waits)
  );
  writeFileSync(log, [...held.map((line) => line.replace(waits, `${waits} again`)), ""].join("\n"));
  expect(printed("dispatch_log_lines", log, waits, "event_id=4207")).toEqual([]);
});

host.test("dispatch_log_level_lines selects a line of either form by its severity", () => {
  for (const [log, eventId] of [
    [heldEvent, 4199],
    [heldEventText, "4199"],
  ] as const) {
    const errors = printed("dispatch_log_level_lines", log, "ERROR");
    expect(errors.map((line) => [line.message, line.event_id])).toEqual([
      ["dispatch outbox: event reached dead-letter threshold", eventId],
    ]);
    expect(printed("dispatch_log_level_lines", log, "ERROR", "event_id=4207")).toEqual([]);
    expect(printed("dispatch_log_level_lines", log, "INFO", "event_id=4207")).toHaveLength(3);
  }
});
