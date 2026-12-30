import { sortQueryParameters } from "./lib/url-query";
import {
  comparePageCommits,
  type LinkedHead,
  type Manifest,
  middleMerge,
} from "./results-many-heads-fixture";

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

export function fixedComparisonSendProblems(
  sends: readonly string[],
  expected: readonly string[],
  repo: string,
  installation: number
): string[] {
  const tokenPath = new Set([
    `GET /repos/${repo}/installation`,
    `GET /app/installations/${installation}`,
    `POST /app/installations/${installation}/access_tokens`,
  ]);
  const counts = new Map(expected.map((path) => [path, 0]));
  const problems: string[] = [];
  for (const send of sends) {
    const count = counts.get(send);
    if (count !== undefined) counts.set(send, count + 1);
    else if (expected.length === 0 || !tokenPath.has(send))
      problems.push(`unexpected send ${send}`);
  }
  for (const [path, count] of counts) {
    if (count !== 1) problems.push(`${path}: ${count} sends, want exactly one`);
  }
  return problems;
}

export function comparisonBasisProblems(
  answer: JsonValue,
  expected: Readonly<Record<string, JsonValue>>
): string[] {
  const checks = checksOfAnswer(answer);
  const seen = new Set<string>();
  const problems: string[] = [];
  for (const check of checks) {
    const id = textOf(check.block_id);
    if (seen.has(id)) problems.push(`duplicate check ${id}`);
    seen.add(id);
    const want = expected[id];
    if (want === undefined) {
      problems.push(`unexpected check ${id}`);
      continue;
    }
    const got = objectsOf(check.compared_with).map(({ learned_at: _learnedAt, ...basis }) => basis);
    problems.push(...jsonDiff(got, want).map((diff) => `${id} compared_with: ${diff}`));
  }
  for (const id of Object.keys(expected)) {
    if (!seen.has(id)) problems.push(`missing check ${id}`);
  }
  return problems;
}

export interface StoredHeadTime {
  readonly repo: string;
  readonly number: number;
  readonly commit: string;
  readonly checked_at: string | null;
  readonly event_at: string | null;
  readonly checked_us: number | null;
  readonly event_us: number | null;
}

