import { createHash } from "node:crypto";
import { sortQueryParameters } from "./lib/url-query";
import type { Manifest } from "./results-many-heads-fixture";

export type JsonValue =
  | null
  | boolean
  | number
  | string
  | JsonValue[]
  | { [key: string]: JsonValue };
export type JsonObject = { [key: string]: JsonValue };

function isObject(value: JsonValue | undefined): value is JsonObject {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export const objectOf = (value: JsonValue | undefined): JsonObject =>
  isObject(value) ? value : {};
export const objectsOf = (value: JsonValue | undefined): JsonObject[] =>
  Array.isArray(value) ? value.filter(isObject) : [];
export const textOf = (value: JsonValue | undefined): string =>
  typeof value === "string" || typeof value === "number" ? String(value) : "";
export const numberOf = (value: JsonValue | undefined): number | null =>
  typeof value === "number" ? value : null;

export function parsedJson(text: string): JsonValue {
  return JSON.parse(text) as JsonValue;
}

export interface ConsumedResponse {
  readonly logical_read: string;
  readonly exchange: number;
  readonly status: number;
  readonly bytes: number;
  readonly sha256: string;
}

export interface CapturedRead {
  readonly logical_read?: string;
  readonly consumed?: readonly ConsumedResponse[];
  readonly form?: string;
  readonly uncorrelated?: {
    readonly answers: readonly unknown[];
    readonly access: readonly unknown[];
  };
  readonly code: number;
  readonly command: string;
  readonly wall_ms: number;
  readonly answers: readonly {
    readonly exchange: number;
    readonly logical_read?: string | null;
    readonly status: number | null;
    readonly complete: boolean;
    readonly bytes: number;
  }[];
  readonly access: readonly {
    readonly exchange?: number | null;
    readonly status: number | null;
    readonly elapsed_ms: number | null;
    readonly db_calls: number | null;
    readonly bytes: number | null;
  }[];
}

export interface SelectedResponse {
  readonly answer?: JsonValue;
  readonly exchange?: number;
  readonly access?: CapturedRead["access"][number];
  readonly problems: readonly string[];
}

function asTheCommandPrints(answer: JsonValue): JsonValue {
  if (!isObject(answer) || answer.items === undefined) return answer;
  const { items, limit: _limit, offset: _offset, total: _total, ...around } = answer;
  return { ...around, checks: items };
}

export function consumedResponseOf(
  read: CapturedRead,
  bodies: ReadonlyMap<number, string>,
  stdout?: string
): SelectedResponse {
  const receipts = read.consumed ?? [];
  const receipt = receipts.at(-1);
  if (receipt === undefined) {
    return {
      problems: ["no consumed-response receipt; the client's response cannot be identified"],
    };
  }
  const problems: string[] = [];
  if ((read.uncorrelated?.answers.length ?? 0) > 0 || (read.uncorrelated?.access.length ?? 0) > 0) {
    problems.push("some physical responses or server requests have no logical-read correlation");
  }
  if (read.logical_read === undefined || receipt.logical_read !== read.logical_read) {
    problems.push("the consumed-response receipt names another logical read");
  }
  if (
    receipts.some((each) => each.logical_read !== read.logical_read) ||
    receipts
      .slice(0, -1)
      .some(
        (each) =>
          (each.exchange === receipt.exchange && each.status !== receipt.status) ||
          (each.status === 200 &&
            (each.exchange !== receipt.exchange ||
              each.sha256 !== receipt.sha256 ||
              each.bytes !== receipt.bytes))
      )
  ) {
    problems.push("conflicting consumed-response receipts name different successful responses");
  }
  const matches = read.answers.filter((each) => each.exchange === receipt.exchange);
  const captured = matches[0];
  if (matches.length !== 1 || captured?.logical_read !== receipt.logical_read) {
    problems.push(
      `consumed exchange ${receipt.exchange} does not identify one attempt of this logical read`
    );
  }
  if (captured?.complete !== true || captured.status !== 200 || receipt.status !== 200) {
    problems.push(`consumed exchange ${receipt.exchange} is no complete 200 answer`);
  }
  const body = bodies.get(receipt.exchange);
  if (
    body === undefined ||
    captured?.bytes !== receipt.bytes ||
    Buffer.byteLength(body) !== receipt.bytes ||
    createHash("sha256").update(body).digest("hex") !== receipt.sha256
  ) {
    problems.push(`consumed exchange ${receipt.exchange} does not match the bytes the client read`);
  }
  const access = read.access.filter((each) => each.exchange === receipt.exchange);
  if (access.length !== 1 || access[0]?.status !== receipt.status) {
    problems.push(`consumed exchange ${receipt.exchange} has no unique matching server request`);
  }
  if (access.length === 1 && access[0]?.elapsed_ms === null) {
    problems.push(`consumed exchange ${receipt.exchange} has no server request timing`);
  }
  let answer: JsonValue | undefined;
  if (body !== undefined) {
    try {
      const whole = parsedJson(body);
      answer = read.form === "v2" ? whole : asTheCommandPrints(whole);
    } catch {
      problems.push(`consumed exchange ${receipt.exchange} holds no whole JSON answer`);
    }
  }
  if (read.form === "json" && answer !== undefined && stdout !== undefined) {
    try {
      if (jsonDiff(parsedJson(stdout), answer).length > 0) {
        problems.push("the client's printed JSON differs from its consumed response");
      }
    } catch {
      problems.push("the client's printed JSON is not a whole answer");
    }
  }
  return {
    access: access[0],
    answer: problems.length === 0 ? answer : undefined,
    exchange: receipt.exchange,
    problems,
  };
}

export function logicalReadProblems(
  read: CapturedRead,
  selected: SelectedResponse,
  boundMs: number
): string[] {
  const problems = [...selected.problems];
  if (read.wall_ms >= boundMs) {
    problems.push(`it took ${read.wall_ms} ms, past the client's ${boundMs}`);
  }
  if (selected.answer === undefined)
    problems.push("its client got no complete consumed 200 answer");
  return problems;
}

const uuidPattern = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi;
const isoTimePattern = /\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)/g;
const printedTimePattern =
  /\d{4}-\d\d-\d\d[ T]\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?: ?(?:UTC|Z|[+-]\d\d:?\d\d))?/g;
