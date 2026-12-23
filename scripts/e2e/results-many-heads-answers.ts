// What results-many-heads.ts judges an answer by (scripts/e2e/docs/results-many-heads.md): the
// normalization two answers are compared after, and the checks each cell makes of an answer of
// `GET /api/v1/issues/{key}/results`, of the GitHub requests a read made, and of the credential
// table. Everything here is pure over its arguments, so the checker's own negative controls (cell
// 8) hand it planted answers and read what it says.
import { sortQueryParameters } from "./lib/url-query";
import { comparePageCommits, type LinkedHead, type Manifest } from "./results-many-heads-fixture";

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

/** The narrowing every reader of a parsed answer goes through: an object or an empty one, the
 *  objects of an array, a string or a number as text, and a number or null. */
export const objectOf = (value: JsonValue | undefined): JsonObject =>
  isObject(value) ? value : {};
export const objectsOf = (value: JsonValue | undefined): JsonObject[] =>
  Array.isArray(value) ? value.filter(isObject) : [];
export const textOf = (value: JsonValue | undefined): string =>
  typeof value === "string" || typeof value === "number" ? String(value) : "";
export const numberOf = (value: JsonValue | undefined): number | null =>
  typeof value === "number" ? value : null;

/** A value JSON.parse made, which is a JsonValue by construction: the one cast of parsed JSON. */
export function parsedJson(text: string): JsonValue {
  return JSON.parse(text) as JsonValue;
}

// --- normalization ---------------------------------------------------------------------------

/** A generated id: a UUID, wherever it stands in a string. */
const uuidPattern = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi;
/** A time as the server writes one: RFC 3339, with or without fractions. */
const isoTimePattern = /\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)/g;
/** A time as a client may print one: a date and a clock time, with an optional zone. */
const printedTimePattern =
  /\d{4}-\d\d-\d\d[ T]\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?: ?(?:UTC|Z|[+-]\d\d:?\d\d))?/g;
/** An age a client may print beside a time: `12 minutes ago`, `3h ago`. */
const agePattern =
  /\b\d+(?:\.\d+)?\s?(?:ms|s|m|h|d|w|secs?|seconds?|mins?|minutes?|hours?|days?|weeks?|months?|years?)\s+ago\b/g;

/** One normalized value with what the normalization replaced: each id to the name it took, in the
 *  order the walk met them, and how many times it replaced. */
export interface Normalized<T> {
  readonly value: T;
  readonly ids: Readonly<Record<string, string>>;
  readonly times: number;
}

/** The token a recorded fake GitHub origin takes (normalizeString). */
export const fakeGithubToken = "<fake-github>";

/** `text` with each of `origins` replaced by fakeGithubToken where it stands as a whole origin:
 *  `http://127.0.0.1:39731` in `http://127.0.0.1:39731/repos/acme/many`, never in
 *  `http://127.0.0.1:397310` or `http://127.0.0.1:39731.example`. Each origin is a fake GitHub's
 *  `scheme://host:port` as its stack recorded it (stack.json's `github_url`), so another host or
 *  another port stays as it is and still compares. */
function replaceOrigins(text: string, origins: readonly string[]): string {
  let out = text;
  for (const origin of origins) {
    const escaped = origin.replace(/[.*+?^${}()|[\]\\/]/g, "\\$&");
    out = out.replace(new RegExp(`${escaped}(?![0-9A-Za-z.\\-])`, "g"), fakeGithubToken);
  }
  return out;
}

/** Replaces the generated parts of a string: each UUID with `<id:n>`, n its place among the ids
 *  `ids` has met, and each time `pattern` matches with `<time>`, or `<age> ago` for an age. Each
 *  URL that has a query is put in its normalized form first (sortQueryParameters, lib/url-query.ts):
 *  a query's order carries no meaning, and two builds may write the same request's query in either
 *  order, as since #9595 (6261507a) githubapp builds it with net/url, whose Encode sorts the keys
 *  (`?filter=all&page=1&per_page=100`), where the frozen baseline wrote it by hand
 *  (`?filter=all&per_page=100&page=1`). Then each of `origins` becomes fakeGithubToken: each stack
 *  runs its own fake GitHub on a port the kernel chose, and a CI detail names the URL it failed on. */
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

/** An answer with its generated ids and times replaced, each URL that has a query in its normal
 *  form, and its object keys sorted, so two answers of one state are equal as JSON text. A string
 *  field holding a UUID anywhere (a result's id, a document's id, a reference that carries one)
 *  takes `<id:n>`; one holding a time (`created_at`, a basis's `learned_at.at`, a retraction's time)
 *  takes `<time>`; a URL with a query takes `<url …>` with its parameters sorted by name, each value
 *  decoded and encoded again, so two spellings of one value (`:` and `%3A`, `%20` and `+`) compare
 *  equal and a different value still differs (a CI detail naming a failed GitHub request;
 *  lib/url-query.ts); and each of `origins`, the fake GitHub origins the run's stacks recorded,
 *  becomes `<fake-github>`. Nothing else changes: an answer, a reason, a commit, a pull request's
 *  number, an array's order and a count all compare as they are. */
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

