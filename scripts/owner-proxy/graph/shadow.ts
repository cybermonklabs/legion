import { Database } from "bun:sqlite";
import { appendFile, mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import { basename, join } from "node:path";
import { graphAskLine } from "./ask-marker.ts";
import {
  type GraphConfig,
  GraphConfigError,
  graphConfigOf,
  isMode,
  type Mode,
  parseDuration,
} from "./config.ts";
import { type GhGet, type PullRequest, reviewCoverage } from "./coverage.ts";
import type { RunCtx } from "./ctx.ts";
import {
  type GraphEntry,
  GraphEntryError,
  latestEntries,
  parseGraphEntry,
  renderGraphEntry,
} from "./entry.ts";
import { asObject, field, isStrings, stringField, stringsField } from "./json.ts";
import { answerOf, type JudgeRun } from "./judge.ts";
import { type GraphWorkItem, listGraphWork } from "./listing.ts";
import {
  buildPacket,
  type DispatchRead,
  issueText,
  knownIssueKeys,
  type Packet,
  type PacketDeps,
  PacketUnreadable,
} from "./packet.ts";
import {
  type DispatchGet,
  type GraphPrevious,
  getOk,
  readGraphAsks,
  readGraphItems,
  Unreadable,
} from "./source.ts";

/**
 * The graph_items kind in shadow, as a program of its own: each
 * wake reads the graph, lists the items to judge, judges each with a judge that can only read its
 * evidence, and appends what it would do to its own log. It makes no ask, comment, issue or graph
 * write: its dependencies hold no writer, and a judge answer that came from any tool but `read`
 * is not used.
 */
export interface ShadowDeps {
  readConfig: (path: string) => Promise<Record<string, unknown>>;
  ctx: (server: string) => RunCtx;
  dispatchGet: DispatchGet;
  dispatchRead: DispatchRead;
  dispatchSearch: (query: string) => Promise<{ ok: boolean; text: string }>;
  gh: GhGet;
  judge: (request: { dir: string; prompt: string }) => Promise<JudgeRun>;
  reference: () => Promise<string>;
  now: () => Date;
  newId: () => string;
  out: (line: string) => void;
}

/** What one wake read and listed, one JSON line of `wakes.jsonl`. */
export type WakeRecord =
  | { at: string; source: "graph_items"; ok: false; reason: string }
  | {
      at: string;
      source: "graph_items";
      ok: true;
      owner: string[];
      waiting_on: string[];
      items: number;
      listed: string[];
      running: number;
      waiting: number;
    };

type ReadableWake = Extract<WakeRecord, { ok: true }>;

/** The session an entry names when the runner, not a judge, wrote it. */
const RUNNER_SESSION = "graph-shadow-runner";
const MAX_SEARCHES = 3;
const MAX_NEEDED_ISSUES = 5;
const SEARCH_BYTES = 8_000;

const USAGE = `usage:
  graph-shadow wake --config <owner-proxy.yaml> --state <dir> [--repeat <n>]
  graph-shadow report --state <dir>`;

export function flag(argv: string[], name: string): string | undefined {
  const i = argv.indexOf(name);
  return i === -1 ? undefined : argv[i + 1];
}

/** True for a read that failed only because the file or directory does not exist yet. */
function absent(error: unknown): boolean {
  return field(error, "code") === "ENOENT";
}

async function readLines(path: string): Promise<unknown[]> {
  let text: string;
  try {
    text = await readFile(path, "utf8");
  } catch (error) {
    if (absent(error)) return [];
    throw error;
  }
  return text
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => JSON.parse(line));
}

async function readEntries(state: string): Promise<GraphEntry[]> {
  return (await readLines(join(state, "entries.jsonl"))).map(parseGraphEntry);
}

function badWake(n: number, what: string): never {
  throw new Error(`wakes.jsonl record ${n}: ${what}`);
}

/** One record of `wakes.jsonl`. The empty-read check compares with it, so a guess is refused. */
function parseWake(value: unknown, i: number): WakeRecord {
  const raw = asObject(value);
  if (raw === null) return badWake(i + 1, "not an object");
  const { at, source, ok, reason, owner, waiting_on, items, listed, running, waiting } = raw;
  if (typeof at !== "string" || source !== "graph_items") {
    return badWake(i + 1, "not a graph_items wake");
  }
  if (ok === false) {
    if (typeof reason !== "string") return badWake(i + 1, "an unreadable wake with no reason");
    return { at, source, ok, reason };
  }
  if (
    ok !== true ||
    !isStrings(owner) ||
    !isStrings(waiting_on) ||
    !isStrings(listed) ||
    typeof items !== "number" ||
    typeof running !== "number" ||
    typeof waiting !== "number"
  ) {
    return badWake(i + 1, "a readable wake without its paths and counts");
  }
  return { at, source, ok, owner, waiting_on, items, listed, running, waiting };
}

