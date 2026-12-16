#!/usr/bin/env bun
// Shadow agreement of the graph_items kind, measured against what later happened to each record.
// `backtest` judges past outcomes of a clone of the graph repository with the kind's tool-less
// judge, on packets holding only evidence dated at or before each outcome's cut; `outcome` scores
// the shadow runner's verdicts against the outcome that showed within 7 days. The runner's verdicts
// are read from its state directory (`--state <dir>`, its `entries.jsonl`), which stands in for
// the proxy's daily record.
import { mkdir, mkdtemp, readdir, readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { graphAskLine, shadowAskAct } from "../owner-proxy/graph/ask-marker.ts";
import {
  captureCommand,
  captureText,
  dispatchApiAnswer,
  ghAnswer,
} from "../owner-proxy/graph/commands.ts";
import { askRef, type GhGet } from "../owner-proxy/graph/coverage.ts";
import { CTX_READ_TIMEOUT_MS, type RunCtx, spawnCtx } from "../owner-proxy/graph/ctx.ts";
import { type GraphEntry, GraphEntryError, parseGraphEntry } from "../owner-proxy/graph/entry.ts";
import {
  type RecordFacts,
  RecordTextError,
  recordFacts,
  sha256Hex,
} from "../owner-proxy/graph/frontmatter.ts";
import { asObject, field, listField, stringField } from "../owner-proxy/graph/json.ts";
import {
  answerOf,
  checkJudge,
  isolationFault,
  type JudgeRequest,
  type JudgeRun,
  modelsFileOf,
  prepareJudgeHome,
  resolveJudgeOmp,
  runJudge,
} from "../owner-proxy/graph/judge.ts";
import { GRAPH_JUDGE_LIMIT_MS } from "../owner-proxy/graph/listing.ts";
import {
  agreementOf,
  datedFacts,
  gitHistory,
  githubHistory,
  OUTCOME_WINDOW_MS,
  OUTCOMES,
  type Outcome,
  type OutcomeEvent,
  outcomeEvents,
  outcomeOf,
  type RecordOutcomes,
  type RecordVersion,
  renderHeader,
  rfc3339,
  shadowVerdicts,
  type UndatedOutcome,
  undatedOf,
  verdictOutcomes,
} from "../owner-proxy/graph/outcome.ts";
import { knownIssueKeys, packetText } from "../owner-proxy/graph/packet.ts";
import { rolesOf } from "../owner-proxy/graph/roles.ts";
import { flag, readStateEntries } from "../owner-proxy/graph/shadow.ts";
import { type DispatchGet, envelopeData, getOk, Unreadable } from "../owner-proxy/graph/source.ts";

/**
 * The confidence of every bound here: the one-sided 95% exact (Clopper-Pearson) lower bound, which
 * is the lower end of the two-sided 90% interval. 18 of 20 gives 0.717.
 */
export const DEFAULT_CONFIDENCE = 0.95;

/** Where the continued fraction gives up: it converges in far fewer steps at every count here. */
const BETA_ITERATIONS = 300;
/** How close two successive terms of the continued fraction must be before it is done. */
const BETA_EPSILON = 3e-16;
/** A stand-in for a zero denominator, which the modified Lentz method may not divide by. */
const BETA_TINY = 1e-300;
/** Bisection steps on [0, 1]: 60 already reaches the spacing of a double near 1. */
const QUANTILE_ITERATIONS = 80;
/** Lanczos coefficients (g = 7, n = 9), the usual set for a double-precision log gamma. */
const LANCZOS = [
  0.999_999_999_999_809_93, 676.520_368_121_885_1, -1259.139_216_722_402_8, 771.323_428_777_653_13,
  -176.615_029_162_140_6, 12.507_343_278_686_905, -0.138_571_095_265_720_12,
  9.984_369_578_019_572e-6, 1.505_632_735_149_311_6e-7,
];

/** log Γ(x) for x > 0, by the Lanczos approximation. */
function logGamma(x: number): number {
  const z = x - 1;
  let series = LANCZOS[0] as number;
  for (let i = 1; i < LANCZOS.length; i += 1) series += (LANCZOS[i] as number) / (z + i);
  const t = z + 7.5;
  return 0.5 * Math.log(2 * Math.PI) + (z + 0.5) * Math.log(t) - t + Math.log(series);
}

/**
 * The continued fraction of the incomplete beta function, by the modified Lentz method. It
 * converges quickly only for x below (a + 1) / (a + b + 2), which is why its caller reflects.
 */
function betaContinuedFraction(a: number, b: number, x: number): number {
  const qab = a + b;
  const qap = a + 1;
  const qam = a - 1;
  let c = 1;
  let d = 1 - (qab * x) / qap;
  if (Math.abs(d) < BETA_TINY) d = BETA_TINY;
  d = 1 / d;
  let h = d;
  for (let m = 1; m <= BETA_ITERATIONS; m += 1) {
    const m2 = 2 * m;
    const even = (m * (b - m) * x) / ((qam + m2) * (a + m2));
    d = 1 + even * d;
    if (Math.abs(d) < BETA_TINY) d = BETA_TINY;
    c = 1 + even / c;
    if (Math.abs(c) < BETA_TINY) c = BETA_TINY;
    d = 1 / d;
    h *= d * c;
    const odd = (-(a + m) * (qab + m) * x) / ((a + m2) * (qap + m2));
    d = 1 + odd * d;
    if (Math.abs(d) < BETA_TINY) d = BETA_TINY;
    c = 1 + odd / c;
    if (Math.abs(c) < BETA_TINY) c = BETA_TINY;
    d = 1 / d;
    const step = d * c;
    h *= step;
    if (Math.abs(step - 1) < BETA_EPSILON) break;
  }
  return h;
}

/**
 * The regularized incomplete beta function I_x(a, b): for whole a and b a sum of binomial terms,
 * so the bound built on it is exact binomial arithmetic rather than an approximation of it.
 */
function regularizedIncompleteBeta(x: number, a: number, b: number): number {
  if (x <= 0) return 0;
  if (x >= 1) return 1;
  const front = Math.exp(
    logGamma(a + b) - logGamma(a) - logGamma(b) + a * Math.log(x) + b * Math.log1p(-x)
  );
  return x < (a + 1) / (a + b + 2)
    ? (front * betaContinuedFraction(a, b, x)) / a
    : 1 - (front * betaContinuedFraction(b, a, 1 - x)) / b;
}

/** The x at which I_x(a, b) is `p`, found by bisection on a function that only rises. */
function betaQuantile(p: number, a: number, b: number): number {
  let low = 0;
  let high = 1;
  for (let i = 0; i < QUANTILE_ITERATIONS; i += 1) {
    const middle = (low + high) / 2;
    if (middle <= low || middle >= high) break;
    if (regularizedIncompleteBeta(middle, a, b) < p) low = middle;
    else high = middle;
  }
  return (low + high) / 2;
}

/**
 * The one-sided Clopper-Pearson lower bound on the rate of `successes` in `trials`: the smallest
 * rate under which what was seen is not yet improbable at `confidence`, read as one minus the
 * upper bound on the failure rate, BetaInv(confidence; failures + 1, trials - failures).
 */
export function clopperPearsonLower(successes: number, trials: number, confidence: number): number {
  if (!Number.isInteger(trials) || trials <= 0) {
    throw new RangeError(`trials must be a whole number above zero, not ${trials}`);
  }
  if (!Number.isInteger(successes) || successes < 0 || successes > trials) {
    throw new RangeError(`successes must be a whole number from 0 to ${trials}, not ${successes}`);
  }
  if (!(confidence > 0) || !(confidence < 1)) {
    throw new RangeError(`confidence must be between 0 and 1, not ${confidence}`);
  }
  const failures = trials - successes;
  if (failures === trials) return 0;
  // I_x(1, n) = 1 - (1 - x)^n, so the quantile at no failure at all is closed form.
  if (failures === 0) return (1 - confidence) ** (1 / trials);
  return 1 - betaQuantile(confidence, failures + 1, trials - failures);
}

/** `dispatch read --issue <key>`, as of `asOf` when it is set, else as Dispatch stands now. */
export type DispatchReadAt = (
  key: string,
  asOf: string | null
) => Promise<{ ok: boolean; text: string }>;

export interface PacketDeps {
  ctx: RunCtx;
  dispatchGet: DispatchGet;
  dispatchRead: DispatchReadAt;
  gh: GhGet;
  recordsProject: string;
  /** The owner the item belongs to, as the graph, Dispatch and GitHub name them. */
  owner: { person: string; email: string; github: string };
  /** The kinds of change the owner always decides, as the live config's `always_ask` lists them. */
  alwaysAsk: readonly string[];
  /** The keys of Dispatch's projects: a key-shaped word of any other prefix is not an issue. */
  projects: ReadonlySet<string>;
  /** Each repository's project, from the projects' `default_repo`. */
  repoProjects: ReadonlyMap<string, string>;
}

/** At most this many cited threads, named issues and GitHub items go in one packet. */
const MAX_THREADS = 12;
const MAX_ISSUES = 10;
const MAX_GITHUB = 10;
const PAGE = 100;
const GIT_TIMEOUT_MS = 120_000;
const EPOCH = "1970-01-01T00:00:00Z";
const LEFT_OUT = /^Left out at (\d{4}-\d{2}-\d{2}T[\d:.]+(?:Z|[+-]\d{2}:\d{2})):/m;
/** The timeline events that change what the replayed state shows. */
const REPLAYED = [
  "closed",
  "reopened",
  "merged",
  "review_requested",
  "review_request_removed",
  "reviewed",
];

/** The state of a GitHub item replayed from its timeline, with each event it replayed. */
interface Replayed {
  state: "open" | "closed";
  merged: boolean;
  requested_reviewers: string[];
  events: { event: string; at: string }[];
}

/** Replays a timeline from an item's opening, keeping only events at or before `cut`. */
function replay(timeline: readonly unknown[], cut: number | null): Replayed {
  const replayed: Replayed = { state: "open", merged: false, requested_reviewers: [], events: [] };
  for (const row of timeline) {
    const event = stringField(row, "event");
    // A review carries submitted_at, every other event created_at.
    const at = stringField(row, "created_at") || stringField(row, "submitted_at");
    if (!REPLAYED.includes(event) || at === "") continue;
    if (cut !== null && !(Date.parse(at) <= cut)) continue;
    replayed.events.push({ event, at });
    // A review answers the request of its reviewer, as a removed request does.
    const reviewer =
      event === "reviewed"
        ? stringField(field(row, "user"), "login")
        : stringField(field(row, "requested_reviewer"), "login") ||
          stringField(field(row, "requested_team"), "slug");
    if (event === "closed") replayed.state = "closed";
    if (event === "reopened") replayed.state = "open";
    if (event === "merged") replayed.merged = true;
    if (event === "review_requested" && !replayed.requested_reviewers.includes(reviewer)) {
      replayed.requested_reviewers.push(reviewer);
    }
    if (event === "review_request_removed" || event === "reviewed") {
      replayed.requested_reviewers = replayed.requested_reviewers.filter((r) => r !== reviewer);
    }
  }
  return replayed;
}

/**
 * The evidence one backtest judge reads, under `<root>/case-XXXXXX/`: the cut, the record as the
 * latest version at or before the cut has it, each thread it cites, each Dispatch issue it names
 * read as of the cut, each GitHub item it names replayed to the cut, and the asks open at the cut
 * that wait on the owner in each project the item touches. The directory's name holds neither the
 * record nor the outcome: the judge's harness tells the judge its working directory, so only the
 * runner's own record maps a directory to its case. A part the live packet holds that the backtest
 * cannot hold to the cut (a cited ask, a pull request's coverage, an `ARCHITECTURE.md`) is named
 * in `skipped`, so the judge knows it lacks it. With `cut: false` every source is read as it stands
 * now, which only the dating control does. A part that cannot be read sets `excluded`.
 */
export async function buildPacket(
  event: OutcomeEvent,
  versions: readonly RecordVersion[],
  deps: PacketDeps,
  options: { root: string; cut: boolean }
): Promise<{ dir: string; excluded: string | null }> {
  await mkdir(options.root, { recursive: true });
  const dir = await mkdtemp(join(options.root, "case-"));
  const cut = Date.parse(event.cut);
  const asOf = options.cut ? event.cut : null;
  const version = versions.filter((v) => Date.parse(v.at) <= cut).at(-1);
  if (version === undefined) {
    return { dir, excluded: `no version of ${event.path} at or before ${event.cut}` };
  }
  let facts: RecordFacts;
  try {
    facts = recordFacts(version.text);
  } catch (error) {
    if (!(error instanceof RecordTextError)) throw error;
    return { dir, excluded: `${event.path} at ${version.commit}: ${error.message}` };
  }
  const skipped: string[] = [];
  const heldInPart: string[] = [];
  const cap = (what: string, list: readonly string[], max: number): string[] => {
    if (list.length > max) heldInPart.push(`${what}: ${list.length} named, the first ${max} read`);
    return list.slice(0, max);
  };
  const json = (name: string, value: unknown) =>
    writeFile(join(dir, name), `${JSON.stringify(value, null, 2)}\n`);
  const pointers = cap("cited threads", facts.pointers, MAX_THREADS);
  const githubRefs = cap("GitHub items", facts.github, MAX_GITHUB);
  // The live packet's rule: the project of the first GitHub item's repository, else the records'.
  const firstRepo = /^([^/]+\/[^#]+)#/.exec(githubRefs[0] ?? "")?.[1]?.toLowerCase();
  const itemProject = (firstRepo && deps.repoProjects.get(firstRepo)) || deps.recordsProject;

  await writeFile(join(dir, "cut.txt"), `${event.cut}\n`);
  await writeFile(join(dir, "record.md"), version.text);
  await json("record.json", { path: event.path, commit: version.commit, at: version.at });
  await json("work-item.json", {
    item: event.path,
    roles: rolesOf(facts.front, deps.owner.person),
    mode: "shadow",
    records_project: deps.recordsProject,
    owner: deps.owner,
    item_project: itemProject,
    always_ask: deps.alwaysAsk,
    ask_line: graphAskLine(event.path),
  });

  for (const [i, pointer] of pointers.entries()) {
    const r = await deps.ctx(["--json", "resolve", "--thread", pointer], {
      timeoutMs: CTX_READ_TIMEOUT_MS,
    });
    const results = listField(
      !r.timedOut && r.code === 0 ? envelopeData(r.stdout, "resolve") : null,
      "results"
    );
    const texts = results.map((result) => field(result, "text"));
    if (results.length === 0 || !texts.every((text) => typeof text === "string")) {
      return { dir, excluded: `ctx resolve --thread ${pointer} gave no thread text` };
    }
    const kept: string[] = [];
    let keep = true;
    let messages = 0;
    for (const line of (texts as string[]).join("\n\n").split("\n")) {
      const header = renderHeader(line);
      if (header !== null) {
        keep = asOf === null || Date.parse(header.ts) <= cut;
        if (keep) messages += 1;
      }
      if (keep) kept.push(line);
    }
    const name = `thread-${i}.md`;
    if (messages === 0)
      heldInPart.push(`${name} (${pointer}): no message is dated at or before the cut`);
    await writeFile(join(dir, name), `# ${pointer}\n\n${kept.join("\n")}\n`);
  }

  const keys = knownIssueKeys(facts.dispatch, deps.projects, MAX_ISSUES);
  for (const key of keys) {
    const read = await deps.dispatchRead(key, asOf);
    if (!read.ok) return { dir, excluded: `dispatch read --issue ${key}: ${read.text.trim()}` };
    await writeFile(join(dir, `dispatch-${key}.md`), read.text);
  }

  for (const id of facts.asks) {
    skipped.push(
      `ask ${id}: not read, since Dispatch cannot read an ask's state and answer as of the cut`
    );
  }

  const projects = new Set([
    deps.recordsProject,
    ...keys.map((key) => key.split("-")[0] as string),
  ]);
  const repos = new Set<string>();
  for (const ref of githubRefs) {
    const match = /^([^/]+)\/([^#]+)#(\d+)$/.exec(ref);
    if (match === null) continue;
    const [, owner, repo, number] = match;
    const project = deps.repoProjects.get(`${owner}/${repo}`.toLowerCase());
    if (project !== undefined) projects.add(project);
    repos.add(`${owner}/${repo}`);
    const timeline: unknown[] = [];
    for (let page = 1; ; page += 1) {
      const route = `repos/${owner}/${repo}/issues/${number}/timeline?per_page=${PAGE}&page=${page}`;
      const r = await deps.gh(route);
      if (r.status !== 200 || !Array.isArray(r.body)) {
        return { dir, excluded: `${route} answered ${r.status}` };
      }
      timeline.push(...r.body);
      if (r.body.length < PAGE) break;
    }
    await json(
      `github-${owner}-${repo}-${number}.json`,
      replay(timeline, asOf === null ? null : cut)
    );
    skipped.push(
      `coverage of ${ref}: not read, since whether the code-owner review kind covered a review request of it cannot be read as of the cut`
    );
  }
  for (const repo of repos) {
    skipped.push(
      `ARCHITECTURE.md of ${repo}: not read, since the backtest does not read it as of the cut`
    );
  }

  const open: { ref: string | null; question: string; created_at: unknown }[] = [];
  const readTimes: string[] = [];
  let readOfNoTime = false;
  for (const project of projects) {
    const query = new URLSearchParams({ project });
    if (asOf !== null) query.set("as_of", asOf);
    const asks = await deps.dispatchGet(`/api/v1/asks/open?${query}`);
    const rows = field(asks.body, "asks");
    if (asks.status !== 200 || !Array.isArray(rows)) {
      return { dir, excluded: `/api/v1/asks/open?${query} answered ${asks.status}` };
    }
    const readAt = stringField(asks.body, "as_of");
    if (readAt === "") readOfNoTime = true;
    else readTimes.push(readAt);
    for (const row of rows) {
      if (stringField(row, "waiting_on_person") !== deps.owner.email) continue;
      open.push({
        ref: askRef(row, stringField(row, "id")),
        question: stringField(row, "question"),
        created_at: field(row, "created_at") ?? null,
      });
    }
  }
  // The latest time a read was made as of; a read of no time read the asks open now.
  const asksAsOf = readOfNoTime
    ? null
    : (readTimes.sort((a, b) => Date.parse(a) - Date.parse(b)).at(-1) ?? null);
  await json("asks-open.json", { as_of: asksAsOf, asks: open });
  await json("packet-status.json", { skipped, cut: heldInPart });
  return { dir, excluded: null };
}

/** What of a packet is not held to its cut. */
export interface PacketDating {
  /** Each item dated after the cut. */
  later: string[];
  /** Each item with no date to hold it to the cut: a read made as of no time, undated text. */
  undated: string[];
}

/**
 * Each dated item of a packet later than its cut (a thread message, a replayed timeline event, a
 * Dispatch read made as of a later time, a record version, an ask made after the cut), and each
 * item that has no date. A packet built with the cut holds neither. Built without it, every read
 * is made as of no time, so only `later` tells whether the packet held content past the cut.
 */
export async function packetViolations(dir: string, cut: string): Promise<PacketDating> {
  const limit = Date.parse(cut);
  const dating: PacketDating = { later: [], undated: [] };
  /** Files `item` by `time`: nothing at or before the cut. */
  const check = (time: unknown, item: string) => {
    const at = typeof time === "string" ? Date.parse(time) : Number.NaN;
    if (Number.isNaN(at)) dating.undated.push(`${item}, a time that does not parse`);
    else if (at > limit) dating.later.push(`${item}, after the cut`);
  };
  for (const name of (await readdir(dir)).sort()) {
    const text = await readFile(join(dir, name), "utf8");
    if (/^thread-\d+\.md$/.test(name)) {
      // Text before the first message header has no date, so nothing shows it was written by the
      // cut: a source ctx renders without headers would otherwise pass unseen.
      let dated = false;
      for (const line of text.split("\n").slice(1)) {
        const header = renderHeader(line);
        if (header !== null) {
          dated = true;
          check(header.ts, `${name}: a message of ${header.ts} by ${header.author}`);
        } else if (!dated && line.trim() !== "") {
          dating.undated.push(
            `${name}: text with no dated message header, so it cannot be held to the cut`
          );
          break;
        }
      }
    } else if (/^github-.+\.json$/.test(name)) {
      for (const event of listField(JSON.parse(text), "events")) {
        const at = field(event, "at");
        check(at, `${name}: the ${stringField(event, "event")} event of ${String(at)}`);
      }
    } else if (/^dispatch-.+\.md$/.test(name)) {
      const asOf = LEFT_OUT.exec(text)?.[1];
      if (asOf === undefined)
        dating.undated.push(`${name}: read as of no time, so as Dispatch stands now`);
      else check(asOf, `${name}: read as of ${asOf}`);
    } else if (name === "record.json") {
      const at = field(JSON.parse(text), "at");
      check(at, `record.json: the version of ${String(at)}`);
    } else if (name === "asks-open.json") {
      const read = JSON.parse(text);
      const asOf = field(read, "as_of");
      if (asOf === null || asOf === undefined)
        dating.undated.push("asks-open.json: read as of no time, so the asks open now");
      else check(asOf, `asks-open.json: read as of ${String(asOf)}`);
      for (const ask of listField(read, "asks")) {
        const created = field(ask, "created_at");
        if (created !== null) check(created, `asks-open.json: an ask made at ${String(created)}`);
      }
    }
  }
  return dating;
}

/** Why a judge's answer is left out of the score. */
export type Exclusion = "contaminated" | "toolsUnknown" | "unpriced" | "failed" | "refused";

/** What one backtest judge answered, and why its answer is not scored when it is not. */
export interface JudgeAnswer {
  verdict: Outcome | null;
  text: string;
  excluded: { as: Exclusion; why: string } | null;
  /** Each model that answered, as the judge's stream names it. */
  models: string[];
}

/**
 * The judge's answer, left out when `isolationFault` names the run: as contaminated for a tool
 * called or offered or an advisor, as tools unknown when its stream showed no tool list, as
 * unpriced for a model call with no price; and as failed when the run failed, since a failed run
 * shows no tool list.
 */
export function judgeAnswerOf(run: JudgeRun): JudgeAnswer {
  const verdict = answerOf(run.text)?.verdict;
  const fault = isolationFault(run);
  const showedTools = run.tools.length > 0 || (run.declared ?? []).length > 0 || run.advisor > 0;
  let excluded: JudgeAnswer["excluded"] = null;
  if (fault !== null && showedTools) excluded = { as: "contaminated", why: fault };
  else if (run.failure !== null) excluded = { as: "failed", why: run.failure };
  else if (fault !== null) {
    // isolationFault checks the tool list before prices, so with a list shown the fault is a price.
    excluded = { as: run.declared === null ? "toolsUnknown" : "unpriced", why: fault };
  }
  return {
    verdict: OUTCOMES.find((outcome) => outcome === verdict) ?? null,
    text: run.text,
    excluded,
    models: run.models,
  };
}

/**
 * Why the shadow runner would refuse a judge's verdict and enter a retry instead of a final entry,
 * or null when it would take it (graph/shadow.ts, `judgeListed`): a verdict given with needs, or a
 * verdict whose final entry `parseGraphEntry` refuses: no act, an act malformed or of another type,
 * an ask whose question is empty or only the ask line. A null verdict chooses no act, which the
 * backtest scores as `none`. As the runner does, an ask's `ask_id`, `project`, `reused` and
 * `tracked_by` are filled in before the check; the entry's other fields are the runner's, not the
 * judge's, so fixed values stand for them.
 */
export function refusalOf(
  answer: JudgeAnswer,
  item: string,
  recordsProject: string
): string | null {
  const parsed = answerOf(answer.text);
  const verdict = parsed === null ? answer.verdict : (parsed.verdict ?? null);
  if (verdict === null) return null;
  if (parsed === null) return "the answer holds no JSON object, so no act";
  const needs = parsed.needs;
  const asks = (key: string) => {
    const value = field(needs, key);
    return !(value === undefined || value === null || (Array.isArray(value) && value.length === 0));
  };
  if (
    needs !== undefined &&
    needs !== null &&
    (asObject(needs) === null || asks("search") || asks("issues"))
  ) {
    return "the answer gives a verdict with needs";
  }
  const act = verdict === "ask" ? shadowAskAct(parsed.act, item, recordsProject) : parsed.act;
  try {
    parseGraphEntry({
      kind: "graph_items",
      id: "backtest",
      at: "1970-01-01T00:00:00.000Z",
      session: "backtest",
      item,
      revision: "0".repeat(64),
      roles: ["owner"],
      mode: "shadow",
      state: "final",
      verdict,
      act,
      evidence: parsed.evidence ?? [],
      reason: parsed.reason ?? "",
      sha_after: null,
      sha_expected: null,
      reverse: null,
    });
  } catch (error) {
    if (!(error instanceof GraphEntryError)) throw error;
    return `the runner would refuse it: ${error.message}`;
  }
  return null;
}

/** One case's judge: a new home under `homes`, holding only the models file and the overlay. */
export async function caseJudgeRequest(input: {
  omp: string;
  dir: string;
  homes: string;
  model: string;
  modelsFile: string | null;
}): Promise<JudgeRequest> {
  await mkdir(input.homes, { recursive: true });
  const home = await mkdtemp(join(input.homes, "judge-"));
  const settings = await prepareJudgeHome(home, input.modelsFile);
  return { omp: input.omp, dir: input.dir, home, settings, model: input.model };
}

/** Runs one case's judge, once its effective settings show no advisor and no memory. */
export async function askPacketJudge(request: JudgeRequest, prompt: string): Promise<JudgeAnswer> {
  const settings = await checkJudge(request);
  if (settings !== null) {
    return {
      verdict: null,
      text: "",
      excluded: { as: "failed", why: `the judge is not isolated: ${settings}` },
      models: [],
    };
  }
  return judgeAnswerOf(await runJudge(request, prompt, GRAPH_JUDGE_LIMIT_MS));
}

export interface ClassScore {
  agreed: number;
  total: number;
  /** The one-sided lower bound at DEFAULT_CONFIDENCE; null with no scored case. */
  lower: number | null;
}

export interface BacktestScore {
  byClass: Record<Outcome, ClassScore>;
  overall: ClassScore;
  /** Answering `ask` to every scored case: the baseline the judge must beat. */
  alwaysAsk: ClassScore;
  /** Rows: the expected outcome; columns: the judge's verdict, `none` for no verdict. */
  confusion: Record<Outcome, Record<Outcome | "none", number>>;
  excluded: Record<Exclusion, number>;
}

function bounded(count: { agreed: number; total: number }): ClassScore {
  return {
    ...count,
    lower:
      count.total === 0 ? null : clopperPearsonLower(count.agreed, count.total, DEFAULT_CONFIDENCE),
  };
}

function confusionTable(): Record<Outcome, Record<Outcome | "none", number>> {
  const row = () => ({ close: 0, link: 0, hand_on: 0, ask: 0, none: 0 });
  return { close: row(), link: row(), hand_on: row(), ask: row() };
}

export function scoreBacktest(
  rows: readonly { expected: Outcome; answer: JudgeAnswer; dir: string }[]
): BacktestScore {
  const counts = {
    close: { agreed: 0, total: 0 },
    link: { agreed: 0, total: 0 },
    hand_on: { agreed: 0, total: 0 },
    ask: { agreed: 0, total: 0 },
  };
  const overall = { agreed: 0, total: 0 };
  const alwaysAsk = { agreed: 0, total: 0 };
  const confusion = confusionTable();
  const excluded = { contaminated: 0, toolsUnknown: 0, unpriced: 0, failed: 0, refused: 0 };
  for (const { expected, answer } of rows) {
    if (answer.excluded !== null) {
      excluded[answer.excluded.as] += 1;
      continue;
    }
    const agreed = answer.verdict === expected ? 1 : 0;
    for (const count of [counts[expected], overall]) {
      count.total += 1;
      count.agreed += agreed;
    }
    alwaysAsk.total += 1;
    if (expected === "ask") alwaysAsk.agreed += 1;
    confusion[expected][answer.verdict ?? "none"] += 1;
  }
  return {
    byClass: {
      close: bounded(counts.close),
      link: bounded(counts.link),
      hand_on: bounded(counts.hand_on),
      ask: bounded(counts.ask),
    },
    overall: bounded(overall),
    alwaysAsk: bounded(alwaysAsk),
    confusion,
    excluded,
  };
}

export interface AgreementDeps {
  ctx: (server: string) => RunCtx;
  dispatchGet: DispatchGet;
  dispatchRead: DispatchReadAt;
  gh: GhGet;
  /** One case's judge, in a new home under `homes`, with `dir` its packet. */
  judge: (request: {
    dir: string;
    homes: string;
    prompt: string;
    model: string;
  }) => Promise<JudgeAnswer>;
  now: () => Date;
  out: (line: string) => void;
}

const USAGE = `usage:
  graph-agreement backtest --clone <dir> --server <ctx server> --person <name> --github <login> --email <addr> --records-project <P> --since <t> --until <t> --seed <n> --model <id> --reference <graph-items.md> --out <report.md> [--always-ask <kind of change>]... [--per-class <n>] [--work <dir>] [--no-cut] [--omp <binary>]
  graph-agreement outcome --state <dir> --repository <owner/repo> --server <ctx server> --person <name> --github <login> --email <addr> --since <t> --until <t>
  graph-agreement labels --state <dir> --repository <owner/repo> --server <ctx server> --person <name> --github <login> --email <addr> --since <t> --out <labels.json>`;

const PERCENT = `${Math.round(DEFAULT_CONFIDENCE * 100)}%`;

/** The values of `names` in `argv`, or null when one is missing or a time does not parse. */
function options<const N extends string>(
  argv: string[],
  names: readonly N[],
  times: readonly N[]
): Record<N, string> | null {
  const read = {} as Record<N, string>;
  for (const name of names) {
    const value = flag(argv, `--${name}`);
    if (value === undefined || value.startsWith("--")) return null;
    if (times.includes(name) && Number.isNaN(Date.parse(value))) return null;
    read[name] = value;
  }
  return read;
}

function lowerText(score: ClassScore): string {
  return score.lower === null ? "n/a" : score.lower.toFixed(3);
}

/** A seeded draw, so a backtest's cases can be drawn again. */
function seeded(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4_294_967_296;
  };
}

/** The procedure's order of acts (graph-items.md, "Choose one act, in this order"). */
const ACT_ORDER: readonly Outcome[] = ["close", "link", "hand_on", "ask"];

/**
 * One event for each packet. A packet is built from a record's path and a cut alone, so the events
 * of one path and cut are one case whatever their outcome, `from` or evidence: scoring each would
 * judge one packet twice, or against two answers. The one kept is the act first in the procedure's
 * order, which the judge is told to choose first, then the earliest `from`; the rest are dropped
 * and counted.
 */
export function distinctPackets(events: readonly OutcomeEvent[]): {
  kept: OutcomeEvent[];
  dropped: number;
} {
  const kept = new Map<string, OutcomeEvent>();
  for (const event of events) {
    const key = `${event.path}\0${event.cut}`;
    const known = kept.get(key);
    const rank = ACT_ORDER.indexOf(event.outcome);
    if (
      known === undefined ||
      rank < ACT_ORDER.indexOf(known.outcome) ||
      (rank === ACT_ORDER.indexOf(known.outcome) && Date.parse(event.from) < Date.parse(known.from))
    ) {
      kept.set(key, event);
    }
  }
  return { kept: [...kept.values()], dropped: events.length - kept.size };
}

/**
 * At most `perClass` cases of each outcome and 2 of each record, in a seeded order, of the events
 * `distinctPackets` keeps: one case for each packet.
 */
export function drawCases(
  events: readonly OutcomeEvent[],
  perClass: number,
  seed: number
): OutcomeEvent[] {
  const random = seeded(seed);
  const key = (e: OutcomeEvent) => `${e.path}\0${e.cut}`;
  const order = distinctPackets(events).kept.sort((a, b) =>
    key(a) < key(b) ? -1 : key(a) > key(b) ? 1 : 0
  );
  for (let i = order.length - 1; i > 0; i -= 1) {
    const j = Math.floor(random() * (i + 1));
    [order[i], order[j]] = [order[j] as OutcomeEvent, order[i] as OutcomeEvent];
  }
  const ofClass = { close: 0, link: 0, hand_on: 0, ask: 0 };
  const ofRecord = new Map<string, number>();
  const drawn: OutcomeEvent[] = [];
  for (const event of order) {
    const taken = ofRecord.get(event.path) ?? 0;
    if (ofClass[event.outcome] >= perClass || taken >= 2) continue;
    ofClass[event.outcome] += 1;
    ofRecord.set(event.path, taken + 1);
    drawn.push(event);
  }
  return drawn;
}

interface CaseResult {
  event: OutcomeEvent;
  dir: string;
  /** Why the case was not judged, or the judge's answer. */
  outcome: { skipped: string } | { answer: JudgeAnswer };
}

function caseLine(result: CaseResult): string {
  const { event } = result;
  let what: string;
  if ("skipped" in result.outcome) what = result.outcome.skipped;
  else {
    const { answer } = result.outcome;
    what =
      answer.excluded !== null
        ? `${answer.excluded.as}: ${answer.excluded.why}`
        : `verdict ${answer.verdict ?? "none"}`;
  }
  return `- \`${event.path}\` at ${event.cut}, expected ${event.outcome}: ${what}. Packet: ${result.dir}`;
}

async function backtest(argv: string[], deps: AgreementDeps): Promise<number> {
  const o = options(
    argv,
    [
      "clone",
      "server",
      "person",
      "github",
      "email",
      "records-project",
      "since",
      "until",
      "seed",
      "model",
      "reference",
      "out",
    ] as const,
    ["since", "until"]
  );
  const perClass = Number(flag(argv, "--per-class") ?? "50");
  const seed = Number(o?.seed);
  // The live config's `always_ask`, one kind of change per flag.
  const alwaysAsk = argv.flatMap((arg, i) => (arg === "--always-ask" ? [argv[i + 1] ?? ""] : []));
  if (
    o === null ||
    !Number.isInteger(perClass) ||
    perClass < 1 ||
    !Number.isInteger(seed) ||
    alwaysAsk.some((kind) => kind === "" || kind.startsWith("--"))
  ) {
    deps.out(USAGE);
    return 2;
  }
  const noCut = argv.includes("--no-cut");
  const unknown = (why: string): number => {
    deps.out(`graph_items backtest: UNKNOWN: ${why}`);
    return 2;
  };
  let reference: string;
  try {
    reference = await readFile(o.reference, "utf8");
  } catch (error) {
    return unknown(`the reference ${o.reference} cannot be read: ${String(error)}`);
  }

  const listed = await captureCommand(
    [
      "git",
      "-C",
      o.clone,
      "log",
      `--since=${o.since}`,
      `--until=${o.until}`,
      "--name-only",
      "--format=",
      "--",
      "commitments",
      "questions",
      "decisions",
    ],
    { timeoutMs: GIT_TIMEOUT_MS }
  );
  if (listed.timedOut || listed.code !== 0) {
    return unknown(`git log of ${o.clone} failed: ${listed.stderr.trim()}`);
  }
  const paths = [...new Set(listed.stdout.split("\n").filter((p) => p.endsWith(".md")))].sort();
  const history = gitHistory(o.clone);
  const who = { person: o.person, github: o.github, email: o.email };
  const facts = datedFacts(deps.ctx(o.server), deps.dispatchGet, deps.gh);
  const versionsOf = new Map<string, RecordVersion[]>();
  const events: OutcomeEvent[] = [];
  const undated: UndatedOutcome[] = [];
  /** Each record whose history or a source it cites could not be read, with why. */
  const unreadableRecords: string[] = [];
  const [since, until] = [Date.parse(o.since), Date.parse(o.until)];
  for (const path of paths) {
    try {
      const versions = await history(path, EPOCH, o.until);
      const found = await outcomeEvents(path, versions, who, facts);
      versionsOf.set(path, versions);
      // An outcome counts in the window when its cut does; one with no date has no cut, so the
      // version that shows it stands in for one.
      undated.push(
        ...found.undated.filter((u) => Date.parse(u.at) >= since && Date.parse(u.at) <= until)
      );
      events.push(
        ...found.events.filter((e) => Date.parse(e.cut) >= since && Date.parse(e.cut) <= until)
      );
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      unreadableRecords.push(`- \`${path}\`: ${error.message}`);
    }
  }
  const distinct = distinctPackets(events);
  const cases = drawCases(distinct.kept, perClass, seed);
  if (cases.length === 0) {
    return unknown(
      `no dated outcome of ${paths.length} records changed from ${o.since} to ${o.until} (${undated.length} undated, ${unreadableRecords.length} unreadable)`
    );
  }

  let projects: Set<string>;
  const repoProjects = new Map<string, string>();
  try {
    const body = await getOk(deps.dispatchGet, "/api/v1/projects");
    const rows = Array.isArray(body) ? body : field(body, "projects");
    if (!Array.isArray(rows)) throw new Unreadable("/api/v1/projects answered no project list");
    projects = new Set(rows.map((row) => stringField(row, "key")).filter((key) => key !== ""));
    // The live runner's map: each repository's first project by its `default_repo`.
    for (const row of rows) {
      const repo = stringField(row, "default_repo").toLowerCase();
      if (repo !== "" && !repoProjects.has(repo)) repoProjects.set(repo, stringField(row, "key"));
    }
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    return unknown(error.message);
  }
  const work = flag(argv, "--work") ?? (await mkdtemp(join(tmpdir(), "graph-backtest-")));
  const packetDeps: PacketDeps = {
    ctx: deps.ctx(o.server),
    dispatchGet: deps.dispatchGet,
    dispatchRead: deps.dispatchRead,
    gh: deps.gh,
    recordsProject: o["records-project"],
    owner: who,
    alwaysAsk,
    projects,
    repoProjects,
  };

  const results: CaseResult[] = [];
  /** The dating control's cases whose packet holds later evidence. */
  let named = 0;
  for (const event of cases) {
    const versions = versionsOf.get(event.path) ?? [];
    const packet = await buildPacket(event, versions, packetDeps, {
      root: join(work, "cases"),
      cut: !noCut,
    });
    const result = (outcome: CaseResult["outcome"]) =>
      results.push({ event, dir: packet.dir, outcome });
    if (packet.excluded !== null) {
      result({ skipped: `unreadable: ${packet.excluded}` });
      if (noCut) {
        deps.out(
          `dating control: ${event.path} at ${event.cut} (${event.outcome}): unreadable: ${packet.excluded}`
        );
      }
      continue;
    }
    const dating = await packetViolations(packet.dir, event.cut);
    if (noCut) {
      // Built without the cut, every Dispatch read is made as of no time, so a read of no time
      // would name each case whatever the threads hold: the control names only later content.
      if (dating.later.length > 0) named += 1;
      for (const item of dating.later) {
        deps.out(`dating control: ${event.path} at ${event.cut} (${event.outcome}): ${item}`);
      }
      continue;
    }
    const violations = [...dating.later, ...dating.undated];
    if (violations.length > 0) {
      result({ skipped: `refused: ${violations.join("; ")}` });
      continue;
    }
    const prompt = [
      reference.trimEnd(),
      "",
      "---",
      "",
      `Backtest at ${event.cut}: the packet below is all the evidence there is, as it stood then.`,
      "Mode: shadow. One round only: answer with no needs.",
      `Now: ${event.cut}.`,
      "",
      "The packet:",
      "",
      await packetText(packet.dir),
    ].join("\n");
    const answer = await deps.judge({
      dir: packet.dir,
      homes: join(work, "homes"),
      prompt,
      model: o.model,
    });
    const refusal =
      answer.excluded === null ? refusalOf(answer, event.path, o["records-project"]) : null;
    result({
      answer: refusal === null ? answer : { ...answer, excluded: { as: "refused", why: refusal } },
    });
  }

  if (noCut) {
    // Only an unreadable packet gets a result here, so the rest were checked.
    const checked = cases.length - results.length;
    if (named > 0) {
      deps.out(
        `dating control: ${named} of ${checked} readable packets built without the cut hold evidence from after it; ${results.length} unreadable (${work})`
      );
      return 1;
    }
    if (checked === 0) {
      deps.out(
        `dating control: UNKNOWN: each of ${cases.length} packets built without the cut was unreadable, so none was checked`
      );
      return 2;
    }
    deps.out(
      `dating control: no readable packet of ${checked} built without the cut holds evidence from after it (${results.length} unreadable); the packets cannot show the dating works`
    );
    return 0;
  }

  const judged = results.flatMap((r) =>
    "answer" in r.outcome
      ? [{ expected: r.event.outcome, answer: r.outcome.answer, dir: r.dir }]
      : []
  );
  const score = scoreBacktest(judged);
  const unreadable = results.filter(
    (r) => "skipped" in r.outcome && r.outcome.skipped.startsWith("unreadable")
  ).length;
  const refused = results.filter(
    (r) => "skipped" in r.outcome && r.outcome.skipped.startsWith("refused")
  ).length;
  const answeredBy = new Map<string, number>();
  let answeredByNone = 0;
  for (const { answer } of judged) {
    if (answer.models.length === 0) answeredByNone += 1;
    for (const model of answer.models) answeredBy.set(model, (answeredBy.get(model) ?? 0) + 1);
  }
  const answered =
    [...answeredBy].map(([model, runs]) => `${model} (${runs} runs)`).join(", ") || "none";
  const row = (name: string, s: ClassScore) =>
    `| ${name} | ${s.agreed} | ${s.total} | ${lowerText(s)} |`;
  const report = [
    "# graph_items backtest",
    "",
    `Window ${o.since} to ${o.until}; ${cases.length} cases drawn (at most ${perClass} per outcome and 2 per record, seed ${seed}); judge model asked for ${o.model}; models that answered: ${answered}; runs that named no model ${answeredByNone}.`,
    `Left out before judging: undated outcomes ${undated.length}; unreadable records ${unreadableRecords.length}; outcomes that build the same packet as another ${distinct.dropped}; unreadable packets ${unreadable}; packets with evidence after their cut, or with no date ${refused}.`,
    `Left out after judging, judge runs: that called or were offered a tool or ran an advisor ${score.excluded.contaminated}; whose stream showed no tool list ${score.excluded.toolsUnknown}; with a model call that carried no price ${score.excluded.unpriced}; that failed ${score.excluded.failed}; whose answer the runner would refuse ${score.excluded.refused}.`,
    "",
    `| Outcome | Agreed | Total | ${PERCENT} lower bound |`,
    "| --- | --- | --- | --- |",
    ...OUTCOMES.map((outcome) => row(outcome, score.byClass[outcome])),
    row("overall", score.overall),
    row("always ask", score.alwaysAsk),
    "",
    "## Confusion: expected outcome by the judge's verdict",
    "",
    "| expected | close | link | hand_on | ask | none |",
    "| --- | --- | --- | --- | --- | --- |",
    ...OUTCOMES.map((expected) => {
      const counts = score.confusion[expected];
      return `| ${expected} | ${counts.close} | ${counts.link} | ${counts.hand_on} | ${counts.ask} | ${counts.none} |`;
    }),
    "",
    "## Cases",
    "",
    ...results.map(caseLine),
    "",
    "## Records whose history or sources could not be read",
    "",
    ...(unreadableRecords.length === 0 ? ["None."] : unreadableRecords),
    "",
  ].join("\n");
  await writeFile(o.out, report);
  if (score.overall.total === 0) {
    return unknown(`no case was scored of ${cases.length} drawn; the report is ${o.out}`);
  }
  deps.out(
    `graph_items backtest: ${score.overall.agreed} of ${score.overall.total} agreed (${PERCENT} lower bound ${lowerText(score.overall)}); always ask ${score.alwaysAsk.agreed} of ${score.alwaysAsk.total} (${lowerText(score.alwaysAsk)}); report ${o.out}`
  );
  return 0;
}

/** What happened to each path, read once per path over its whole GitHub history. */
function outcomesReader(
  o: Record<"repository" | "server" | "person" | "github" | "email", string>,
  deps: AgreementDeps
): {
  history: (path: string) => Promise<RecordVersion[]>;
  outcomes: (path: string) => Promise<RecordOutcomes>;
} {
  const now = rfc3339(deps.now().getTime());
  const read = githubHistory(o.repository, deps.gh);
  const facts = datedFacts(deps.ctx(o.server), deps.dispatchGet, deps.gh);
  const who = { person: o.person, github: o.github, email: o.email };
  const histories = new Map<string, Promise<RecordVersion[]>>();
  const outcomes = new Map<string, Promise<RecordOutcomes>>();
  const history = (path: string) => {
    let known = histories.get(path);
    if (known === undefined) {
      known = read(path, EPOCH, now);
      histories.set(path, known);
    }
    return known;
  };
  return {
    history,
    outcomes: (path) => {
      let known = outcomes.get(path);
      if (known === undefined) {
        known = history(path).then((versions) => outcomeEvents(path, versions, who, facts));
        outcomes.set(path, known);
      }
      return known;
    },
  };
}

/** The line that names a verdict whose outcome has no date, and the outcome. */
function undatedLine(entry: GraphEntry, undated: UndatedOutcome): string {
  return `undated: ${entry.id} ${entry.item}: the outcome ${undated.commit} shows at ${undated.at} has no date (${undated.evidence.join(", ") || "no source added"})`;
}

async function outcome(argv: string[], deps: AgreementDeps): Promise<number> {
  const o = options(
    argv,
    ["state", "repository", "server", "person", "github", "email", "since", "until"] as const,
    ["since", "until"]
  );
  if (o === null) {
    deps.out(USAGE);
    return 2;
  }
  const entries = await readStateEntries(o.state);
  const reader = outcomesReader(o, deps);
  const rows = await verdictOutcomes(entries, reader.outcomes, { from: o.since, to: o.until });
  const reading = agreementOf(rows);
  const head = `graph_items shadow, outcome within 7 days, ${o.since} to ${o.until}`;
  const named = rows.flatMap(({ entry, undated, unreadable: why }) => [
    ...(undated === null ? [] : [undatedLine(entry, undated)]),
    ...(why === null ? [] : [`unreadable: ${entry.id} ${entry.item}: ${why}`]),
  ]);
  const apart = `${reading.none} with no outcome; ${reading.undated} with an outcome that has no date; ${reading.unreadable} unreadable`;
  if (reading.total === 0) {
    deps.out(
      `${head}: UNKNOWN: no shadow verdict of ${entries.length} entries read has a dated outcome within 7 days (${apart})`
    );
    for (const line of named) deps.out(line);
    return 2;
  }
  const confusion = confusionTable();
  for (const { entry, event, undated, unreadable: why } of rows) {
    if (why === null && undated === null && entry.verdict !== null) {
      confusion[entry.verdict][event?.outcome ?? "none"] += 1;
    }
  }
  const overall = bounded(reading);
  deps.out(
    `${head}: ${reading.agreed} of ${reading.total} agreed (${PERCENT} lower bound ${lowerText(overall)}); ${apart}`
  );
  for (const verdict of OUTCOMES) {
    const s = bounded(reading.byVerdict[verdict]);
    deps.out(`verdict ${verdict}: ${s.agreed} of ${s.total} agreed (lower bound ${lowerText(s)})`);
  }
  deps.out("confusion, verdict by outcome (none: no outcome within 7 days):");
  deps.out("verdict | close | link | hand_on | ask | none");
  for (const verdict of OUTCOMES) {
    const c = confusion[verdict];
    deps.out(`${verdict} | ${c.close} | ${c.link} | ${c.hand_on} | ${c.ask} | ${c.none}`);
  }
  for (const line of named) deps.out(line);
  return 0;
}

/** One row of C-eval's `labels.json`: a shadow verdict, its outcome and the commit it judged. */
interface Label {
  source: "owner-proxy graph_items shadow";
  labeller: "outcome within 7 days (prx-g14)";
  entry: string;
  path: string;
  verdict: Outcome | null;
  outcome: Outcome | null;
  judged_at: string | null;
}

/**
 * One label per final shadow entry made since `--since`. `judged_at` is the newest commit at or
 * before the entry whose text hashes to the entry's revision, and null when no version does: an
 * entry holds the hash of the text it judged and no commit, so a commit is never guessed. An entry
 * whose record's history or sources cannot be read gets no row, since neither field is known; nor
 * does one whose outcome within 7 days has no date, since its outcome is not known.
 */
async function labels(argv: string[], deps: AgreementDeps): Promise<number> {
  const o = options(
    argv,
    ["state", "repository", "server", "person", "github", "email", "since", "out"] as const,
    ["since"]
  );
  if (o === null) {
    deps.out(USAGE);
    return 2;
  }
  const entries = await readStateEntries(o.state);
  if (entries.length === 0) {
    deps.out(`graph_items labels: UNKNOWN: no entry in ${join(o.state, "entries.jsonl")}`);
    return 2;
  }
  const now = deps.now().getTime();
  const reader = outcomesReader(o, deps);
  const rows: Label[] = [];
  const undated: string[] = [];
  const unreadable: string[] = [];
  for (const entry of shadowVerdicts(entries, { from: o.since, to: rfc3339(now) })) {
    const at = Date.parse(entry.at);
    try {
      const judged = (await reader.history(entry.item))
        .filter((v) => Date.parse(v.at) <= at && sha256Hex(v.text) === entry.revision)
        .at(-1);
      // Until 7 days have passed, an outcome can still come.
      let event: OutcomeEvent | null = null;
      if (now - at >= OUTCOME_WINDOW_MS) {
        const found = await reader.outcomes(entry.item);
        event = outcomeOf(entry, found.events);
        const noDate = event === null ? undatedOf(entry, found.undated) : null;
        if (noDate !== null) {
          undated.push(undatedLine(entry, noDate));
          continue;
        }
      }
      rows.push({
        source: "owner-proxy graph_items shadow",
        labeller: "outcome within 7 days (prx-g14)",
        entry: entry.id,
        path: entry.item,
        verdict: entry.verdict,
        outcome: event?.outcome ?? null,
        judged_at: judged?.commit ?? null,
      });
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      unreadable.push(`unreadable: ${entry.id} ${entry.item}: ${error.message}`);
    }
  }
  if (rows.length === 0 && undated.length + unreadable.length > 0) {
    deps.out(
      `graph_items labels: UNKNOWN: of ${undated.length + unreadable.length} shadow verdicts, ${unreadable.length} have a record that cannot be read and ${undated.length} an outcome that has no date; nothing written`
    );
    for (const line of [...undated, ...unreadable]) deps.out(line);
    return 2;
  }
  await writeFile(o.out, `${JSON.stringify(rows, null, 2)}\n`);
  deps.out(
    `graph_items labels: ${rows.length} rows from ${entries.length} entries read, to ${o.out}; ${rows.filter((r) => r.outcome === null).length} with no outcome, ${rows.filter((r) => r.judged_at === null).length} with no judged_at, ${undated.length} with an outcome that has no date, ${unreadable.length} unreadable`
  );
  for (const line of [...undated, ...unreadable]) deps.out(line);
  return 0;
}

export async function main(argv: string[], deps: AgreementDeps): Promise<number> {
  const [command, ...rest] = argv;
  if (command === "backtest") return backtest(rest, deps);
  if (command === "outcome") return outcome(rest, deps);
  if (command === "labels") return labels(rest, deps);
  deps.out(USAGE);
  return 2;
}

if (import.meta.main) {
  const argv = process.argv.slice(2);
  let judgeSetup: Promise<{ omp: string; modelsFile: string | null }> | null = null;
  // The models file of the operator's own profile, which the judge's home gets a copy of.
  const setup = async () => {
    const omp = resolveJudgeOmp(flag(argv, "--omp"), process.env.PATH ?? "");
    return { omp, modelsFile: await modelsFileOf(omp) };
  };
  const code = await main(argv, {
    ctx: (server) => spawnCtx(server),
    dispatchGet: async (path) => {
      const r = await captureCommand(["dispatch", "api", "--path", path], {
        timeoutMs: CTX_READ_TIMEOUT_MS,
      });
      return dispatchApiAnswer(r.code, r.stdout, r.stderr);
    },
    dispatchRead: (key, asOf) =>
      captureText(
        ["dispatch", "read", "--issue", key, ...(asOf === null ? [] : ["--as-of", asOf])],
        CTX_READ_TIMEOUT_MS
      ),
    gh: async (path) => {
      const r = await captureCommand(["gh", "api", "--include", path], {
        timeoutMs: CTX_READ_TIMEOUT_MS,
      });
      return ghAnswer(r.stdout, r.code);
    },
    judge: async ({ dir, homes, prompt, model }) => {
      judgeSetup ??= setup();
      let found: { omp: string; modelsFile: string | null };
      try {
        found = await judgeSetup;
      } catch (error) {
        return {
          verdict: null,
          text: "",
          excluded: { as: "failed", why: String(error) },
          models: [],
        };
      }
      return askPacketJudge(await caseJudgeRequest({ ...found, dir, homes, model }), prompt);
    },
    now: () => new Date(),
    out: (line) => console.log(line),
  });
  process.exit(code);
}