/** What a client printed, with each UUID, each time, each age and each of `origins` replaced as
 *  `normalizeAnswer` replaces them, so the text of two reads of one state compares equal. */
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

/** The paths where two normalized answers differ, `limit` of them at most, each with both values
 *  shortened: `$.checks[3].pass_stands.answer: "unknown", want "no"`. */
export function jsonDiff(got: JsonValue, want: JsonValue, limit = 20): string[] {
  const out: string[] = [];
  const short = (value: JsonValue | undefined) =>
    value === undefined ? "absent" : JSON.stringify(value).slice(0, 160);
  const walk = (a: JsonValue | undefined, b: JsonValue | undefined, path: string) => {
    if (out.length >= limit || JSON.stringify(a) === JSON.stringify(b)) return;
    if (Array.isArray(a) && Array.isArray(b)) {
      if (a.length !== b.length) out.push(`${path}: ${a.length} items, want ${b.length}`);
      for (let index = 0; index < Math.min(a.length, b.length); index++) {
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
    out.push(`${path}: ${short(a)}, want ${short(b)}`);
  };
  walk(got, want, "$");
  return out;
}

/** The first lines where two normalized texts differ, `limit` of them at most. */
export function textDiff(got: string, want: string, limit = 10): string[] {
  const a = got.split("\n");
  const b = want.split("\n");
  const out: string[] = [];
  for (let line = 0; line < Math.max(a.length, b.length) && out.length < limit; line++) {
    if (a[line] !== b[line]) {
      out.push(
        `line ${line + 1}: ${JSON.stringify(a[line] ?? null)}, want ${JSON.stringify(b[line] ?? null)}`
      );
    }
  }
  return out;
}

// --- reading an answer -----------------------------------------------------------------------

/** The checks of an answer, in its order. */
export function checksOfAnswer(answer: JsonValue): JsonObject[] {
  return objectsOf(objectOf(answer).checks);
}

/** A basis or a subject's basis in one string, so two answers' bases compare: its kind, its
 *  repository where it names one, its pull request, its commit and its branch. */
function basisKey(basis: JsonObject): string {
  return [basis.kind, basis.repo, basis.pull_request, basis.commit, basis.branch]
    .map(textOf)
    .join("|");
}

/** Whether a basis is the head `head` of the main issue: a pull request basis at that commit, of
 *  that number, in that repository (the own repository's may leave `repo` out). */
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

/** Where a result's commit stands, in one word: the answer, with its reason after a colon. */
export function standsOf(result: JsonObject): string {
  const stands = objectOf(result.commit_stands);
  const reason = textOf(stands.reason);
  return reason === "" ? textOf(stands.answer) || "unset" : `${textOf(stands.answer)}:${reason}`;
}

/** Whether a pass of a check stands, in one word: the answer, with its reason after a colon. */
export function passOf(check: JsonObject): string {
  const pass = objectOf(check.pass_stands);
  const reason = textOf(pass.reason);
  return reason === "" ? textOf(pass.answer) : `${textOf(pass.answer)}:${reason}`;
}

const subjectsOf = (check: JsonObject) => objectsOf(objectOf(check.pass_stands).subjects);

// --- what a healthy read must answer ----------------------------------------------------------

/** What a default read of the main issue must answer, by the manifest rather than by another
 *  read: every check in the document's order; each `before_merge` check comparing with the ten
 *  open heads and the 196 merged ones, and naming exactly the ten as its subjects, by repository,
 *  number and commit; each check's pass where the manifest states it; each recorded result under
 *  its check, standing where the manifest says, and the retracted one carrying its retraction. */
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

/** What a read at one commit (`--at`, `?at=`) must answer: every check compares with that commit
 *  alone, and only the results at it stand at a basis. */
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

/** The second issue's one check, or undefined. */
function mergedOnlyCheck(answer: JsonValue, manifest: Manifest): JsonObject | undefined {
  return checksOfAnswer(answer).find((check) => check.block_id === manifest.merged_only.check);
}

/** What a healthy default read of the second issue must answer: the open head its discovery
 *  reveals is a subject, with no result there, so no pass stands, and the three merged heads are
 *  bases beside it; the result at the last merge's final head stands at it and the revealing one
 *  at another commit. */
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

/** What the repaired read of the second issue must answer while the discovery that would reveal
 *  its open head fails: the merged bases stay, the last merge's final head stays a subject with
 *  the pass recorded there, and the check's pass is not known for `read_failed`, never a pass of
 *  the merged-only comparison. */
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

// --- what a failed discovery must answer ------------------------------------------------------

/** How `failedDiscoveryProblems` reads one cell's answer. */
export interface FailedDiscoveryRule {
  /** The commits whose discovery failed. */
  readonly commits: ReadonlySet<string>;
  /** The repositories whose discoveries the cell's faults fail. */
  readonly repos: ReadonlySet<string>;
  /** The repository the main issue resolves to, which every recorded result that is not of a
   *  linked repository is of (manifest.own). */
  readonly own: string;
  /** The repository of each recorded result of a linked repository, by the result's id. */
  readonly linkedResults: ReadonlyMap<string, string>;
  /** The checks whose subjects the cell's faults may move (a CI-proved check whose runs a held
   *  installation refused), whose subjects are not held to the oracle's. */
  readonly freeSubjects: readonly string[];
  /** Whether a check that is no `before_merge` check may read not known too, where the faults
   *  reach its reads (an installation held for its rate limit). */
  readonly looseBranchChecks: boolean;
}

/** What the repaired read must answer where a discovery of a result's commit failed, beside the
 *  undelayed baseline's answer `oracle`: each result at such a commit reads `unknown` for
 *  `read_failed`; every other result of a check holding one that the oracle places at no basis
 *  reads the same; a result the oracle places at a basis stays there; each `before_merge` check
 *  reads its pass `unknown` for `read_failed`, whatever it read before, since the failed discovery
 *  could extend the heads it needs; and each subject the read still names keeps the oracle's
 *  answer for it. An `after_merge` or `default_branch` check is held by branchCheckProblems where
 *  the faults reach only discoveries (`rule.looseBranchChecks` false), and else may read its pass
 *  not known or answer as the oracle does. A result that reads `unknown` for `read_failed` names
 *  a repository (`commit_stands.repo`, which a client prints as the repository whose read did not
 *  answer) only where it is of a linked repository whose discovery the cell fails (`rule.repos`),
 *  and then names that repository: a result of a linked repository whose discoveries all
 *  answered, or of the own repository, names none (namingProblems). */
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

/** The problem with the repository a result that reads `unknown` for `read_failed` names, if
 *  any: it names its linked repository where that repository's discovery failed (`rule.repos`),
 *  and none where it is of the own repository or of a linked one whose discoveries all answered. */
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

/** What an `after_merge` or `default_branch` check must answer where the cell's faults reach only
 *  discoveries of result commits. Every issue of the fixture holds a known merge, so a failed
 *  discovery in a repository can change only that repository's merges: each result of a
 *  repository in `rule.repos` (the linked repository the manifest records it under, else
 *  `rule.own`) reads `unknown` for `read_failed`, naming its repository where it is linked and
 *  none where it is the own one (namingProblems), and every other result stands as the oracle's
 *  result of the same id does. The case of no known merge, where a failed discovery in any
 *  repository leaves every result and the pass unknown while the check keeps its bases, is held by
 *  the Go rows of `TestAFailedDiscoveryLeavesTheCheckNotKnown`, not by this proof.
 *
 *  The pass follows newestResultStands (packages/envoy/internal/dispatch/api/results_pass_stands.go),
 *  which reads the results that count newest first, in the order the answer lists them, and lets
 *  the first that is unknown or at a basis decide. A result counts as standingCommit there has it:
 *  no retraction stands against it, it is counted, and the check's words have not moved since it
 *  was recorded. Walking the answer's results that count, the first of a repository in
 *  `rule.repos` makes the pass `unknown` for `not_placed`, and the first the oracle reads at a
 *  basis or unknown makes it the oracle's pass; with neither, the oracle's pass stands. */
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

/** The checks of a read whose attribution of an open head failed, after the head's row was found:
 *  each `before_merge` check reads its pass not known for `read_failed`, never a pass that leaves
 *  the head out. */
export function unreadAttributionProblems(answer: JsonValue): string[] {
  return checksOfAnswer(answer)
    .filter((check) => check.when === "before_merge" && passOf(check) !== "unknown:read_failed")
    .map(
      (check) =>
        `${textOf(check.block_id)}: a pass stands ${passOf(check)}, want unknown:read_failed`
    );
}

// --- the words a client prints for a pass not known -------------------------------------------

/** The words the head's client prints for a check with heads whose pass is not known for
 *  `read_failed` (`passStandsText`, check-results.ts): the cause, then the heads Dispatch knows. */
export const headReadFailedWords =
  /A pass stands: not known, as a read Dispatch made did not answer, so a head may be missing; (\d+) of the (\d+) heads Dispatch knows read yes\./;
/** The words a released client that predates them prints for the same answer: the tally alone. */
const releasedTallyWords = /A pass stands: not known, as (\d+) of (\d+) heads read yes\./;
/** The phrases of the head's words that no released client's words hold. */
const headOnlyPhrases = ["so a head may be missing", "heads Dispatch knows read yes"] as const;

/** The block a check prints in the text of `dispatch results`: its head line, `- <id> (`, and
 *  every line under it up to the blank line before the next check, or "" where none is. */
export function checkBlockOf(text: string, id: string): string {
  return text.split("\n\n").find((block) => block.startsWith(`- ${id} (`)) ?? "";
}

/** The line of a check's block that says whether a pass of it stands, or "" where none does. */
export function passLineOf(text: string, id: string): string {
  return (
    checkBlockOf(text, id)
      .split("\n")
      .find((line) => line.includes("A pass stands:"))
      ?.trim() ?? ""
  );
}

/** How the words judges (headReadFailedWordsProblems, readFailedWordsProblems) read a cell's
 *  texts. */
export interface ReadFailedWordsRule {
  /** The check that must read unknown for `read_failed` with heads. */
  readonly check: string;
  /** The heads Dispatch knows of that check, each of which reads yes. */
  readonly heads: number;
  /** The linked repositories whose discoveries all answered. */
  readonly answered: readonly string[];
}

/** The checks the words judges read of `answer`: each `before_merge` check that reads its pass
 *  `unknown` for `read_failed` and names heads. */
function readFailedWithHeads(answer: JsonValue): JsonObject[] {
  return checksOfAnswer(answer).filter(
    (check) =>
      check.when === "before_merge" &&
      passOf(check) === "unknown:read_failed" &&
      subjectsOf(check).length > 0
  );
}

/** What the head's client prints, in the text of one `dispatch results` read, full or brief, for
 *  the answer of a read whose failed discovery leaves each `before_merge` check's pass not known:
 *  `answer` is that read's, and every such check of it that names heads (readFailedWithHeads)
 *  prints the cause first and counts the heads Dispatch knows, never the bare tally;
 *  `rule.check` is among them and reads `rule.heads` of the `rule.heads` heads; and the text
 *  names no repository of `rule.answered` as one whose read did not answer. */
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

/** What the two clients print, in the text of one `dispatch results` read each, for the answer of
 *  a read whose failed discovery leaves each `before_merge` check's pass not known: the head's
 *  client as headReadFailedWordsProblems holds it, and the released client its tally alone, with
 *  the head's counts, and none of the head's words. */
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

// --- GitHub requests --------------------------------------------------------------------------

/** `maxHistoryCommits` (delivery/intake.go): the most commits of a comparison a history read takes
 *  before it stops the history incomplete. A total at GitHub's cap of 10,000 stops it too
 *  (`githubCommitCap`, delivery/commit_history.go), so the most it reads whole is 9,999. */
export const maxHistoryCommits = 10_000;
/** The pages Dispatch reads of a route at most: a pull request's commits at GitHub's 3 pages, which
 *  hold the newest 250 commits it lists; a commit's pull requests at 10 pages, 30 a page; a
 *  history's compare up to `maxHistoryCommits` at the commits its page 1 holds; and
 *  `ciCheckRunPages` for a head's check runs (api/results_ci.go). */
const pageBounds: Readonly<Record<string, number>> = {
  check_runs: 100,
  commit_pulls: 10,
  compare_history: Math.ceil(maxHistoryCommits / comparePageCommits),
  pull_commits: 3,
};
/** `githubPageAttempts` (delivery/github_pages.go): the tries one page takes at most. */
const pageAttempts = 3;

/** The keys one read asked GitHub for more than once, and the requests past the page and retry
 *  bounds, from the fake's `routes` counts of that read alone (`KeyCounts` of fake-github.ts). */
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

/** The requests one read made about the open pull requests of the linked repositories
 *  (Manifest.targets.linked_heads), from the fake's `routes` counts of that read: a commit-pulls
 *  request of a head commit, and a read of the pull request or of its commit list. Each is the
 *  issue's head by its link whatever credit its row holds (delivery.AttributedHead.Proven), so the
 *  read neither reads its head commit's pull requests through nor reads it again. */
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

// --- server log lines --------------------------------------------------------------------------

/** One line of the server's log, read into its fields: a JSON line as it stands, and a line of
 *  log/slog's text handler (`time=… level=INFO msg="…" key=value …`) with each value as the
 *  text it holds, a quoted one unquoted. The server writes both: its default logger is the text
 *  handler, and its rate reading writes JSON (cmd/dispatch). */
export type LogFields = { readonly [key: string]: JsonValue };

const textField = /([A-Za-z0-9_.-]+)=("(?:[^"\\]|\\.)*"|\S*)/g;

/** One line read into its fields, or undefined for a line that is neither a JSON object nor a
 *  text handler's line naming its level. */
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
      // A Go quote JSON does not read, such as \x escapes: the text between the quotes as it is.
      fields[key] = raw.slice(1, -1);
    }
  }
  return typeof fields.level === "string" ? fields : undefined;
}

