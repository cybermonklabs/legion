/**
 * The census of who runs a check, in two readings: `texts`, which reads the documents and plans
 * that still hold the old rule on who runs a check; and `rounds`, which reads each testing round
 * that started since a time and says which of the testing step's checks it has no run of. It
 * reads no prompt text.
 *
 * `--json` prints one object and nothing else.
 *
 * Exit 0: the run is complete and nothing is listed. Exit 1: the run is complete and holds rows
 * for a reader. Exit 3: UNKNOWN, with the reason — a list below its total, a text, page or
 * handoff that did not load, an issue Dispatch does not know, no issue or round at all, or an
 * error that stopped the run, such as Dispatch not configured, a write to `--out` that failed or
 * a time that does not parse. A run that enumerated nothing says so rather than reading clean,
 * and a source it could not read is a row of the report's `unknown`, never a bare error.
 */

import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { z } from "zod";
import type {
  Artifact,
  ArtifactText,
  CheckBlock,
  CheckResult,
  GraphEdge,
  GraphReferences,
  Handoff,
  HandoffSummary,
  IssueCheckResults,
  IssueDetails,
  IssueSummary,
} from "../../packages/contracts/src/dispatch-api";
import { MAX_ISSUE_PAGE_LIMIT } from "../../packages/contracts/src/dispatch-api";
import {
  dispatchToolSchema,
  dispatchToolSpecs,
  ISSUE_STATUSES,
} from "../../packages/contracts/src/dispatch-tools";
import { zodSchemaApi } from "../../packages/contracts/src/tool-schema";
import { parseCommand } from "../../packages/envoy-client/src/dispatch-command";
import {
  DISPATCH_TOOL_DEADLINE_MS,
  DispatchClient,
} from "../../packages/envoy-client/src/dispatch-http";
import { parseDispatchRef } from "../../packages/envoy-client/src/dispatch-owner";
import {
  type DispatchConfig,
  date,
  dispatchConfig,
  eachIssue,
  fetchIssueEvents,
  get,
} from "./census-dispatch.ts";

/** The two statuses whose texts the first reading leaves: a closed issue's document keeps its
 *  rule, and an issue in `retro` starts no testing round until its work goes back to testing. */
const LEFT_STATUSES = ["done", "retro"] as const;
const OPEN_STATUSES = ISSUE_STATUSES.filter(
  (status) => !(LEFT_STATUSES as readonly string[]).includes(status)
);

const VERIFICATION_SLUG = "verification-md";
const PLAN_SLUG = "plan-md";

/**
 * One listed row. Each mode fills the members of its own reading, so one shape carries the whole
 * report: `texts` names the issue, the document, its version and token, the match and its
 * paragraph; `rounds` names the round, its head and session, the check, its words and the step of
 * the census that lists it.
 */
export interface CensusRow {
  readonly issue: string;
  readonly document?: string;
  readonly version?: number | null;
  readonly token?: string;
  /** Which matcher found it: `p1` to `p6`, `old-rule`, `ci-recording`. */
  readonly rules?: string[];
  readonly match?: string;
  readonly paragraph?: string;
  readonly round?: number;
  readonly head?: string;
  readonly session?: string;
  readonly check?: string;
  readonly words?: string;
  /** The step of `rounds` that lists it: `jobs`, the check against the jobs of an ordinary pull
   *  request at the round's head, or `run`, the round session's own run of it at the head. */
  readonly step?: "jobs" | "run";
  readonly reason?: string;
  readonly detail?: string;
}

/** What the run could not read. A row here means the run is not complete, whatever else it found. */
export interface CensusUnknown {
  readonly issue: string;
  readonly what: string;
  readonly reason: string;
}

/** A text the run did not read, with why: its issue is done, or in `retro`. */
export interface CensusNotRead {
  readonly issue: string;
  readonly reason: string;
}

/** A check a round leaves out, with the reason and what shows it. */
export interface CensusExcluded {
  readonly issue: string;
  readonly round: number;
  readonly check: string;
  readonly reason: string;
  readonly detail?: string;
}

/** A check a job of an ordinary pull request proves at the round's head: CI's, not the round's. */
export interface CensusCICheck {
  readonly issue: string;
  readonly round: number;
  readonly check: string;
  readonly job: string;
  readonly command: string;
}

export interface CensusReport {
  readonly mode: "texts" | "rounds";
  /** Whether every read the mode names answered. False where `unknown` holds a row. */
  readonly complete: boolean;
  readonly rows: CensusRow[];
  readonly unknown: CensusUnknown[];
  readonly read?: { readonly issues: number; readonly texts: number };
  readonly notRead?: CensusNotRead[];
  readonly excluded?: CensusExcluded[];
  readonly ci?: CensusCICheck[];
  /** A job or step a label, another event or the merge queue gates: no proof on an ordinary
   *  pull request. */
  readonly gated?: { readonly job: string; readonly gate: string }[];
  /** A job or step whose condition is false: it never runs, so it proves nothing. */
  readonly disabled?: { readonly job: string; readonly condition: string }[];
  /** Each result the run took whose actor does not carry `proven`. */
  readonly unproven?: string[];
  readonly issues?: string[];
}

// ---------------------------------------------------------------------------
// The matchers

/** The six fixed wordings of the old rule, p1 to p6. Each is matched as a fixed string over the
 *  flattened text, so bold marks and a line break inside it hide none of them. */
const FIXED: readonly (readonly [string, string])[] = [
  ["p1", "The tester repeats no check"],
  ["p2", "the tester does not repeat what CI or the implementer already ran"],
  ["p3", "does not run again a check that holds a current result"],
  ["p4", "No role repeats another role's check"],
  [
    "p5",
    "Each check is recorded once at a head, by the implementer, unless the check names another role",
  ],
  ["p6", "records a check from the CI run at the head"],
];

/** A pattern that matches nothing, for a run whose matchers are broken on purpose. */
const NEVER = /(?!x)x/;

/** The old rule in other words, and the rule that a role records a check from a CI run, in other
 *  words. */
export const DEFAULT_PATTERNS = {
  old: /records? (?:each|every) check once|(?:each|every) check is recorded once|recorded once,? at|tester (?:does not|doesn't|never|need not|will not) (?:run|re-?run|repeat)|repeats? no check|implementer records (?:each|every) check|no role (?:repeats|re-?runs)|(?:each|every) check (?:is )?(?:run|recorded) (?:only )?by the implementer|runs once at (?:that|the) head|(?:does not|doesn't|never) (?:run|re-?run) (?:it |a check |the row )?again/i,
  cirec:
    /record\w*[^.]{0,60}?from (?:the |a |CI's |its )?(?:CI|GitHub)(?:'s)? (?:run|job|check run)|record\w*[^.]{0,40}?(?:result|check)[^.]{0,40}?from (?:the |a )?CI run/i,
} as const;

/** The clauses that give a rule to one named check, `id`: the object of a verb of the old rule
 *  ("does not run c13 again"), the subject of that verb's passive ("c13 is not run again"), or the
 *  subject of a one-run rule ("c13 runs once at the head"). The id may stand in backticks, after
 *  `the`, and with its own noun (`check c13`, `the c13 check`). */
function oneCheckClauses(id: string): RegExp[] {
  const ref = `(?<![\\w-])(?:the\\s+)?(?:check\\s+)?\`?${escaped(id)}\`?(?![\\w-])(?:\\s+check\\b)?`;
  return [
    new RegExp(
      `\\b(?:does not|doesn't|do not|don't|never|need not|will not|won't|must not)\\s+(?:run|re-?run|repeat)\\s+${ref}\\s+again\\b`,
      "i"
    ),
    new RegExp(`${ref}\\s+is\\s+(?:not|never)\\s+(?:run|re-?run|repeated)\\s+again\\b`, "i"),
    new RegExp(
      `${ref}\\s+(?:runs|is\\s+run)\\s+(?:only\\s+)?once(?:,?\\s+at\\s+(?:the|that|each)\\s+head)?\\b`,
      "i"
    ),
  ];
}

/** What may follow such a clause in its sentence: nothing, a new clause after a colon or a dash,
 *  a reason (`because`, `since`, `as`, `so`), or who runs the check (`by the implementer`).
 *  Anything else, a comma and a list or an `or` among them, may add to what the rule covers. */
const CLAUSE_END = /^(?:[.!?]?$|\s*[:—–]|\s+-\s|,?\s+(?:because|since|as|so|by)\b)/i;

/** Words in the rest of such a sentence that can carry its rule past the one named check: a check
 *  noun, a quantifier, a plural or indefinite pronoun, an example or an additive marker. */
const BEYOND_ONE_CHECK =
  /\bchecks?\b|\b(?:any|anything|each|every|everything|all|other|others|rest|same|both|either|neither|nor|none|too|also|them|they|those|these)\b|\binclud\w*|\bsuch as\b|\bfor example\b|\be\.g\.|\blike\b|\bamong\b|\bas well\b/i;

/**
 * Whether a sentence's rule is on one of the document's own checks alone, as the census can show
 * it rather than infer it: the sentence names exactly one of the document's checks, that check is
 * what the rule's verb acts on in one of `oneCheckClauses`, the clause ends its sentence or a
 * clause of it (`CLAUSE_END`), and the rest of the sentence holds no other rule of the two
 * patterns and no word that can carry the rule past that check (`BEYOND_ONE_CHECK`). Every other
 * sentence is listed for a reader.
 */
function ruleOnOneOwnCheck(
  sentence: string,
  ownChecks: ReadonlySet<string>,
  patterns: { readonly old: RegExp; readonly cirec: RegExp }
): boolean {
  const named = [...ownChecks].filter((id) => namesCheck(sentence, new Set([id])));
  const [id] = named;
  if (named.length !== 1 || id === undefined) return false;
  for (const clause of oneCheckClauses(id)) {
    const found = clause.exec(sentence);
    if (found === null) continue;
    const after = sentence.slice(found.index + found[0].length);
    if (!CLAUSE_END.test(after)) continue;
    const rest = `${sentence.slice(0, found.index)} ${after}`;
    if (BEYOND_ONE_CHECK.test(rest) || patterns.old.test(rest) || patterns.cirec.test(rest)) {
      continue;
    }
    return true;
  }
  return false;
}

/** A plan line that gives a check one run at a head. */
const ONCE = /\bonce,? at (?:the|that|each) head|\bits only run\b|\bruns? once\b|\bonly once\b/i;

