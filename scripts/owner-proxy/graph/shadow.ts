import { Database } from "bun:sqlite";
import { appendFile, mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import { basename, join } from "node:path";
import { MAX_NEEDED_ISSUES, readJudgeAnswer, type Search } from "./answer.ts";
import {
  type GraphConfig,
  GraphConfigError,
  graphConfigOf,
  isMode,
  type Mode,
  parseDuration,
} from "./config.ts";
import { COST_LINE, costLine, dayOutcomes, type MetricsGet } from "./cost.ts";
import { type GhGet, type PullRequest, reviewCoverage } from "./coverage.ts";
import type { RunCtx } from "./ctx.ts";
import { type GraphEntry, latestEntries, parseGraphEntry, renderGraphEntry } from "./entry.ts";
import { asObject, field, isStrings, stringField } from "./json.ts";
import { isolationFault, type JudgeRun, packetsRootOf } from "./judge.ts";
import { type GraphWorkItem, listGraphWork } from "./listing.ts";
import { datedFacts, githubHistory, outcomeEvents } from "./outcome.ts";
import {
  buildPacket,
  type DispatchRead,
  issueText,
  knownIssueKeys,
  type Packet,
  type PacketDeps,
  PacketUnreadable,
  packetText,
} from "./packet.ts";
import {
  appendRecordEntry,
  inRecord,
  missingFromRecord,
  type RecordDeps,
  recordDay,
  recordName,
} from "./record-doc.ts";
import {
  type DispatchGet,
  type GraphPrevious,
  getOk,
  readGraphAsks,
  readGraphItems,
  Unreadable,
} from "./source.ts";

/**
 * The graph_items kind in shadow, as a program of its own: each wake reads the graph, lists the
 * items to judge, judges each with a judge that has no tools and reads only the packet in its
 * message, and appends what it would do to its own log and to its own section of the day's record
 * document of the records project. It makes no ask, comment, issue or graph write: its only writer
 * is that append, and an answer whose stream shows a tool, an offered tool or an advisor is not used.
 */
export interface ShadowDeps {
  readConfig: (path: string) => Promise<Record<string, unknown>>;
  ctx: (server: string) => RunCtx;
  dispatchGet: DispatchGet;
  /** `dispatch whoami`: its text, which names the session Dispatch records the runner's writes as. */
  dispatchWhoami: () => Promise<{ ok: boolean; text: string }>;
  dispatchRead: DispatchRead;
  /** `dispatch search`, in one project when `project` is set. */
  dispatchSearch: (query: string, project: string | null) => Promise<{ ok: boolean; text: string }>;
  /** Makes the day's record document when the records project holds none. */
  dispatchArtifact: RecordDeps["dispatchArtifact"];
  /** Inserts one entry into the day's record document. */
  dispatchDocEdit: RecordDeps["dispatchDocEdit"];
  gh: GhGet;
  /** Cloud Monitoring's time series, which the report's cost line reads. */
  metrics: MetricsGet;
  judge: (request: { dir: string; prompt: string; model: string }) => Promise<JudgeRun>;
  /** Why the judge's effective settings, read in `dir`, are not isolated, or null when they are. */
  checkJudge: (dir: string) => Promise<string | null>;
  reference: () => Promise<string>;
  now: () => Date;
  newId: () => string;
  out: (line: string) => void;
}

/** The judge's model when neither the config's `model` nor `--model` names one. */
export const DEFAULT_JUDGE_MODEL = "anthropic/claude-opus-5-5";

/** Who Dispatch records the runner's writes as, in the shape of a Dispatch event's `actor`. */
interface DispatchActor {
  kind: string;
  id: string;
}

/**
 * What one wake read and listed, one JSON line of `wakes.jsonl`. `dispatch_actor` is null on a
 * record written before the field and on a wake that could not read it, which wrote nothing.
 */
type WakeRecord =
  | {
      at: string;
      source: "graph_items";
      ok: false;
      reason: string;
      dispatch_actor: DispatchActor | null;
    }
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
      dispatch_actor: DispatchActor | null;
    };

