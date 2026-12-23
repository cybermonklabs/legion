import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { expectNoMissingHelpers, nameMissingHelpers, scriptFunctions } from "./script-functions";

const script = join(import.meta.dir, "..", "envoy-session-delivery.sh");
const fn = scriptFunctions(script);

function orderSelector(): string {
  const found = /^written_order=\$\(jq -r '([\s\S]*?)' "\$events"/m.exec(
    readFileSync(script, "utf8")
  );
  if (found === null) {
    throw new Error(
      "envoy-session-delivery.sh fills written_order in a shape this row cannot read"
    );
  }
  return found[1];
}

test("the issue-order selector reads the comment rows record() writes", () => {
  const dir = mkdtempSync(join(tmpdir(), "session-delivery-order."));
  try {
    const events = join(dir, "events.jsonl");
    const written = Bun.spawnSync([
      "bash",
      "-c",
      `${nameMissingHelpers(script)}
set -u
events=${JSON.stringify(events)}
: >"$events"
${fn("record")}
marker=LDT0001-001Z
record a issue comment-1 "pi cc" 1 '{"id":"one"}'
marker=LDT0001-002Z
record a issue comment-2 "pi cc" 1 '{"id":"two"}'`,
    ]);
    expectNoMissingHelpers(written.stdout.toString(), written.stderr.toString());
    expect(written.stderr.toString()).toBe("");
    expect(written.exitCode).toBe(0);

    const selected = Bun.spawnSync(["jq", "-r", orderSelector(), events]);
    expect(selected.stderr.toString()).toBe("");
    expect(selected.stdout.toString()).toBe("LDT0001-001Z\nLDT0001-002Z\n");
  } finally {
    rmSync(dir, { force: true, recursive: true });
  }
});
