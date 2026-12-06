import { randomUUID } from "node:crypto";
import {
  closeSync, constants, fstatSync, fsyncSync, linkSync, lstatSync,
  mkdirSync, openSync, readFileSync, readdirSync, unlinkSync, writeFileSync,
} from "node:fs";
import { join } from "node:path";

export type BehaviorRow = {
  id: string;
  predicate: string;
  assertions: string[];
  client: string;
  source: string;
};
export type CaseDefinition = { id: string; parent?: string; rows: BehaviorRow[] };
/** One behavior assertion a wrong build must fail, for the registered reason. */
export type ControlMatch = {
  case: string;
  row: string;
  assertion: string;
  mismatch: string;
};
/**
 * One wrong build. Several matches are allowed only where one overlay removes one protection and
 * so fails each of those assertions; every match must then be caught.
 */
export type ControlDefinition = {
  id: string;
  matches: ControlMatch[];
  protection: string;
  overlay: string;
  binary: string;
};
export type CheckDefinition = {
  id: string;
  executor: "builds" | "grade" | "paired-ci";
  requiredCases: string[];
  cases: CaseDefinition[];
  controls: ControlDefinition[];
};

export type Outcome = "passed" | "failed" | "skipped";
export type FailureCategory = "behavior" | "build" | "startup" | "authentication" | "timeout" | "fixture";
export type AssertionInput = {
  case: string;
  row: string;
  assertion: string;
  observation: Record<string, unknown>;
  outcome: Outcome;
  reason?: string;
  category?: FailureCategory;
  mismatch?: string;
};
export type AssertionEvent = Readonly<AssertionInput & {
  type: "assertion";
  check: string;
  attempt: string;
  arm: string;
  predicate: string;
}>;
export type TerminalEvent = Readonly<{
  type: "terminal";
  check: string;
  case: string;
  attempt: string;
  arm: string;
  outcome: Outcome;
  assertions: number;
  failed_assertions: readonly string[];
  skipped_assertions: readonly string[];
  failed_children: readonly string[];
  skipped_children: readonly string[];
  missing_children: readonly string[];
}>;
export type EvidenceEvent = AssertionEvent | TerminalEvent;
export type LedgerSummary = {
  passed: number;
  failed: number;
  skipped: number;
  missing: number;
  ok: boolean;
  errors: string[];
};

type RegisteredRow = Readonly<Omit<BehaviorRow, "assertions">> & { readonly assertions: readonly string[] };
type CaseInfo = {
  parent?: string;
  rows: Map<string, RegisteredRow>;
  children: string[];
};
const categories: Record<FailureCategory, true> = {
  behavior: true, build: true, startup: true, authentication: true, timeout: true, fixture: true,
};
const outcomes: Record<Outcome, true> = { passed: true, failed: true, skipped: true };
const controlFields = ["id", "protection", "overlay", "binary"] as const;
const matchFields = ["case", "row", "assertion", "mismatch"] as const;

/** A control's copy with its matches in a fixed order, so equal definitions compare equal. */
function normalizedControl(control: ControlDefinition): ControlDefinition {
  const matches = control.matches.map((match) => Object.freeze(Object.fromEntries(matchFields.map((field) => [field, match[field]]))) as ControlMatch);
  matches.sort((left, right) => assertionKey(left.case, left.row, left.assertion).localeCompare(assertionKey(right.case, right.row, right.assertion)));
  return Object.freeze({ ...Object.fromEntries(controlFields.map((field) => [field, control[field]])), matches: Object.freeze(matches) }) as ControlDefinition;
}
const assertionKey = (caseId: string, row: string, assertion: string): string => JSON.stringify([caseId, row, assertion]);
const nonempty = (value: unknown): value is string => typeof value === "string" && value.trim().length > 0;