async function readWakes(state: string): Promise<WakeRecord[]> {
  return (await readLines(join(state, "wakes.jsonl"))).map(parseWake);
}

function lastReadable(wakes: readonly WakeRecord[]): ReadableWake | undefined {
  return wakes.filter((w): w is ReadableWake => w.ok).at(-1);
}

function previousOf(wakes: readonly WakeRecord[]): GraphPrevious | null {
  const last = lastReadable(wakes);
  return last === undefined ? null : { owner: last.owner, waiting_on: last.waiting_on };
}

/** The code-owner review kind's mode for a repository's project, as the owner's config sets it. */
function reviewModeOf(raw: Record<string, unknown>, project: string | null): Mode {
  const own =
    project === null
      ? undefined
      : field(field(field(raw.projects, project), "kinds"), "code_owner_reviews");
  const mode = own ?? field(raw.kinds, "code_owner_reviews") ?? "off";
  if (!isMode(mode)) {
    const where = own === undefined ? "" : `projects.${project}.`;
    throw new GraphConfigError(`${where}kinds.code_owner_reviews must be off, shadow or decide`);
  }
  return mode;
}

function withMarker(question: string, item: string): string {
  const line = graphAskLine(item);
  return question.split(/\r?\n/).includes(line) ? question : `${question.trimEnd()}\n\n${line}`;
}

function promptOf(reference: string, files: string[], round: 1 | 2, now: Date): string {
  const roundLine =
    round === 1
      ? "Round 1 of 2."
      : "Round 2 of 2: the results of your needs are in the packet. Choose now, with no needs.";
  return [
    reference.trimEnd(),
    "",
    "---",
    "",
    "Mode: shadow. Your answer is recorded; nothing is written.",
    `Now: ${now.toISOString()}.`,
    "The packet is your working directory. Its files:",
    ...files.map((file) => `- ${file}`),
    "",
    roundLine,
  ].join("\n");
}

class Wake {
  constructor(
    private readonly deps: ShadowDeps,
    private readonly state: string,
    private readonly config: GraphConfig,
    private readonly packetDeps: PacketDeps
  ) {}

  private async append(entry: GraphEntry): Promise<void> {
    await appendFile(
      join(this.state, "entries.jsonl"),
      `${JSON.stringify(parseGraphEntry(entry))}\n`
    );
    this.deps.out(renderGraphEntry(entry).split("\n")[0] as string);
  }

  private entry(work: GraphWorkItem, over: Partial<GraphEntry>): GraphEntry {
    return {
      kind: "graph_items",
      id: work.entry_id,
      at: this.deps.now().toISOString(),
      session: RUNNER_SESSION,
      item: work.item,
      revision: work.revision,
      roles: work.roles,
      mode: "shadow",
      state: "in_progress",
      verdict: null,
      act: null,
      evidence: [],
      reason: `listed: ${work.reason}`,
      sha_after: null,
      sha_expected: null,
      reverse: null,
      ...over,
    };
  }

  private async serveNeeds(needs: unknown, dir: string): Promise<void> {
    const discovered: string[] = [];
    for (const [i, query] of stringsField(needs, "search").slice(0, MAX_SEARCHES).entries()) {
      const r = await this.deps.dispatchSearch(query);
      const text = r.ok ? r.text : `error: ${r.text}`;
      await writeFile(
        join(dir, `search-${i + 1}.md`),
        `# dispatch search ${query}\n\n${text.slice(0, SEARCH_BYTES)}\n`
      );
      if (r.ok) discovered.push(...(r.text.match(/\b[A-Z][A-Z0-9]*-\d+\b/g) ?? []));
    }
    const keys = knownIssueKeys(
      [...new Set([...stringsField(needs, "issues"), ...discovered])],
      this.packetDeps.projects,
      MAX_NEEDED_ISSUES
    );
    for (const key of keys) {
      const r = await this.deps.dispatchRead(key);
      await writeFile(
        join(dir, `dispatch-${key}.md`),
        r.ok ? issueText(r.text) : `error: ${r.text.trim().split("\n")[0]}\n`
      );
    }
  }

  async judge(work: GraphWorkItem): Promise<void> {
    await this.append(this.entry(work, {}));
    try {
      await this.judgeListed(work);
    } catch (error) {
      await this.append(
        this.entry(work, {
          state: "retry",
          reason: `the judgement failed: ${error instanceof Error ? error.message : String(error)}`,
        })
      );
    }
  }

