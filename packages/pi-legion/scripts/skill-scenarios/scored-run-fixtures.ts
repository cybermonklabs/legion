// The helpers the tests of the rig's scored runs share (owner-cases-score.test.ts,
// owner-cases.test.ts, scored-runs.test.ts, controller-p0.test.ts, owner-cases-rig.test.ts,
// rig.test.ts): a score's clause by its id, a plan whose one task block names its steps, and the
// sha256 of a file.
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import type { ScoreClause } from "./scored-runs-contracts";

/** A score's clause, by its id. */
export function clauseOf(clauses: readonly ScoreClause[], id: string): ScoreClause {
  const found = clauses.find((clause) => clause.id === id);
  if (found === undefined) throw new Error(`the score holds no clause ${id}`);
  return found;
}

/** A plan whose one `plan_task` block, `#a`, names `steps` and holds `text`. */
export const planOf = (steps: string, text: string) =>
  `# Plan\n\n:::plan_task{#a steps="${steps}"}\n${text}\n:::\n`;

/** The sha256 of a file's bytes, in hex. */
export const sha256 = (file: string) =>
  createHash("sha256").update(readFileSync(file)).digest("hex");
