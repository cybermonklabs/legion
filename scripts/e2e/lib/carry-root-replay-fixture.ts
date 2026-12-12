import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

// What carry-root-replay.test.ts and carry-root-replay-judge.test.ts both use: the readers that
// narrow parsed JSON, the labels of each batch of the driver's batch table, and a file writer.

/** The move sequences, as the driver's SEQUENCES holds them. */
export const sequences = [1, 2, 3];

export function object(value: unknown): Record<string, unknown> {
  if (value === null || typeof value !== "object" || Array.isArray(value))
    throw new Error("expected a JSON object");
  return value as Record<string, unknown>;
}

export function strings(value: unknown): string[] {
  if (!Array.isArray(value) || !value.every((item) => typeof item === "string"))
    throw new Error("expected JSON strings");
  return value;
}

export function present<T>(value: T | null | undefined, what: string): T {
  if (value === null || value === undefined) throw new Error(`missing ${what}`);
  return value;
}

/** A batch's labels in run order, as the driver's batch table holds them: a head's H, Arm1 and
 * each sequence's T(H) and Arm3, P''s listing and its three moves, or a split head's H, Arm1 and
 * one sequence's T(H) and Arm3. */
export function batchSlots(batch: string): string[] {
  if (batch === "pprime") return ["pprime/original", ...sequences.map((each) => `pprime/s${each}`)];
  const [pr, sequence] = batch.split("-s");
  return [
    `${pr}/H`,
    `${pr}/Arm1`,
    ...(sequence === undefined ? sequences : [Number(sequence)]).flatMap((each) => [
      `${pr}/s${each}/T(H)`,
      `${pr}/s${each}/Arm3`,
    ]),
  ];
}

/** Writes text to path, making its directory first. */
export function put(path: string, text: string) {
  mkdirSync(join(path, ".."), { recursive: true });
  writeFileSync(path, text);
}