/** Open heads are ordered by when Dispatch last learned them through a writer, not by metadata refreshed by this GET. */
export function writerOrderedOracle(
  before: JsonValue,
  own: string,
  heads: readonly StoredHeadTime[]
): JsonValue {
  const facts = new Map(heads.map((head) => [`${head.repo}#${head.number}@${head.commit}`, head]));
  const learned = (head: StoredHeadTime) =>
    Math.max(head.checked_us ?? -Infinity, head.event_us ?? -Infinity);
  const fromStore = (basis: JsonObject): StoredHeadTime => {
    const key = `${textOf(basis.repo) || own}#${textOf(basis.pull_request)}@${textOf(basis.commit)}`;
    const head = facts.get(key);
    if (head === undefined)
      throw new Error(`the oracle names ${key}, but the seed holds no such head`);
    return head;
  };
  const compare = (a: JsonObject, b: JsonObject): number => {
    const one = fromStore(a);
    const two = fromStore(b);
    if (learned(one) !== learned(two)) return learned(one) > learned(two) ? -1 : 1;
    if (one.number !== two.number) return two.number - one.number;
    return one.repo < two.repo ? -1 : one.repo > two.repo ? 1 : 0;
  };
  const useWriterTime = (value: JsonValue): void => {
    if (Array.isArray(value)) {
      value.forEach(useWriterTime);
    } else if (isObject(value)) {
      if (
        value.kind === "pull_request" &&
        value.pull_request !== undefined &&
        value.commit !== undefined
      ) {
        const fact = fromStore(value);
        if (
          fact.event_us !== null &&
          (fact.checked_us === null || fact.event_us > fact.checked_us)
        ) {
          value.learned_at = { at: fact.event_at, kind: "updated_at" };
        } else if (fact.checked_us !== null) {
          value.learned_at = { at: fact.checked_at, kind: "read_at" };
        } else {
          delete value.learned_at;
        }
      }
      Object.values(value).forEach(useWriterTime);
    }
  };
  const expected = structuredClone(before);
  const root = objectOf(expected);
  for (const check of objectsOf(root.checks ?? root.items)) {
    if (check.when !== "before_merge") continue;
    const bases = objectsOf(check.compared_with);
    if (bases.length === 0 || bases.some((basis) => basis.kind !== "pull_request")) continue;
    check.compared_with = bases.sort(compare);
    const pass = objectOf(check.pass_stands);
    if (Array.isArray(pass.subjects)) {
      pass.subjects = objectsOf(pass.subjects).sort((a, b) =>
        compare(objectOf(a.basis), objectOf(b.basis))
      );
    }
    useWriterTime(check.compared_with);
    if (pass.subjects !== undefined) useWriterTime(pass.subjects);
    for (const result of objectsOf(check.results)) {
      if (result.commit_stands !== undefined) useWriterTime(result.commit_stands);
    }
  }
  return expected;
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
  readonly unreadCI: ReadonlySet<string>;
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
      const words = (one: JsonObject) => `${textOf(one.answer)}:${textOf(one.reason)}`;
      for (const subject of subjectsOf(check)) {
        const basis = objectOf(subject.basis);
        const key = basisKey(basis);
        const was = oracleSubjects.get(key);
        const repo = textOf(basis.repo) || rule.own;
        if (isObject(check.ci) && rule.unreadCI.has(repo)) {
          if (words(subject) !== "unknown:read_failed") {
            problems.push(
              `${id}: the subject ${key} reads ${words(subject)}, want unknown:read_failed, since its check runs are read with a token of ${repo}, which the read could not have`
            );
          }
        } else if (was === undefined) {
          problems.push(`${id}: a subject the oracle does not name, ${key}`);
        } else if (words(subject) !== words(was)) {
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

function readFailedWithHeads(answer: JsonValue): JsonObject[] {
  return checksOfAnswer(answer).filter(
    (check) =>
      check.when === "before_merge" &&
      passOf(check) === "unknown:read_failed" &&
      subjectsOf(check).length > 0
  );
}

export function headReadFailedWordsProblems(
  answer: JsonValue,
  headText: string,
  rule: ReadFailedWordsRule
): string[] {
  const problems: string[] = [];
  const checks = readFailedWithHeads(answer);
  if (!checks.some((check) => check.block_id === rule.check)) {
    problems.push(`${rule.check} does not read unknown:read_failed with heads`);
  }
  for (const check of checks) {
    const id = textOf(check.block_id);
    const head = checkBlockOf(headText, id);
    const words = head.match(headReadFailedWords);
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

export function readFailedWordsProblems(
  answer: JsonValue,
  headText: string,
  releasedText: string,
  rule: ReadFailedWordsRule
): string[] {
  const problems = headReadFailedWordsProblems(answer, headText, rule);
  for (const check of readFailedWithHeads(answer)) {
    const id = textOf(check.block_id);
    const words = checkBlockOf(headText, id).match(headReadFailedWords);
    const released = checkBlockOf(releasedText, id);
    const tally = released.match(releasedTallyWords);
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
  return problems;
}

export const maxHistoryCommits = 10_000;
const pageBounds: Readonly<Record<string, number>> = {
  check_runs: 100,
  commit_pulls: 10,
  compare_history: Math.ceil(maxHistoryCommits / comparePageCommits),
  pull_commits: 3,
};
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

export const appRoutes: readonly string[] = [
  "installation",
  "installation_grant",
  "access_token",
  "installations",
];

export function withoutAppRoutes(routes: JsonValue): JsonObject {
  return Object.fromEntries(
    Object.entries(objectOf(routes)).filter(([route]) => !appRoutes.includes(route))
  );
}

export interface AppCallRule {
  readonly route: string;
  readonly key: string;
  readonly status: number;
  readonly asks: number;
  readonly limit: boolean;
}

export function appCallRetryProblems(requests: JsonValue, rule: AppCallRule): string[] {
  const all = objectOf(requests);
  const counts = objectOf(objectOf(objectOf(all.routes)[rule.route])[rule.key]);
  const asked = numberOf(counts.requests) ?? 0;
  const at = `${rule.route} ${rule.key}`;
  if (asked === 0) return [`${at}: no request, so the planted failure reached no call of the read`];
  const problems: string[] = [];
  const answered = numberOf(objectOf(counts.statuses)[String(rule.status)]) ?? 0;
  if (answered !== asked) {
    problems.push(`${at}: ${answered} of its ${asked} requests answered ${rule.status}, want each`);
  }
  if (rule.limit && asked > 1) {
    problems.push(
      `${at}: ${asked} requests, want 1: the limit GitHub answered holds every later call the App's key signs for its Retry-After`
    );
  }
  if (!rule.limit && asked > rule.asks) {
    problems.push(
      `${at}: ${asked} requests, past ${rule.asks}, one try for each ask of the token the read makes`
    );
  }
  if (!rule.limit) return problems;
  const log = objectsOf(all.log);
  const limited = log.find((entry) => entry.route === rule.route && entry.key === rule.key);
  const since = numberOf(limited?.seq) ?? Number.POSITIVE_INFINITY;
  const after = log.filter(
    (entry) => appRoutes.includes(textOf(entry.route)) && (numberOf(entry.seq) ?? 0) > since
  );
  if (after.length > 0) {
    problems.push(
      `${after.length} calls the App's key signs reached GitHub after the limit, inside its Retry-After: ${after
        .slice(0, 3)
        .map((entry) => `${textOf(entry.route)} ${textOf(entry.key)}`)
        .join(", ")}`
    );
  }
  return problems;
}

export function linkedHeadReadProblems(routes: JsonValue, heads: readonly LinkedHead[]): string[] {
  const asked = objectOf(routes);
  const problems: string[] = [];
  for (const head of heads) {
    for (const [route, key] of [
      ["commit_pulls", head.commit],
      ["pull", head.pull],
      ["pull_commits", head.pull],
    ] as const) {
      const counts = objectOf(asked[route])[key];
      if (counts === undefined) continue;
      const requests = numberOf(objectOf(counts).requests) ?? 0;
      problems.push(
        `${route} ${key}: asked ${requests} time${requests === 1 ? "" : "s"}, a linked head the issue's link makes its own`
      );
    }
  }
  return problems;
}

export type LogFields = { readonly [key: string]: JsonValue };

const textField = /([A-Za-z0-9_.-]+)=("(?:[^"\\]|\\.)*"|\S*)/g;

export function logFieldsOf(line: string): LogFields | undefined {
  const trimmed = line.trim();
  if (trimmed.startsWith("{")) {
    try {
      const value = parsedJson(trimmed);
      return isObject(value) ? value : undefined;
    } catch {
      return undefined;
    }
  }
  const fields: Record<string, JsonValue> = {};
  for (const [, key = "", raw = ""] of trimmed.matchAll(textField)) {
    if (!raw.startsWith('"')) {
      fields[key] = raw;
      continue;
    }
    try {
      fields[key] = textOf(parsedJson(raw));
    } catch {
      fields[key] = raw.slice(1, -1);
    }
  }
  return typeof fields.level === "string" ? fields : undefined;
}

export function logLinesOf(text: string): LogFields[] {
  return text
    .split("\n")
    .map(logFieldsOf)
    .filter((line): line is LogFields => line !== undefined);
}

function atInfoOrAbove(line: LogFields): boolean {
  return /^(INFO|WARN|ERROR)/.test(textOf(line.level).toUpperCase());
}

export function fieldNumber(line: LogFields, name: string): number | null {
  const text = textOf(line[name]);
  return text === "" || Number.isNaN(Number(text)) ? null : Number(text);
}

export function isRequestLine(line: LogFields): boolean {
  return line.msg === "dispatch: request";
}

export const historyRateLimitMessage =
  "dispatch delivery: a pull request's history read met a rate limit";

export const diagnosticFields = {
  causeMessage: "dispatch: a results read could not learn a fact its answer rests on",
  checks: "checks",
  earlierAt: "earlier_at",
  earlierError: "earlier_error",
  earlierLogId: "earlier_log_id",
  failedReadMessages: [
    "dispatch delivery: a pull request head is attributed without its commit messages",
    historyRateLimitMessage,
  ],
  logId: "log_id",
  readId: "read_id",
} as const;

export function causeLinesOf(lines: readonly LogFields[], logId: string): LogFields[] {
  if (logId === "") return [];
  return lines.filter(
    (line) =>
      line.msg === diagnosticFields.causeMessage &&
      atInfoOrAbove(line) &&
      textOf(line[diagnosticFields.logId]) === logId
  );
}

export function mapCauseErrors(line: LogFields, change: (error: string) => string): LogFields {
  const changed = { ...line };
  for (const field of ["error", diagnosticFields.earlierError]) {
    const error = line[field];
    if (typeof error === "string") changed[field] = change(error);
  }
  return changed;
}

export function plantedLegacySends(
  requests: JsonValue,
  route: string,
  key?: string | null
): number {
  return objectsOf(objectOf(requests).log).filter(
    (send) => send.fault === true && send.route === route && (key == null || send.key === key)
  ).length;
}

function causeChecksOf(line: LogFields): string[] {
  const checks = line[diagnosticFields.checks];
  if (Array.isArray(checks)) return checks.map(textOf);
  return textOf(checks)
    .replace(/^\[/, "")
    .replace(/\]$/, "")
    .split(" ")
    .filter((id) => id !== "");
}

export function notKnownChecks(answer: JsonValue): string[] {
  return checksOfAnswer(answer)
    .filter(
      (check) =>
        passOf(check).startsWith("unknown") ||
        objectsOf(check.results).some((result) => standsOf(result).startsWith("unknown")) ||
        objectOf(check.ci).state === "unread" ||
        subjectsOf(check).some(
          (subject) =>
            objectOf(subject.ci).state === "unread" ||
            (subject.answer === "unknown" && subject.reason === "read_failed")
        )
    )
    .map((check) => textOf(check.block_id));
}

export interface DiagnosedTarget {
  readonly repo: string;
  readonly names: Readonly<
    Partial<Record<"branch" | "commit" | "dependency" | "merge" | "number", string>>
  >;
  readonly status?: number;
  readonly holds?: readonly string[];
  readonly message?: string;
}

function diagnosticLinesOf(lines: readonly LogFields[], logId: string): LogFields[] {
  if (logId === "") return [];
  const { causeMessage, failedReadMessages } = diagnosticFields;
  return lines.filter(
    (line) =>
      (line.msg === causeMessage || failedReadMessages.some((message) => line.msg === message)) &&
      atInfoOrAbove(line) &&
      textOf(line[diagnosticFields.logId]) === logId &&
      textOf(line.error) !== ""
  );
}

function namesTarget(line: LogFields, target: DiagnosedTarget): boolean {
  const diagnostic = `${textOf(line.error)} ${textOf(line.earlier_error)}`;
  return (
    textOf(line.repo) === target.repo &&
    Object.entries(target.names).every(([key, value]) => textOf(line[key]) === value) &&
    (target.status === undefined || diagnostic.includes(`status ${target.status}`)) &&
    (target.holds ?? []).every((text) => diagnostic.includes(text)) &&
    (target.message === undefined || line.msg === target.message)
  );
}

function targetText(target: DiagnosedTarget): string {
  const names = Object.entries(target.names).map(([key, value]) => `${key}=${value}`);
  const status = target.status === undefined ? "" : ` and status ${target.status}`;
  const holds = (target.holds ?? []).map((text) => ` and "${text}"`).join("");
  const message = target.message === undefined ? "" : ` in a line "${target.message}"`;
  return `${target.repo} with ${names.join(", ")}${status}${holds}${message}`;
}

export interface DiagnosedRead {
  readonly name: string;
  readonly log_id: string;
  readonly not_known: readonly string[];
  readonly target?: DiagnosedTarget;
  readonly earlier?: string;
}

function earlierReadProblems(line: LogFields): string[] {
  const { earlierAt, earlierError, earlierLogId } = diagnosticFields;
  const named = `the cause line with ${earlierLogId}=${textOf(line[earlierLogId])}`;
  const problems: string[] = [];
  const at = Date.parse(textOf(line[earlierAt]));
  const written = Date.parse(textOf(line.time));
  if (Number.isNaN(at) || at <= 0) {
    problems.push(`${named} carries no ${earlierAt}: ${JSON.stringify(line[earlierAt] ?? null)}`);
  } else if (!Number.isNaN(written) && at > written) {
    problems.push(
      `${named} dates the earlier read ${textOf(line[earlierAt])}, after its own line at ${textOf(line.time)}`
    );
  }
  if (textOf(line[earlierError]) === "") problems.push(`${named} carries no ${earlierError}`);
  return problems;
}

export function diagnosticsProblems(
  lines: readonly LogFields[],
  reads: readonly DiagnosedRead[]
): string[] {
  const problems: string[] = [];
  const { checks, earlierLogId, logId, readId } = diagnosticFields;
  for (const read of reads) {
    if (read.log_id === "") {
      problems.push(`${read.name}: its request line carries no ${logId}`);
      continue;
    }
    const causes = causeLinesOf(lines, read.log_id);
    if (read.not_known.length === 0) {
      problems.push(
        `${read.name}: no check reads not known, so its planted failure reached no answer`
      );
    }
    for (const check of read.not_known) {
      if (!causes.some((line) => causeChecksOf(line).includes(check))) {
        problems.push(
          `${read.name}: ${check} reads not known, and no cause line with ${logId}=${read.log_id} holds it among its ${checks}`
        );
      }
    }
    const target = read.target;
    if (
      target !== undefined &&
      !diagnosticLinesOf(lines, read.log_id).some((line) => namesTarget(line, target))
    ) {
      problems.push(`${read.name}: no diagnostic line of its request names ${targetText(target)}`);
    }
    const earlier = read.earlier;
    if (earlier === undefined) continue;
    if (earlier === "" || earlier === read.log_id) {
      problems.push(`${read.name}: the earlier read it rests on has no id of its own`);
      continue;
    }
    const resting = causes.filter((line) => textOf(line[earlierLogId]) === earlier);
    if (resting.length === 0) {
      problems.push(
        `${read.name}: no cause line of its request carries ${earlierLogId}=${earlier}`
      );
    }
    for (const line of resting) {
      problems.push(...earlierReadProblems(line).map((problem) => `${read.name}: ${problem}`));
    }
    const named = lines.some(
      (line) =>
        atInfoOrAbove(line) && (textOf(line[logId]) === earlier || textOf(line[readId]) === earlier)
    );
    if (!named) {
      problems.push(
        `${read.name}: no line at Info or above of the earlier read names ${earlier} as its ${logId} or ${readId}`
      );
    }
  }
  for (const read of reads) {
    for (const other of reads) {
      const theirs = other.target;
      if (read === other || theirs === undefined) continue;
      if (JSON.stringify(read.target) === JSON.stringify(theirs)) continue;
      if (diagnosticLinesOf(lines, read.log_id).some((line) => namesTarget(line, theirs))) {
        problems.push(
          `${read.name}: a diagnostic line of its request names ${other.name}'s failure, ${targetText(theirs)}`
        );
      }
    }
  }
  return problems;
}

export const dependencies = {
  checkRuns: "a head's check runs",
  commitPulls: "a commit's pull requests",
  defaultBranch: "the repository's default branch",
  history: "a pull request's history",
  holds: "a merge a commit holds",
  onBranch: "a commit on a branch",
  pull: "a pull request",
  storedHeads: "the pull request heads stored at a commit",
} as const;

export const githubDeadlineText = "the results read's GitHub deadline passed";
export const ownDeadlineText = "deadline exceeded";

export const answerBoundMs = 50_000;

export function answerBoundProblems(elapsedMs: number | null): string[] {
  if (elapsedMs === null) return ["its request line carries no elapsed_ms"];
  return elapsedMs > answerBoundMs
    ? [`its request took ${elapsedMs} ms (elapsed_ms), past ${answerBoundMs}`]
    : [];
}

export function readFailedProblems(answer: JsonValue, checks: readonly string[]): string[] {
  return checks.flatMap((id) => {
    const check = checkOf(answer, id);
    if (textOf(check.block_id) === "") return [`the answer holds no check ${id}`];
    const failed =
      passOf(check) === "unknown:read_failed" ||
      objectsOf(check.results).some((result) => standsOf(result) === "unknown:read_failed") ||
      subjectsOf(check).some(
        (subject) => subject.answer === "unknown" && subject.reason === "read_failed"
      ) ||
      objectOf(check.ci).state === "unread";
    return failed
      ? []
      : [
          `${id}: a pass stands ${passOf(check) || "nothing"}, and neither a result nor a subject reads unknown:read_failed, nor is its CI unread`,
        ];
  });
}

export interface HungCause {
  readonly dependency: string;
  readonly repo: string;
  readonly names: Readonly<Partial<Record<"branch" | "commit" | "merge" | "number", string>>>;
  readonly errors: readonly string[];
}

function hungCauseText(cause: HungCause): string {
  const names = Object.entries(cause.names).map(([key, value]) => `, ${key}=${value}`);
  return `${cause.dependency} of ${cause.repo}${names.join("")}`;
}

export function hungCauseProblems(
  lines: readonly LogFields[],
  logId: string,
  causes: readonly HungCause[],
  chained: readonly string[]
): string[] {
  const mine = causeLinesOf(lines, logId);
  const problems: string[] = [];
  for (const cause of causes) {
    const named = mine.filter(
      (line) =>
        textOf(line.dependency) === cause.dependency &&
        textOf(line.repo) === cause.repo &&
        Object.entries(cause.names).every(([key, value]) => textOf(line[key]) === value)
    );
    if (named.length === 0) {
      problems.push(`no cause line of its request names ${hungCauseText(cause)}`);
    } else if (
      !named.some((line) =>
        cause.errors.some((text) =>
          `${textOf(line.error)} ${textOf(line.earlier_error)}`.includes(text)
        )
      )
    ) {
      problems.push(
        `the cause line of ${hungCauseText(cause)} holds none of ${cause.errors.map((text) => `"${text}"`).join(", ")} in its error: ${textOf(named[0]?.error)}`
      );
    }
  }
  const cut = mine.some(
    (line) =>
      chained.includes(textOf(line.dependency)) &&
      `${textOf(line.error)} ${textOf(line.earlier_error)}`.includes(githubDeadlineText)
  );
  if (chained.length > 0 && !cut) {
    problems.push(
      `no cause line of ${chained.join(" or ")} holds "${githubDeadlineText}": the read's deadline cut none of its calls one after another`
    );
  }
  return problems;
}

const historyDeadlineMs = 40_000;
const historyMarginMs = 10_000;
export const historyStopMessage =
  "dispatch: a results read's history read stopped at the results history deadline";
export const historyReadMessage = "dispatch delivery: a pull request's history was read";

export function historyStopProblems(lines: readonly LogFields[]): string[] {
  return lines
    .filter((line) => line.msg === historyStopMessage)
    .map(
      (line) =>
        `a history read stopped at the results history deadline: ${textOf(line.repo)}#${textOf(line.number)} after ${textOf(line.calls)} calls with ${textOf(line.pages_left)} pages left`
    );
}

const clientTimeoutText = "The operation timed out.";

export interface ClientRun {
  readonly code: number;
  readonly wall_ms: number;
  readonly stdout: string;
  readonly stderr: string;
}

export function clientTimeoutProblems(run: ClientRun, boundMs: number): string[] {
  const printed = `${run.stdout}${run.stderr}`;
  if (run.code === 0) {
    return [`the negative control read completed in ${run.wall_ms} ms with exit 0`];
  }
  if (!printed.includes(clientTimeoutText)) {
    return [
      `it exited ${run.code} without "${clientTimeoutText}": ${printed.trim().slice(0, 300)}`,
    ];
  }
  if (run.wall_ms < boundMs - 1_000) {
    return [`it timed out after ${run.wall_ms} ms, before the client's ${boundMs}`];
  }
  return [];
}

function firstLineOf(run: ClientRun): string {
  const line = [run.stderr, run.stdout]
    .flatMap((text) => text.split("\n"))
    .find((each) => each.trim() !== "");
  return line === undefined ? "it printed nothing" : line.trim().slice(0, 300);
}

export function stopControlProblems(
  lines: readonly LogFields[],
  run: (ClientRun & { readonly whole: boolean }) | undefined,
  boundMs: number
): string[] {
  if (historyStopProblems(lines).length > 0) return [];
  const stopped =
    "the build before wrote no line of a history read stopped at the history deadline";
  if (run === undefined) return [`${stopped} and the cell kept no read`];
  if (run.whole) return [`${stopped} and answered whole in ${run.wall_ms} ms`];
  if (clientTimeoutProblems(run, boundMs).length === 0) return [];
  return [
    `${stopped}, and its client did not stop at its own ${boundMs} ms timeout: it exited ${run.code} in ${run.wall_ms} ms: ${firstLineOf(run)}`,
  ];
}

export function historyPeakProblems(
  peak: number,
  rule: { readonly atLeast?: number; readonly atMost?: number }
): string[] {
  const problems: string[] = [];
  if (rule.atLeast !== undefined && peak < rule.atLeast) {
    problems.push(
      `compare_history peaked at ${peak} in flight, want at least ${rule.atLeast}: the histories were walked one after another`
    );
  }
  if (rule.atMost !== undefined && peak > rule.atMost) {
    problems.push(`compare_history peaked at ${peak} in flight, past ${rule.atMost}`);
  }
  return problems;
}

export interface HistoryTiming {
  readonly start: number | null;
  readonly end: number | null;
  readonly last_history_end: number | null;
}

export function historyTimingProblems(timing: HistoryTiming, boundMs: number): string[] {
  const problems: string[] = [];
  const { end, last_history_end: last, start } = timing;
  if (start === null || end === null) {
    problems.push("the request's start or end was not recorded");
  } else if (end - start >= boundMs) {
    problems.push(`the request took ${end - start} ms, past the client's ${boundMs}`);
  }
  if (last === null) problems.push("the read made no history call");
  else if (start !== null && last - start > historyDeadlineMs - historyMarginMs) {
    problems.push(
      `its last history page ended ${last - start} ms after the request started, leaving under ${historyMarginMs} ms of the ${historyDeadlineMs} ms history deadline`
    );
  }
  return problems;
}

export function checkOf(answer: JsonValue, id: string): JsonObject {
  return checksOfAnswer(answer).find((check) => check.block_id === id) ?? {};
}

export function ciOfSubject(check: JsonObject, commit: string): JsonObject {
  const subject = subjectsOf(check).find((each) => objectOf(each.basis).commit === commit);
  return objectOf(subject?.ci);
}

export function unreadCIProblems(
  answer: JsonValue,
  checkId: string,
  repo: string,
  commit: string,
  run: string,
  missing: string
): string[] {
  const check = checkOf(answer, checkId);
  const ci = ciOfSubject(check, commit);
  const detail = textOf(ci.detail);
  if (
    passOf(check).startsWith("unknown") &&
    ci.state === "unread" &&
    [repo, commit, run, missing].every((part) => detail.includes(part))
  )
    return [];
  return [
    `${checkId} stands ${passOf(check)}, target ${textOf(ci.state)}: ${detail}, want not known with ${repo}, ${commit}, ${run} and ${missing}`,
  ];
}

export function oracleWithUnreadBranchResult(healthy: JsonValue, commit: string): JsonValue {
  const expected = structuredClone(healthy);
  const check = checkOf(expected, "c-default");
  const results = objectsOf(check.results);
  const result = results[0];
  const id = textOf(result?.id);
  if (
    check.when !== "default_branch" ||
    results.length !== 1 ||
    result?.commit_sha !== commit ||
    !id
  ) {
    throw new Error(`the healthy oracle must hold just the c-default result at ${commit}`);
  }
  result.commit_stands = { answer: "unknown", reason: "read_failed" };
  check.pass_stands = { answer: "unknown", commit, reason: "not_placed", results: [id] };
  return expected;
}

export function namesPullHead(
  check: JsonObject,
  pull: { readonly repo: string; readonly number: number; readonly head: string }
): { readonly basis: boolean; readonly subject: boolean } {
  return {
    basis: objectsOf(check.compared_with).some((basis) => isHead(basis, pull, pull.repo)),
    subject: subjectsOf(check).some((subject) => isHead(objectOf(subject.basis), pull, pull.repo)),
  };
}

export interface StoredHead {
  readonly issue: string;
  readonly source: string;
  readonly complete: boolean;
  readonly marked: boolean;
}

const attributionBackfillCalls = 120;

export interface ReconcileEvidence {
  readonly head: StoredHead | null;
  readonly delivery: { readonly marked: boolean; readonly read: boolean } | null;
  readonly lines: readonly { readonly calls: number | null; readonly whole: boolean }[];
  readonly list_pages: number;
  readonly compare_pages: number;
  readonly pull_reads: number;
  readonly want_pages: number;
}

export function reconcileProblems(evidence: ReconcileEvidence): string[] {
  const problems: string[] = [];
  const { delivery, head } = evidence;
  if (head === null) problems.push("the sized pull request has no head row");
  else if (!head.complete || !head.marked) {
    problems.push(
      `the sized pull request's head row is ${head.complete ? "complete" : "incomplete"}${head.marked ? " with" : " without"} a whole read's marker, want complete with one`
    );
  }
  if (delivery === null) problems.push("the sized pull request has no delivery row");
  else if (!delivery.read || !delivery.marked) {
    problems.push(
      `the sized pull request's delivery row is ${delivery.read ? "read" : "unread"}${delivery.marked ? " with" : " without"} a whole read's marker, want read whole`
    );
  }
  const refreshCalls = 3 + evidence.want_pages;
  const refresh = evidence.lines.findIndex((line) => line.calls === refreshCalls && line.whole);
  if (refresh === -1) {
    problems.push(
      `no Delivery history line of the sized pull request names ${refreshCalls} calls and a whole history; its lines: ${JSON.stringify(evidence.lines)}`
    );
  } else if (!evidence.lines.slice(refresh + 1).some((line) => line.calls === 0 && line.whole)) {
    problems.push(
      "no Delivery history line after the refresh's names 0 calls and a whole history: the backfill row read the history again"
    );
  }
  if (evidence.list_pages !== 3) {
    problems.push(
      `the pass asked ${evidence.list_pages} list pages of the sized pull request, want 3`
    );
  }
  if (evidence.compare_pages !== evidence.want_pages) {
    problems.push(
      `the pass asked ${evidence.compare_pages} compare pages of the sized pull request, want ${evidence.want_pages}, each once`
    );
  }
  if (evidence.pull_reads < 1) problems.push("the refresh made no read of the sized pull request");
  const calls = evidence.list_pages + evidence.compare_pages + evidence.pull_reads;
  if (calls > attributionBackfillCalls) {
    problems.push(
      `the pass made ${calls} calls for the sized pull request, past the ${attributionBackfillCalls} a pass allows`
    );
  }
  return problems;
}

export const intakeHistoryWidth = 2;
export const intakeHistoryDeadlineMs = 40_000;

export interface IntakeWidthEvidence {
  readonly number: number;
  readonly announced_ms: number;
  readonly complete: boolean;
  readonly whole_read_ms: number | null;
  readonly compare_peak: number;
  readonly list_pages: number;
  readonly compare_pages: number;
  readonly want_pages: number;
  readonly last_history_ms: number | null;
  readonly failed_read_errors: string[];
}

export function intakeWidthProblems(evidence: IntakeWidthEvidence): string[] {
  const problems: string[] = [];
  const { announced_ms: announced, complete, number, whole_read_ms: whole } = evidence;
  if (!complete || whole === null) {
    problems.push(
      `#${number}'s head row is stored ${complete ? "complete" : "incomplete"}${whole === null ? " without" : " with"} a whole read's marker, want complete with one before the intake's ${intakeHistoryDeadlineMs} ms history deadline`
    );
  } else if (whole - announced >= intakeHistoryDeadlineMs) {
    problems.push(
      `#${number}'s head row was read whole ${whole - announced} ms after the envelope, not before the intake's ${intakeHistoryDeadlineMs} ms history deadline`
    );
  }
  problems.push(...historyPeakProblems(evidence.compare_peak, { atMost: intakeHistoryWidth }));
  if (evidence.list_pages !== 3) {
    problems.push(`the intake asked ${evidence.list_pages} list pages of #${number}, want 3`);
  }
  if (evidence.compare_pages !== evidence.want_pages) {
    problems.push(
      `the intake asked ${evidence.compare_pages} compare pages of #${number}, want ${evidence.want_pages}`
    );
  }
  return problems;
}

export function intakeWidthControlProblems(evidence: IntakeWidthEvidence): string[] {
  const {
    announced_ms: announced,
    complete,
    last_history_ms: last,
    number,
    whole_read_ms: whole,
  } = evidence;
  const problems: string[] = [];
  if (complete && whole !== null && whole - announced < intakeHistoryDeadlineMs) {
    problems.push(
      `#${number}'s head row was read whole ${whole - announced} ms after the envelope, inside the intake's ${intakeHistoryDeadlineMs} ms history deadline, where the build before must leave it incomplete`
    );
  }
  if (evidence.compare_peak !== 1) {
    problems.push(
      `compare_history peaked at ${evidence.compare_peak} in flight, where the build before asks #${number}'s compare pages one at a time`
    );
  }
  if (last !== null && last - announced >= intakeHistoryDeadlineMs) return problems;
  if (evidence.failed_read_errors.some((error) => error.includes(ownDeadlineText))) {
    return problems;
  }
  const ended =
    last === null
      ? "no history call of it ended"
      : `its last history call ended ${last - announced} ms after the envelope, inside the intake's ${intakeHistoryDeadlineMs} ms history deadline`;
  const [error] = evidence.failed_read_errors;
  const line =
    error === undefined
      ? "the intake wrote no line of a failed history read of it"
      : `the intake's line of its failed history read holds no "${ownDeadlineText}": ${error.slice(0, 300)}`;
  problems.push(
    `#${number}: ${ended}, after ${evidence.compare_pages} of ${evidence.want_pages} compare pages, and ${line}, so nothing shows that deadline stopped its history read`
  );
  return problems;
}

export const rateReadingMessage = "github_rate_reading";

export function rateReadingProblems(
  lines: readonly LogFields[],
  rule: {
    readonly installation: number;
    readonly firstCoreReadMs: number | null;
    readonly historyCalls: number;
    readonly withinMs: number;
  }
): string[] {
  const first = rule.firstCoreReadMs;
  if (first === null) return ["the fake recorded no core read, so its core counter never ran"];
  const reading = lines.find((line) => {
    const at = Date.parse(textOf(line.time));
    return (
      line.msg === rateReadingMessage &&
      textOf(line.installation_id) === String(rule.installation) &&
      line.before_reset === true &&
      !Number.isNaN(at) &&
      at <= first + rule.withinMs
    );
  });
  if (reading === undefined) {
    return [
      `no rate reading of installation ${rule.installation} before its core reset within ${rule.withinMs} ms of the first core read`,
    ];
  }
  const counted = numberOf(objectOf(reading.core_own).commit_history) ?? 0;
  return counted >= rule.historyCalls
    ? []
    : [
        `the reading before the core reset counts ${counted} commit_history calls of installation ${rule.installation}, fewer than the request line's ${rule.historyCalls}`,
      ];
}

export function githubCallsByInstallation(metrics: string, caller: string): Record<string, number> {
  const out: Record<string, number> = {};
  for (const line of metrics.split("\n")) {
    if (!line.startsWith("envoy_dispatch_github_requests_total{")) continue;
    const labels = Object.fromEntries(
      Array.from(line.matchAll(/(\w+)="([^"]*)"/g), (match) => [match[1] ?? "", match[2] ?? ""])
    );
    if (labels.caller !== caller) continue;
    const installation = labels.installation ?? "";
    out[installation] = (out[installation] ?? 0) + Number(line.slice(line.lastIndexOf(" ") + 1));
  }
  return out;
}

export const resultsReadCallCap = 32;
export const coldReadStatementMs = 3.0;

export interface ColdReadFigures {
  readonly elapsed_ms: number | null;
  readonly db_calls: number | null;
  readonly db_ms: number | null;
  readonly github_calls: number | null;
  readonly peak_in_flight: Readonly<Record<string, number>>;
}

export function statementMsOf(figures: ColdReadFigures): number | null {
  const { db_calls: calls, db_ms: ms } = figures;
  return calls === null || ms === null || calls === 0 ? null : ms / calls;
}

export function coldReadProblems(figures: ColdReadFigures): string[] {
  const problems = answerBoundProblems(figures.elapsed_ms);
  const statement = statementMsOf(figures);
  if (statement === null) problems.push("its request line counts no db_calls or no db_ms");
  else if (statement < coldReadStatementMs) {
    problems.push(
      `its statements cost ${statement.toFixed(2)} ms each (db_ms ${figures.db_ms} over db_calls ${figures.db_calls}), under ${coldReadStatementMs} ms: the read did not run at production's database latency`
    );
  }
  const peak = figures.peak_in_flight.commit_pulls ?? 0;
  if (peak !== 0) {
    problems.push(`commit_pulls peaked at ${peak} in flight, want none from the GET`);
  }
  if ((figures.github_calls ?? 0) !== 0) {
    problems.push(`the stored read sent ${figures.github_calls} GitHub requests, want none`);
  }
  return problems;
}

export function coldReadControlProblems(figures: ColdReadFigures, wallMs: number): string[] {
  const took = figures.elapsed_ms ?? wallMs;
  return took > answerBoundMs
    ? []
    : [
        `the prior build's read ended in ${took} ms, inside the ${answerBoundMs} ms this build's is held to`,
      ];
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

export function middleMergeAnswerProblems(answer: JsonValue): string[] {
  const problems: string[] = [];
  const checks = checksOfAnswer(answer);
  const ids = checks.map((check) => textOf(check.block_id));
  if (ids.join(",") !== "k5,k6,k7,k8") {
    problems.push(`middle merge checks are ${ids.join(",")}, want k5,k6,k7,k8`);
  }
  for (const plan of middleMerge.checks) {
    const check = checkOf(answer, plan.id);
    if (passOf(check) !== plan.pass) {
      problems.push(`${plan.id}: a pass stands ${passOf(check)}, want ${plan.pass}`);
    }
    const results = objectsOf(check.results);
    const ownResult = results.find((result) => result.commit_sha === middleMerge.main);
    if (ownResult === undefined || !standsOf(ownResult).startsWith("unknown")) {
      problems.push(
        `${plan.id}: the intermediate main result stands ${ownResult === undefined ? "absent" : standsOf(ownResult)}, want unknown`
      );
    }
    if (plan.scoped) {
      if (results.length !== 1 || ownResult?.verdict !== "pass") {
        problems.push(`${plan.id}: want the scoped pass at the intermediate main merge alone`);
      }
    } else {
      const linkedResult = results.find((result) => result.commit_sha === middleMerge.linkedMain);
      if (
        results.length !== 2 ||
        results[0]?.commit_sha !== middleMerge.main ||
        ownResult?.verdict !== "fail" ||
        linkedResult?.verdict !== "pass" ||
        standsOf(linkedResult ?? {}) !== "at_basis"
      ) {
        problems.push(`${plan.id}: want the newer own failure beside the older proven linked pass`);
      }
      if (objectOf(objectOf(linkedResult?.commit_stands).basis).repo !== middleMerge.linked) {
        problems.push(`${plan.id}: the linked pass names no proven linked repository basis`);
      }
    }
  }
  return problems;
}

export function middleMergePrintedProblems(stdout: string): string[] {
  try {
    return middleMergeAnswerProblems(parsedJson(stdout)).map(
      (problem) => `the packaged client's JSON: ${problem}`
    );
  } catch {
    return ["the packaged client printed no valid JSON answer"];
  }
}