const agePattern =
  /\b\d+(?:\.\d+)?\s?(?:ms|s|m|h|d|w|secs?|seconds?|mins?|minutes?|hours?|days?|weeks?|months?|years?)\s+ago\b/g;

export interface Normalized<T> {
  readonly value: T;
  readonly ids: Readonly<Record<string, string>>;
  readonly times: number;
}

export const fakeGithubToken = "<fake-github>";

function replaceOrigins(text: string, origins: readonly string[]): string {
  let out = text;
  for (const origin of origins) {
    const escaped = origin.replace(/[.*+?^${}()|[\]\\/]/g, "\\$&");
    out = out.replace(new RegExp(`${escaped}(?![0-9A-Za-z.\\-])`, "g"), fakeGithubToken);
  }
  return out;
}

function normalizeString(
  text: string,
  ids: Map<string, string>,
  count: { times: number },
  patterns: readonly RegExp[],
  origins: readonly string[]
): string {
  let out = replaceOrigins(sortQueryParameters(text), origins);
  for (const pattern of patterns) {
    out = out.replace(pattern, (match) => {
      count.times++;
      return match.endsWith(" ago") ? "<age> ago" : "<time>";
    });
  }
  return out.replace(uuidPattern, (id) => {
    const key = id.toLowerCase();
    const name = ids.get(key) ?? `<id:${ids.size + 1}>`;
    ids.set(key, name);
    return name;
  });
}

export function normalizeAnswer(
  answer: JsonValue,
  origins: readonly string[] = []
): Normalized<JsonValue> {
  const ids = new Map<string, string>();
  const count = { times: 0 };
  const walk = (value: JsonValue): JsonValue => {
    if (typeof value === "string")
      return normalizeString(value, ids, count, [isoTimePattern], origins);
    if (Array.isArray(value)) return value.map(walk);
    if (!isObject(value)) return value;
    const sorted: JsonObject = {};
    for (const key of Object.keys(value).sort()) sorted[key] = walk(value[key] ?? null);
    return sorted;
  };
  const value = walk(answer);
  return { ids: Object.fromEntries(ids), times: count.times, value };
}

export function normalizeText(text: string, origins: readonly string[] = []): Normalized<string> {
  const ids = new Map<string, string>();
  const count = { times: 0 };
  const value = normalizeString(
    text,
    ids,
    count,
    [isoTimePattern, printedTimePattern, agePattern],
    origins
  );
  return { ids: Object.fromEntries(ids), times: count.times, value };
}

const headKey = (number: string, repo: string, commit: string) =>
  `${number.padStart(12, "0")} ${repo} ${commit}`;

function inKeyOrder<T>(heads: readonly T[], keyOf: (head: T) => string): T[] {
  return heads
    .map((head) => ({ head, key: keyOf(head) }))
    .sort((a, b) => (a.key < b.key ? -1 : a.key > b.key ? 1 : 0))
    .map(({ head }) => head);
}