/** Every line of `text` that logFieldsOf reads, in order. */
export function logLinesOf(text: string): LogFields[] {
  return text
    .split("\n")
    .map(logFieldsOf)
    .filter((line): line is LogFields => line !== undefined);
}

/** Whether a line is at Info or above, which production keeps while it drops Debug. */
function atInfoOrAbove(line: LogFields): boolean {
  return /^(INFO|WARN|ERROR)/.test(textOf(line.level).toUpperCase());
}

/** A field of a line as a number, whether the handler wrote it as JSON's number or as text. */
export function fieldNumber(line: LogFields, name: string): number | null {
  const text = textOf(line[name]);
  return text === "" || Number.isNaN(Number(text)) ? null : Number(text);
}

/** Whether a line is a request line: the access log's message (accesslog.Message), matched whole,
 *  since another line's message starts with the same words. */
export function isRequestLine(line: LogFields): boolean {
  return line.msg === "dispatch: request";
}

// --- diagnostics -------------------------------------------------------------------------------

/** Delivery's line of a history read that met GitHub's rate limit, which names the pull request
 *  whose history it read and the limit's answer. */
export const historyRateLimitMessage =
  "dispatch delivery: a pull request's history read met a rate limit";

/** The server's names the diagnostics judges read a request's causes by, the one place they are
 *  written (docs/results-many-heads.md, "Diagnostics"). A results read's request line and each
 *  cause line it writes (api's resultsCauseMessage) carry the request's id as `log_id`. A cause
 *  line names the checks it served as `checks`, and a cause that rests on an earlier read names
 *  that read's id, moment and error. Delivery's line of a failed history read (its two
 *  `failedReadMessages`) names the read it is part of as `read_id`. */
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