  private async judgeListed(work: GraphWorkItem): Promise<void> {
    let packet: Packet;
    try {
      packet = await buildPacket(work, this.packetDeps, join(this.state, "packets"));
    } catch (error) {
      if (!(error instanceof PacketUnreadable)) throw error;
      await this.append(
        this.entry(work, {
          state: "retry",
          reason: `the evidence could not be read: ${error.message}`,
        })
      );
      return;
    }
    const retry = (reason: string, session = RUNNER_SESSION) =>
      this.append(this.entry(work, { state: "retry", revision: packet.revision, session, reason }));
    const reference = await this.deps.reference();
    await mkdir(join(this.state, "judgements"), { recursive: true });

    for (const round of [1, 2] as const) {
      const files = (await readdir(packet.dir)).sort();
      const run = await this.deps.judge({
        dir: packet.dir,
        prompt: promptOf(reference, files, round, this.deps.now()),
      });
      await writeFile(
        join(this.state, "judgements", `${basename(packet.dir)}-round-${round}.json`),
        `${JSON.stringify({ item: work.item, round, ...run }, null, 2)}\n`
      );
      const session = run.session ?? RUNNER_SESSION;
      if (run.failure !== null) return retry(run.failure, session);
      const others = [...new Set(run.tools.filter((tool) => tool !== "read"))];
      if (others.length > 0) {
        return retry(
          `the judge called ${others.join(", ")}, a tool other than read; its answer is not used`,
          session
        );
      }
      const answer = answerOf(run.text);
      if (answer === null) return retry("the judge gave no JSON answer", session);
      const verdict = answer.verdict ?? null;
      const needs = answer.needs;
      const searches = field(needs, "search") ?? [];
      const issues = field(needs, "issues") ?? [];
      if (
        (needs !== undefined && needs !== null && asObject(needs) === null) ||
        !isStrings(searches) ||
        !isStrings(issues) ||
        searches.length > MAX_SEARCHES ||
        issues.length > MAX_NEEDED_ISSUES ||
        searches.some((query) => query.trim() === "")
      ) {
        return retry(
          "the judge's needs are refused: expected up to 3 searches and 5 issue keys",
          session
        );
      }
      const hasNeeds = searches.length > 0 || issues.length > 0;
      if (hasNeeds && (round !== 1 || verdict !== null)) {
        return retry(
          "the judge requested unserved needs with a verdict or after round one",
          session
        );
      }
      if (hasNeeds) {
        await this.serveNeeds(needs, packet.dir);
        continue;
      }
      if (verdict === null)
        return retry(stringField(answer, "reason") || "the judge chose no act", session);

      let act = answer.act;
      if (verdict === "ask") {
        const question = field(act, "question");
        act = {
          ...(asObject(act) ?? {}),
          ask_id: null,
          project: this.config.recordsProject,
          reused: false,
          tracked_by: null,
          // The marker alone is no question: an empty one stays empty for the entry to refuse.
          question:
            typeof question === "string" && question.trim() !== ""
              ? withMarker(question, work.item)
              : question,
        };
      }
      let entry: GraphEntry;
      try {
        entry = parseGraphEntry({
          ...this.entry(work, { state: "final", session, revision: packet.revision }),
          verdict,
          act,
          evidence: answer.evidence ?? [],
          reason: answer.reason ?? "",
        });
      } catch (error) {
        if (!(error instanceof GraphEntryError)) throw error;
        return retry(`the judge's answer is refused: ${error.message}`, session);
      }
      return this.append(entry);
    }
  }
}

async function wake(configPath: string, state: string, deps: ShadowDeps): Promise<number> {
  const raw = await deps.readConfig(configPath);
  let config: GraphConfig;
  try {
    config = graphConfigOf(raw, parseDuration);
  } catch (error) {
    if (!(error instanceof GraphConfigError)) throw error;
    deps.out(`graph_items: the config is refused: ${error.message}`);
    return 2;
  }
  if (config.mode === "off") {
    deps.out(config.declared ? "graph_items: off" : "graph_items: off (not in config)");
    return 0;
  }
  if (config.mode === "decide") {
    deps.out(
      "graph_items: decide is not run here; this runner judges in shadow only and writes nothing"
    );
    return 2;
  }
  const orgs = field(raw.github, "orgs") ?? [];
  const teams = field(raw.github, "teams") ?? [];
  if (!isStrings(orgs) || !isStrings(teams)) {
    deps.out("graph_items: the config is refused: github.orgs and github.teams must be lists");
    return 2;
  }

  await mkdir(state, { recursive: true });
  // A database lock is released on process death, unlike a lock-directory reservation.
  const lock = new Database(join(state, "wake.sqlite"), { create: true });
  try {
    try {
      lock.exec("BEGIN EXCLUSIVE");
    } catch (error) {
      if (field(error, "code") !== "SQLITE_BUSY") throw error;
      deps.out("graph_items: a wake is already running for this state directory");
      return 1;
    }
    return await judgeWake(raw, config, orgs, teams, state, deps);
  } finally {
    lock.close();
  }
}