function basesInHeadOrder(
  list: JsonValue | undefined,
  basisOf: (item: JsonObject) => JsonObject
): JsonValue | undefined {
  if (!Array.isArray(list)) return list;
  return inKeyOrder(list, (item) => {
    const basis = basisOf(objectOf(item));
    return headKey(textOf(basis.pull_request), textOf(basis.repo), textOf(basis.commit));
  });
}

export function inHeadOrder(answer: JsonValue): JsonValue {
  if (!isObject(answer)) return answer;
  const out: JsonObject = { ...answer };
  for (const list of ["checks", "items"]) {
    const checks = answer[list];
    if (!Array.isArray(checks)) continue;
    out[list] = checks.map((check) => {
      if (!isObject(check)) return check;
      const ordered: JsonObject = { ...check };
      const bases = basesInHeadOrder(check.compared_with, (basis) => basis);
      if (bases !== undefined) ordered.compared_with = bases;
      if (isObject(check.pass_stands)) {
        const subjects = basesInHeadOrder(check.pass_stands.subjects, (subject) =>
          objectOf(subject.basis)
        );
        ordered.pass_stands =
          subjects === undefined ? check.pass_stands : { ...check.pass_stands, subjects };
      }
      return ordered;
    });
  }
  return out;
}

const headItemPattern = /^ {2}- (\S*)#(\d+) at ([0-9a-f]{40}) /;
const headInLinePattern =
  /the (?:final )?head of (?:pull request |(\S+?))#(\d+) at ([0-9a-f]{40})(?: \([^()]*\))?/g;

export function textInHeadOrder(text: string): string {
  const out: string[] = [];
  let heads: string[][] = [];
  const flush = () => {
    const ordered = inKeyOrder(heads, ([first = ""]) => {
      const [, repo = "", number = "", commit = ""] = headItemPattern.exec(first) ?? [];
      return headKey(number, repo, commit);
    });
    out.push(...ordered.flat());
    heads = [];
  };
  for (const line of text.split("\n")) {
    if (headItemPattern.test(line)) heads.push([line]);
    else if (heads.length > 0 && line.startsWith("    ")) heads.at(-1)?.push(line);
    else {
      flush();
      const named = [...line.matchAll(headInLinePattern)];
      const ordered = inKeyOrder(named, ([, repo = "", number = "", commit = ""]) =>
        headKey(number, repo, commit)
      );
      let next = 0;
      out.push(
        line.startsWith("- ")
          ? line.replace(headInLinePattern, (head) => ordered[next++]?.[0] ?? head)
          : line
      );
    }
  }
  flush();
  return out.join("\n");
}

export interface KnownAdditions {
  readonly ownRepository: (issueKey: string) => string | undefined;
  readonly runLink: (repo: string, commit: string) => string | undefined;
}

function withoutRunLink(
  ci: JsonValue,
  other: JsonValue | undefined,
  known: KnownAdditions
): JsonValue {
  if (!isObject(ci) || !("url" in ci) || (isObject(other) && "url" in other)) return ci;
  const link = known.runLink(textOf(ci.repo), textOf(ci.commit));
  if (link === undefined || ci.url !== link) return ci;
  const { url: _url, ...rest } = ci;
  return rest;
}

function withoutCheckAdditions(
  check: JsonValue,
  other: JsonValue | undefined,
  known: KnownAdditions
): JsonValue {
  if (!isObject(check) || other === undefined) return check;
  const wanted = objectOf(other);
  let out: JsonObject = check;
  if (
    "repo" in check &&
    !("repo" in wanted) &&
    check.repo === known.ownRepository(textOf(check.issue_key))
  ) {
    const { repo: _repo, ...rest } = check;
    out = rest;
  }
  const ci = check.ci;
  if (ci !== undefined) out = { ...out, ci: withoutRunLink(ci, wanted.ci, known) };
  const pass = check.pass_stands;
  const subjects = isObject(pass) ? pass.subjects : undefined;
  if (isObject(pass) && Array.isArray(subjects)) {
    const wantSubjects = objectOf(wanted.pass_stands).subjects;
    out = {
      ...out,
      pass_stands: {
        ...pass,
        subjects: subjects.map((subject, index) => {
          const otherSubject = Array.isArray(wantSubjects) ? wantSubjects[index] : undefined;
          const subjectCi = isObject(subject) ? subject.ci : undefined;
          if (!isObject(subject) || subjectCi === undefined || otherSubject === undefined) {
            return subject;
          }
          return { ...subject, ci: withoutRunLink(subjectCi, objectOf(otherSubject).ci, known) };
        }),
      },
    };
  }
  return out;
}

