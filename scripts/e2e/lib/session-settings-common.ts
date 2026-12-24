export interface Rig {
  readonly work: string;
  readonly evidence: string;
  readonly omp: string;
  readonly chromium: string;
  readonly dispatchUrl: string;
  readonly envoyUrl: string;
  readonly natsUrl: string;
  readonly models: readonly [string, string];
  readonly plugin: string;
  readonly home: string;
  readonly agentDir: string;
  readonly sessionCwd: string;
  readonly tmp: string;
  readonly envoyTokenFile: string;
  readonly dispatchTokenFile: string;
  readonly pidFile: string;
  readonly defaultLevel: string;
  readonly unkeyedModel: string;
}

export const PERSON = "alice";

export class CheckFailure extends Error {}

let current = "setup";
let checkNumber = 0;
let checkStarted = Date.now();

export function currentName(): string {
  return current;
}
export function currentNumber(): number {
  return checkNumber;
}

export function begin(name: string): void {
  checkNumber += 1;
  current = name;
  checkStarted = Date.now();
  process.stdout.write(`== ${name}\n`);
}
export function stage(name: string): void {
  current = name;
  process.stdout.write(`-- ${name}\n`);
}
export function note(text: string): void {
  process.stdout.write(`   ${text}\n`);
}
export function pass(): void {
  process.stdout.write(`ok ${current} (${Math.round((Date.now() - checkStarted) / 1000)}s)\n`);
}
export function fail(message: string): never {
  throw new CheckFailure(message);
}
export function expect(condition: boolean, message: string): void {
  if (!condition) fail(message);
}

export const sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));

export async function until<T>(
  what: string,
  limitMs: number,
  probe: () => Promise<T | undefined> | T | undefined,
  last?: () => string
): Promise<T> {
  const deadline = Date.now() + limitMs;
  for (;;) {
    const value = await probe();
    if (value !== undefined) return value;
    if (Date.now() > deadline) {
      fail(
        `timed out after ${limitMs / 1000}s waiting for ${what}${last ? `; last: ${last()}` : ""}`
      );
    }
    await sleep(250);
  }
}
