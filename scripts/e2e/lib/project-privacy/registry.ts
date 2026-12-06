import { createHash } from "node:crypto";
import catalog from "./catalog.json";
import behaviors from "./behaviors.json";
import type { CheckDefinition, ControlDefinition } from "./ledger";

export type ControlObligation = { id: string; predicate: string; source: string };
/** A control the plan names, with the canonical cases its wrong build must fail. */
export type RequiredControl = { id: string; cases: string[]; source: string };
export type PrivacyCheck = CheckDefinition & {
  client: string;
  controlObligations: ControlObligation[];
  requiredControls: RequiredControl[];
};
export type ClientControl = ControlDefinition & { obligations: string[] };
const predicates: Record<string, string> = behaviors.predicates;
const tables: Record<string, { id: string; predicate: string; source: string }[]> = behaviors.cases;

/** The exact command identities and full owning tables are independent inventories. */
export const checks: PrivacyCheck[] = catalog.checks.map((check) => ({
  id: check.id,
  executor: check.executor as CheckDefinition["executor"],
  client: check.client,
  requiredCases: [...check.requiredCases],
  cases: check.requiredCases.map((identity) => ({
    id: identity,
    ...(identity.includes("/") ? { parent: identity.slice(0, identity.lastIndexOf("/")) } : {}),
    rows: (tables[`${check.id}#${identity}`] ?? []).map((row) => ({
      id: row.id,
      predicate: predicates[row.predicate] ?? "",
      assertions: [`${identity}:${row.id}`],
      client: check.client,
      source: row.source,
    })),
  })),
  // a26/a31's committed executable supplies its concrete protection-only build matrix.
  // The driver validates that matrix against every source obligation before running either arm.
  controls: [],
  controlObligations: check.negative_control
    .split(/(?<=[.!?])\s+(?=[A-Z])/)
    .filter((predicate) => !predicate.startsWith("Run the following deliberately wrong") && !predicate.startsWith("A startup or compilation failure"))
    .map((predicate) => ({
      id: `wrong-${createHash("sha256").update(predicate).digest("hex").slice(0, 16)}`,
      predicate,
      source: `${check.source}, negative_control`,
    })),
  requiredControls: check.required_controls.map((control) => ({ ...control, cases: [...control.cases] })),
}));

export function validateRegistry(): void {
  if (catalog.verification_version !== 39 || catalog.selected_identity_count !== 384 || checks.length !== 17) throw new Error("canonical verification inventory changed without its coverage test");
  const checkIds = new Set<string>();
  let count = 0;
  for (const check of checks) {
    if (checkIds.has(check.id)) throw new Error(`duplicate check: ${check.id}`);
    checkIds.add(check.id);
    const cases = new Set<string>();
    for (const entry of check.cases) {
      if (cases.has(entry.id)) throw new Error(`duplicate canonical case: ${entry.id}`);
      cases.add(entry.id);
      if (!entry.rows.length) throw new Error(`unmapped behavior table: ${entry.id}`);
      const rows = new Set<string>();
      for (const row of entry.rows) {
        if (rows.has(row.id)) throw new Error(`duplicate behavior row: ${entry.id}/${row.id}`);
        rows.add(row.id);
        if (!row.predicate || !row.source || !row.assertions.length || row.client !== check.client) throw new Error(`incomplete executable assertion mapping: ${entry.id}/${row.id}`);
        if (new Set(row.assertions).size !== row.assertions.length) throw new Error(`duplicate assertion mapping: ${entry.id}/${row.id}`);
      }
    }
    for (const entry of check.cases) {
      if (entry.parent && !cases.has(entry.parent)) throw new Error(`missing canonical parent: ${entry.id}`);
    }
    if (check.requiredCases.length !== cases.size || check.requiredCases.some((id) => !cases.has(id))) throw new Error(`case inventory differs from required command: ${check.id}`);
    if (!check.controlObligations.length) throw new Error(`missing negative-control specification: ${check.id}`);
    const named = new Set<string>();
    for (const control of check.requiredControls) {
      if (named.has(control.id) || !control.cases.length || control.cases.some((id) => !cases.has(id))) throw new Error(`invalid named control: ${check.id}/${control.id}`);
      named.add(control.id);
    }
    count += cases.size;
  }
  if (count !== 384 || Object.keys(tables).length !== count) throw new Error("canonical case count differs from Verification v39");
}

export function validateControls(check: PrivacyCheck, controls: unknown): ClientControl[] {
  if (!Array.isArray(controls) || !controls.length) throw new Error("client supplied no concrete wrong-build control matrix");
  const ids = new Set<string>();
  const covered = new Set<string>();
  const obligations = new Set(check.controlObligations.map((entry) => entry.id));
  for (const control of controls) {
    if (!control || typeof control !== "object" || typeof control.id !== "string" || !/^[a-z][a-z0-9-]*$/.test(control.id) || control.id === "positive" || ids.has(control.id)) throw new Error("unknown, duplicate or invalid control identity");
    ids.add(control.id);
    for (const field of ["protection", "overlay", "binary"]) {
      if (typeof control[field] !== "string" || !control[field].trim()) throw new Error(`control ${control.id} lacks ${field}`);
    }
    if (!Array.isArray(control.matches) || !control.matches.length) throw new Error(`control ${control.id} names no matching assertion`);
    const keys = new Set<string>();
    for (const match of control.matches) {
      for (const field of ["case", "row", "assertion", "mismatch"]) {
        if (!match || typeof match[field] !== "string" || !match[field].trim()) throw new Error(`control ${control.id} has a match without ${field}`);
      }
      const key = JSON.stringify([match.case, match.row, match.assertion]);
      if (keys.has(key)) throw new Error(`control ${control.id} names one assertion twice`);
      keys.add(key);
      const entry = check.cases.find((candidate) => candidate.id === match.case);
      const row = entry?.rows.find((candidate) => candidate.id === match.row);
      if (!row?.assertions.includes(match.assertion)) throw new Error(`control ${control.id} names an unknown matching assertion`);
    }
    if (!Array.isArray(control.obligations) || !control.obligations.length || new Set(control.obligations).size !== control.obligations.length) throw new Error(`control ${control.id} has empty or duplicate source obligations`);
    for (const obligation of control.obligations) {
      if (!obligations.has(obligation)) throw new Error(`control ${control.id} names an unknown wrong behavior`);
      covered.add(obligation);
    }
  }
  if (covered.size !== obligations.size) throw new Error("client's control matrix omits required wrong behaviors");
  for (const required of check.requiredControls) {
    const control = controls.find((candidate) => candidate.id === required.id);
    if (!control) throw new Error(`client's control matrix omits named control ${required.id}`);
    const matchedCases = new Set(control.matches.map((match: { case: string }) => match.case));
    const missed = required.cases.filter((id) => !matchedCases.has(id));
    if (missed.length) throw new Error(`named control ${required.id} does not match ${missed.join(", ")}`);
  }
  return controls as ClientControl[];
}