export function withoutKnownAdditions(
  got: JsonValue,
  want: JsonValue,
  known: KnownAdditions
): JsonValue {
  if (!isObject(got)) return got;
  const wanted = objectOf(want);
  let out: JsonObject = got;
  for (const list of ["checks", "items"]) {
    const checks = got[list];
    const wantChecks = wanted[list];
    if (!Array.isArray(checks)) continue;
    out = {
      ...out,
      [list]: checks.map((check, index) =>
        withoutCheckAdditions(
          check,
          Array.isArray(wantChecks) ? wantChecks[index] : undefined,
          known
        )
      ),
    };
  }
  return out;
}

export function jsonDiff(got: JsonValue, want: JsonValue): string[] {
  const out: string[] = [];
  const whole = (value: JsonValue | undefined) =>
    value === undefined ? "absent" : JSON.stringify(value);
  const walk = (a: JsonValue | undefined, b: JsonValue | undefined, path: string) => {
    if (JSON.stringify(a) === JSON.stringify(b)) return;
    if (Array.isArray(a) && Array.isArray(b)) {
      if (a.length !== b.length) out.push(`${path}: ${a.length} items, want ${b.length}`);
      for (let index = 0; index < Math.max(a.length, b.length); index++) {
        walk(a[index], b[index], `${path}[${index}]`);
      }
      return;
    }
    if (isObject(a) && isObject(b)) {
      for (const key of [...new Set([...Object.keys(a), ...Object.keys(b)])].sort()) {
        walk(a[key], b[key], `${path}.${key}`);
      }
      return;
    }
    out.push(`${path}: ${whole(a)}, want ${whole(b)}`);
  };
  walk(got, want, "$");
  return out;
}

export function diffSummary(diff: readonly string[], shown = 5): string {
  const kinds = new Map<string, number>();
  for (const line of diff) {
    const kind = line.replace(/\[\d+\]/g, "[*]");
    const key = kind.length > 200 ? `${kind.slice(0, 200)}…` : kind;
    kinds.set(key, (kinds.get(key) ?? 0) + 1);
  }
  const listed = [...kinds].slice(0, shown).map(([kind, count]) => `${count}× ${kind}`);
  const more = kinds.size > shown ? `; and ${kinds.size - shown} more kinds` : "";
  return `${diff.length} difference${diff.length === 1 ? "" : "s"}: ${listed.join("; ")}${more}`;
}

export function textDiff(got: string, want: string): string[] {
  const a = got.split("\n");
  const b = want.split("\n");
  const out: string[] = [];
  for (let line = 0; line < Math.max(a.length, b.length); line++) {
    if (a[line] !== b[line]) {
      out.push(
        `line ${line + 1}: ${JSON.stringify(a[line] ?? null)}, want ${JSON.stringify(b[line] ?? null)}`
      );
    }
  }
  return out;
}

export function checksOfAnswer(answer: JsonValue): JsonObject[] {
  return objectsOf(objectOf(answer).checks);
}

function basisKey(basis: JsonObject): string {
  return [basis.kind, basis.repo, basis.pull_request, basis.commit, basis.branch]
    .map(textOf)
    .join("|");
}

function isHead(
  basis: JsonObject,
  head: { repo: string; number: number; head: string },
  own: string
) {
  const repo = textOf(basis.repo);
  return (
    basis.kind === "pull_request" &&
    basis.commit === head.head &&
    basis.pull_request === head.number &&
    (repo === head.repo || (repo === "" && head.repo === own))
  );
}

export function standsOf(result: JsonObject): string {
  const stands = objectOf(result.commit_stands);
  const reason = textOf(stands.reason);
  return reason === "" ? textOf(stands.answer) || "unset" : `${textOf(stands.answer)}:${reason}`;
}

export function passOf(check: JsonObject): string {
  const pass = objectOf(check.pass_stands);
  const reason = textOf(pass.reason);
  return reason === "" ? textOf(pass.answer) : `${textOf(pass.answer)}:${reason}`;
}

const subjectsOf = (check: JsonObject) => objectsOf(objectOf(check.pass_stands).subjects);