/** The cause lines of the request `logId`: the cause message at Info or above with that log_id.
 *  A request with no id has none. */
export function causeLinesOf(lines: readonly LogFields[], logId: string): LogFields[] {
  if (logId === "") return [];
  return lines.filter(
    (line) =>
      line.msg === diagnosticFields.causeMessage &&
      atInfoOrAbove(line) &&
      textOf(line[diagnosticFields.logId]) === logId
  );
}

/** The block ids a cause line served: a JSON line's array, or the text handler's `[a b c]`. */
function causeChecksOf(line: LogFields): string[] {
  const checks = line[diagnosticFields.checks];
  if (Array.isArray(checks)) return checks.map(textOf);
  return textOf(checks)
    .replace(/^\[/, "")
    .replace(/\]$/, "")
    .split(" ")
    .filter((id) => id !== "");
}

/** The checks of an answer that rest on a not-known read, as the server's restsOnNotKnownRead
 *  counts them: the pass or a result's commit reads unknown, the CI or a subject's CI reads
 *  unread, or a subject of the pass reads unknown for read_failed, a check whose pass reads no
 *  beside such a subject among them. */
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

/** What the diagnostic of a planted read names: its repository (`repo`), the keys that name what
 *  it read there with their values (`commit`, `number`, `branch`, `merge`, or, for a read of the
 *  repository itself, which names no other key, its `dependency`), the status the planted fault
 *  answered, which the line's error names (`status 502`), and where one line must say it, that
 *  line's message (`message`). */