/** Copy JSON values so later client mutations cannot change recorded evidence. */
function copyJSON(value: unknown, ancestors = new Set<object>()): unknown {
  if (value === null || typeof value === "string" || typeof value === "boolean") return value;
  if (typeof value === "number" && Number.isFinite(value)) return value;
  if (typeof value !== "object" || value === null || ancestors.has(value)) throw new Error("value is not JSON data");
  if (!Array.isArray(value) && Object.getPrototypeOf(value) !== Object.prototype && Object.getPrototypeOf(value) !== null) {
    throw new Error("value is not a JSON object");
  }
  if (Object.getOwnPropertySymbols(value).length) throw new Error("JSON data contains symbol keys");
  ancestors.add(value);
  try {
    if (Array.isArray(value)) {
      const result: unknown[] = [];
      for (const entry of value) result.push(copyJSON(entry, ancestors));
      return Object.freeze(result);
    }
    return Object.freeze(Object.fromEntries(Object.entries(value).map(([key, entry]) => [key, copyJSON(entry, ancestors)])));
  } finally {
    ancestors.delete(value);
  }
}

/** Assertion evidence and terminal case results are separate from process exit statuses. */
export class Ledger {
  readonly check: string;
  readonly attempt: string;
  readonly arm: string;
  readonly control: Readonly<ControlDefinition> | undefined;
  private readonly cases = new Map<string, CaseInfo>();
  private readonly required: readonly string[];
  private readonly assertions = new Map<string, AssertionEvent>();
  private readonly terminals = new Map<string, TerminalEvent>();
  private readonly recorded: EvidenceEvent[] = [];
  private readonly runErrors: string[] = [];
  private sealed = false;

  constructor(check: CheckDefinition, attempt: string, arm: string, control?: ControlDefinition) {
    if (!check || !nonempty(check.id) || !["builds", "grade", "paired-ci"].includes(check.executor)) throw new Error("invalid check definition");
    if (!nonempty(attempt) || !nonempty(arm)) throw new Error("attempt and arm must be nonempty strings");
    if (!Array.isArray(check.cases) || !Array.isArray(check.requiredCases) || !Array.isArray(check.controls)) {
      throw new Error("check must register cases, required cases and controls");
    }
    this.check = check.id;
    this.attempt = attempt;
    this.arm = arm;
    this.required = Object.freeze([...check.requiredCases]);
    for (const entry of check.cases) {
      if (!entry || !nonempty(entry.id) || this.cases.has(entry.id)) throw new Error("invalid or duplicate registered case");
      if (entry.parent !== undefined && !nonempty(entry.parent)) throw new Error(`invalid parent for case ${entry.id}`);
      if (!Array.isArray(entry.rows) || !entry.rows.length) throw new Error(`case has no behavior rows: ${entry.id}`);
      const rows = new Map<string, RegisteredRow>();
      for (const row of entry.rows) {
        if (!row || !nonempty(row.id) || rows.has(row.id)) throw new Error(`invalid or duplicate row in case ${entry.id}`);
        if (!nonempty(row.predicate) || !nonempty(row.client) || !nonempty(row.source)) throw new Error(`incomplete behavior row: ${entry.id}/${row.id}`);
        if (!Array.isArray(row.assertions) || !row.assertions.length || [...row.assertions].some((id) => !nonempty(id)) || new Set(row.assertions).size !== row.assertions.length) {
          throw new Error(`invalid or duplicate assertions: ${entry.id}/${row.id}`);
        }
        rows.set(row.id, Object.freeze({ ...row, assertions: Object.freeze([...row.assertions]) }));
      }
      this.cases.set(entry.id, { parent: entry.parent, rows, children: [] });
    }
    if (new Set(this.required).size !== this.required.length || this.required.some((id) => !this.cases.has(id))) {
      throw new Error("required selection contains unknown or duplicate cases");
    }
    for (const [id, info] of this.cases) {
      const parent = info.parent;
      if (parent !== undefined) {
        const owner = this.cases.get(parent);
        if (!owner) throw new Error(`unknown parent for case ${id}`);
        owner.children.push(id);
      }
      const seen = new Set([id]);
      let ancestor = parent;
      while (ancestor !== undefined) {
        if (seen.has(ancestor)) throw new Error(`cyclic case hierarchy: ${id}`);
        seen.add(ancestor);
        const owner = this.cases.get(ancestor);
        if (!owner) throw new Error(`unknown parent for case ${id}`);
        ancestor = owner.parent;
      }
    }
    const controls = new Map<string, ControlDefinition>();
    for (const entry of check.controls) {
      if (!entry || controlFields.some((field) => !nonempty(entry[field])) || controls.has(entry.id)) throw new Error("invalid or duplicate registered control");
      if (!Array.isArray(entry.matches) || !entry.matches.length) throw new Error(`control has no matching assertion: ${entry.id}`);
      const keys = new Set<string>();
      for (const match of entry.matches) {
        if (!match || matchFields.some((field) => !nonempty(match[field]))) throw new Error(`control has an incomplete match: ${entry.id}`);
        const key = assertionKey(match.case, match.row, match.assertion);
        if (keys.has(key)) throw new Error(`control names one assertion twice: ${entry.id}`);
        keys.add(key);
        const row = this.cases.get(match.case)?.rows.get(match.row);
        if (!row?.assertions.includes(match.assertion)) throw new Error(`control names an unknown assertion: ${entry.id}`);
      }
      controls.set(entry.id, normalizedControl(entry));
    }
    if (control !== undefined) {
      const registered = controls.get(control.id);
      if (!registered || !Array.isArray(control.matches) || JSON.stringify(registered) !== JSON.stringify(normalizedControl(control))) throw new Error("control does not match its registered definition");
      this.control = registered;
    }
  }