async function judgeWake(
  raw: Record<string, unknown>,
  config: GraphConfig,
  orgs: string[],
  teams: string[],
  state: string,
  deps: ShadowDeps
): Promise<number> {
  const entries = await readEntries(state);
  const at = deps.now().toISOString();
  const unreadable = async (reason: string): Promise<number> => {
    const record: WakeRecord = { at, source: "graph_items", ok: false, reason };
    await appendFile(join(state, "wakes.jsonl"), `${JSON.stringify(record)}\n`);
    deps.out(`graph_items shadow wake ${at}: unreadable: ${reason}`);
    return 1;
  };

  const run = deps.ctx(config.server);
  const read = await readGraphItems(config, run, previousOf(await readWakes(state)));
  if (!read.ok) return unreadable(read.reason);
  const asks = await readGraphAsks(config, entries, deps.dispatchGet);
  if (!asks.ok) return unreadable(asks.reason);
  let projectRows: unknown[];
  try {
    const body = await getOk(deps.dispatchGet, "/api/v1/projects");
    const rows = Array.isArray(body) ? body : field(body, "projects");
    if (!Array.isArray(rows)) throw new Unreadable("/api/v1/projects answered no project list");
    if (
      rows.some(
        (row) =>
          !/^[A-Z][A-Z0-9]*$/.test(stringField(row, "key")) ||
          (field(row, "default_repo") !== null && typeof field(row, "default_repo") !== "string")
      )
    ) {
      throw new Unreadable("/api/v1/projects answered an unreadable project");
    }
    projectRows = rows;
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    return unreadable(error.message);
  }

  const projects = new Set(
    projectRows.map((row) => stringField(row, "key")).filter((key) => key !== "")
  );
  const repoProjects = new Map<string, string>();
  for (const row of projectRows) {
    const repo = stringField(row, "default_repo").toLowerCase();
    if (repo !== "" && !repoProjects.has(repo)) repoProjects.set(repo, stringField(row, "key"));
  }
  const packetDeps: PacketDeps = {
    run,
    dispatchRead: deps.dispatchRead,
    dispatchGet: deps.dispatchGet,
    gh: deps.gh,
    coverage: (pr: PullRequest) =>
      reviewCoverage(
        pr,
        {
          orgs,
          teams,
          ownerGithub: config.ownerGithub,
          ownerEmail: config.ownerEmail,
          recordsProject: config.recordsProject,
          modeOf: async (owner, repo) => {
            const project = repoProjects.get(`${owner}/${repo}`.toLowerCase()) ?? null;
            return { mode: reviewModeOf(raw, project), project };
          },
        },
        deps.gh,
        deps.dispatchGet
      ),
    projects,
    repoProjects,
    recordsProject: config.recordsProject,
    ownerEmail: config.ownerEmail,
  };

  const listing = listGraphWork({
    config,
    items: read.items,
    entries,
    asks: asks.asks,
    now: deps.now(),
    newId: deps.newId,
  });
  const record: WakeRecord = {
    at,
    source: "graph_items",
    ok: true,
    owner: read.owner,
    waiting_on: read.waiting_on,
    items: read.items.length,
    listed: listing.work.map((work) => work.item),
    running: listing.running,
    waiting: listing.waiting,
  };
  await appendFile(join(state, "wakes.jsonl"), `${JSON.stringify(record)}\n`);
  deps.out(
    `graph_items shadow wake ${at}: owner ${read.owner.length}, waiting_on ${read.waiting_on.length}, ${read.items.length} items; listed ${listing.work.length}, running ${listing.running}, waiting ${listing.waiting}`
  );
  const runner = new Wake(deps, state, config, packetDeps);
  const judged = await Promise.allSettled(listing.work.map((work) => runner.judge(work)));
  for (const result of judged) {
    if (result.status === "rejected") throw result.reason;
  }
  return 0;
}