export interface DiagnosedTarget {
  readonly repo: string;
  readonly names: Readonly<
    Partial<Record<"branch" | "commit" | "dependency" | "merge" | "number", string>>
  >;
  readonly status?: number;
  readonly message?: string;
}

/** The lines of the request `logId` that can name a read it failed, each with its error: its
 *  cause lines, and Delivery's line of a history read of its own that failed. Where GitHub's rate
 *  limit is answered up, the cause line names the commit's pull-request read the limit failed,
 *  and Delivery's line names the pull request (`repo`, `number`) whose history read met it. */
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

/** Whether a line names `target`: its repository, each of its keys, the planted status in the
 *  line's error, and the target's message where it names one. */
function namesTarget(line: LogFields, target: DiagnosedTarget): boolean {
  return (
    textOf(line.repo) === target.repo &&
    Object.entries(target.names).every(([key, value]) => textOf(line[key]) === value) &&
    (target.status === undefined || textOf(line.error).includes(`status ${target.status}`)) &&
    (target.message === undefined || line.msg === target.message)
  );
}

function targetText(target: DiagnosedTarget): string {
  const names = Object.entries(target.names).map(([key, value]) => `${key}=${value}`);
  const status = target.status === undefined ? "" : ` and status ${target.status}`;
  const message = target.message === undefined ? "" : ` in a line "${target.message}"`;
  return `${target.repo} with ${names.join(", ")}${status}${message}`;
}

/** One read a diagnostics judge holds to its causes: its name in the cell, its request line's
 *  id, the checks its answer reads not known, what its planted failure names, and the id of the
 *  earlier read its causes rest on, where they rest on one. */
export interface DiagnosedRead {
  readonly name: string;
  readonly log_id: string;
  readonly not_known: readonly string[];
  readonly target?: DiagnosedTarget;
  readonly earlier?: string;
}

/** What a cause line that rests on an earlier read says of it beside its id: when it was made,
 *  no later than the line itself, and why it failed. */