export function defaultAnswerProblems(answer: JsonValue, manifest: Manifest): string[] {
  const problems: string[] = [];
  const checks = checksOfAnswer(answer);
  const plans = manifest.checks.filter((check) => check.issue === "main");
  const ids = checks.map((check) => textOf(check.block_id));
  if (ids.join(",") !== plans.map((plan) => plan.id).join(",")) {
    problems.push(
      `the checks are ${ids.join(",")}, want ${plans.map((plan) => plan.id).join(",")}`
    );
  }
  const byId = new Map(manifest.recorded.map((result) => [result.id, result]));
  for (const check of checks) {
    const id = textOf(check.block_id);
    const plan = plans.find((each) => each.id === id);
    if (plan === undefined) continue;
    const pass = textOf(objectOf(check.pass_stands).answer);
    if (plan.pass !== null && pass !== plan.pass) {
      problems.push(`${id}: a pass stands ${passOf(check)}, want ${plan.pass}`);
    }
    if (plan.when === "before_merge") {
      const bases = objectsOf(check.compared_with);
      const subjects = subjectsOf(check).map((subject) => objectOf(subject.basis));
      for (const head of manifest.open_heads) {
        const name = `${head.repo}#${head.number} at ${head.head.slice(0, 12)}`;
        if (!bases.some((basis) => isHead(basis, head, manifest.own))) {
          problems.push(`${id}: no basis is ${name}`);
        }
        if (!subjects.some((basis) => isHead(basis, head, manifest.own))) {
          problems.push(`${id}: no subject is ${name}`);
        }
      }
      if (subjects.length !== manifest.open_heads.length) {
        problems.push(`${id}: ${subjects.length} subjects, want ${manifest.open_heads.length}`);
      }
      const merged = bases.filter(
        (basis) => basis.kind === "pull_request" && basis.merged === true
      );
      if (merged.length !== manifest.merged) {
        problems.push(`${id}: ${merged.length} merged bases, want ${manifest.merged}`);
      }
      if (bases.length !== manifest.open_heads.length + manifest.merged) {
        problems.push(
          `${id}: ${bases.length} bases, want ${manifest.open_heads.length + manifest.merged}`
        );
      }
    }
    const results = objectsOf(check.results);
    const recorded = manifest.recorded.filter((each) => each.issue === "main" && each.check === id);
    if (plan.ci === undefined && results.length !== recorded.length) {
      problems.push(`${id}: ${results.length} results, want ${recorded.length}`);
    }
    for (const result of results) {
      const want = byId.get(textOf(result.id));
      if (want === undefined) continue;
      if (want.stands !== null && textOf(objectOf(result.commit_stands).answer) !== want.stands) {
        problems.push(
          `${id}: the result at ${want.commit.slice(0, 12)} stands ${standsOf(result)}, want ${want.stands}`
        );
      }
      if (want.retract === true && !isObject(result.retracted)) {
        problems.push(
          `${id}: the retracted result at ${want.commit.slice(0, 12)} carries no retraction`
        );
      }
    }
  }
  return problems;
}

export function atAnswerProblems(answer: JsonValue, commit: string): string[] {
  const problems: string[] = [];
  const checks = checksOfAnswer(answer);
  if (checks.length === 0) problems.push("the answer holds no check");
  for (const check of checks) {
    const id = textOf(check.block_id);
    const bases = objectsOf(check.compared_with);
    if (bases.length !== 1 || bases[0]?.commit !== commit) {
      problems.push(
        `${id}: compared with ${bases.map(basisKey).join("; ") || "nothing"}, want ${commit}`
      );
    }
    for (const result of objectsOf(check.results)) {
      const want = result.commit_sha === commit ? "at_basis" : "other_commit";
      if (textOf(objectOf(result.commit_stands).answer) !== want) {
        problems.push(
          `${id}: the result at ${textOf(result.commit_sha).slice(0, 12)} stands ${standsOf(result)}, want ${want}`
        );
      }
    }
  }
  return problems;
}

function mergedOnlyCheck(answer: JsonValue, manifest: Manifest): JsonObject | undefined {
  return checksOfAnswer(answer).find((check) => check.block_id === manifest.merged_only.check);
}

export function mergedOnlyHealthyProblems(answer: JsonValue, manifest: Manifest): string[] {
  const check = mergedOnlyCheck(answer, manifest);
  if (check === undefined) return [`the answer holds no check ${manifest.merged_only.check}`];
  const problems: string[] = [];
  const open = { ...manifest.merged_only.open, repo: manifest.own };
  if (!subjectsOf(check).some((subject) => isHead(objectOf(subject.basis), open, manifest.own))) {
    problems.push(`no subject is the open #${open.number} at ${open.head.slice(0, 12)}`);
  }
  problems.push(...mergedBasesProblems(check, manifest));
  if (passOf(check) !== "no") problems.push(`a pass stands ${passOf(check)}, want no`);
  for (const result of objectsOf(check.results)) {
    const wants: Readonly<Record<string, string>> = {
      [manifest.merged_only.final_head]: "at_basis",
      [manifest.merged_only.revealing_commit]: "other_commit",
    };
    const want = wants[textOf(result.commit_sha)];
    if (want !== undefined && textOf(objectOf(result.commit_stands).answer) !== want) {
      problems.push(
        `the result at ${textOf(result.commit_sha).slice(0, 12)} stands ${standsOf(result)}, want ${want}`
      );
    }
  }
  return problems;
}

