// How `upgrade-row.ts read` judges a case of scripts/e2e/upgrade-row.sh that stopped short, from what
// lib/upgrade-row-case.sh wrote in the case's evidence directory.
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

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