function earlierReadProblems(line: LogFields): string[] {
  const { earlierAt, earlierError, earlierLogId } = diagnosticFields;
  const named = `the cause line with ${earlierLogId}=${textOf(line[earlierLogId])}`;
  const problems: string[] = [];
  const at = Date.parse(textOf(line[earlierAt]));
  const written = Date.parse(textOf(line.time));
  // Go's zero time, written for a read that kept no moment, parses before the epoch.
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

/** What each not-known answer of the reads must have written on its own request: a cause line
 *  whose checks hold each check it reads not known; a diagnostic line (diagnosticLinesOf) naming
 *  the planted failure's repository, keys and status; and, for a read whose causes rest on an
 *  earlier read, a cause line carrying that read's id, moment and error, and a line of the
 *  earlier read naming the same id as its log_id or read_id. No diagnostic line of one read names
 *  another read's failure, so two overlapping reads of two issues never cross. `lines` is the
 *  server's whole log. */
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

// --- a GitHub that never answers -------------------------------------------------------------

/** The dependencies a cause line names (api/results_causes.go), of the reads a results read makes
 *  of GitHub. */
export const dependencies = {
  checkRuns: "a head's check runs",
  commitPulls: "a commit's pull requests",
  defaultBranch: "the repository's default branch",
  history: "a pull request's history",
  holds: "a merge a commit holds",
  onBranch: "a commit on a branch",
  pull: "a pull request",
} as const;

/** The cause of each GitHub call a results read's deadline cut (api's stop, 40 s from the start
 *  of the read's wait for its results slot). */
export const githubDeadlineText = "the results read's GitHub deadline passed";
/** What a call that a bound of its own ended before the read's deadline fails with: the check
 *  runs' read at ciReadDeadline (10 s), and a read of one try at githubapp.RequestTimeout
 *  (20 s). */
export const ownDeadlineText = "deadline exceeded";

/** The longest a results read's request may take (its line's elapsed_ms): 10 s inside the
 *  client's 60 s. */
export const answerBoundMs = 50_000;

/** A request line's elapsed_ms held to answerBoundMs. */
export function answerBoundProblems(elapsedMs: number | null): string[] {
  if (elapsedMs === null) return ["its request line carries no elapsed_ms"];
  return elapsedMs > answerBoundMs
    ? [`its request took ${elapsedMs} ms (elapsed_ms), past ${answerBoundMs}`]
    : [];
}

/** Each of `checks` reads not known for read_failed, since the dependency GitHub never answered
 *  could change it: its pass, one of its results, one of its pass's subjects (where a head's
 *  check runs went unread, that head's subject reads so, beside the CI of the heads that
 *  answered), or its CI unread. */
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

/** A cause line a read of a GitHub that never answers one of its routes must write: the
 *  dependency, the repository and the other keys of the read GitHub never answered, and the
 *  texts one of which its error holds (the read's deadline, or a bound of the call's own). */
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

/** The cause lines of the request `logId`, of a read whose GitHub never answered a route: one
 *  names each of `causes` with an error holding one of its texts, and where the read made such
 *  calls one after another (`chained`, their dependencies), one of their lines holds
 *  githubDeadlineText, since the read's deadline cut the chain. */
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
      !named.some((line) => cause.errors.some((text) => textOf(line.error).includes(text)))
    ) {
      problems.push(
        `the cause line of ${hungCauseText(cause)} holds none of ${cause.errors.map((text) => `"${text}"`).join(", ")} in its error: ${textOf(named[0]?.error)}`
      );
    }
  }
  const cut = mine.some(
    (line) =>
      chained.includes(textOf(line.dependency)) && textOf(line.error).includes(githubDeadlineText)
  );
  if (chained.length > 0 && !cut) {
    problems.push(
      `no cause line of ${chained.join(" or ")} holds "${githubDeadlineText}": the read's deadline cut none of its calls one after another`
    );
  }
  return problems;
}

// --- the history read --------------------------------------------------------------------------

/** `resultsGitHubTimeout` (api/server_results_state.go): how long a results read's GitHub calls
 *  may run from the start of its wait for a results slot, its history reads among them. */
const historyDeadlineMs = 40_000;
/** What a history walk must leave of that deadline: a walk stopped at it is a failing answer, so
 *  the deadline is a guard with measured margin. */
const historyMarginMs = 10_000;
/** The line a history read the results history deadline stopped writes (api's
 *  historyStopMessage). */
export const historyStopMessage =
  "dispatch: a results read's history read stopped at the results history deadline";
/** The line a Delivery read whose attribution needed a history writes (delivery's
 *  historyReadMessage). */
export const historyReadMessage = "dispatch delivery: a pull request's history was read";

/** Each history read the results history deadline stopped, from its line. */
export function historyStopProblems(lines: readonly LogFields[]): string[] {
  return lines
    .filter((line) => line.msg === historyStopMessage)
    .map(
      (line) =>
        `a history read stopped at the results history deadline: ${textOf(line.repo)}#${textOf(line.number)} after ${textOf(line.calls)} calls with ${textOf(line.pages_left)} pages left`
    );
}

/** The control of a history the head walks side by side: a build that walks its pages one after
 *  another must meet the history deadline (a stop line in its log) or the client's bound, so a
 *  read of it that wrote no stop line and gave its client a whole answer (`answeredMs`, null
 *  where it gave none) shows nothing the head repairs. */
export function stopControlProblems(
  lines: readonly LogFields[],
  answeredMs: number | null
): string[] {
  if (historyStopProblems(lines).length > 0 || answeredMs === null) return [];
  return [
    `the build before wrote no line of a history read stopped at the history deadline and answered whole in ${answeredMs} ms`,
  ];
}

