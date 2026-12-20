import { describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { expectNoMissingHelpers, nameMissingHelpers, scriptFunctions } from "./script-functions";

// envoy-session-delivery.sh's exit_record is how a clean restart (`touch pi-clean-restart`) tells
// whether the Oh My Pi it SIGTERMed wrote the session_exit record Oh My Pi appends as it exits.
// The restart counts the transcript's records before the SIGTERM (the mark), and the record must
// be found after that mark: these rows run the script's own stored_records and exit_record on the
// two transcripts that a read of the last record alone gets wrong, a session_exit of this stop with
// a record after it, and an earlier stop's session_exit with nothing written by this one.

const script = join(import.meta.dir, "..", "envoy-session-delivery.sh");
const fn = scriptFunctions(script);

const message = (role: string) => JSON.stringify({ type: "message", message: { role } });
const exit = (recordedAt: string) =>
  JSON.stringify({
    type: "custom",
    customType: "session_exit",
    data: { reason: "sigterm", kind: "signal", recordedAt },
  });

/** What exit_record printed and returned for the file-storage session `pi` whose transcript is
 *  `before`, the records stored before the SIGTERM, then `since`, those stored after it. */
function exitRecord(
  before: readonly string[],
  since: readonly string[]
): { status: number; said: string } {
  const dir = mkdtempSync(join(tmpdir(), "session-delivery-exit-record."));
  const file = join(dir, "transcript.jsonl");
  writeFileSync(file, [...before, ...since].map((record) => `${record}\n`).join(""));
  const result = Bun.spawnSync([
    "bash",
    "-c",
    `${nameMissingHelpers(script)}
set -uo pipefail
declare -A transcript=([pi]=${JSON.stringify(file)})
${fn("stored_records")}
${fn("exit_record")}
exit_record pi ${before.length}
printf 'status=%s\\n' "$?"`,
  ]);
  rmSync(dir, { force: true, recursive: true });
  const output = result.stdout.toString();
  expectNoMissingHelpers(output, result.stderr.toString());
  expect(result.exitCode).toBe(0);
  const status = Number(/^status=(\d+)$/m.exec(output)?.[1] ?? Number.NaN);
  return { status, said: output.replace(/^status=\d+\n/m, "").trim() };
}

describe("exit_record", () => {
  const earlier = [message("user"), message("assistant"), exit("2026-12-20T10:00:00.000Z")];

  test("finds the session_exit this stop wrote, though a record follows it", () => {
    const answer = exitRecord(
      [...earlier, message("user"), message("assistant")],
      [exit("2026-12-20T11:00:00.000Z"), JSON.stringify({ type: "custom", customType: "left" })]
    );
    expect(answer).toEqual({
      status: 0,
      said: 'it wrote session_exit {"reason":"sigterm","kind":"signal","recordedAt":"2026-12-20T11:00:00.000Z"} after the SIGTERM',
    });
  });

  test("does not take an earlier stop's session_exit for this one's", () => {
    expect(exitRecord(earlier, [])).toEqual({
      status: 1,
      said: "it wrote no session_exit after the SIGTERM: of the 0 records stored since, the last is none it can read",
    });
  });
});
