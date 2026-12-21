// How `upgrade-row.ts read` judges a case of scripts/e2e/upgrade-row.sh that stopped short, from what
// lib/upgrade-row-case.sh wrote in the case's evidence directory, and which process the rig's
// monitor holds unrecorded.
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

/** A process as /proc shows it: its binary and its argv. */
export type ProcessImage = { exe: string; argv: readonly string[] };

/** A process the monitor reads: its binary, its argv and its environment, `undefined` where the
 *  environment cannot be read. */
export type ProcessReading = ProcessImage & { env: ReadonlyMap<string, string> | undefined };

/** Whether `upgrade-row.ts monitor` holds a process unrecorded, as it does not yet read as what it
 *  runs: mid-exec its environment and its argv read empty, each until the exec sets it up, and
 *  between its fork and its exec it reads as its parent, binary and argv. An environment that
 *  cannot be read at all (`undefined`) is not one an exec is setting up. */
export function notYetExeced(own: ProcessReading, parent: ProcessImage): boolean {
  return (
    own.env?.size === 0 ||
    own.argv.length === 0 ||
    (own.exe === parent.exe && own.argv.join("\0") === parent.argv.join("\0"))
  );
}

/** `firstSight`'s verdict; a process it reads carries the environment that names the run. */
export type Sight =
  | { verdict: "hold" }
  | { verdict: "ignore" }
  | { verdict: "read"; env: ReadonlyMap<string, string> };

/** What `upgrade-row.ts monitor` does with a process it has not recorded: "hold" it for the next
 *  pass while it does not yet read as what it runs (`notYetExeced`) and its hold has not run its
 *  bound; else "read" it where its environment names the run (`LEGION_E2E_RUN` is `mark`), and
 *  "ignore" it for good where not. The hold comes first because mid-exec the environment reads
 *  empty, and so names no run, until the exec sets it up. `boundPassed` is asked only of a process
 *  it would hold, so a clock behind it starts at the hold, not at first sight: a process can run
 *  unrecorded past the bound before it execs, as the plugin's wrapper does. */
export function firstSight(
  own: ProcessReading,
  parent: ProcessImage,
  mark: string,
  boundPassed: () => boolean
): Sight {
  if (notYetExeced(own, parent) && !boundPassed()) return { verdict: "hold" };
  const env = own.env;
  return env?.get("LEGION_E2E_RUN") === mark ? { verdict: "read", env } : { verdict: "ignore" };
}

/** Where and why a case stopped short (`aborted.json`, `mark_abort`). */
export type CaseAbort = { check: string; reason: string; at: number };

/** A case's aborted.json, undefined where the case did not stop short. */
export function readAbort(dir: string): CaseAbort | undefined {
  const path = join(dir, "aborted.json");
  if (!existsSync(path)) return undefined;
  const record = JSON.parse(readFileSync(path, "utf8")) as Partial<CaseAbort>;
  return { check: String(record.check), reason: String(record.reason), at: Number(record.at) };
}

/** The times, in ms since the epoch, at which the case reached a quiet (`settled.txt`,
 *  `mark_settled`). */
export function readSettled(dir: string): number[] {
  const path = join(dir, "settled.txt");
  if (!existsSync(path)) return [];
  return readFileSync(path, "utf8").split("\n").filter(Boolean).map(Number).filter(Number.isFinite);
}

/** The verdict of a Send posted at `postedAt` in a case that stopped short, in place of its own:
 *  UNSTAGED where no quiet came between its post and the stop, since its time to reach the model,
 *  and what the case's later steps would have done with it, never came; undefined where a quiet
 *  did, so the Send keeps its own verdict, or where the case did not stop. */
export function unstagedByAbort(
  abort: CaseAbort | undefined,
  settled: readonly number[],
  postedAt: number
): string | undefined {
  if (abort === undefined) return undefined;
  if (settled.some((at) => at > postedAt && at < abort.at)) return undefined;
  return `UNSTAGED: the case stopped at ${abort.check} (${abort.reason}) before a quiet settled this Send`;
}

/** The case's own verdict once it stopped short: it has no result that counts. */
export function abortedCase(abort: CaseAbort): string {
  return `UNSTAGED: the case stopped at ${abort.check}: ${abort.reason}`;
}
