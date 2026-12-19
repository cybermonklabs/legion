import { expect } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

// lib/rig.sh's dispatch_listening, the pattern plan-pointer-drive.sh and the skill scenarios'
// start_dispatch hand report_port, over the lines a local start of one tree wrote built twice:
// once with the slog text handler an earlier build writes, once with this tree's JSON handler
// (packages/dispatch/e2e/__tests__/fixtures/dispatch-listening, the one capture every reader of
// the listening line reads). A host without bash or grep skips the row by name outside CI and
// fails it under GITHUB_ACTIONS.
const host = hostGate({ programs: ["bash", "grep"] });

const root = join(import.meta.dir, "..", "..", "..");
const captured = (form: "text" | "json") =>
  join(root, "packages/dispatch/e2e/__tests__/fixtures/dispatch-listening", `${form}.stderr`);
const logs = temporaryDirectories("report-port");

/** The rig as a drive sources it, with the note and the fail every drive defines; $1 is the
 *  checkout and $2 the log report_port reads with dispatch_listening. */
const rig = `set -euo pipefail
note() { :; }
fail() { echo "$*" >&2; exit 1; }
root=$1
evidence=''
work=''
timeout_hook=''
. "$root/scripts/e2e/lib/rig.sh"
report_port "$2" "$dispatch_listening"
`;

/** The port report_port printed for `log`, or undefined where it found no line. */
function reportedPort(log: string): number | undefined {
  const run = Bun.spawnSync(["bash", "-c", rig, "rig", root, log], {
    stderr: "pipe",
    stdout: "pipe",
  });
  expect(run.stderr.toString()).toBe("");
  return run.exitCode === 0 ? Number(run.stdout.toString().trim()) : undefined;
}

host.test("report_port reads the port of Dispatch's listening line in both forms", () => {
  expect(reportedPort(captured("text"))).toBe(17431);
  expect(reportedPort(captured("json"))).toBe(17432);
});

host.test("report_port passes over another message and another address in either form", () => {
  const dir = logs();
  const nearMisses = (["text", "json"] as const).flatMap((form) => {
    const lines = readFileSync(captured(form), "utf8");
    return [
      {
        form,
        near: "another message",
        text: lines.replaceAll("dispatch: listening", "dispatch: listening soon"),
      },
      { form, near: "another address", text: lines.replaceAll("127.0.0.1:", "127.0.0.2:") },
    ];
  });
  const found = nearMisses.flatMap(({ form, near, text }) => {
    const log = join(dir, `${form}-${near.replaceAll(" ", "-")}.stderr`);
    writeFileSync(log, text);
    const port = reportedPort(log);
    return port === undefined ? [] : [`${form}, ${near}: ${port}`];
  });
  expect(found).toEqual([]);
});