function mergedBasesProblems(check: JsonObject, manifest: Manifest): string[] {
  const bases = objectsOf(check.compared_with);
  return manifest.merged_only.merged
    .filter(
      (merged) =>
        !bases.some((basis) => isHead(basis, { ...merged, repo: manifest.own }, manifest.own))
    )
    .map((merged) => `no basis is the merged #${merged.number} at ${merged.head.slice(0, 12)}`);
}

export function mergedOnlyFaultProblems(answer: JsonValue, manifest: Manifest): string[] {
  const check = mergedOnlyCheck(answer, manifest);
  if (check === undefined) return [`the answer holds no check ${manifest.merged_only.check}`];
  const problems = mergedBasesProblems(check, manifest);
  const final = subjectsOf(check).find(
    (subject) => objectOf(subject.basis).commit === manifest.merged_only.final_head
  );
  if (final === undefined) {
    problems.push(
      `no subject is the last merge's final head ${manifest.merged_only.final_head.slice(0, 12)}`
    );
  } else if (final.answer !== "yes") {
    problems.push(`the last merge's final head reads ${textOf(final.answer)}, want yes`);
  }
  if (passOf(check) !== "unknown:read_failed") {
    problems.push(`a pass stands ${passOf(check)}, want unknown:read_failed`);
  }
  return problems;
}

export interface FailedDiscoveryRule {
  readonly commits: ReadonlySet<string>;
  readonly repos: ReadonlySet<string>;
  readonly own: string;
  readonly linkedResults: ReadonlyMap<string, string>;
  readonly freeSubjects: readonly string[];
  readonly looseBranchChecks: boolean;
}

export function failedDiscoveryProblems(
  answer: JsonValue,
  oracle: JsonValue,
  rule: FailedDiscoveryRule
): string[] {
  const problems: string[] = [];
  const oracleChecks = new Map(
    checksOfAnswer(oracle).map((check) => [textOf(check.block_id), check])
  );
  for (const check of checksOfAnswer(answer)) {
    const id = textOf(check.block_id);
    const before = oracleChecks.get(id);
    if (before === undefined) {
      problems.push(`${id}: the oracle holds no such check`);
      continue;
    }
    const oracleResults = new Map(
      objectsOf(before.results).map((result) => [textOf(result.id), result])
    );
    const results = objectsOf(check.results);
    if (check.when !== "before_merge") {
      if (!rule.looseBranchChecks) {
        problems.push(...branchCheckProblems(check, before, oracleResults, rule));
        continue;
      }
      const loose = passOf(check).startsWith("unknown");
      if (!loose && passOf(check) !== passOf(before)) {
        problems.push(`${id}: a pass stands ${passOf(check)}, the oracle ${passOf(before)}`);
      }
      continue;
    }
    if (passOf(check) !== "unknown:read_failed") {
      problems.push(
        `${id}: a pass stands ${passOf(check)} (the oracle ${passOf(before)}), want unknown:read_failed`
      );
    }
    if (!rule.freeSubjects.includes(id)) {
      const oracleSubjects = new Map(
        subjectsOf(before).map((subject) => [basisKey(objectOf(subject.basis)), subject])
      );
      for (const subject of subjectsOf(check)) {
        const key = basisKey(objectOf(subject.basis));
        const was = oracleSubjects.get(key);
        const words = (one: JsonObject) => `${textOf(one.answer)}:${textOf(one.reason)}`;
        if (was === undefined) problems.push(`${id}: a subject the oracle does not name, ${key}`);
        else if (words(subject) !== words(was)) {
          problems.push(
            `${id}: the subject ${key} reads ${words(subject)}, the oracle ${words(was)}`
          );
        }
      }
    }
    const holdsFailed = results.some((result) => rule.commits.has(textOf(result.commit_sha)));
    for (const result of results) {
      const commit = textOf(result.commit_sha);
      const was = oracleResults.get(textOf(result.id));
      const stands = standsOf(result);
      const at = `${id}: the result at ${commit.slice(0, 12)}`;
      problems.push(...namingProblems(at, result, rule));
      if (rule.commits.has(commit)) {
        if (stands !== "unknown:read_failed")
          problems.push(`${at} stands ${stands}, want unknown:read_failed`);
        continue;
      }
      const oracleStands = was === undefined ? "" : standsOf(was);
      if (oracleStands === "at_basis" && stands !== "at_basis") {
        problems.push(`${at} stands ${stands}, the oracle at_basis`);
      }
      if (oracleStands === "other_commit" && holdsFailed && stands !== "unknown:read_failed") {
        problems.push(`${at} stands ${stands}, want unknown:read_failed beside the failed one`);
      }
      if (
        oracleStands === "other_commit" &&
        stands !== "other_commit" &&
        stands !== "unknown:read_failed"
      ) {
        problems.push(`${at} stands ${stands}, the oracle other_commit`);
      }
    }
  }
  return problems;
}