  get events(): readonly EvidenceEvent[] {
    return Object.freeze([...this.recorded]);
  }

  /** Record a run failure without inventing an assertion or terminal result. */
  fail(reason: string): void {
    if (!nonempty(reason)) this.reject("run failure reason must be a nonempty string");
    this.runErrors.push(reason);
  }

  private reject(message: string): never {
    this.runErrors.push(message);
    throw new Error(message);
  }

  recordAssertion(input: AssertionInput): void {
    if (this.sealed) this.reject("cannot record an assertion after finish");
    if (!input || typeof input !== "object") this.reject("assertion input is not an object");
    const info = this.cases.get(input.case);
    if (!info) this.reject(`unknown case: ${String(input.case)}`);
    const row = info.rows.get(input.row);
    if (!row) this.reject(`unknown row: ${input.case}/${String(input.row)}`);
    if (!row.assertions.includes(input.assertion)) this.reject(`unknown assertion: ${input.case}/${input.row}/${String(input.assertion)}`);
    const key = assertionKey(input.case, input.row, input.assertion);
    if (this.assertions.has(key)) this.reject(`duplicate assertion: ${input.case}/${input.row}/${input.assertion}`);
    if (this.terminals.has(input.case)) this.reject(`assertion arrived after terminal: ${input.case}`);
    if (typeof input.outcome !== "string" || !Object.hasOwn(outcomes, input.outcome)) this.reject(`invalid assertion outcome: ${input.case}/${input.row}/${input.assertion}`);
    if (input.category !== undefined && (typeof input.category !== "string" || !Object.hasOwn(categories, input.category))) this.reject("invalid assertion failure category");
    if (input.reason !== undefined && !nonempty(input.reason)) this.reject("assertion reason must be a nonempty string");
    if (input.mismatch !== undefined && !nonempty(input.mismatch)) this.reject("assertion mismatch must be a nonempty string");
    const observation = input.observation;
    if (!observation || typeof observation !== "object" || Array.isArray(observation) || !Object.keys(observation).length) {
      this.reject(`assertion has no nonempty observation object: ${input.case}/${input.row}/${input.assertion}`);
    }
    let copied: Record<string, unknown>;
    try {
      copied = copyJSON(observation) as Record<string, unknown>;
    } catch {
      this.reject(`assertion observation is not JSON data: ${input.case}/${input.row}/${input.assertion}`);
    }
    const event: AssertionEvent = Object.freeze({
      type: "assertion", check: this.check, case: input.case, row: input.row,
      assertion: input.assertion, attempt: this.attempt, arm: this.arm,
      predicate: row.predicate, observation: copied, outcome: input.outcome,
      ...(input.reason !== undefined ? { reason: input.reason } : {}),
      ...(input.category !== undefined ? { category: input.category } : {}),
      ...(input.mismatch !== undefined ? { mismatch: input.mismatch } : {}),
    });
    this.assertions.set(key, event);
    this.recorded.push(event);
  }