/** A check's words that name the tester, and words that give its run to another runner: a role,
 *  a person or an operator. A check that names no tester and gives its run to another runner is
 *  not the round's. */
const TESTER = /\btesters?\b|\btester's\b/i;
const ROLE =
  "(?:the\\s+)?(?:implementer|architect|reviewer|merger|planner|a\\s+person|owner|an?\\s+operator|controller|author)";
const RUNNER = new RegExp(
  `runner\\s*:\\s*${ROLE}|run by ${ROLE}|${ROLE}(?:\\s+or\\s+${ROLE})?\\s+(?:runs|records|reads|makes|walks|starts)\\s+(?:it|this|the\\s+check)\\b`,
  "i"
);

/** A reading that carries an earlier run rather than reporting one at this head. */
const CARRIED = /carried from\s+(\S+)/i;

/** Text as the matchers read it: bold marks gone, every run of whitespace one space, so a wording
 *  broken across lines or emphasised inside is the same string. */
function flat(text: string): string {
  return text.replace(/\*\*|\s+/g, (match) => (match === "**" ? "" : " ")).trim();
}

function paragraphsOf(markdown: string): string[] {
  return markdown
    .split(/\n\s*\n/)
    .map(flat)
    .filter((paragraph) => paragraph !== "");
}

function sentencesOf(paragraph: string): string[] {
  return paragraph.split(/(?<=[.;])\s+/);
}