function namingProblems(at: string, result: JsonObject, rule: FailedDiscoveryRule): string[] {
  if (standsOf(result) !== "unknown:read_failed") return [];
  const named = textOf(objectOf(result.commit_stands).repo);
  const linked = rule.linkedResults.get(textOf(result.id));
  const want = linked !== undefined && rule.repos.has(linked) ? linked : "";
  return named === want
    ? []
    : [
        `${at} stands unknown:read_failed naming ${named || "no repository"}, want ${want || "no repository"}, since the failed discoveries are of ${[...rule.repos].join(", ")}`,
      ];
}

function branchCheckProblems(
  check: JsonObject,
  before: JsonObject,
  oracleResults: ReadonlyMap<string, JsonObject>,
  rule: FailedDiscoveryRule
): string[] {
  const problems: string[] = [];
  const id = textOf(check.block_id);
  let want: string | undefined;
  for (const result of objectsOf(check.results)) {
    const at = `${id}: the result at ${textOf(result.commit_sha).slice(0, 12)}`;
    const stands = standsOf(result);
    const repo = rule.linkedResults.get(textOf(result.id)) ?? rule.own;
    const was = oracleResults.get(textOf(result.id));
    const oracleStands = was === undefined ? "" : standsOf(was);
    const counts =
      !isObject(result.retracted) &&
      textOf(result.not_counted) === "" &&
      result.check_words_moved === false;
    if (rule.repos.has(repo)) {
      if (counts) want ??= "unknown:not_placed";
      problems.push(...namingProblems(at, result, rule));
      if (stands !== "unknown:read_failed") {
        problems.push(
          `${at} stands ${stands}, want unknown:read_failed, since the discovery of ${repo} failed`
        );
      }
      continue;
    }
    if (counts && (oracleStands === "at_basis" || oracleStands.startsWith("unknown"))) {
      want ??= passOf(before);
    }
    if (was === undefined) problems.push(`${at}: the oracle holds no such result`);
    else if (stands !== oracleStands)
      problems.push(`${at} stands ${stands}, the oracle ${oracleStands}`);
  }
  want ??= passOf(before);
  if (passOf(check) !== want) {
    problems.push(
      `${id}: a pass stands ${passOf(check)} (the oracle ${passOf(before)}), want ${want}`
    );
  }
  return problems;
}

export function unreadAttributionProblems(answer: JsonValue): string[] {
  return checksOfAnswer(answer)
    .filter((check) => check.when === "before_merge" && passOf(check) !== "unknown:read_failed")
    .map(
      (check) =>
        `${textOf(check.block_id)}: a pass stands ${passOf(check)}, want unknown:read_failed`
    );
}

export const headReadFailedWords =
  /A pass stands: not known, as a read Dispatch made did not answer, so a head may be missing; (\d+) of the (\d+) heads Dispatch knows read yes\./;
const releasedTallyWords = /A pass stands: not known, as (\d+) of (\d+) heads read yes\./;
const headOnlyPhrases = ["so a head may be missing", "heads Dispatch knows read yes"] as const;

export function checkBlockOf(text: string, id: string): string {
  return text.split("\n\n").find((block) => block.startsWith(`- ${id} (`)) ?? "";
}

export function passLineOf(text: string, id: string): string {
  return (
    checkBlockOf(text, id)
      .split("\n")
      .find((line) => line.includes("A pass stands:"))
      ?.trim() ?? ""
  );
}

export interface ReadFailedWordsRule {
  readonly check: string;
  readonly heads: number;
  readonly answered: readonly string[];
}