function actLine(entry: GraphEntry): string {
  const act = entry.act;
  switch (act?.type) {
    case "close":
      return `close (${act.status}) on ${act.evidence.source}`;
    case "link":
      return `link ${act.urls.join(", ")}`;
    case "hand_on":
      return `hand on to ${act.to} by ${act.via}${act.url === "" ? "" : ` on ${act.url}`}`;
    default:
      return entry.verdict ?? entry.state;
  }
}

async function report(state: string, deps: ShadowDeps): Promise<number> {
  const entries = await readEntries(state);
  const wakes = await readWakes(state);
  const latest = latestEntries(entries);
  const tools: string[] = [];
  let cost = 0;
  let runs = 0;
  const dir = join(state, "judgements");
  let names: string[] = [];
  try {
    names = (await readdir(dir)).sort();
  } catch (error) {
    if (!absent(error)) throw error;
  }
  for (const name of names) {
    const judgement: unknown = JSON.parse(await readFile(join(dir, name), "utf8"));
    const called = field(judgement, "tools");
    const spent = field(judgement, "cost");
    // The tool count is the report's evidence that no judge wrote: an uncountable run stops it.
    if (!isStrings(called) || typeof spent !== "number") {
      throw new Error(`${join(dir, name)} holds no list of tools and cost`);
    }
    tools.push(...called);
    cost += spent;
    runs += 1;
  }

  const finals = [...latest.values()].filter((e) => e.state === "final");
  const retries = [...latest.values()].filter((e) => e.state === "retry");
  const inProgress = [...latest.values()].filter((e) => e.state === "in_progress");
  const count = (verdict: string) => finals.filter((e) => e.verdict === verdict).length;
  const lastOk = lastReadable(wakes);
  const lines = [`graph_items shadow log: ${state}`];
  if (lastOk === undefined) lines.push("No readable wake yet.");
  else {
    lines.push(
      `Latest readable wake ${lastOk.at}: owner ${lastOk.owner.length}, waiting_on ${lastOk.waiting_on.length}, ${lastOk.items} items; listed ${lastOk.listed.length}, running ${lastOk.running}, waiting ${lastOk.waiting}`
    );
  }
  lines.push(
    `Wakes: ${wakes.length}, unreadable ${wakes.filter((w) => !w.ok).length}`,
    `${finals.length} items judged: close ${count("close")}, link ${count("link")}, hand_on ${count("hand_on")}, ask ${count("ask")}; retry ${retries.length}`,
    `Judgements in progress ${inProgress.length}`,
    `Judge tools called: read ${tools.filter((t) => t === "read").length}; any other tool ${tools.filter((t) => t !== "read").length}`,
    `Judge cost: $${cost.toFixed(2)} over ${runs} judge runs`,
    tools.some((tool) => tool !== "read")
      ? "Writes: UNKNOWN. A judge called a tool other than read."
      : "Writes: none. In shadow the kind makes no ask, comment, issue or graph write.",
    ""
  );
  const asks = finals.filter((e) => e.act?.type === "ask");
  lines.push(`## Would ask the owner (${asks.length})`, "");
  for (const entry of asks) {
    if (entry.act?.type !== "ask") continue;
    const options = entry.act.options.map((o) => o.label).join(" | ");
    lines.push(
      `- \`${entry.item}\` (${entry.roles.join(", ")}): ${entry.act.question.split("\n")[0]}`
    );
    lines.push(`  Options: ${options || "none"}. ${entry.reason}`);
  }
  const settled = finals.filter((e) => e.act?.type !== "ask");
  lines.push("", `## Settled without the owner (${settled.length})`, "");
  for (const entry of settled)
    lines.push(
      `- \`${entry.item}\` (${entry.roles.join(", ")}): ${actLine(entry)}. ${entry.reason}`
    );
  lines.push("", `## Judged again on a later wake (${retries.length})`, "");
  for (const entry of retries) lines.push(`- \`${entry.item}\`: ${entry.reason}`);
  for (const line of lines) deps.out(line);
  return 0;
}

export async function main(argv: string[], deps: ShadowDeps): Promise<number> {
  const [command, ...rest] = argv;
  const state = flag(rest, "--state");
  if (state === undefined) {
    deps.out(USAGE);
    return 2;
  }
  if (command === "report") return report(state, deps);
  if (command !== "wake") {
    deps.out(USAGE);
    return 2;
  }
  const config = flag(rest, "--config");
  const repeat = Number(flag(rest, "--repeat") ?? "1");
  if (config === undefined || !Number.isInteger(repeat) || repeat < 1) {
    deps.out(USAGE);
    return 2;
  }
  let code = 0;
  for (let i = 0; i < repeat; i++) {
    code = await wake(config, state, deps);
    if (code !== 0) break;
  }
  return code;
}