type ReadableWake = Extract<WakeRecord, { ok: true }>;

/** The session an entry names when the runner, not a judge, wrote it. */
const RUNNER_SESSION = "graph-shadow-runner";
/**
 * The ctx session of every call the runner makes, so a graph commit it made would carry
 * `Session: owner-proxy.graph_items.shadow-runner` and the audit's commit check would name it.
 */
export const RUNNER_CTX_SESSION = "owner-proxy.graph_items.shadow-runner";
const SEARCH_BYTES = 8_000;
const DAY_MS = 86_400_000;
/** The record's frontmatter: a quote there is someone else's words, not the owner's edit. */
const FRONTMATTER = /^\uFEFF?---\r?\n[\s\S]*?\r?\n---(?:\r?\n|$)/;

/** Why the judge cost is a floor: model calls with no price, or an advisor whose calls no stream prices. */
function costFloor(unpriced: number, advisor: number): string {
  const causes: string[] = [];
  if (unpriced > 0) causes.push(`${unpriced} model calls carried no price`);
  if (advisor > 0) causes.push(`an advisor ran (${advisor} events) and its calls carry no price`);
  return causes.length === 0 ? "" : `; ${causes.join(" and ")}, so the cost is a floor`;
}

/** Adds reads that failed or were cut after the packet was built to its `packet-status.json`. */
async function addPacketStatus(dir: string, skipped: string[], cut: string[]): Promise<void> {
  if (skipped.length === 0 && cut.length === 0) return;
  const path = join(dir, "packet-status.json");
  const status: unknown = JSON.parse(await readFile(path, "utf8"));
  const before = { skipped: field(status, "skipped"), cut: field(status, "cut") };
  if (!isStrings(before.skipped) || !isStrings(before.cut)) {
    throw new Error(`${path} holds no skipped and cut lists`);
  }
  await writeFile(
    path,
    `${JSON.stringify({ skipped: [...before.skipped, ...skipped], cut: [...before.cut, ...cut] }, null, 2)}\n`
  );
}

const USAGE = `usage:
  graph-shadow wake --config <owner-proxy.yaml> --state <dir> [--repeat <n>] [--omp <binary>] [--model <id>]
  graph-shadow report --state <dir> [--config <owner-proxy.yaml>] [--day <YYYY-MM-DD>]
  graph-shadow check-judge [--omp <path>] [--config <owner-proxy.yaml>] [--model <id>] [--state <dir>]`;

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