export function readFailedWordsProblems(
  answer: JsonValue,
  headText: string,
  releasedText: string,
  rule: ReadFailedWordsRule
): string[] {
  const problems: string[] = [];
  const checks = checksOfAnswer(answer).filter(
    (check) =>
      check.when === "before_merge" &&
      passOf(check) === "unknown:read_failed" &&
      subjectsOf(check).length > 0
  );
  if (!checks.some((check) => check.block_id === rule.check)) {
    problems.push(`${rule.check} does not read unknown:read_failed with heads`);
  }
  for (const check of checks) {
    const id = textOf(check.block_id);
    const head = checkBlockOf(headText, id);
    const released = checkBlockOf(releasedText, id);
    const words = head.match(headReadFailedWords);
    const tally = released.match(releasedTallyWords);
    if (words === null) {
      problems.push(
        `${id}: the head's client prints "${passLineOf(headText, id)}", want the cause and the heads Dispatch knows`
      );
    } else if (
      id === rule.check &&
      (words[1] !== `${rule.heads}` || words[2] !== `${rule.heads}`)
    ) {
      problems.push(
        `${id}: the head's client counts ${words[1]} of the ${words[2]} heads Dispatch knows, want ${rule.heads} of the ${rule.heads}`
      );
    }
    if (releasedTallyWords.test(head))
      problems.push(`${id}: the head's client prints the bare tally`);
    if (tally === null) {
      problems.push(
        `${id}: the released client prints "${passLineOf(releasedText, id)}", want its tally`
      );
    }
    for (const phrase of headOnlyPhrases) {
      if (released.includes(phrase)) problems.push(`${id}: the released client prints "${phrase}"`);
    }
    if (words !== null && tally !== null && (words[1] !== tally[1] || words[2] !== tally[2])) {
      problems.push(
        `${id}: the head's client counts ${words[1]} of ${words[2]} heads, the released client ${tally[1]} of ${tally[2]}`
      );
    }
  }
  for (const repo of rule.answered) {
    const named = `a read Dispatch made of ${repo} did not answer`;
    if (headText.includes(named)) {
      problems.push(
        `the head's client prints "${named}", while every discovery of ${repo} answered`
      );
    }
  }
  return problems;
}

const pageBounds: Readonly<Record<string, number>> = { pull_commits: 5 };
const pageAttempts = 3;

export function oncePerKeyProblems(routes: JsonValue): string[] {
  const problems: string[] = [];
  for (const [route, keys] of Object.entries(objectOf(routes))) {
    for (const [key, raw] of Object.entries(objectOf(keys))) {
      const counts = objectOf(raw);
      const fetches = numberOf(counts.fetches) ?? 0;
      const attempts = numberOf(counts.most_attempts) ?? 0;
      const lastPage = Math.max(1, ...Object.keys(objectOf(counts.pages)).map(Number));
      if (fetches > 1) {
        problems.push(
          `${route} ${key}: ${fetches} fetches (${textOf(counts.requests)} requests) in one read`
        );
      }
      if (attempts > pageAttempts) {
        problems.push(`${route} ${key}: a page took ${attempts} attempts, past ${pageAttempts}`);
      }
      if (lastPage > (pageBounds[route] ?? 1)) {
        problems.push(`${route} ${key}: page ${lastPage} asked, past ${pageBounds[route] ?? 1}`);
      }
    }
  }
  return problems;
}

export interface CredentialRow {
  readonly credential: string;
  readonly request: string;
  readonly status: number;
  readonly code: string;
  readonly counts_before?: Readonly<Record<string, number>>;
  readonly counts_after?: Readonly<Record<string, number>>;
}

export interface CredentialWant {
  readonly credential: string;
  readonly status: number;
  readonly code?: string;
}

export function credentialProblems(
  base: readonly CredentialRow[],
  head: readonly CredentialRow[],
  want: readonly CredentialWant[]
): string[] {
  const problems: string[] = [];
  for (const row of want) {
    const at = head.find((each) => each.credential === row.credential);
    const was = base.find((each) => each.credential === row.credential);
    if (at === undefined || was === undefined) {
      problems.push(`${row.credential}: no row at the ${at === undefined ? "head" : "base"}`);
      continue;
    }
    if (at.status !== was.status || at.code !== was.code) {
      problems.push(
        `${row.credential}: the base answers ${was.status} ${was.code}, the head ${at.status} ${at.code}`
      );
    }
    if (at.status !== row.status || (row.code !== undefined && at.code !== row.code)) {
      problems.push(
        `${row.credential}: the head answers ${at.status} ${at.code}, want ${row.status} ${row.code ?? ""}`
      );
    }
    if (
      at.counts_before !== undefined &&
      JSON.stringify(at.counts_before) !== JSON.stringify(at.counts_after)
    ) {
      problems.push(
        `${row.credential}: the read changed the rows ${JSON.stringify(at.counts_before)} to ${JSON.stringify(at.counts_after)}`
      );
    }
  }
  return problems;
}