  completeCase(caseId: string): void {
    if (this.sealed) this.reject("cannot complete a case after finish");
    const info = this.cases.get(caseId);
    if (!info) this.reject(`unknown case: ${String(caseId)}`);
    if (this.terminals.has(caseId)) this.reject(`duplicate terminal: ${caseId}`);
    const missing: string[] = [];
    const failed: string[] = [];
    const skipped: string[] = [];
    let count = 0;
    for (const row of info.rows.values()) {
      for (const assertion of row.assertions) {
        const event = this.assertions.get(assertionKey(caseId, row.id, assertion));
        const name = `${row.id}/${assertion}`;
        if (!event) missing.push(name);
        else {
          count++;
          if (event.outcome === "failed") failed.push(name);
          if (event.outcome === "skipped") skipped.push(name);
        }
      }
    }
    if (missing.length) this.reject(`cannot complete case ${caseId}: missing assertions ${missing.join(", ")}`);
    const failedChildren: string[] = [];
    const skippedChildren: string[] = [];
    const missingChildren: string[] = [];
    for (const child of info.children) {
      const terminal = this.terminals.get(child);
      if (!terminal) missingChildren.push(child);
      else if (terminal.outcome === "failed") failedChildren.push(child);
      else if (terminal.outcome === "skipped") skippedChildren.push(child);
    }
    const outcome: Outcome = failed.length || failedChildren.length || missingChildren.length ? "failed"
      : skipped.length || skippedChildren.length ? "skipped" : "passed";
    const event: TerminalEvent = Object.freeze({
      type: "terminal", check: this.check, case: caseId, attempt: this.attempt, arm: this.arm,
      outcome, assertions: count,
      failed_assertions: Object.freeze(failed), skipped_assertions: Object.freeze(skipped),
      failed_children: Object.freeze(failedChildren), skipped_children: Object.freeze(skippedChildren),
      missing_children: Object.freeze(missingChildren),
    });
    this.terminals.set(caseId, event);
    this.recorded.push(event);
  }