/** The runner's entries, one JSON line each in `entries.jsonl`; none when the file is absent. */
export async function readStateEntries(state: string): Promise<GraphEntry[]> {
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
  const actor = raw.dispatch_actor ?? null;
  const kind = field(actor, "kind");
  const id = field(actor, "id");
  if (
    actor !== null &&
    (typeof kind !== "string" || kind === "" || typeof id !== "string" || id === "")
  ) {
    return badWake(i + 1, "a dispatch_actor without its kind and id");
  }
  const dispatch_actor = actor === null ? null : { kind: kind as string, id: id as string };
  if (ok === false) {
    if (typeof reason !== "string") return badWake(i + 1, "an unreadable wake with no reason");
    return { at, source, ok, reason, dispatch_actor };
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
  return { at, source, ok, owner, waiting_on, items, listed, running, waiting, dispatch_actor };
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

/** The actor `dispatch whoami`'s text names: every form of it starts `Session <id> `. */
function actorOf(text: string): DispatchActor | null {
  const id = /^Session (\S+) /.exec(text.trim())?.[1];
  return id === undefined ? null : { kind: "session", id };
}

/**
 * Why a judge's "the owner reversed the last act" does not stand, or null when it does: the
 * owner's reversal is a line of the record's body naming the entry of the act it reverses, and a
 * judge's word alone would otherwise settle an item.
 */
function reversalFault(last: GraphEntry | undefined, record: string): string | null {
  const claim = "the judge answered that the owner reversed the last act";
  if (last === undefined) return `${claim}, but the log holds no act of this item`;
  const line = `Reversed at the owner's word: owner proxy entry ${last.id}`;
  const body = record.replace(FRONTMATTER, "").split(/\r?\n/);
  return body.some((l) => l.trim().replace(/^[-*]\s+/, "") === line)
    ? null
    : `${claim}, but the record's body has no line "${line}"`;
}

/**
 * A line as the terminal gets it: a judge's or a record's text can hold escape sequences that move
 * the cursor or rewrite earlier output, so control characters other than tab and line feed go.
 */
function printable(line: string): string {
  return line.replace(/[^\t\n -~\u00a0-\uffff]/g, "");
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

function promptOf(reference: string, packet: string, round: 1 | 2, now: Date): string {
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
    roundLine,
    "",
    "The packet:",
    "",
    packet,
  ].join("\n");
}

/**
 * The days whose record document Dispatch refused an entry of as too large to store, one line each
 * of the state's `record-full.jsonl`. Every later insert there would be refused too, so the runner
 * sends that document nothing more, on this wake or a later one; the entries stay in
 * `entries.jsonl`, and the report and the audit count them as missing from the record.
 */
class FullRecords {
  private constructor(
    private readonly path: string,
    private readonly days: Set<string>
  ) {}

  static async read(state: string): Promise<FullRecords> {
    const path = join(state, "record-full.jsonl");
    const days = (await readLines(path)).map((value, i) => {
      const day = field(value, "day");
      if (typeof day !== "string" || !/^\d{4}-\d{2}-\d{2}$/.test(day)) {
        throw new Error(`record-full.jsonl record ${i + 1}: no day`);
      }
      return day;
    });
    return new FullRecords(path, new Set(days));
  }

  has(day: string): boolean {
    return this.days.has(day);
  }

  /** The full days from `day` on, in order. */
  since(day: string): string[] {
    return [...this.days].filter((d) => d >= day).sort();
  }

  async add(day: string, at: string, reason: string): Promise<void> {
    if (this.days.has(day)) return;
    this.days.add(day);
    await appendFile(this.path, `${JSON.stringify({ day, at, reason })}\n`);
  }
}

/** Appends an entry to its day's record document; one it cannot add waits for the next wake. */
async function recordEntry(
  deps: ShadowDeps,
  project: string,
  entry: GraphEntry,
  full: FullRecords
): Promise<boolean> {
  const day = recordDay(entry.at);
  const name = `${recordName(day)} of project ${project}`;
  if (full.has(day)) {
    deps.out(
      `graph_items: entry ${entry.id} (${entry.state}) is not sent to ${name}, which Dispatch refused as too large`
    );
    return false;
  }
  const appended = await appendRecordEntry(deps, project, entry);
  if (!appended.ok) {
    if (appended.full) await full.add(day, deps.now().toISOString(), appended.reason);
    deps.out(
      `graph_items: entry ${entry.id} (${entry.state}) is not yet in ${name}: ${appended.reason}`
    );
  }
  return appended.ok;
}

/**
 * Adds to the record documents of the last two UTC days each entry of the log that they lack: one
 * whose sends failed, or that another writer's racing create dropped. A full document is not read.
 */
async function reconcileRecord(
  deps: ShadowDeps,
  project: string,
  entries: readonly GraphEntry[],
  full: FullRecords
): Promise<void> {
  const now = deps.now().getTime();
  for (const day of [now - DAY_MS, now].map((ms) => recordDay(new Date(ms).toISOString()))) {
    const ofDay = entries.filter((e) => recordDay(e.at) === day);
    if (ofDay.length === 0 || full.has(day)) continue;
    let missing: GraphEntry[];
    try {
      missing = await missingFromRecord(deps.dispatchGet, project, ofDay);
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      deps.out(`graph_items record ${day}: ${error.message}`);
      continue;
    }
    let added = 0;
    for (const entry of missing) {
      if (full.has(day)) break;
      if (await recordEntry(deps, project, entry, full)) added += 1;
    }
    if (added > 0) deps.out(`graph_items record ${day}: added ${added} entries it lacked`);
  }
}

class Wake {
  /** The runner's appends go one at a time, so its own two judges never race for a version. */
  private recorded: Promise<unknown> = Promise.resolve();

  constructor(
    private readonly deps: ShadowDeps,
    private readonly state: string,
    private readonly config: GraphConfig,
    private readonly packetDeps: PacketDeps,
    private readonly model: string,
    /** The latest final entry of each item, whose act a reversal names. */
    private readonly acts: ReadonlyMap<string, GraphEntry>,
    private readonly full: FullRecords
  ) {}

  private async append(entry: GraphEntry): Promise<void> {
    await appendFile(
      join(this.state, "entries.jsonl"),
      `${JSON.stringify(parseGraphEntry(entry))}\n`
    );
    this.deps.out(renderGraphEntry(entry).split("\n")[0] as string);
    if (!inRecord(entry)) return;
    const recorded = this.recorded.then(() =>
      recordEntry(this.deps, this.config.recordsProject, entry, this.full)
    );
    this.recorded = recorded.catch(() => undefined);
    await recorded;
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

  private async serveNeeds(searches: Search[], issues: string[], dir: string): Promise<void> {
    const skipped: string[] = [];
    const cut: string[] = [];
    const discovered: string[] = [];
    for (const [i, search] of searches.entries()) {
      const project =
        search.project !== null && this.packetDeps.projects.has(search.project)
          ? search.project
          : null;
      const r = await this.deps.dispatchSearch(search.query, project);
      const name = `search-${i + 1}.md`;
      if (!r.ok) skipped.push(`${name}: ${r.text.trim().split("\n")[0]}`);
      if (r.ok && r.text.length > SEARCH_BYTES) {
        cut.push(`${name}: only its first ${SEARCH_BYTES} characters`);
      }
      const text = r.ok ? r.text.slice(0, SEARCH_BYTES) : `error: ${r.text}`;
      await writeFile(
        join(dir, name),
        `# dispatch search ${search.query}${project === null ? "" : ` (project ${project})`}\n\n${text}\n`
      );
      if (r.ok) discovered.push(...(r.text.match(/\b[A-Z][A-Z0-9]*-\d+\b/g) ?? []));
    }
    const keys = knownIssueKeys(
      [...new Set([...issues, ...discovered])],
      this.packetDeps.projects,
      MAX_NEEDED_ISSUES
    );
    for (const key of keys) {
      const r = await this.deps.dispatchRead(key);
      if (!r.ok) skipped.push(`dispatch ${key}: ${r.text.trim().split("\n")[0]}`);
      await writeFile(
        join(dir, `dispatch-${key}.md`),
        r.ok ? issueText(r.text) : `error: ${r.text.trim().split("\n")[0]}\n`
      );
    }
    await addPacketStatus(dir, skipped, cut);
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
      packet = await buildPacket(work, this.packetDeps, packetsRootOf(this.state));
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
      const run = await this.deps.judge({
        dir: packet.dir,
        prompt: promptOf(reference, await packetText(packet.dir), round, this.deps.now()),
        model: this.model,
      });
      await writeFile(
        join(this.state, "judgements", `${basename(packet.dir)}-round-${round}.json`),
        `${JSON.stringify({ item: work.item, round, ...run }, null, 2)}\n`
      );
      const session = run.session ?? RUNNER_SESSION;
      if (run.failure !== null) return retry(run.failure, session);
      const fault = isolationFault(run);
      if (fault !== null) return retry(fault, session);
      const answer = readJudgeAnswer(run.text, work.item, this.config.recordsProject);
      switch (answer.kind) {
        case "refused":
        case "none":
          return retry(answer.reason, session);
        case "needs":
          if (round !== 1) {
            return retry(
              "the judge requested needs after round one, where no read serves them",
              session
            );
          }
          await this.serveNeeds(answer.searches, answer.issues, packet.dir);
          continue;
        case "reversed": {
          const record = await readFile(join(packet.dir, "record.md"), "utf8");
          const fault = reversalFault(this.acts.get(work.item), record);
          if (fault !== null) return retry(fault, session);
          return this.append(
            this.entry(work, {
              state: "reversed",
              session,
              revision: packet.revision,
              reason: answer.reason,
            })
          );
        }
        case "act":
          return this.append(
            this.entry(work, {
              state: "final",
              session,
              revision: packet.revision,
              verdict: answer.verdict,
              act: answer.act,
              evidence: answer.evidence,
              reason: answer.reason,
            })
          );
      }
    }
  }
}

async function wake(configPath: string, state: string, deps: ShadowDeps): Promise<number> {
  let raw: Record<string, unknown>;
  try {
    raw = await deps.readConfig(configPath);
  } catch (error) {
    deps.out(`graph_items: ${error instanceof Error ? error.message : String(error)}`);
    return 2;
  }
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
  const alwaysAsk = raw.always_ask ?? [];
  const model = raw.model ?? DEFAULT_JUDGE_MODEL;
  if (!isStrings(orgs) || !isStrings(teams) || !isStrings(alwaysAsk) || typeof model !== "string") {
    deps.out(
      "graph_items: the config is refused: github.orgs, github.teams and always_ask must be lists of text, and model text"
    );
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
    return await judgeWake(raw, config, { orgs, teams, alwaysAsk, model }, state, deps);
  } finally {
    lock.close();
  }
}

async function judgeWake(
  raw: Record<string, unknown>,
  config: GraphConfig,
  settings: { orgs: string[]; teams: string[]; alwaysAsk: string[]; model: string },
  state: string,
  deps: ShadowDeps
): Promise<number> {
  const { orgs, teams } = settings;
  const entries = await readStateEntries(state);
  const at = deps.now().toISOString();
  let actor: DispatchActor | null = null;
  const unreadable = async (reason: string): Promise<number> => {
    const record: WakeRecord = {
      at,
      source: "graph_items",
      ok: false,
      reason,
      dispatch_actor: actor,
    };
    await appendFile(join(state, "wakes.jsonl"), `${JSON.stringify(record)}\n`);
    deps.out(`graph_items shadow wake ${at}: unreadable: ${reason}`);
    return 1;
  };
  // Read before any write, reconciliation's too: the audit names the runner's writes by this actor.
  const whoami = await deps.dispatchWhoami();
  actor = whoami.ok ? actorOf(whoami.text) : null;
  if (actor === null) {
    const said = whoami.text.trim().split("\n")[0];
    return unreadable(
      `the runner's Dispatch actor is unknown: dispatch whoami ${whoami.ok ? "named no session" : "failed"}: ${said}`
    );
  }
  const full = await FullRecords.read(state);
  await reconcileRecord(deps, config.recordsProject, entries, full);

  const packets = packetsRootOf(state);
  await mkdir(packets, { recursive: true });
  const isolation = await deps.checkJudge(packets);
  if (isolation !== null) return unreadable(`the judge is not isolated: ${isolation}`);
  const ctx = deps.ctx(config.server);
  const run: RunCtx = (args, options) => ctx(args, { ...options, session: RUNNER_CTX_SESSION });
  const read = await readGraphItems(config.person, run, previousOf(await readWakes(state)));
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
          ((field(row, "default_repo") ?? null) !== null &&
            typeof field(row, "default_repo") !== "string")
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
    owner: { person: config.person, email: config.ownerEmail, github: config.ownerGithub },
    alwaysAsk: settings.alwaysAsk,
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
    dispatch_actor: actor,
  };
  await appendFile(join(state, "wakes.jsonl"), `${JSON.stringify(record)}\n`);
  deps.out(
    `graph_items shadow wake ${at}: owner ${read.owner.length}, waiting_on ${read.waiting_on.length}, ${read.items.length} items; listed ${listing.work.length}, running ${listing.running}, waiting ${listing.waiting}`
  );
  const acts = latestEntries(entries, (e) => e.state === "final");
  const runner = new Wake(deps, state, config, packetDeps, settings.model, acts, full);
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

/**
 * The records the owner owned or waited on through `day`: each readable wake of the state's
 * `wakes.jsonl` before the day ended. Without a wake from before the day began, a record that
 * closed early that day was never listed, so the set is not known.
 */
function pathsOpenOn(wakes: readonly WakeRecord[], day: string): string[] {
  const start = Date.parse(`${day}T00:00:00Z`);
  const readable = wakes.filter(
    (w): w is ReadableWake => w.ok && Date.parse(w.at) < start + DAY_MS
  );
  if (!readable.some((w) => Date.parse(w.at) <= start)) {
    throw new Unreadable(
      `no readable wake at or before ${day}T00:00:00Z, so the records open that day are not known`
    );
  }
  return [...new Set(readable.flatMap((w) => [...w.owner, ...w.waiting_on]))];
}

/**
 * The cost line of `day`: the day's ctx agent cost over the records whose history shows an
 * outcome that day, the records read from the state's wakes rather than a daily record. An outcome
 * with no date that day goes with them, so the line says when its count is a floor.
 */
async function costOf(
  configPath: string | undefined,
  day: string,
  wakes: readonly WakeRecord[],
  deps: ShadowDeps
): Promise<string> {
  if (configPath === undefined) {
    return `${COST_LINE} UNKNOWN (no --config, so graph.metrics_project is not known)`;
  }
  let config: GraphConfig;
  try {
    config = graphConfigOf(await deps.readConfig(configPath), parseDuration);
  } catch (error) {
    const refused = error instanceof GraphConfigError ? "the config is refused: " : "";
    return `${COST_LINE} UNKNOWN (${refused}${error instanceof Error ? error.message : String(error)})`;
  }
  if (config.mode === "off") return `${COST_LINE} off (kinds.graph_items is off)`;
  const until = deps.now().toISOString();
  const who = { person: config.person, github: config.ownerGithub, email: config.ownerEmail };
  return costLine(config.metricsProject, day, deps.metrics, async () => {
    const facts = datedFacts(deps.ctx(config.server), deps.dispatchGet, deps.gh);
    return dayOutcomes(
      pathsOpenOn(wakes, day),
      day,
      until,
      githubHistory(config.repository, deps.gh),
      (path, versions) => outcomeEvents(path, versions, who, facts)
    );
  });
}

const RECORD_LINE = "graph_items entries not yet in the record:";

/**
 * How many entries of the log made on `day` or later their day's record document lacks. The next
 * wake adds those of the last two UTC days; one older than that is the audit's failure. `full`
 * names the days from `day` on whose document Dispatch refused as too large.
 */
async function recordLine(
  configPath: string | undefined,
  day: string,
  entries: readonly GraphEntry[],
  full: readonly string[],
  deps: ShadowDeps
): Promise<string> {
  if (configPath === undefined) {
    return `${RECORD_LINE} UNKNOWN (no --config, so the records project is not known)`;
  }
  let project: string;
  try {
    project = graphConfigOf(await deps.readConfig(configPath), parseDuration).recordsProject;
  } catch (error) {
    const refused = error instanceof GraphConfigError ? "the config is refused: " : "";
    return `${RECORD_LINE} UNKNOWN (${refused}${error instanceof Error ? error.message : String(error)})`;
  }
  if (project === "") return `${RECORD_LINE} UNKNOWN (the config names no records project)`;
  try {
    const since = entries.filter((e) => recordDay(e.at) >= day);
    const missing = (await missingFromRecord(deps.dispatchGet, project, since)).length;
    const refused =
      full.length === 0
        ? ""
        : `; Dispatch refused ${full.map(recordName).join(", ")} as too large, so the runner sends ${full.length === 1 ? "it" : "them"} nothing more`;
    return `${RECORD_LINE} ${missing}${refused}`;
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    return `${RECORD_LINE} UNKNOWN (${error.message})`;
  }
}

async function report(
  state: string,
  deps: ShadowDeps,
  configPath: string | undefined,
  day: string
): Promise<number> {
  const entries = await readStateEntries(state);
  const wakes = await readWakes(state);
  const latest = latestEntries(entries);
  const tools: string[] = [];
  const offered: string[] = [];
  const models = new Set<string>();
  let advisor = 0;
  let unpriced = 0;
  let cost = 0;
  let runs = 0;
  const dir = join(state, "judgements");
  let names: string[] = [];
  try {
    names = (await readdir(dir)).sort();
  } catch (error) {
    if (!absent(error)) throw error;
  }
  let failedEarly = 0;
  for (const name of names) {
    const judgement: unknown = JSON.parse(await readFile(join(dir, name), "utf8"));
    const called = field(judgement, "tools");
    const declared = field(judgement, "declared");
    const spent = field(judgement, "cost");
    const advised = field(judgement, "advisor");
    const unpricedCalls = field(judgement, "unpriced");
    const answered = field(judgement, "models");
    const failure = field(judgement, "failure");
    // These counts are the report's evidence that no judge could write: an uncountable run stops it.
    if (
      !isStrings(called) ||
      (declared !== null && !isStrings(declared)) ||
      typeof spent !== "number" ||
      typeof advised !== "number" ||
      typeof unpricedCalls !== "number" ||
      !isStrings(answered) ||
      (failure !== null && typeof failure !== "string")
    ) {
      throw new Error(`${join(dir, name)} holds no tools, offered tools, advisor, cost and models`);
    }
    runs += 1;
    cost += spent;
    // A run that failed before any model call offered nothing and answered nothing: it is a
    // failed run, not a judge whose tools are unknown.
    if (
      failure !== null &&
      declared === null &&
      called.length === 0 &&
      advised === 0 &&
      answered.length === 0
    ) {
      failedEarly += 1;
      continue;
    }
    tools.push(...called);
    if (declared === null) offered.push("(unknown)");
    else offered.push(...declared);
    advisor += advised;
    unpriced += unpricedCalls;
    for (const model of answered) models.add(model);
  }
  const costText = await costOf(configPath, day, wakes, deps);
  const full = (await FullRecords.read(state)).since(day);
  const recordText = await recordLine(configPath, day, entries, full, deps);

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
  const isolated = tools.length === 0 && offered.length === 0 && advisor === 0;
  lines.push(
    `Wakes: ${wakes.length}, unreadable ${wakes.filter((w) => !w.ok).length}`,
    `${finals.length} items judged: close ${count("close")}, link ${count("link")}, hand_on ${count("hand_on")}, ask ${count("ask")}; retry ${retries.length}`,
    `Judgements in progress ${inProgress.length}`,
    `Judge runs ${runs}: tool calls ${tools.length}, tools offered ${offered.length}, advisor events ${advisor}; failed before a model call ${failedEarly}`,
    `Judge cost: $${cost.toFixed(2)} over ${runs} judge runs${costFloor(unpriced, advisor)}`,
    costText,
    recordText,
    `Judge models: ${[...models].sort().join(", ") || "none"}`,
    isolated
      ? "Writes: only the day's record document: the kind's own section, and the document's heading when it makes the document. No ask, comment, issue or graph write, and no judge had a tool."
      : "Writes: UNKNOWN. A judge called or was offered a tool, or an advisor ran beside it.",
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

export async function main(argv: string[], given: ShadowDeps): Promise<number> {
  const deps: ShadowDeps = { ...given, out: (line) => given.out(printable(line)) };
  const [command, ...rest] = argv;
  const state = flag(rest, "--state");
  if (state === undefined) {
    deps.out(USAGE);
    return 2;
  }
  if (command === "report") {
    const day =
      flag(rest, "--day") ?? new Date(deps.now().getTime() - DAY_MS).toISOString().slice(0, 10);
    const parsed = Date.parse(`${day}T00:00:00Z`);
    if (
      !/^\d{4}-\d{2}-\d{2}$/.test(day) ||
      Number.isNaN(parsed) ||
      new Date(parsed).toISOString().slice(0, 10) !== day
    ) {
      deps.out(USAGE);
      return 2;
    }
    return report(state, deps, flag(rest, "--config"), day);
  }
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
