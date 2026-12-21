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
// a record after it, and an earlier stop's session_exit with nothing written by this one, and on a
// transcript neither read can reach, which a count of 0 would make the second case's mark.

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
 *  `before`, the records stored before the SIGTERM, then `since`, those stored after it; with
 *  `before` undefined, a transcript that is not there to read. */
function exitRecord(
  before: readonly string[] | undefined,
  since: readonly string[]
): { status: number; said: string } {
  const dir = mkdtempSync(join(tmpdir(), "session-delivery-exit-record."));
  const file = join(dir, "transcript.jsonl");
  if (before !== undefined) {
    writeFileSync(file, [...before, ...since].map((record) => `${record}\n`).join(""));
  }
  const result = Bun.spawnSync([
    "bash",
    "-c",
    `${nameMissingHelpers(script)}
set -uo pipefail
declare -A transcript=([pi]=${JSON.stringify(file)})
${fn("stored_records")}
${fn("exit_record")}
exit_record pi ${before?.length ?? 0}
printf 'status=%s\\n' "$?"`,
  ]);
  rmSync(dir, { force: true, recursive: true });
  const output = result.stdout.toString();
  expectNoMissingHelpers(output, result.stderr.toString());
  expect(result.exitCode).toBe(0);
  const status = Number(/^status=(\d+)$/m.exec(output)?.[1] ?? Number.NaN);
  return { status, said: output.replace(/^status=\d+\n/m, "").trim() };
}

/** What a clean restart of the file-storage session `pi` printed and exited with, its transcript
 *  `records`, or none there to read where undefined; the restart's other steps print what they
 *  were given. */
function cleanRestart(records: readonly string[] | undefined): {
  code: number;
  output: string;
} {
  const dir = mkdtempSync(join(tmpdir(), "session-delivery-exit-record."));
  const file = join(dir, "transcript.jsonl");
  if (records !== undefined) {
    writeFileSync(file, records.map((record) => `${record}\n`).join(""));
  }
  const result = Bun.spawnSync([
    "bash",
    "-c",
    `${nameMissingHelpers(script)}
set -euo pipefail
step=serve
declare -A transcript=([pi]=${JSON.stringify(file)}) sid=([pi]=S1)
instance_id() { printf 'i1\\n'; }
clean_stop_omp() { printf 'SIGTERM %s\\n' "$1"; }
close_fd() { :; }
err_log() { :; }
start_omp() { :; }
await() { :; }
${fn("fail")}
${fn("stored_records")}
${fn("exit_record")}
${fn("restart_omp")}
restart_omp pi "Oh My Pi" clean
printf '%s\\n' "$exit_seen"`,
  ]);
  rmSync(dir, { force: true, recursive: true });
  const output = result.stdout.toString();
  expectNoMissingHelpers(output, result.stderr.toString());
  return { code: result.exitCode, output: output.trim() };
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

  test("says it could not read the transcript where the read fails, rather than that no session_exit came", () => {
    expect(exitRecord(undefined, [])).toEqual({
      status: 1,
      said: "its stored transcript could not be read after the SIGTERM",
    });
  });
});

describe("a clean restart", () => {
  test("fails, naming why, before its SIGTERM where it cannot read the transcript's records, and counts them where it can, none among them", () => {
    expect(cleanRestart(undefined)).toEqual({
      code: 1,
      output:
        "FAIL serve: could not read the stored transcript of Oh My Pi session S1 before its clean restart, to tell its session_exit from an earlier stop's",
    });
    const none =
      "SIGTERM pi\nit wrote no session_exit after the SIGTERM: of the 0 records stored since, the last is none it can read";
    const earlier = [message("user"), exit("2026-12-20T10:00:00.000Z"), message("assistant")];
    expect(cleanRestart(earlier)).toEqual({ code: 0, output: none });
    expect(cleanRestart([])).toEqual({ code: 0, output: none });
  });
});
