// A check's findings, the report they make, and the read whose failure is a gap in it.
import { Unreadable } from "../owner-proxy/graph/source.ts";

export class Findings {
  readonly faults: string[] = [];
  readonly unknown: string[] = [];
  readonly lines: string[] = [];
}

export function report(name: string, findings: Findings, out: (line: string) => void): number {
  const code = findings.faults.length > 0 ? 1 : findings.unknown.length > 0 ? 2 : 0;
  out(`${name}: ${["PASS", "FAIL", "UNKNOWN"][code]}`);
  for (const fault of findings.faults) out(`FAIL: ${fault}`);
  for (const gap of findings.unknown) out(`UNKNOWN: ${gap}`);
  for (const line of findings.lines) out(line);
  return code;
}

export function message(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/** A read that fails is a gap in the report, never an empty result. */
export async function attempt<T>(findings: Findings, read: () => Promise<T>): Promise<T | null> {
  try {
    return await read();
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    findings.unknown.push(error.message);
    return null;
  }
}