  finish(): LedgerSummary {
    this.sealed = true;
    const summary: LedgerSummary = { passed: 0, failed: 0, skipped: 0, missing: 0, ok: false, errors: [...this.runErrors] };
    if (!this.assertions.size) summary.errors.push("empty ledger: no assertion evidence was recorded");
    const control = this.control;
    const allowedFailures = new Set<string>();
    const matched = new Set<string>();
    for (const match of control?.matches ?? []) {
      matched.add(assertionKey(match.case, match.row, match.assertion));
      let id: string | undefined = match.case;
      while (id !== undefined) {
        allowedFailures.add(id);
        id = this.cases.get(id)!.parent;
      }
      const target = this.assertions.get(assertionKey(match.case, match.row, match.assertion));
      if (!target || target.outcome !== "failed" || target.category !== "behavior" || target.mismatch !== match.mismatch) {
        summary.errors.push(`control ${control!.id} did not catch its registered behavior mismatch at ${match.case}/${match.row}/${match.assertion}`);
      }
    }
    for (const [id, info] of this.cases) {
      const terminal = this.terminals.get(id);
      if (!terminal) {
        summary.missing++;
        summary.errors.push(`missing terminal case: ${id}`);
      } else {
        summary[terminal.outcome]++;
        const expected = allowedFailures.has(id) ? "failed" : "passed";
        if (terminal.outcome !== expected) summary.errors.push(`case ${id} is ${terminal.outcome}, expected ${expected}`);
        // A parent completed too early must not become valid when its children finish later.
        if (terminal.missing_children.length) summary.errors.push(`case ${id} completed before children: ${terminal.missing_children.join(", ")}`);
      }
      for (const row of info.rows.values()) {
        for (const assertion of row.assertions) {
          const event = this.assertions.get(assertionKey(id, row.id, assertion));
          const name = `${id}/${row.id}/${assertion}`;
          if (!event) summary.errors.push(`missing assertion: ${name}`);
          else if (event.outcome !== "passed" && !matched.has(assertionKey(id, row.id, assertion))) {
            summary.errors.push(`${control ? "unrelated " : ""}${event.outcome} assertion: ${name}`);
          }
        }
      }
    }
    for (const id of this.required) {
      if (!this.terminals.has(id)) summary.errors.push(`required case did not complete: ${id}`);
    }
    summary.ok = summary.errors.length === 0 && summary.missing === 0;
    return summary;
  }
}

/** Install a complete file atomically, without replacing a previous attempt's file. */
function atomicCreate(directory: string, name: string, contents: string): void {
  const temporary = join(directory, `.${name}.${randomUUID()}.tmp`);
  const fd = openSync(temporary, "wx", 0o600);
  try {
    try {
      writeFileSync(fd, contents);
      fsyncSync(fd);
    } finally {
      closeSync(fd);
    }
    // Unlike rename, linking refuses an existing destination, including a symbolic link.
    linkSync(temporary, join(directory, name));
  } finally {
    unlinkSync(temporary);
  }
}

export function writeEvidence(directory: string, manifest: Record<string, unknown>, ledger: Ledger): void {
  const identity = { schema_version: 1, check: ledger.check, attempt: ledger.attempt, arm: ledger.arm };
  for (const [key, value] of Object.entries(identity)) {
    if (Object.hasOwn(manifest, key) && manifest[key] !== value) throw new Error(`manifest conflicts with ledger ${key}`);
  }
  const record = copyJSON({ ...manifest, ...identity });
  const summary = ledger.finish();
  const outputs: [string, string][] = [
    ["manifest.json", `${JSON.stringify(record, null, 2)}\n`],
    ["cases.jsonl", ledger.events.map((event) => `${JSON.stringify(event)}\n`).join("")],
    ["summary.json", `${JSON.stringify({ ...identity, ...summary, ...(ledger.control ? { control: ledger.control.id, control_caught: summary.ok } : {}) }, null, 2)}\n`],
  ];
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const stat = lstatSync(directory);
  if (stat.isSymbolicLink() || !stat.isDirectory()) throw new Error("evidence destination is not a regular directory");
  for (const [name] of outputs) {
    let present = false;
    try { lstatSync(join(directory, name)); present = true; }
    catch (error) { if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error; }
    if (present) throw new Error(`evidence output already exists: ${name}`);
  }
  // The manifest claims the attempt first. A second writer cannot install any later output.
  for (const [name, contents] of outputs) atomicCreate(directory, name, contents);
}

function credentialForms(secrets: readonly string[]): Buffer[] {
  const forms = new Set<string>();
  for (const secret of secrets) {
    if (!secret.length) continue;
    const escaped = JSON.stringify(secret).slice(1, -1);
    const base64 = Buffer.from(secret).toString("base64");
    const uri = encodeURIComponent(secret);
    const encoded = [
      secret, escaped, escaped.replaceAll("/", "\\/"),
      uri, uri.replaceAll("%20", "+"), encodeURI(secret),
      new URLSearchParams({ credential: secret }).toString().slice("credential=".length),
      base64, base64.replace(/=+$/, ""), base64.replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, ""),
    ];
    for (const value of encoded) {
      forms.add(value);
      forms.add(value.replace(/%[0-9A-F]{2}/g, (escape) => escape.toLowerCase()));
      forms.add(JSON.stringify(value).slice(1, -1));
    }
  }
  return [...forms].filter((value) => value.length > 0).map((value) => Buffer.from(value));
}

