import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { CannotRunError, recordOf, stringOf, UsageError } from "./corpus-io";
import { scrubSecrets, servedModelFault } from "./models";
import type { Interval, PairedComparison } from "./stats";

/** Readers for historical two-arm result files consumed by pool-runs.ts. */
export type Shape = "with" | "without";
const SHAPES: readonly Shape[] = ["with", "without"];
export type ArmName = "with-skill" | "no-skill";
export const ARMS: readonly ArmName[] = ["with-skill", "no-skill"];
export interface AnswerRow {
  arm: ArmName;
  caseId: string;
  model: string | null;
  modelChecked?: true;
  chosen: string[];
  agreed: boolean;
  fault: "agent" | "model" | "unreadable" | null;
  faultDetail: string | null;
  latencyMs: number;
  at: string;
}
export interface ArmReading {
  arm: ArmName;
  models: string[];
  cases: number;
  agreed: number;
  agreement: number;
  interval: Interval;
  decided: number;
  faults: number;
  falseApprovals: number;
  falseRequests: number;
  otherErrors: number;
}
export interface RoundNumbers {
  skillArm: string;
  skillAgreement: number;
  controlArm: string;
  controlAgreement: number;
  gain: number;
  cases: number;
}
export interface FreshReport {
  neighbours: Shape;
  startedAt: string;
  finishedAt: string;
  wallMs: number;
  asked: number;
  read: number;
  model: string;
  caseIds: string[];
  arms: ArmReading[];
  paired: PairedComparison;
  round: RoundNumbers | null;
  modelFaults?: number;
  verdict: { passes: boolean; line: string };
}
export type FreshShapes = { [shape in Shape]?: FreshReport };
export class FreshError extends CannotRunError {
  override readonly name = "FreshError";
}
export function shapeOf(
  value: string | undefined,
  flag: string,
  fallback: Shape,
  usage: string
): Shape {
  if (value === undefined) return fallback;
  const named = value.trim();
  if (SHAPES.includes(named as Shape)) return named as Shape;
  throw new UsageError(`${flag} takes with or without, and not ${named}\n\n${usage}`);
}

/** Preserve the historical format: shape names are the top-level keys. */
export async function readShapes(out: string): Promise<FreshShapes> {
  let text: string;
  try {
    text = await readFile(join(out, "fresh-agent.json"), "utf8");
  } catch {
    return {};
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    return {};
  }
  const held: FreshShapes = {};
  for (const shape of SHAPES) {
    const report = recordOf(recordOf(parsed)?.[shape]);
    if (report !== null) held[shape] = report as unknown as FreshReport;
  }
  return held;
}
export function finishedAtOf(shapes: FreshShapes, shape: Shape): string | null {
  return stringOf(shapes[shape]?.finishedAt ?? null);
}

/** Unchecked legacy model fields are not evidence of the verdict's served model. */
function answerRowOf(line: string): AnswerRow | null {
  let parsed: unknown;
  try {
    parsed = JSON.parse(line);
  } catch {
    return null;
  }
  const record = recordOf(parsed);
  if (record === null || typeof record.arm !== "string" || typeof record.caseId !== "string")
    return null;
  const row = record as unknown as AnswerRow;
  if (row.fault !== null) return row;
  const fault =
    row.modelChecked === true
      ? servedModelFault("claude-opus-5-5", row.model ?? null, true)
      : "the row was written before the agent's model was read from its answer's own message";
  if (fault === null) return row;
  const lineDetail = scrubSecrets(fault).replace(/\s+/g, " ").trim();
  return {
    ...row,
    agreed: false,
    fault: "model",
    faultDetail: lineDetail.length > 400 ? `${lineDetail.slice(0, 400)}…` : lineDetail,
  };
}
export function answersPath(out: string, shape: Shape): string {
  return join(out, `answers-${shape}.jsonl`);
}
export async function readAnswerRows(path: string): Promise<AnswerRow[] | null> {
  let text: string;
  try {
    text = await readFile(path, "utf8");
  } catch {
    return null;
  }
  const rows: AnswerRow[] = [];
  for (const line of text.split("\n")) {
    if (!line.trim()) continue;
    const row = answerRowOf(line);
    if (row !== null) rows.push(row);
  }
  return rows;
}
/** Historical pooling uses the last row of each arm/case, including a later fault. */
export function heldAnswers(rows: readonly AnswerRow[]): Map<string, AnswerRow> {
  const held = new Map<string, AnswerRow>();
  for (const row of rows) held.set(`${row.arm}\u0000${row.caseId}`, row);
  return held;
}