/** The peak of history compare pages in flight at once, held to `atLeast` and `atMost`. */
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

/** When a read's request started and ended (the proxy's record of its exchange) and when its last
 *  history call ended (the fake's log), each in milliseconds since the epoch. */
export interface HistoryTiming {
  readonly start: number | null;
  readonly end: number | null;
  readonly last_history_end: number | null;
}

/** A read whose history calls the fake served at a measured latency: the whole request ends
 *  inside the client's bound, and its last history page leaves `historyMarginMs` of the history
 *  deadline. */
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

/** The check `id` of an answer, or an empty one. */
export function checkOf(answer: JsonValue, id: string): JsonObject {
  return checksOfAnswer(answer).find((check) => check.block_id === id) ?? {};
}

/** Whether a check names pull request `pull` at its head among its bases and among its subjects. */
export function namesPullHead(
  check: JsonObject,
  pull: { readonly repo: string; readonly number: number; readonly head: string }
): { readonly basis: boolean; readonly subject: boolean } {
  return {
    basis: objectsOf(check.compared_with).some((basis) => isHead(basis, pull, pull.repo)),
    subject: subjectsOf(check).some((subject) => isHead(objectOf(subject.basis), pull, pull.repo)),
  };
}

/** A pull request's stored head row as a history cell reads it: the issue it credits ("" for
 *  none), its source, whether it is complete, and whether a whole read of its commits stored it
 *  (attribution_whole_read_at, which the prior build has no column for). */
export interface StoredHead {
  readonly issue: string;
  readonly source: string;
  readonly complete: boolean;
  readonly marked: boolean;
}

/** `attributionBackfillCalls` (delivery/reconcile.go): the GitHub calls one reconcile pass's
 *  attribution backfill may make. */
const attributionBackfillCalls = 120;

/** What the reconcile cell kept of its one pass over the sized pull request: its head row and
 *  delivery row after the pass, each Delivery history line of it in the order the server wrote
 *  them, and the fake's requests of it in the pass: its list pages, its compare pages and its
 *  reads of the pull request. */
export interface ReconcileEvidence {
  readonly head: StoredHead | null;
  readonly delivery: { readonly marked: boolean; readonly read: boolean } | null;
  readonly lines: readonly { readonly calls: number | null; readonly whole: boolean }[];
  readonly list_pages: number;
  readonly compare_pages: number;
  readonly pull_reads: number;
  /** The compare pages a whole read of its history walks. */
  readonly want_pages: number;
}

/** The first reconcile pass completes the sized pull request's head row and its delivery row
 *  whole. The head row's refresh writes its Delivery line with the 3 list pages and the compare's
 *  pages, beside the read of the pull request it makes itself, and the backfill row, which the
 *  refresh's memo answers, writes its line with no call, all within the pass's budget. */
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

/** `intakeHistoryWidth` (delivery): the compare pages after page 1 an intake's history read asks
 *  at once. */
export const intakeHistoryWidth = 2;
/** `intakeTuning.historyTimeout` (delivery/intake_tuning.go): the deadline of an intake's own
 *  history read, two thirds of its 60 s message timeout. */
export const intakeHistoryDeadlineMs = 40_000;

/** What the intake-width cell (9q) kept of the intake of a pull request of 9,999 commits, the most
 *  a history read reads whole, whose history calls the fake served at a measured latency: when the
 *  driver published its envelope, its head row after the intake and when a whole read marked it
 *  (attribution_whole_read_at), each moment in milliseconds since the epoch on the runner's clock,
 *  and the fake's counts since the envelope: the peak of compare pages in flight, the list and
 *  compare pages asked, and when the last history call of the pull request ended. */
export interface IntakeWidthEvidence {
  readonly number: number;
  readonly announced_ms: number;
  readonly complete: boolean;
  /** null where no whole read marked the row. */
  readonly whole_read_ms: number | null;
  readonly compare_peak: number;
  readonly list_pages: number;
  readonly compare_pages: number;
  /** The compare pages a whole read of its history walks. */
  readonly want_pages: number;
  readonly last_history_ms: number | null;
}

/** The intake reads the pull request's whole history, its 3 list pages and every compare page,
 *  asking at most intakeHistoryWidth compare pages at once, and stores its head row complete,
 *  marked by that whole read, before the intake's history deadline from the envelope. */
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

/** The control of the intake-width cell, the build before, must show the defect the head repairs:
 *  it asks the compare pages one at a time (a compare_history peak of 1, so a build that asked none
 *  or two at once shows nothing), its history read meets the intake's history deadline from the
 *  envelope (its last history call ends at or past it, or it asks fewer compare pages than a whole
 *  read walks), and the row has no whole read inside that deadline. */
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
  if (evidence.compare_pages < evidence.want_pages) return problems;
  const ended =
    last === null
      ? "no history call of it ended"
      : `its last history call ended ${last - announced} ms after the envelope, inside the intake's ${intakeHistoryDeadlineMs} ms history deadline`;
  problems.push(
    `#${number}: ${ended}, and the intake asked all ${evidence.want_pages} compare pages, so nothing shows that deadline stopped its history read`
  );
  return problems;
}