/** Reject links, special files and credentials without printing a credential or an absolute path. */
export function scanEvidence(directory: string, secrets: readonly string[]): void {
  const needles = credentialForms(secrets);
  const raw = secrets.filter((secret) => secret.length > 0).map((secret) => Buffer.from(secret));
  const shortest = raw.reduce((length, secret) => Math.min(length, secret.length), Infinity);
  const contains = (contents: Buffer): boolean => {
    if (!needles.length) return false;
    if (needles.some((needle) => contents.includes(needle))) return true;
    const text = contents.toString("utf8");
    // Percent escapes are case-insensitive, even when a file mixes upper and lower case.
    const normalized = Buffer.from(text.replace(/%[0-9a-f]{2}/gi, (escape) => escape.toUpperCase()));
    if (needles.some((needle) => normalized.includes(needle))) return true;
    for (const match of text.matchAll(/"(?:[^"\\\x00-\x1f]|\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}))*"/g)) {
      const decoded = Buffer.from(JSON.parse(match[0]) as string);
      if (needles.some((needle) => decoded.includes(needle))) return true;
    }
    // Decode complete base64 tokens too: the credential can be inside a larger encoded value.
    for (const match of text.matchAll(/[A-Za-z0-9+/_-]+={0,2}/g)) {
      if (match[0].length * 3 / 4 < shortest) continue;
      const decoded = Buffer.from(match[0], "base64");
      if (raw.some((secret) => decoded.includes(secret))) return true;
    }
    return false;
  };
  const filename = (relative: string): string => contains(Buffer.from(relative)) ? "[redacted filename]" : relative;
  const visit = (path: string, relative: string): void => {
    let stat;
    try { stat = lstatSync(path); }
    catch { throw new Error(`cannot inspect evidence: ${filename(relative)}`); }
    if (stat.isSymbolicLink()) throw new Error(`symbolic link in evidence: ${filename(relative)}`);
    if (stat.isDirectory()) {
      if (contains(Buffer.from(relative))) throw new Error(`credential in evidence filename: ${filename(relative)}`);
      let entries: string[];
      try { entries = readdirSync(path); }
      catch { throw new Error(`cannot read evidence directory: ${filename(relative)}`); }
      for (const entry of entries.sort()) visit(join(path, entry), relative === "." ? entry : `${relative}/${entry}`);
      return;
    }
    if (!stat.isFile()) throw new Error(`nonregular evidence file: ${filename(relative)}`);
    if (contains(Buffer.from(relative))) throw new Error(`credential in evidence filename: ${filename(relative)}`);
    let contents: Buffer;
    let fd: number;
    try { fd = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK); }
    catch { throw new Error(`cannot open regular evidence file: ${filename(relative)}`); }
    try {
      if (!fstatSync(fd).isFile()) throw new Error("not a regular file");
      contents = readFileSync(fd);
    } catch {
      throw new Error(`cannot read regular evidence file: ${filename(relative)}`);
    } finally {
      closeSync(fd);
    }
    if (contains(contents)) throw new Error(`credential in evidence file: ${filename(relative)}`);
  };
  let root;
  try { root = lstatSync(directory); }
  catch { throw new Error("cannot inspect evidence directory: ."); }
  if (root.isSymbolicLink() || !root.isDirectory()) throw new Error("evidence directory is not a real directory: .");
  visit(directory, ".");
}

export function retainedStatus(original: number, teardown: number, evidence: number): number {
  return original !== 0 ? original : teardown !== 0 ? teardown : evidence;
}
