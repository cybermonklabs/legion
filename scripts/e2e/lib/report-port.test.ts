import { expect } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const host = hostGate({ programs: ["bash", "grep", "jq"] });

const root = join(import.meta.dir, "..", "..", "..");
const captured = (form: "text" | "json") =>
  join(root, "packages/dispatch/e2e/fixtures/dispatch-listening", `${form}.stderr`);
const logs = temporaryDirectories("report-port");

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

function printedPort(...argv: string[]): number | undefined {
  const run = Bun.spawnSync(["bash", "-c", rig, "rig", root, ...argv], {
    stderr: "pipe",
    stdout: "pipe",
  });
  expect(run.stderr.toString()).toBe("");
  return run.exitCode === 0 ? Number(run.stdout.toString().trim()) : undefined;
}

host.test(
  "dispatch_listening_port reads the port of Dispatch's listening line in both forms",
  () => {
    expect(printedPort("dispatch_listening_port", captured("text"))).toBe(17431);
    expect(printedPort("dispatch_listening_port", captured("json"))).toBe(17432);
  }
);

host.test(
  "dispatch_listening_port passes over another message and another address in either form",
  () => {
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
      const port = printedPort("dispatch_listening_port", log);
      return port === undefined ? [] : [`${form}, ${near}: ${port}`];
    });
    expect(found).toEqual([]);
  }
);

host.test(
  "report_port reads the digits after the first match on the first line that matches",
  () => {
    const log = join(logs(), "reported.log");
    writeFileSync(
      log,
      "starting\naddr=127.0.0.1:41234 peer=127.0.0.1:59999\naddr=127.0.0.1:41235\n"
    );
    expect(printedPort("report_port", log, "127\\.0\\.0\\.1:")).toBe(41234);
    expect(printedPort("report_port", log, "127\\.0\\.0\\.2:")).toBeUndefined();
  }
);