/** The rate reading's message (githubrate.Msg). */
export const rateReadingMessage = "github_rate_reading";

/** The rate reading takes its reading before the core reset `rule.withinMs` after the first core
 *  read the fake recorded, and counts at least `rule.historyCalls` calls of caller kind
 *  commit_history for the installation. */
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

/** The calls of caller kind `caller` /metrics counts in envoy_dispatch_github_requests_total, by
 *  installation. */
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

// --- the cold read at production's latency ----------------------------------------------------

/** `resultsReadCallCap` (api): the most GitHub calls one results computation keeps in flight. */
export const resultsReadCallCap = 32;
/** The least a cold read's statements must cost on average (its line's db_ms over db_calls), so
 *  the read is known to have run at production's database latency. */
export const coldReadStatementMs = 3.0;
/** The fewest commit-pulls calls a cold read must keep in flight at its peak: past half the cap,
 *  so a read held to the eight calls of the build before fails. */
const coldReadCommitPullsPeak = 17;

/** What a cold-read cell records of its read: its request line's elapsed_ms, db_calls, db_ms and
 *  github_calls, and the fake's peak in flight of each route (`*` for every route together). */
export interface ColdReadFigures {
  readonly elapsed_ms: number | null;
  readonly db_calls: number | null;
  readonly db_ms: number | null;
  readonly github_calls: number | null;
  readonly peak_in_flight: Readonly<Record<string, number>>;
}

/** The milliseconds a statement of the read cost on average, or null where its line counts no
 *  statement or no time. */
export function statementMsOf(figures: ColdReadFigures): number | null {
  const { db_calls: calls, db_ms: ms } = figures;
  return calls === null || ms === null || calls === 0 ? null : ms / calls;
}

/** A cold read of this build at production's latency: it ends inside answerBoundMs, its
 *  statements cost coldReadStatementMs or more each, its commit-pulls calls peak between
 *  coldReadCommitPullsPeak and resultsReadCallCap in flight, and its line counts its GitHub
 *  calls. */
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
  if (peak < coldReadCommitPullsPeak) {
    problems.push(
      `commit_pulls peaked at ${peak} in flight, want at least ${coldReadCommitPullsPeak}`
    );
  } else if (peak > resultsReadCallCap) {
    problems.push(`commit_pulls peaked at ${peak} in flight, past ${resultsReadCallCap}`);
  }
  if (figures.github_calls === null) problems.push("its request line carries no github_calls");
  return problems;
}

/** The prior build's cold read, the control: it shows the cell can fail when it ends past
 *  answerBoundMs, by its line's elapsed_ms, or by its client's wall time where the server wrote
 *  no line for it. */
export function coldReadControlProblems(figures: ColdReadFigures, wallMs: number): string[] {
  const took = figures.elapsed_ms ?? wallMs;
  return took > answerBoundMs
    ? []
    : [
        `the prior build's read ended in ${took} ms, inside the ${answerBoundMs} ms this build's is held to`,
      ];
}

/** What a cold read asked GitHub, by the fake's counts of it (`routes`): a branch compare of each
 *  commit of `compared`, the 48 the default_branch checks' results are at, and a commit list of
 *  each pull request of `listed` (`<repo>#<number>`), the rows a first read after a deploy reads
 *  again. */
export function coldReadRouteProblems(
  routes: JsonValue,
  want: { readonly compared: readonly string[]; readonly listed: readonly string[] }
): string[] {
  const problems: string[] = [];
  const compares = Object.keys(objectOf(objectOf(routes).compare));
  const uncompared = want.compared.filter((sha) => !compares.some((key) => key.includes(sha)));
  if (uncompared.length > 0) {
    problems.push(
      `${uncompared.length} of the ${want.compared.length} commits off the default branch were compared with no branch, ${uncompared.map((sha) => sha.slice(0, 12)).join(", ")}`
    );
  }
  const lists = objectOf(objectOf(routes).pull_commits);
  const unlisted = want.listed.filter((key) => lists[key] === undefined);
  if (unlisted.length > 0) {
    problems.push(
      `${unlisted.length} of the ${want.listed.length} pull requests credited by title had no commit list read, ${unlisted.join(", ")}`
    );
  }
  return problems;
}

// --- credentials ------------------------------------------------------------------------------

/** One row of the credential table: a credential class, the request it made, and what the
 *  server answered; the read-only row also carries the row counts before and after its read. */
export interface CredentialRow {
  readonly credential: string;
  readonly request: string;
  readonly status: number;
  readonly code: string;
  readonly counts_before?: Readonly<Record<string, number>>;
  readonly counts_after?: Readonly<Record<string, number>>;
}

/** What each credential row must answer, the status and the code where the row names one. */
export interface CredentialWant {
  readonly credential: string;
  readonly status: number;
  readonly code?: string;
}

/** The credential differential: each row the head answers as `want` says and as the base answers
 *  the same row, and the read-only token's read changes no row count at the head. */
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
