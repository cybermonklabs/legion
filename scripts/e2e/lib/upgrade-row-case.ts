import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

export type ProcessImage = { exe: string; argv: readonly string[] };

export type ProcessReading = ProcessImage & { env: ReadonlyMap<string, string> | undefined };

export function notYetExeced(own: ProcessReading, parent: ProcessImage): boolean {
  return (
    own.env?.size === 0 ||
    own.argv.length === 0 ||
    (own.exe === parent.exe && own.argv.join("\0") === parent.argv.join("\0"))
  );
}

export type Sight =
  | { verdict: "hold" }
  | { verdict: "ignore" }
  | { verdict: "read"; env: ReadonlyMap<string, string> };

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

export type CaseAbort = { check: string; reason: string; at: number };

export function readAbort(dir: string): CaseAbort | undefined {
  const path = join(dir, "aborted.json");
  if (!existsSync(path)) return undefined;
  const record = JSON.parse(readFileSync(path, "utf8")) as Partial<CaseAbort>;
  return { check: String(record.check), reason: String(record.reason), at: Number(record.at) };
}

export function readSettled(dir: string): number[] {
  const path = join(dir, "settled.txt");
  if (!existsSync(path)) return [];
  return readFileSync(path, "utf8").split("\n").filter(Boolean).map(Number).filter(Number.isFinite);
}

export function unstagedByAbort(
  abort: CaseAbort | undefined,
  settled: readonly number[],
  postedAt: number
): string | undefined {
  if (abort === undefined) return undefined;
  if (settled.some((at) => at > postedAt && at < abort.at)) return undefined;
  return `UNSTAGED: the case stopped at ${abort.check} (${abort.reason}) before a quiet settled this Send`;
}

export function abortedCase(abort: CaseAbort): string {
  return `UNSTAGED: the case stopped at ${abort.check}: ${abort.reason}`;
}