function escaped(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** Whether a text names one of `ids` as a word of its own. */
function namesCheck(text: string, ids: ReadonlySet<string>): boolean {
  for (const id of ids) {
    if (new RegExp(`(^|[^\\w-])${escaped(id)}([^\\w-]|$)`).test(text)) return true;
  }
  return false;
}

/** The ids of the checks a document declares, which its own paragraphs may narrow. */
function checkIdsOf(markdown: string): Set<string> {
  const ids = new Set<string>();
  for (const match of markdown.matchAll(/:::check\{#([^\s}]+)/g)) {
    if (match[1] !== undefined) ids.add(match[1]);
  }
  return ids;
}

export interface TextMatch {
  readonly rules: string[];
  readonly match: string;
  readonly paragraph: string;
}

/**
 * Each sentence of a text that holds the old rule: first the fixed strings p1 to p6, then the two
 * patterns over the sentences that hold none of them. A pattern hit whose rule is on one of the
 * document's own checks alone (`ruleOnOneOwnCheck`) is the owner's narrower rule for that check,
 * and is not listed; every other hit is listed, among them one that names an own check as an
 * example of a wider rule, or more than one own check.
 */
export function matchesIn(
  markdown: string,
  ownChecks: ReadonlySet<string>,
  patterns: { readonly old: RegExp; readonly cirec: RegExp }
): TextMatch[] {
  const found: TextMatch[] = [];
  for (const paragraph of paragraphsOf(markdown)) {
    for (const sentence of sentencesOf(paragraph)) {
      const fixed = FIXED.filter(([, wording]) =>
        sentence.toLowerCase().includes(wording.toLowerCase())
      );
      if (fixed.length > 0) {
        const [, first] = fixed[0] as readonly [string, string];
        const at = sentence.toLowerCase().indexOf(first.toLowerCase());
        found.push({
          rules: fixed.map(([id]) => id),
          match: sentence.slice(at, at + first.length),
          paragraph,
        });
        continue;
      }
      const old = patterns.old.exec(sentence);
      const cirec = patterns.cirec.exec(sentence);
      if (old === null && cirec === null) continue;
      if (ruleOnOneOwnCheck(sentence, ownChecks, patterns)) continue;
      found.push({
        rules: [...(old === null ? [] : ["old-rule"]), ...(cirec === null ? [] : ["ci-recording"])],
        match: (old ?? cirec)?.[0] ?? sentence,
        paragraph,
      });
    }
  }
  return found;
}

/**
 * Each line of a plan that names a check and gives it one run at a head: a table row whose first
 * cell is the id, or a paragraph, flagged where it holds a one-run wording, or where it is a row
 * `The same` under a first row that does.
 */
export function oneRunLines(markdown: string, id: string): string[] {
  const named = new Set([id]);
  const flagged: string[] = [];
  let firstRowRuns: boolean | null = false;
  for (const line of markdown.split("\n")) {
    if (line.startsWith("| ---")) {
      firstRowRuns = null;
      continue;
    }
    if (line.startsWith("|") && firstRowRuns === null) firstRowRuns = ONCE.test(line);
    else if (!line.startsWith("|")) firstRowRuns = false;
    if (!namesCheck(line, named)) continue;
    if (line.startsWith("|")) {
      const cells = (line.replace(/^\||\|$/g, "").split("|")[0] ?? "")
        .split(",")
        .map((cell) => cell.trim().replace(/`/g, ""));
      if (!cells.includes(id)) continue;
      const same = line.trimEnd().replace(/\|$/, "").trimEnd().endsWith("The same");
      if (ONCE.test(line) || (same && firstRowRuns === true)) flagged.push(flat(line));
      continue;
    }
    if (ONCE.test(line)) flagged.push(flat(line));
  }
  return flagged;
}

// ---------------------------------------------------------------------------
// The reads of Dispatch

function why(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

type DocumentRow = Pick<Artifact, "slug" | "name"> & { readonly role?: string };
type IssueRead = Pick<IssueDetails, "key" | "status"> & {
  readonly artifacts?: readonly DocumentRow[] | null;
};
type IssueKeyRow = Pick<IssueSummary, "key">;
interface IssuePage {
  readonly issues: IssueKeyRow[] | null;
  readonly total: number;
}

/** An event as `rounds` takes it: its place in the issue's order, its time, and the status an
 *  `issue.*` event carries. A history older than a field carries none, so each is read as
 *  optional. */
interface RecordedEvent {
  readonly seq: number;
  readonly created_at: string;
  readonly type: string;
  readonly payload?: { readonly status?: string };
}

/** One status's listing: its unique issues, the total the listing reports, and how many rows
 *  repeated an issue already read. */
interface StatusListing {
  readonly keys: string[];
  readonly total: number;
  readonly repeated: number;
}

/**
 * Every issue of one status, page by page, with the total the listing reports and how many rows
 * repeated an issue already read. The walk ends at the total, at an empty page, or at a page that
 * adds no new issue, so a listing that repeats itself ends the walk short rather than forever; its
 * caller then holds the unique count against the total.
 */
async function issuesOfStatus(
  config: DispatchConfig,
  project: string,
  status: string,
  onePageOf?: number
): Promise<StatusListing> {
  const seen = new Set<string>();
  const limit = onePageOf ?? MAX_ISSUE_PAGE_LIMIT;
  let repeated = 0;
  let offset = 0;
  while (true) {
    const page = await get<IssuePage>(
      config,
      `/api/v1/issues?project=${encodeURIComponent(project)}&status=${encodeURIComponent(status)}` +
        `&limit=${limit}&offset=${offset}`
    );
    const rows = page.issues ?? [];
    const before = seen.size;
    for (const row of rows) {
      if (seen.has(row.key)) repeated += 1;
      else seen.add(row.key);
    }
    offset += rows.length;
    const added = seen.size - before;
    if (onePageOf !== undefined || added === 0 || seen.size >= page.total) {
      return { keys: [...seen], total: page.total, repeated };
    }
  }
}

async function issueRead(config: DispatchConfig, issue: string): Promise<IssueRead> {
  return get<IssueRead>(config, `/api/v1/issues/${encodeURIComponent(issue)}`);
}

async function documentText(
  config: DispatchConfig,
  issue: string,
  slug: string
): Promise<ArtifactText> {
  return get<ArtifactText>(
    config,
    `/api/v1/issues/${encodeURIComponent(issue)}/artifacts/${encodeURIComponent(slug)}/text`
  );
}

/** The document a reference edge names: an artifact node is its own document, and a block node is
 *  the document it belongs to. Any other edge names no document. */
function documentOfEdge(edge: GraphEdge): { issue: string; slug: string } | undefined {
  const { node } = edge;
  const reference = node.kind === "artifact" ? node.ref : node.document;
  if (reference === undefined) return undefined;
  const parsed = parseDispatchRef(reference);
  if (parsed === null || parsed.kind !== "artifact" || parsed.owner.kind !== "issue") {
    return undefined;
  }
  return { issue: parsed.owner.issue, slug: parsed.id };
}

// ---------------------------------------------------------------------------
// `texts`

interface TextsOptions {
  readonly mode: "texts";
  readonly project: string;
  readonly keysPath?: string;
  readonly referencedBy?: string;
  readonly onePageOf?: number;
  readonly breakPatterns: boolean;
  readonly json: boolean;
}

/** What one issue's texts are read for: the slugs this run wants of it. */
interface TextWork {
  readonly issue: string;
  readonly slugs: Set<string>;
}

function wants(work: Map<string, TextWork>, issue: string, slug: string): void {
  const held = work.get(issue);
  if (held === undefined) work.set(issue, { issue, slugs: new Set([slug]) });
  else held.slugs.add(slug);
}

/** The document of an issue's list under a slug: the slug itself, else the document whose role is
 *  the one that slug names. A list that names neither has no such document. */
function documentNamed(issue: IssueRead, slug: string): DocumentRow | undefined {
  const documents = issue.artifacts ?? [];
  const bySlug = documents.find((document) => document.slug === slug);
  if (bySlug !== undefined) return bySlug;
  const role =
    slug === VERIFICATION_SLUG ? "verification" : slug === PLAN_SLUG ? "plan" : undefined;
  return role === undefined ? undefined : documents.find((document) => document.role === role);
}

/** The first source: each document the comment's Referenced by list names, by issue and slug. */
async function referencedDocuments(
  config: DispatchConfig,
  reference: string,
  unknown: CensusUnknown[]
): Promise<{ issue: string; slug: string }[]> {
  let edges: GraphEdge[];
  try {
    const references = await get<Pick<GraphReferences, "edges">>(
      config,
      `/api/v1/references?to=${encodeURIComponent(reference)}`
    );
    edges = references.edges ?? [];
  } catch (error) {
    unknown.push({ issue: "", what: reference, reason: why(error) });
    return [];
  }
  const documents = new Map<string, { issue: string; slug: string }>();
  for (const edge of edges) {
    const document = documentOfEdge(edge);
    if (document !== undefined) documents.set(`${document.issue}/${document.slug}`, document);
  }
  if (documents.size === 0) {
    unknown.push({
      issue: "",
      what: reference,
      reason: `its Referenced by list of ${edges.length} edge(s) named no document`,
    });
  }
  return [...documents.values()];
}

/** The second source: each issue of the project neither done nor in `retro`, every page of each
 *  status, with the unique issues held against each status's total. */
async function openIssues(
  config: DispatchConfig,
  options: TextsOptions,
  unknown: CensusUnknown[]
): Promise<string[]> {
  const keys: string[] = [];
  for (const status of OPEN_STATUSES) {
    const what = `the ${status} listing of ${options.project}`;
    let listing: StatusListing;
    try {
      listing = await issuesOfStatus(config, options.project, status, options.onePageOf);
    } catch (error) {
      unknown.push({ issue: "", what, reason: why(error) });
      continue;
    }
    if (listing.keys.length < listing.total) {
      const repeated =
        listing.repeated === 0 ? "" : `; ${listing.repeated} row(s) repeated an issue already read`;
      unknown.push({
        issue: "",
        what,
        reason: `it holds ${listing.keys.length} of ${listing.total} issues${repeated}`,
      });
    }
    keys.push(...listing.keys);
  }
  return keys;
}

async function runTexts(config: DispatchConfig, options: TextsOptions): Promise<CensusReport> {
  const rows: CensusRow[] = [];
  const unknown: CensusUnknown[] = [];
  const notRead: CensusNotRead[] = [];
  const patterns = options.breakPatterns ? { old: NEVER, cirec: NEVER } : DEFAULT_PATTERNS;
  const work = new Map<string, TextWork>();

  if (options.keysPath === undefined) {
    const reference = options.referencedBy;
    if (reference === undefined) {
      throw new Error("texts without --keys needs --referenced-by");
    }
    for (const document of await referencedDocuments(config, reference, unknown)) {
      wants(work, document.issue, document.slug);
      wants(work, document.issue, PLAN_SLUG);
    }
    for (const key of await openIssues(config, options, unknown)) {
      wants(work, key, VERIFICATION_SLUG);
    }
  } else {
    let listed: string[] = [];
    try {
      listed = (await readFile(options.keysPath, "utf8"))
        .split("\n")
        .map((line) => line.trim())
        .filter((line) => line !== "" && !line.startsWith("#"));
    } catch (error) {
      unknown.push({ issue: "", what: options.keysPath, reason: why(error) });
    }
    for (const key of listed) {
      wants(work, key, VERIFICATION_SLUG);
      wants(work, key, PLAN_SLUG);
    }
  }

  const keys = [...work.keys()].sort();
  let issuesRead = 0;
  let textsRead = 0;

  const readIssue = async (key: string): Promise<void> => {
    const wanted = work.get(key);
    if (wanted === undefined) return;
    let issue: IssueRead;
    try {
      issue = await issueRead(config, key);
    } catch (error) {
      unknown.push({ issue: key, what: "the issue", reason: why(error) });
      return;
    }
    issuesRead += 1;
    // A listed issue is read whether it is done or not; the two sources of a whole run leave a
    // done or `retro` issue's texts, and the report names it.
    if (
      options.keysPath === undefined &&
      (LEFT_STATUSES as readonly string[]).includes(issue.status)
    ) {
      notRead.push({ issue: key, reason: issue.status });
      return;
    }
    for (const slug of [...wanted.slugs].sort()) {
      const named = documentNamed(issue, slug);
      // A document the issue's list does not name counts as read, with no checks.
      if (named === undefined) continue;
      let text: ArtifactText;
      try {
        text = await documentText(config, key, named.slug);
      } catch (error) {
        unknown.push({ issue: key, what: named.slug, reason: why(error) });
        continue;
      }
      textsRead += 1;
      for (const found of matchesIn(text.markdown, checkIdsOf(text.markdown), patterns)) {
        rows.push({
          issue: key,
          document: named.slug,
          version: text.version,
          token: text.token,
          ...found,
        });
      }
    }
  };

  await eachIssue(keys, readIssue);
  if (keys.length === 0) {
    unknown.push({ issue: "", what: "the list of issues", reason: "it holds no issue" });
  }
  rows.sort((left, right) => left.issue.localeCompare(right.issue));
  notRead.sort((left, right) => left.issue.localeCompare(right.issue));
  return {
    mode: "texts",
    complete: unknown.length === 0,
    rows,
    unknown,
    read: { issues: issuesRead, texts: textsRead },
    notRead,
  };
}

// ---------------------------------------------------------------------------
// The reads of the checkout

interface GitRun {
  readonly exitCode: number;
  readonly stdout: string;
  readonly stderr: string;
}

function git(repo: string, args: readonly string[]): GitRun {
  const run = Bun.spawnSync(["git", "-C", repo, ...args], { stdout: "pipe", stderr: "pipe" });
  return {
    exitCode: run.exitCode,
    stdout: run.stdout.toString(),
    stderr: run.stderr.toString(),
  };
}

/** A command as the comparison reads it: every run of whitespace one space. */
function command(text: string): string {
  return text.replace(/\s+/g, " ").trim();
}

/** A word of a shell script: its text as written, and what a shell passes its program for it. */
interface ShellWord {
  readonly raw: string;
  readonly value: string;
}

/** A shell script as the census reads it. */
interface ShellScript {
  /** Its commands, each the words of one. */
  readonly commands: readonly (readonly ShellWord[])[];
  /** The first thing in it, in reading order, that one simple command cannot hold, as
   *  `syntaxOf` names it. */
  readonly beyond?: string;
}

/**
 * A shell script, read once as a shell reads it: split into commands at each unquoted newline,
 * `;`, `&&`, `||` and `|`, and each command into words at unquoted spaces and tabs. Single
 * quotes, double quotes and backslashes are taken out at their boundaries, a line continuation
 * joins its two lines, and a comment runs from a `#` that starts a word to the end of its line.
 * The same pass notes the first thing a simple command cannot hold: an operator, a second line,
 * a comment, an unclosed quote, a backslash at the end, a `$` or backtick inside double quotes,
 * or any other character outside quotes but the plain ones.
 */
function readShell(script: string): ShellScript {
  const commands: ShellWord[][] = [];
  let words: ShellWord[] = [];
  let raw = "";
  let value: string | undefined;
  let beyond: string | undefined;
  const note = (what: string): void => {
    beyond ??= what;
  };
  const add = (written: string, passed: string): void => {
    raw += written;
    value = (value ?? "") + passed;
  };
  const endWord = (): void => {
    if (value !== undefined) words.push({ raw, value });
    raw = "";
    value = undefined;
  };
  const endCommand = (): void => {
    endWord();
    if (words.length > 0) commands.push(words);
    words = [];
  };
  for (let at = 0; at < script.length; at++) {
    const character = script[at] as string;
    const pair = script.slice(at, at + 2);
    if (character === " " || character === "\t") {
      endWord();
    } else if (character === "\\") {
      const next = script[at + 1];
      if (next === undefined) {
        note(`a backslash at its end, ${JSON.stringify("\\")}`);
        add(character, character);
      } else if (next === "\n" || script.slice(at + 1, at + 3) === "\r\n") {
        at += next === "\n" ? 1 : 2;
      } else {
        at++;
        add(`\\${next}`, next);
      }
    } else if (character === "'") {
      const end = script.indexOf("'", at + 1);
      if (end === -1) note(`an unclosed quote, ${JSON.stringify("'")}`);
      const close = end === -1 ? script.length : end;
      add(script.slice(at, close + 1), script.slice(at + 1, close));
      at = close;
    } else if (character === '"') {
      const start = at;
      let quoted = "";
      for (at++; at < script.length && script[at] !== '"'; at++) {
        const inner = script[at] as string;
        const next = script[at + 1];
        if (inner === "$" || inner === "`") note(syntaxOf(inner));
        if (inner === "\\" && next !== undefined && '$`"\\\n'.includes(next)) {
          at++;
          if (next !== "\n") quoted += next;
        } else {
          quoted += inner;
        }
      }
      if (at >= script.length) note(`an unclosed quote, ${JSON.stringify('"')}`);
      add(script.slice(start, at + 1), quoted);
    } else if (character === "#" && value === undefined) {
      note(syntaxOf(character));
      const end = script.indexOf("\n", at);
      at = (end === -1 ? script.length : end) - 1;
    } else if (pair === "&&" || pair === "||") {
      note(syntaxOf(character));
      endCommand();
      at++;
    } else if (character === "\n" || character === ";" || character === "|") {
      note(syntaxOf(character));
      endCommand();
    } else {
      if (!PLAIN.test(character)) note(syntaxOf(character));
      add(character, character);
    }
  }
  endCommand();
  return { commands, ...(beyond === undefined ? {} : { beyond }) };
}

/** A word that sets a variable for the command after it, `NAME=value`. */
const ASSIGNMENT = /^[A-Za-z_][A-Za-z0-9_]*=/;

/**
 * The commands a shell script names, each the words a shell passes its program, as `readShell`
 * reads them, with any leading `NAME=value` assignments left out. A command quoted inside
 * another, as `echo 'bun test x'` holds one, is a word of that other command. A command named
 * here may never run (`false && cmd`); this only finds the steps that name a check's command, and
 * `proofDoubts` judges them.
 */
export function commandsOf(script: string): string[][] {
  return readShell(script).commands.flatMap((words) => {
    const named = words.findIndex((word) => !ASSIGNMENT.test(word.raw));
    return named === -1 ? [] : [words.slice(named).map((word) => word.value)];
  });
}

/** Whether a step's commands name a check's commands, in order: each word for word, the last one
 *  with arguments of its own after it (a redirection, a reporter). It finds the steps that name a
 *  check's command, and proves nothing: `proofDoubts` says whether such a step is CI's proof. */
function namesCommand(
  named: readonly (readonly string[])[],
  wanted: readonly (readonly string[])[]
): boolean {
  if (wanted.length === 0) return false;
  for (let start = 0; start + wanted.length <= named.length; start++) {
    const matches = wanted.every((part, offset) => {
      const step = named[start + offset] as readonly string[];
      const sized =
        offset === wanted.length - 1 ? step.length >= part.length : step.length === part.length;
      return sized && part.every((word, at) => step[at] === word);
    });
    if (matches) return true;
  }
  return false;
}

/** A script as a reason shows it: line continuations joined, each line's runs of whitespace one
 *  space, blank lines left out. */
function scriptLines(script: string): string {
  return script
    .replace(/\\\r?\n/g, " ")
    .split(/\r?\n/)
    .map(command)
    .filter((line) => line !== "")
    .join("\n");
}

/** The characters a shell takes as themselves outside quotes: the ones `dispatch` writes bare. */
const PLAIN = /^[A-Za-z0-9_./:@%+=,-]$/;

/** What each other character outside quotes, and `$` or a backtick inside double quotes, is to
 *  a shell. */
const SHELL_SYNTAX: Record<string, string> = {
  "\n": "a second line",
  ";": "a shell operator",
  "&": "a shell operator",
  "|": "a shell operator",
  "<": "a redirection",
  ">": "a redirection",
  "(": "a group",
  ")": "a group",
  "{": "a brace",
  "}": "a brace",
  $: "a $ expansion",
  "`": "a backtick",
  "*": "a glob",
  "?": "a glob",
  "[": "a glob",
  "]": "a glob",
  "#": "a comment",
  "~": "a tilde",
  "!": "a !",
};

function syntaxOf(character: string): string {
  const name = SHELL_SYNTAX[character] ?? "a character the census does not read as plain text";
  return `${name}, ${JSON.stringify(character)}`;
}

/** What a script that is one simple command passes to its program, or what in it the census
 *  cannot read as part of one. */
type SimpleCommand = { readonly words: string[] } | { readonly cannot: string };

/**
 * The words a script that is one simple command passes to its program, as `readShell` reads
 * them. Any other script is what the census cannot read in it: a second line, an operator, a
 * redirection, a group or brace, a comment, an unclosed quote, a `$` expansion or `${{ }}`
 * expression, a backtick, a glob, a tilde, a `!`, or any character outside quotes but the plain
 * ones.
 */
export function simpleCommandOf(script: string): SimpleCommand {
  const read = readShell(script.trim());
  if (read.beyond !== undefined) return { cannot: read.beyond };
  const [only] = read.commands;
  return only === undefined ? { cannot: "no command" } : { words: only.map((word) => word.value) };
}

/**
 * Why a step that names a check's command is not CI's proof of the check, or nothing where it is.
 * The check's `run` must be one simple command (`simpleCommandOf`): one that is not — an
 * operator, a conditional, an earlier command — is proved by no step, even a step that runs the
 * same script, since its test may never run or its failure may not fail the job. The step's `run`
 * must then be that command alone: the same words, with no other command, operator, comment or
 * `${{ }}` expression before or after them. Last, nothing on the step, its job, the jobs its job
 * needs, its caller job or its workflow may let CI pass without that command running and passing
 * at the repository's root (`Execution.doubts`). A step with any reason is one the census cannot
 * judge.
 */
function proofDoubts(step: Execution, run: string): string[] {
  const wanted = simpleCommandOf(run);
  const ran = simpleCommandOf(step.script);
  const shown = JSON.stringify(scriptLines(step.script));
  let own: string[] = [];
  if ("cannot" in wanted) {
    own = [
      `the check's run is not one simple command (it holds ${wanted.cannot}), so no step proves it: ${JSON.stringify(scriptLines(run))}`,
    ];
  } else if (/\$\{\{/.test(step.script)) {
    own = [`its run holds a \${{ }} expression: ${shown}`];
  } else if (
    "cannot" in ran ||
    ran.words.length !== wanted.words.length ||
    ran.words.some((word, at) => word !== wanted.words[at])
  ) {
    own = [`its run is not the check's command alone: ${shown}`];
  }
  return [...own, ...step.doubts];
}

/** What a job's or step's condition says of an ordinary pull request: it runs there, it never
 *  runs (`off`), it runs only on another event, a label or the merge queue (`gated`), or the
 *  census cannot tell (`unsure`). */
type Condition =
  | { readonly kind: "runs" }
  | { readonly kind: "off" | "gated" | "unsure"; readonly text: string };

const RUNS: Condition = { kind: "runs" };

/** The terms of a condition that hold on an ordinary pull request that is ready for review. */
const TRUE_ON_A_PULL_REQUEST: Record<string, true> = {
  true: true,
  "!github.event.pull_request.draft": true,
  "github.event_name == 'pull_request'": true,
  "github.event_name != 'merge_group'": true,
  "github.event_name != 'push'": true,
  "github.event_name != 'workflow_dispatch'": true,
  "success()": true,
  "!cancelled()": true,
  "always()": true,
};

/**
 * A job's or step's `if`, read as far as it can be read without a run: no condition, or a chain of
 * `&&` terms each in `TRUE_ON_A_PULL_REQUEST`, runs; `false` never runs; a term on another event
 * or on a label gates it; anything else — an `||`, a `needs` output, a path filter — is a question
 * for a reader, never proof.
 */
function conditionOf(value: unknown): Condition {
  if (value === undefined || value === null) return RUNS;
  if (typeof value === "boolean") return value ? RUNS : { kind: "off", text: "false" };
  if (typeof value !== "string") return { kind: "unsure", text: JSON.stringify(value) };
  const text = command(value);
  const bare = text.replace(/^\$\{\{\s*([\s\S]*?)\s*\}\}$/, "$1").trim();
  if (bare.includes("||")) return { kind: "unsure", text };
  let verdict: Condition = RUNS;
  for (const raw of bare.split("&&")) {
    const term = command(raw).replace(/"/g, "'");
    if (term === "false") return { kind: "off", text };
    if (TRUE_ON_A_PULL_REQUEST[term] === true) continue;
    const gates =
      /^github\.event_name == '[^']+'$/.test(term) ||
      /^contains\(github\.event\.pull_request\.labels\.\*\.name, '[^']+'\)$/.test(term);
    if (gates) verdict = { kind: "gated", text };
    else if (verdict.kind === "runs") verdict = { kind: "unsure", text };
  }
  return verdict;
}

const CONDITION_RANK: Record<Condition["kind"], number> = { runs: 0, unsure: 1, gated: 2, off: 3 };

/** Two conditions that both apply: the stronger bar of the two. */
function both(outer: Condition, inner: Condition): Condition {
  return CONDITION_RANK[inner.kind] > CONDITION_RANK[outer.kind] ? inner : outer;
}

/** A parsed workflow's trigger on an ordinary pull request, or nothing where it has none. A
 *  `pull_request` trigger that filters by path or branch runs only for some pull requests, which
 *  the census cannot tell, so it is a reader's question. */
function pullRequestTrigger(workflow: object): Condition | undefined {
  if (!("on" in workflow)) return undefined;
  const on = workflow.on;
  if (on === "pull_request") return RUNS;
  if (Array.isArray(on)) return on.includes("pull_request") ? RUNS : undefined;
  if (on === null || typeof on !== "object" || !("pull_request" in on)) return undefined;
  const trigger = on.pull_request;
  if (trigger === null || typeof trigger !== "object") return RUNS;
  for (const filter of ["paths", "paths-ignore", "branches", "branches-ignore"]) {
    if (filter in trigger) {
      return { kind: "unsure", text: `its pull_request trigger filters by ${filter}` };
    }
  }
  if ("types" in trigger && Array.isArray(trigger.types)) {
    const types: unknown[] = trigger.types;
    if (!types.includes("opened") && !types.includes("synchronize")) {
      return { kind: "gated", text: `it runs on pull request events ${types.join(", ")}` };
    }
  }
  return RUNS;
}

/** How a value of a workflow key reads in a reason. */
function shown(value: unknown): string {
  return typeof value === "string" ? value : JSON.stringify(value);
}

/** A `continue-on-error` set to anything but false, which lets CI pass where what it covers
 *  fails, or nothing. */
function continueOnErrorOf(value: object): string | undefined {
  if (!("continue-on-error" in value) || value["continue-on-error"] === false) return undefined;
  return `continue-on-error: ${shown(value["continue-on-error"])}`;
}

/** The keys of a step, or of a `defaults.run`, that change how or where its script runs: another
 *  shell, or another folder than the repository's root. */
const RUN_KEYS = ["shell", "working-directory"] as const;

/** What a workflow's or a job's `defaults.run` changes of each step's script, said of `owner`. */
function runDefaultsOf(value: object, owner: string): string[] {
  if (!("defaults" in value) || value.defaults === undefined || value.defaults === null) return [];
  const defaults = value.defaults;
  if (typeof defaults !== "object" || Array.isArray(defaults)) {
    return [`the defaults of ${owner} are of a form the census cannot read: ${shown(defaults)}`];
  }
  if (!("run" in defaults) || defaults.run === undefined || defaults.run === null) return [];
  const run = defaults.run;
  if (typeof run !== "object" || Array.isArray(run)) {
    return [`the defaults.run of ${owner} is of a form the census cannot read: ${shown(run)}`];
  }
  const keys: Record<string, unknown> = { ...run };
  return RUN_KEYS.filter((key) => key in keys).map(
    (key) => `the defaults.run of ${owner} sets ${key}: ${shown(keys[key])}`
  );
}

/** A step of a workflow job that runs a shell script. */
interface WorkflowStep {
  /** Its `name`, quoted, else its 1-based place among the job's steps. */
  readonly label: string;
  readonly condition: unknown;
  readonly run: string;
  /** Its keys that can let CI pass without its script running and passing at the repository's
   *  root: `continue-on-error` set to anything but false, `shell` and `working-directory`. */
  readonly forms: string[];
}

/** A job of a workflow, as the census narrows a parsed workflow: a workflow file is whatever the
 *  checkout holds, so each member is read and checked rather than assumed. */
interface WorkflowJob {
  readonly condition: unknown;
  readonly name?: string;
  readonly uses?: string;
  /** Where the inputs a called workflow is given name a label or the merge queue. */
  readonly gate?: string;
  /** The ids of the jobs its `needs` names, or why the census cannot read its `needs`. */
  readonly needs: readonly string[] | string;
  readonly continueOnError?: string;
  /** What its `defaults.run` changes of each step's script. */
  readonly defaults: string[];
  readonly steps: WorkflowStep[];
}

/** The ids a job's `needs` names: one id, or a list of them. */
function needsOf(value: object): readonly string[] | string {
  if (!("needs" in value) || value.needs === undefined || value.needs === null) return [];
  const needs = value.needs;
  if (typeof needs === "string") return [needs];
  if (Array.isArray(needs) && needs.every((need) => typeof need === "string")) return needs;
  return `has a needs the census cannot read: ${shown(needs)}`;
}

function jobOf(id: string, value: unknown): WorkflowJob {
  if (value === null || typeof value !== "object") {
    return { condition: undefined, needs: [], defaults: [], steps: [] };
  }
  const inputs = "with" in value ? JSON.stringify(value.with) : "";
  const name = "name" in value && typeof value.name === "string" ? value.name : undefined;
  const uses = "uses" in value && typeof value.uses === "string" ? value.uses : undefined;
  const continueOnError = continueOnErrorOf(value);
  const steps: WorkflowStep[] = [];
  const listed = "steps" in value && Array.isArray(value.steps) ? value.steps : [];
  for (const [index, step] of listed.entries()) {
    if (step === null || typeof step !== "object") continue;
    if (!("run" in step) || typeof step.run !== "string") continue;
    const stepContinues = continueOnErrorOf(step);
    steps.push({
      label: "name" in step && typeof step.name === "string" ? `"${step.name}"` : `${index + 1}`,
      condition: "if" in step ? step.if : undefined,
      run: step.run,
      forms: [
        ...(stepContinues === undefined ? [] : [stepContinues]),
        ...RUN_KEYS.filter((key) => key in step).map((key) => `${key}: ${shown(step[key])}`),
      ],
    });
  }
  return {
    condition: "if" in value ? value.if : undefined,
    needs: needsOf(value),
    defaults: runDefaultsOf(value, `job ${id}`),
    steps,
    ...(name === undefined ? {} : { name }),
    ...(uses === undefined ? {} : { uses }),
    ...(continueOnError === undefined ? {} : { continueOnError }),
    ...(/full-ci|merge_group/.test(inputs) ? { gate: command(inputs) } : {}),
  };
}

/** The jobs of a parsed workflow, by their ids. */
function jobsOf(workflow: object): Map<string, WorkflowJob> {
  if (!("jobs" in workflow)) return new Map();
  const jobs = workflow.jobs;
  if (jobs === null || typeof jobs !== "object") return new Map();
  return new Map(Object.entries(jobs).map(([id, job]) => [id, jobOf(id, job)]));
}

/**
 * Why the census cannot decide that each job `id` needs runs and succeeds on an ordinary pull
 * request, followed through their own `needs`, or nothing where it can. GitHub skips a job whose
 * needed job is skipped or fails, and a skipped job passes a required check, so a needed job
 * must have no condition but one that holds there, no `continue-on-error`, and no call of
 * another workflow, whose jobs the census does not judge for this; an id the workflow lacks, or a
 * cycle, decides nothing either.
 */
function needsDoubt(
  jobs: ReadonlyMap<string, WorkflowJob>,
  id: string,
  chain: readonly string[] = [id]
): string | undefined {
  const needs = jobs.get(id)?.needs ?? [];
  if (typeof needs === "string") return `job ${id} ${needs}`;
  for (const need of needs) {
    const needed = jobs.get(need);
    const condition = conditionOf(needed?.condition);
    let reason: string | undefined;
    if (chain.includes(need)) reason = "in a cycle";
    else if (needed === undefined) reason = "which the workflow does not hold";
    else if (condition.kind === "off") reason = `which never runs: ${condition.text}`;
    else if (condition.kind === "gated") {
      reason = `which runs only on another event, a label or the merge queue: ${condition.text}`;
    } else if (condition.kind === "unsure") {
      reason = `which runs under a condition the census cannot read: ${condition.text}`;
    } else if (needed.uses !== undefined) {
      reason = `which calls ${needed.uses}, whose jobs the census does not judge for it`;
    } else if (needed.continueOnError !== undefined) {
      reason = `which sets ${needed.continueOnError}`;
    } else {
      const deeper = needsDoubt(jobs, need, [...chain, need]);
      if (deeper !== undefined) return `job ${id} needs ${need}, and ${deeper}`;
    }
    if (reason !== undefined) return `job ${id} needs ${need}, ${reason}`;
  }
  return undefined;
}

/** A workflow file as a YAML object, or the reason it is none. */
function parseWorkflow(path: string, body: string): object | string {
  let parsed: unknown;
  try {
    parsed = Bun.YAML.parse(body);
  } catch (error) {
    return `${path} does not parse as YAML: ${why(error)}`;
  }
  if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) {
    return `${path} is no workflow: its YAML is no mapping`;
  }
  return parsed;
}

/** One step of an ordinary pull request's job that the census does not decide as never running
 *  at the head: where it is, the names a `ci_check` may give its job, its script and the commands
 *  it names, and each reason the census cannot judge that it runs, and fails CI when its script
 *  fails, at the repository's root, whatever its script is. */
interface Execution {
  readonly file: string;
  readonly job: string;
  /** The workflow file, the job id, the caller job of a called workflow, and the step: its
   *  `name`, else its 1-based place among the job's steps. */
  readonly step: string;
  readonly names: readonly string[];
  readonly script: string;
  readonly commands: readonly (readonly string[])[];
  readonly doubts: readonly string[];
}

/** What a job inherits from above it: the bar of its workflow's trigger and of its caller job,
 *  each reason the census cannot judge a step under them, and the caller job, by its place. */
interface Above {
  readonly condition: Condition;
  readonly doubts: readonly string[];
  readonly caller?: { readonly id: string; readonly name?: string; readonly place: string };
}

/** What the workflows at one head say, and what of them the census could not read. */
interface WorkflowReads {
  readonly executions: Execution[];
  /** The lines the search for `dispatch result` found, with the two after each. */
  readonly hits: { file: string; line: number; text: string; first: string }[];
  readonly gated: { job: string; gate: string }[];
  readonly disabled: { job: string; condition: string }[];
  readonly failures: string[];
}

function readWorkflows(repo: string, head: string): WorkflowReads {
  const reads: WorkflowReads = { executions: [], hits: [], gated: [], disabled: [], failures: [] };
  const resolved = git(repo, ["rev-parse", "--verify", "--quiet", `${head}^{commit}`]);
  if (resolved.exitCode !== 0) {
    reads.failures.push(`the checkout holds no commit ${head}`);
    return reads;
  }
  const bodies = new Map<string, string>();
  const bodyOf = (path: string): string | undefined => {
    const held = bodies.get(path);
    if (held !== undefined) return held;
    const shown = git(repo, ["show", `${head}:${path}`]);
    if (shown.exitCode !== 0) {
      reads.failures.push(
        `git show ${head}:${path} answered ${shown.exitCode}: ${command(shown.stderr)}`
      );
      return undefined;
    }
    bodies.set(path, shown.stdout);
    return shown.stdout;
  };

  // The search for the steps that record a result themselves.
  const search = git(repo, ["grep", "-n", "-E", "dispatch result( |$)", head, "--", ".github/"]);
  if (search.exitCode > 1) {
    reads.failures.push(
      `git grep for dispatch result answered ${search.exitCode}: ${command(search.stderr)}`
    );
  }
  for (const line of search.stdout.split("\n")) {
    const matched = line.match(/^[^:]*:([^:]+):(\d+):(.*)$/);
    if (matched === null) continue;
    const [, file = "", number = "0", first = ""] = matched;
    const lines = (bodyOf(file) ?? first).split("\n");
    const at = Number(number) - 1;
    reads.hits.push({
      file,
      line: Number(number),
      first,
      text: lines.slice(at, at + 3).join("\n"),
    });
  }

  const walk = (file: string, workflow: object, above: Above): void => {
    const jobs = jobsOf(workflow);
    const workflowDefaults = runDefaultsOf(workflow, file);
    for (const [id, job] of jobs) {
      const label = `${file} ${id}`;
      const own = conditionOf(job.condition);
      let condition = both(above.condition, own);
      if (job.gate !== undefined) condition = both(condition, { kind: "gated", text: job.gate });
      if (condition.kind === "off") {
        reads.disabled.push({ job: label, condition: condition.text });
        continue;
      }
      if (condition.kind === "gated") {
        reads.gated.push({ job: label, gate: condition.text });
        continue;
      }
      // What of the job, and of what it needs, lets a step under it pass CI unrun: inherited by
      // a workflow it calls. Its `defaults` and its workflow's apply to its own steps alone.
      const needs = needsDoubt(jobs, id);
      const doubts = [
        ...above.doubts,
        ...(own.kind === "unsure"
          ? [`job ${id} runs under a condition the census cannot read: ${own.text}`]
          : []),
        ...(needs === undefined ? [] : [needs]),
        ...(job.continueOnError === undefined ? [] : [`job ${id} sets ${job.continueOnError}`]),
      ];
      const place =
        above.caller === undefined
          ? `${file}, job ${id}`
          : `${file}, job ${id} (called by ${above.caller.place})`;
      const ids = [id, ...(job.name === undefined ? [] : [job.name])];
      const callers =
        above.caller === undefined
          ? []
          : [above.caller.id, ...(above.caller.name === undefined ? [] : [above.caller.name])];
      const names =
        callers.length === 0
          ? ids
          : [...ids, ...callers.flatMap((outer) => ids.map((inner) => `${outer} / ${inner}`))];
      for (const step of job.steps) {
        const stepOwn = conditionOf(step.condition);
        const stepCondition = both(condition, stepOwn);
        if (stepCondition.kind === "off") {
          reads.disabled.push({
            job: `${label} step ${step.label}`,
            condition: stepCondition.text,
          });
          continue;
        }
        if (stepCondition.kind === "gated") {
          reads.gated.push({ job: `${label} step ${step.label}`, gate: stepCondition.text });
          continue;
        }
        reads.executions.push({
          file,
          job: label,
          step: `${place}, step ${step.label}`,
          names,
          script: step.run,
          commands: commandsOf(step.run),
          doubts: [
            ...doubts,
            ...workflowDefaults,
            ...job.defaults,
            ...(stepOwn.kind === "unsure"
              ? [`the step runs under a condition the census cannot read: ${stepOwn.text}`]
              : []),
            ...step.forms.map((form) => `the step sets ${form}`),
          ],
        });
      }
      const called = job.uses?.match(/^\.\/(\.github\/workflows\/[^@]+)$/)?.[1];
      if (called === undefined) continue;
      const body = bodyOf(called);
      if (body === undefined) continue;
      const parsed = parseWorkflow(called, body);
      if (typeof parsed === "string") {
        reads.failures.push(parsed);
        continue;
      }
      walk(called, parsed, {
        condition,
        doubts,
        caller: {
          id,
          place: `${file} job ${id}`,
          ...(job.name === undefined ? {} : { name: job.name }),
        },
      });
    }
  };

  const listed = git(repo, ["ls-tree", "-r", "--name-only", head, "--", ".github/workflows"]);
  if (listed.exitCode !== 0) {
    reads.failures.push(
      `git ls-tree of .github/workflows answered ${listed.exitCode}: ${command(listed.stderr)}`
    );
    return reads;
  }
  for (const path of listed.stdout.split("\n").filter((line) => /\.ya?ml$/.test(line))) {
    const body = bodyOf(path);
    if (body === undefined) continue;
    const parsed = parseWorkflow(path, body);
    if (typeof parsed === "string") {
      reads.failures.push(parsed);
      continue;
    }
    const trigger = pullRequestTrigger(parsed);
    if (trigger === undefined) continue;
    if (trigger.kind === "gated" || trigger.kind === "off") {
      reads.gated.push({ job: path, gate: trigger.text });
      continue;
    }
    walk(path, parsed, {
      condition: trigger,
      doubts:
        trigger.kind === "unsure"
          ? [`${path} runs only for some pull requests: ${trigger.text}`]
          : [],
    });
  }
  return reads;
}

/** The arguments `dispatch result` sends, under the tool's own rule on which go together: a call
 *  this schema refuses records nothing. */
const RESULT_TOOL = dispatchToolSpecs.find((spec) => spec.name === "dispatch_result");
if (RESULT_TOOL === undefined) throw new Error("the Dispatch contracts hold no dispatch_result");
const RESULT_ARGUMENTS = dispatchToolSchema(RESULT_TOOL, zodSchemaApi(z), { strict: true });

/**
 * Why a step's script may record no result of check `id` on `issue`, or nothing where it surely
 * records one. The script must be one simple command (`simpleCommandOf`), `dispatch result`, whose
 * arguments `dispatch`'s own parser (`parseCommand`) reads as a call, not a dry run, help or a
 * retraction, naming the check by its id as `--check` and the round's issue as `--issue`, and
 * holding what the tool's schema asks of a record. A flag's value is one whole argument, so
 * `--check c3` inside a quoted `--observed` is no `--check`.
 */
function recordDoubts(script: string, id: string, issue: string): string[] {
  const shown = JSON.stringify(scriptLines(script));
  const parsed = simpleCommandOf(script);
  if ("cannot" in parsed) {
    return [
      `its run is not one dispatch result command alone (it holds ${parsed.cannot}): ${shown}`,
    ];
  }
  const [program, name, ...rest] = parsed.words;
  if (program !== "dispatch" || name !== "result") {
    return [`its run is not one dispatch result command alone: ${shown}`];
  }
  // The census does not hold a file a `-file` flag names, so its text is a mark that no check id
  // or issue key equals.
  const call = parseCommand([name, ...rest], { readText: (path) => `\u0000the file ${path}` });
  if (call.kind === "help") return ["its dispatch result records nothing with --help"];
  if (call.kind === "refused") {
    return [`dispatch refuses its dispatch result: ${call.problems.join("; ")}`];
  }
  if (call.kind === "unstorable") {
    return [`dispatch refuses its dispatch result: ${call.field} holds bytes that are not UTF-8`];
  }
  const doubts: string[] = [];
  if (call.dryRun) doubts.push("its dispatch result records nothing with --dry-run");
  if (call.args.retract !== undefined) {
    doubts.push("its dispatch result records nothing with --retract");
  }
  if (call.args.check !== id) {
    doubts.push(`its dispatch result does not name it as its one --check: ${shown}`);
  }
  if (call.args.issue !== undefined && call.args.issue !== issue) {
    doubts.push(`its dispatch result records on ${String(call.args.issue)}, not ${issue}`);
  }
  const valid = RESULT_ARGUMENTS.safeParse(call.args);
  if (!valid.success) {
    const problems = valid.error.issues.map((problem) => problem.message);
    doubts.push(`dispatch refuses its arguments: ${problems.join("; ")}`);
  }
  return doubts;
}

/** The steps that record a check themselves, as the search for `dispatch result` finds them. */
interface Recording {
  /** The step that records the check, where one meets the rule. */
  readonly records?: string;
  /** Each step or file that holds `dispatch result` naming the check but that the census
   *  cannot judge as recording it, with why. */
  readonly cannotJudge: string[];
}

/**
 * How a workflow step records a check itself, as the search for `dispatch result` finds it: a step
 * that holds `dispatch result` and names the check. It leaves the check out of the round only
 * where its script surely records the check on the round's issue (`recordDoubts`), and it, its
 * job, what its job needs, its caller job and its workflow meet the proof rule's other terms
 * (`Execution.doubts`). Any other such step, and a search line outside a workflow file that names
 * the check, is one the census cannot judge, never a reason to leave the check out. A search line
 * in a step the census decides never runs on an ordinary pull request records nothing there.
 */
function recorderOf(reads: WorkflowReads, id: string, issue: string): Recording {
  const named = new Set([id]);
  const cannotJudge: string[] = [];
  const judged = new Set<Execution>();
  let records: string | undefined;
  for (const hit of reads.hits) {
    if (!/^\.github\/workflows\/[^/]+\.ya?ml$/.test(hit.file)) {
      if (namesCheck(hit.text, named)) {
        cannotJudge.push(
          `the search found dispatch result naming it in ${hit.file}, which is no workflow step`
        );
      }
      continue;
    }
    // The line as the step's script holds it: a scalar `run:` holds it after its key.
    const line = hit.first.replace(/^\s*(?:-\s+)?(?:run:\s*(?:[|>][-+]?)?)?/, "").trim();
    if (line === "") continue;
    for (const step of reads.executions) {
      if (step.file !== hit.file || !step.script.includes(line) || judged.has(step)) continue;
      judged.add(step);
      if (!namesCheck(step.script, named)) continue;
      const doubts = [...recordDoubts(step.script, id, issue), ...step.doubts];
      if (doubts.length > 0) {
        cannotJudge.push(`cannot judge whether ${step.step} records it: ${doubts.join("; ")}`);
      } else {
        records ??= `${step.step} (line ${hit.line}): ${command(step.script)}`;
      }
    }
  }
  return { cannotJudge, ...(records === undefined ? {} : { records }) };
}

// ---------------------------------------------------------------------------
// `rounds`

interface RoundsOptions {
  readonly mode: "rounds";
  readonly project: string;
  readonly since: string;
  readonly repo: string;
  readonly out: string;
  readonly json: boolean;
}

/** One testing round: the handoff that ends it, the head it tested, the session that wrote it,
 *  and the move into testing that started it. */
interface Round {
  readonly version: number;
  readonly head: string;
  readonly session: string;
  readonly from: number;
  readonly to: number;
}

/** Whether a result was recorded during the round: after the move that started it, by the
 *  handoff that ended it. */
function duringRound(result: Pick<CheckResult, "id" | "created_at">, round: Round): boolean {
  const at = date(result.created_at, `the created_at of result ${result.id}`);
  return at > round.from && at <= round.to;
}

/** Whether a result is a run the `run` step counts: no retraction takes it back, and it was
 *  recorded against the check's words as they are now. */
function isRun(result: Pick<CheckResult, "retracted" | "check_words_moved">): boolean {
  return result.retracted === undefined && result.check_words_moved !== true;
}

/** The role whose own run a pass that Dispatch carries can stand for: the testing step's, as the
 *  tester's results name it. */
const TESTING_ROLE = "tester";

/**
 * The pass of the testing step's role that Dispatch carries to `head` from a former head of its
 * pull request, which names that former head in `carried_from`: that role's run at the head, since
 * the head holds the same change as the head where the role ran the check. Only Dispatch derives
 * such a pass, where git finds the same change; the census decides no carry of its own. So a
 * result with no `carried_from`, or an empty one, carries nothing, and neither does a carried pass
 * of another role, one at another commit, or one that counts for nothing. Until Dispatch builds
 * that derivation, no result names `carried_from`, and this finds none.
 */
function carriedRun(results: readonly CheckResult[], head: string): CheckResult | undefined {
  return results.find(
    (result) =>
      result.verdict === "pass" &&
      result.role === TESTING_ROLE &&
      result.commit_sha === head &&
      (result.carried_from ?? "") !== "" &&
      result.not_counted === undefined &&
      isRun(result)
  );
}

/** Whether a role recorded the result. Dispatch derives a result of a check CI proves from the
 *  check's CI run, with the actor `github_app`, and stores it nowhere. */
function recordedByRole(result: Pick<CheckResult, "actor">): boolean {
  return result.actor.kind !== "github_app";
}

/** Every link a result names, which the census reads for its run. */
function linksOf(result: Pick<CheckResult, "run" | "observed">): string[] {
  const text = `${result.run} ${result.observed}`;
  return [...text.matchAll(/(https?:\/\/[^\s)"']+|dispatch:\/\/[^\s)"']+)/g)].map(
    (match) => match[0]
  );
}

/** The most of a linked output the census reads: 1 MiB. A longer output is not read in part. */
export const OUTPUT_LIMIT = 1024 * 1024;

/** How many redirects the census follows from one link. */
const LINK_REDIRECTS = 5;

/** Whether the census reads output at `url`: GitHub over HTTPS (`github.com`, `api.github.com`
 *  or a host under `githubusercontent.com`, on its own port), or the configured Dispatch's own
 *  origin. */
function readableAt(url: URL, config: DispatchConfig): boolean {
  if (url.origin === new URL(config.url).origin) return true;
  if (url.protocol !== "https:" || url.port !== "") return false;
  const host = url.hostname;
  return (
    host === "github.com" || host === "api.github.com" || host.endsWith(".githubusercontent.com")
  );
}

/** A body's text, read only up to `OUTPUT_LIMIT` bytes: a longer body throws. */
async function boundedText(response: Response, link: string): Promise<string> {
  const reader = response.body?.getReader();
  if (reader === undefined) return "";
  const chunks: Uint8Array[] = [];
  let size = 0;
  while (true) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.byteLength;
    if (size > OUTPUT_LIMIT) {
      await reader.cancel();
      throw new Error(
        `GET ${link}: its body is over ${OUTPUT_LIMIT} bytes, which the census does not read`
      );
    }
    chunks.push(value);
  }
  return new TextDecoder().decode(Bun.concatArrayBuffers(chunks));
}

/**
 * The output a result links, read with no credential: a `dispatch://` document by its text, else
 * a link the census reads at (`readableAt`), with each redirect followed only to another such
 * link, at most `LINK_REDIRECTS` of them, and at most `OUTPUT_LIMIT` bytes of the body read. A
 * link elsewhere, or a longer body, throws, so its check is UNKNOWN with the reason.
 */
async function readLink(config: DispatchConfig, link: string): Promise<string> {
  if (link.startsWith("dispatch://")) {
    const parsed = parseDispatchRef(link);
    if (parsed === null || parsed.kind !== "artifact" || parsed.owner.kind !== "issue") {
      throw new Error(`the census reads no output at ${link}`);
    }
    return (await documentText(config, parsed.owner.issue, parsed.id)).markdown;
  }
  const deadline = AbortSignal.timeout(DISPATCH_TOOL_DEADLINE_MS);
  let url = new URL(link);
  for (let redirects = 0; ; redirects++) {
    if (!readableAt(url, config)) {
      throw new Error(
        `the census reads output only from GitHub and from the configured Dispatch, not from ${url.host}: ${link}`
      );
    }
    const response = await fetch(url, { signal: deadline, redirect: "manual" });
    const location = response.headers.get("location");
    if (response.status >= 300 && response.status < 400 && location !== null) {
      await response.body?.cancel();
      if (redirects === LINK_REDIRECTS) {
        throw new Error(`GET ${link}: more than ${LINK_REDIRECTS} redirects`);
      }
      url = new URL(location, url);
      continue;
    }
    if (!response.ok) throw new Error(`GET ${link}: ${response.status}`);
    return boundedText(response, link);
  }
}

/** Whether an output names the head, as a word: a run at another commit does not. */
function namesHead(output: string, head: string): boolean {
  const named = new RegExp(`(^|[^0-9a-zA-Z])${head.replace(/[^0-9a-zA-Z]/g, "")}([^0-9a-zA-Z]|$)`);
  return named.test(output);
}

/**
 * The rounds of one issue that started at or after `--since`: one for each `test` handoff, its
 * head and session from the handoff, its start the last move into testing before the handoff. A
 * round that started before `--since` is left out whole. A handoff that no move into testing
 * precedes is UNKNOWN, and so is an issue that moved into testing since then and holds no test
 * handoff of a round that started then.
 */
async function roundsOf(
  config: DispatchConfig,
  key: string,
  moves: readonly number[],
  since: number,
  unknown: CensusUnknown[]
): Promise<Round[]> {
  let handoffs: HandoffSummary[];
  try {
    handoffs = await get<HandoffSummary[]>(
      config,
      `/api/v1/issues/${encodeURIComponent(key)}/handoffs`
    );
  } catch (error) {
    unknown.push({ issue: key, what: "the handoffs", reason: why(error) });
    return [];
  }
  const tests = handoffs
    .filter((handoff) => handoff.phase === "test")
    .sort((left, right) => left.version - right.version);
  const rounds: Round[] = [];
  let earlier = 0;
  for (const summary of tests) {
    const what = `test handoff ${summary.version}`;
    const to = date(summary.created_at, `the created_at of ${what}`);
    const starts = moves.filter((move) => move <= to);
    if (starts.length === 0) {
      unknown.push({
        issue: key,
        what,
        reason: "no move into testing precedes it, so its round has no start",
      });
      continue;
    }
    const from = Math.max(...starts);
    if (from < since) {
      earlier += 1;
      continue;
    }
    let handoff: Handoff;
    try {
      handoff = await get<Handoff>(config, `/api/v1/handoffs/${encodeURIComponent(summary.id)}`);
    } catch (error) {
      unknown.push({ issue: key, what, reason: why(error) });
      continue;
    }
    let head: unknown;
    try {
      const body: unknown = JSON.parse(handoff.body);
      head = body !== null && typeof body === "object" && "head" in body ? body.head : undefined;
    } catch (error) {
      unknown.push({ issue: key, what, reason: `its body is no JSON object: ${why(error)}` });
      continue;
    }
    if (typeof head !== "string" || head === "") {
      unknown.push({ issue: key, what, reason: "its body names no head" });
      continue;
    }
    rounds.push({ version: summary.version, head, session: handoff.author.id, from, to });
  }
  if (earlier === tests.length) {
    unknown.push({
      issue: key,
      what: "the test handoffs",
      reason:
        "the issue moved into testing since --since and holds no test handoff of a round that started then, so no round can be read",
    });
  }
  return rounds;
}

async function runRounds(config: DispatchConfig, options: RoundsOptions): Promise<CensusReport> {
  const rows: CensusRow[] = [];
  const unknown: CensusUnknown[] = [];
  const excluded: CensusExcluded[] = [];
  const ci: CensusCICheck[] = [];
  const gated: { job: string; gate: string }[] = [];
  const disabled: { job: string; condition: string }[] = [];
  const unproven: string[] = [];
  const listed: string[] = [];
  const since = date(options.since, "--since");
  const source = `the issues of ${options.project} updated since ${options.since}`;
  let roundsRead = 0;

  let updated: IssueKeyRow[] | undefined;
  try {
    updated = await get<IssueKeyRow[]>(
      config,
      `/api/v1/issues?project=${encodeURIComponent(options.project)}` +
        `&updated_since=${encodeURIComponent(options.since)}`
    );
  } catch (error) {
    unknown.push({ issue: "", what: source, reason: why(error) });
  }

  const readIssue = async (key: string): Promise<void> => {
    let events: RecordedEvent[];
    try {
      // A client's deadline runs from its construction, so each issue's events get one of their
      // own, never what is left of the whole run's.
      const client = new DispatchClient(config.url, config.credential);
      events = await fetchIssueEvents<RecordedEvent>(client, key);
    } catch (error) {
      unknown.push({ issue: key, what: "the events", reason: why(error) });
      return;
    }
    // Every move into testing, those before `--since` among them: a round's start is the last
    // move before its handoff, whenever that move was.
    const moves = events
      .filter((event) => event.type.startsWith("issue.") && event.payload?.status === "testing")
      .map((event) => date(event.created_at, `the created_at of event ${event.seq}`));
    if (!moves.some((move) => move >= since)) return;
    listed.push(key);

    const rounds = await roundsOf(config, key, moves, since, unknown);
    let results: IssueCheckResults;
    let plan = "";
    try {
      results = await get<IssueCheckResults>(
        config,
        `/api/v1/issues/${encodeURIComponent(key)}/results`
      );
      const issue = await issueRead(config, key);
      const named = documentNamed(issue, PLAN_SLUG);
      if (named !== undefined) plan = (await documentText(config, key, named.slug)).markdown;
    } catch (error) {
      unknown.push({ issue: key, what: "the results and the plan", reason: why(error) });
      return;
    }

    for (const round of rounds) {
      roundsRead += 1;
      const workflows = readWorkflows(options.repo, round.head);
      for (const failure of workflows.failures) {
        unknown.push({ issue: key, what: `the workflows at ${round.head}`, reason: failure });
      }
      gated.push(...workflows.gated);
      disabled.push(...workflows.disabled);
      for (const check of results.checks ?? []) {
        const verdict = await judgeCheck({ config, issue: key, round, check, plan, workflows });
        if (verdict.excluded !== undefined) excluded.push(verdict.excluded);
        if (verdict.ci !== undefined) ci.push(verdict.ci);
        if (verdict.unproven !== undefined) unproven.push(verdict.unproven);
        rows.push(...verdict.rows);
        unknown.push(...verdict.unknown);
      }
    }
  };

  await eachIssue(
    (updated ?? []).map((row) => row.key),
    readIssue
  );

  // A population the run enumerated nothing of is no clean reading.
  if (updated !== undefined && roundsRead === 0) {
    unknown.push({
      issue: "",
      what: "the testing rounds",
      reason:
        listed.length === 0
          ? `none of the ${updated.length} issue(s) of ${source} moved into testing after ${options.since}, so no round was read`
          : "no round of the issues that moved into testing could be read",
    });
  }

  listed.sort();
  await mkdir(options.out, { recursive: true });
  await writeFile(join(options.out, "keys.txt"), listed.map((key) => `${key}\n`).join(""));
  return {
    mode: "rounds",
    complete: unknown.length === 0,
    rows,
    unknown,
    excluded,
    ci,
    gated,
    disabled,
    unproven,
    issues: listed,
  };
}

/** What one check of one round is: left out, CI's, listed, or a run the census could read. A
 *  check can be listed by the `jobs` step and still be read by the `run` step, so its rows and its
 *  unknowns are lists. */
interface CheckVerdict {
  excluded?: CensusExcluded;
  ci?: CensusCICheck;
  unproven?: string;
  readonly rows: CensusRow[];
  readonly unknown: CensusUnknown[];
}

/**
 * One `before_merge` check of one round, by the census's two steps. A check a workflow step
 * records is left out of both, where that step meets the recording rule (`recorderOf`). The
 * `jobs` step reads the check against the ordinary pull request's jobs at the head. A step proves
 * the check only where it meets the proof rule (`proofDoubts`); every other step that names the
 * check's command is one the census cannot judge, listed by name as UNKNOWN and never proof, also
 * where another step proves the check. A check with no `ci_check` that such a step proves is
 * listed, and so is a `ci_check` whose named job holds no step that names its command, and a run
 * a role recorded in the round on a check that carries `ci_check`. A check a step proves — of its
 * named job, where it carries `ci_check` — is CI's, and the `run` step reads no run of it. The
 * `run` step then looks for the round session's own run at the head, unless the check's words or
 * the issue's plan give its run to another runner or one run at a head. Where the round's session
 * recorded nothing at the head, a pass of the testing step's role that Dispatch carries there
 * (`carriedRun`) is that run, and the check is left out and named with it. The `jobs` step reads
 * every result a role recorded in the round, a retracted one and one of older words included:
 * each shows that the check carried no `ci_check` when it was written, since Dispatch refuses a
 * result on a check that carries one. The `run` step counts a result as a run only where `isRun`
 * holds.
 */
async function judgeCheck(input: {
  config: DispatchConfig;
  issue: string;
  round: Round;
  check: CheckBlock;
  plan: string;
  workflows: WorkflowReads;
}): Promise<CheckVerdict> {
  const { config, issue, round, check, plan, workflows } = input;
  const id = check.block_id;
  const place = { issue, round: round.version, check: id };
  const what = `${id} at ${round.head}`;
  const verdict: CheckVerdict = { rows: [], unknown: [] };
  if (check.when !== "before_merge") {
    verdict.excluded = { ...place, reason: `its when is ${check.when}` };
    return verdict;
  }
  const recording = recorderOf(workflows, id, issue);
  for (const reason of recording.cannotJudge) verdict.unknown.push({ issue, what, reason });
  if (recording.records !== undefined) {
    verdict.excluded = {
      ...place,
      reason: "a workflow step records it",
      detail: recording.records,
    };
    return verdict;
  }

  const row = { ...place, head: round.head, session: round.session, words: flat(check.text) };
  const wanted = commandsOf(check.run);
  const judged = workflows.executions
    .filter((execution) => namesCommand(execution.commands, wanted))
    .map((execution) => ({ execution, doubts: proofDoubts(execution, check.run) }));
  for (const { execution, doubts } of judged) {
    if (doubts.length === 0) continue;
    verdict.unknown.push({
      issue,
      what,
      reason: `cannot judge whether CI proves it: ${execution.step}: ${doubts.join("; ")}`,
    });
  }
  const proving = judged
    .filter(({ doubts }) => doubts.length === 0)
    .map(({ execution }) => execution);
  const attribute = check.ci_check ?? "";

  // The `jobs` step: the check against the ordinary pull request's jobs at the head.
  let proved: Execution | undefined;
  if (attribute === "") {
    proved = proving[0];
    if (proved !== undefined) {
      verdict.rows.push({
        ...row,
        step: "jobs",
        reason: "a job of an ordinary pull request runs its command, and it carries no ci_check",
        detail: proving.map((execution) => execution.job).join(", "),
      });
    }
  } else {
    proved = proving.find((execution) => execution.names.includes(attribute));
    // A named job whose steps the census cannot judge is UNKNOWN above, not a job that lacks it.
    const named = judged.some(({ execution }) => execution.names.includes(attribute));
    if (proved === undefined && !named) {
      verdict.rows.push({
        ...row,
        step: "jobs",
        reason: `its ci_check names ${attribute}, and no job of that name runs its command on an ordinary pull request`,
      });
    }
    const recorded = (check.results ?? []).filter(
      (result) => recordedByRole(result) && duringRound(result, round)
    );
    if (recorded.length > 0) {
      verdict.rows.push({
        ...row,
        step: "jobs",
        reason:
          "a role recorded a result on it during the round, so it carried no ci_check when that result was written",
        detail: recorded.map((result) => result.id).join(", "),
      });
    }
  }
  if (proved !== undefined) {
    verdict.ci = { ...place, job: proved.job, command: command(check.run) };
    return verdict;
  }

  // The `run` step: the round session's own run at the head.
  const words = `${check.run}\n${check.text}`;
  if (!TESTER.test(words) && RUNNER.test(words)) {
    verdict.excluded = { ...place, reason: "its words give its run only to another runner" };
    return verdict;
  }
  const oneRun = oneRunLines(plan, id);
  if (oneRun.length > 0) {
    verdict.excluded = {
      ...place,
      reason: "its plan gives it one run at a head",
      detail: oneRun.join(" "),
    };
    return verdict;
  }
  const ofRound = (check.results ?? []).filter(
    (result) =>
      result.session === round.session &&
      result.commit_sha === round.head &&
      result.retracted === undefined &&
      duringRound(result, round)
  );
  const taken = ofRound
    .filter(isRun)
    .sort(
      (left, right) =>
        date(left.created_at, `the created_at of result ${left.id}`) -
        date(right.created_at, `the created_at of result ${right.id}`)
    )
    .at(-1);
  const audit = { ...row, step: "run" as const };
  if (taken === undefined) {
    // Every result the round's session recorded at the head is of the check's older words.
    if (ofRound.length > 0) {
      verdict.excluded = {
        ...place,
        reason:
          "its words moved after the round's session recorded its result at the head, so it is not judged",
        detail: ofRound.map((result) => result.id).join(", "),
      };
    } else {
      const carried = carriedRun(check.results ?? [], round.head);
      if (carried === undefined) {
        verdict.rows.push({ ...audit, reason: "no result of the round's session at the head" });
      } else {
        verdict.excluded = {
          ...place,
          reason: `a pass of the tester's role that Dispatch carries to the head from ${carried.carried_from} is its run there`,
          detail: carried.id,
        };
      }
    }
    return verdict;
  }
  if (taken.actor.proven !== true) verdict.unproven = taken.id;
  const carried = CARRIED.exec(`${taken.run} ${taken.observed}`);
  if (carried !== null) {
    verdict.rows.push({ ...audit, reason: `its reading carries an earlier run: ${carried[0]}` });
    return verdict;
  }
  const links = linksOf(taken);
  if (links.length === 0) {
    verdict.unknown.push({
      issue,
      what,
      reason: "its result links no output, so the census cannot see a run",
    });
    return verdict;
  }
  const outputs: string[] = [];
  for (const link of links) {
    try {
      outputs.push(await readLink(config, link));
    } catch (error) {
      verdict.unknown.push({ issue, what, reason: `its output did not load: ${why(error)}` });
      return verdict;
    }
  }
  const atHead = outputs.filter((output) => namesHead(output, round.head));
  if (atHead.length === 0) {
    verdict.rows.push({ ...audit, reason: "its output shows no run at the head" });
    return verdict;
  }
  // The output must show this check's own procedure at the head, not only the head.
  const procedure = command(check.run);
  if (procedure === "" || !atHead.some((output) => command(output).includes(procedure))) {
    verdict.unknown.push({
      issue,
      what,
      reason:
        "its output does not show the check's procedure, so the census cannot tie the run to this check",
    });
  }
  return verdict;
}

// ---------------------------------------------------------------------------
// The run

function printReport(report: CensusReport): void {
  if (report.read !== undefined) {
    console.log(`Read: ${report.read.issues} issues, ${report.read.texts} texts`);
  }
  if (report.notRead !== undefined && report.notRead.length > 0) {
    console.log("Not read");
    console.table(report.notRead);
  }
  if (report.excluded !== undefined && report.excluded.length > 0) {
    console.log("Left out of the round");
    console.table(report.excluded);
  }
  if (report.ci !== undefined && report.ci.length > 0) {
    console.log("CI's checks");
    console.table(report.ci);
  }
  if (report.gated !== undefined && report.gated.length > 0) {
    console.log("Jobs another event, a label or the merge queue gates, which prove no check here");
    console.table(report.gated);
  }
  if (report.disabled !== undefined && report.disabled.length > 0) {
    console.log("Jobs and steps that never run, which prove nothing");
    console.table(report.disabled);
  }
  if (report.unproven !== undefined && report.unproven.length > 0) {
    console.log(`Results taken whose actor does not carry proven: ${report.unproven.join(", ")}`);
  }
  console.log("Listed");
  console.table(report.rows);
  if (report.unknown.length > 0) {
    console.log("UNKNOWN");
    console.table(report.unknown);
  }
  console.log(
    report.unknown.length > 0
      ? "UNKNOWN: the run is not complete."
      : report.rows.length > 0
        ? `Complete, with ${report.rows.length} row(s) for a reader.`
        : "Complete, and nothing is listed."
  );
}

type Options = TextsOptions | RoundsOptions;

function parseArguments(argv: readonly string[]): Options {
  const { values, positionals } = parseArgs({
    args: [...argv],
    options: {
      project: { type: "string" },
      keys: { type: "string" },
      "referenced-by": { type: "string" },
      limit: { type: "string" },
      "break-patterns": { type: "boolean" },
      since: { type: "string" },
      repo: { type: "string" },
      out: { type: "string" },
      json: { type: "boolean" },
    },
    allowPositionals: true,
    strict: true,
  });
  const mode = positionals[0];
  if (mode === undefined) {
    throw new Error("name one mode: texts or rounds");
  }
  if (positionals.length > 1) throw new Error(`one mode only, got ${positionals.join(" ")}`);
  const json = values.json === true;
  if (mode === "texts") {
    const { project, keys, limit } = values;
    if (project === undefined || project === "") throw new Error("--project is required");
    if (keys === undefined && values["referenced-by"] === undefined) {
      throw new Error(
        "--referenced-by is required without --keys: the reference of the comment whose " +
          "Referenced by list names the documents of the first source"
      );
    }
    const onePageOf = limit === undefined ? undefined : Number(limit);
    if (onePageOf !== undefined && (!Number.isInteger(onePageOf) || onePageOf < 1)) {
      throw new Error("--limit takes one whole number of issues a page");
    }
    return {
      mode,
      project,
      breakPatterns: values["break-patterns"] === true,
      json,
      ...(keys === undefined ? {} : { keysPath: keys }),
      ...(values["referenced-by"] === undefined ? {} : { referencedBy: values["referenced-by"] }),
      ...(onePageOf === undefined ? {} : { onePageOf }),
    };
  }
  if (mode === "rounds") {
    const { project, since, repo, out } = values;
    if (project === undefined || project === "") throw new Error("--project is required");
    if (since === undefined) throw new Error("--since is required: an RFC 3339 time");
    if (Number.isNaN(Date.parse(since))) throw new Error(`--since is no time: ${since}`);
    if (repo === undefined) throw new Error("--repo is required: a checkout at the round's head");
    if (out === undefined) throw new Error("--out is required: where the run writes keys.txt");
    return { mode, project, since, repo, out, json };
  }
  throw new Error(`no such mode: ${mode}. The modes are texts and rounds.`);
}

async function run(options: Options): Promise<CensusReport> {
  const config = await dispatchConfig();
  return options.mode === "texts" ? runTexts(config, options) : runRounds(config, options);
}

/** Prints a report, as one JSON object under `--json`, and answers its exit code. */
function answer(report: CensusReport, json: boolean): number {
  if (json) {
    // One object and nothing else on stdout, so a program can read the whole of it.
    console.log(JSON.stringify(report));
  } else {
    printReport(report);
  }
  if (report.unknown.length > 0) return 3;
  return report.rows.length > 0 ? 1 : 0;
}

if (import.meta.main) {
  let options: Options;
  try {
    options = parseArguments(Bun.argv.slice(2));
  } catch (error) {
    // A refused call exits 2, which no answer of the census shares: exit 1 is a complete run with
    // rows, and a refusal is no run at all.
    console.error(`check-runs-census: ${why(error)}`);
    process.exit(2);
  }
  let report: CensusReport;
  try {
    report = await run(options);
  } catch (error) {
    // An error that stopped the run, such as Dispatch not configured, a write to `--out` that
    // failed or a time that does not parse, is UNKNOWN with its reason, never a complete run.
    report = {
      mode: options.mode,
      complete: false,
      rows: [],
      unknown: [{ issue: "", what: "the run", reason: why(error) }],
    };
  }
  process.exit(answer(report, options.json));
}
