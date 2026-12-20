import { Database } from "bun:sqlite";
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises";
import { basename, join } from "node:path";
import { MAX_NEEDED_ISSUES, readJudgeAnswer, type Search } from "./answer.ts";
import { flag } from "./args.ts";
import {
  type GraphConfig,
  GraphConfigError,
  graphConfigOf,
  isMode,
  type Mode,
  parseDuration,
} from "./config.ts";
import { type PullRequest, reviewCoverage } from "./coverage.ts";
import type { RunCtx } from "./ctx.ts";
import { DAY_MS } from "./day.ts";
import { type GraphEntry, latestEntries, parseGraphEntry, renderGraphEntry } from "./entry.ts";
import { FRONTMATTER } from "./frontmatter.ts";
import { field, isStrings, stringField } from "./json.ts";
import { isolationFault, type JudgeRun, packetsRootOf } from "./judge.ts";
import { type GraphWorkItem, listGraphWork } from "./listing.ts";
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
import { type ReportDeps, report } from "./report.ts";
import { type GraphPrevious, getOk, readGraphAsks, readGraphItems, Unreadable } from "./source.ts";
import {
  type DispatchActor,
  FullRecords,
  lastReadable,
  readStateEntries,
  readWakes,
  type WakeRecord,
} from "./state.ts";

/**
 * The graph_items kind in shadow, as a program of its own: each wake reads the graph, lists the
 * items to judge, judges each with a judge that has no tools and reads only the packet in its
 * message, and appends what it would do to its own log and to its own section of the day's record
 * document of the records project. It makes no ask, comment, issue or graph write: its only writer
 * is that append, and an answer whose stream shows a tool, an offered tool or an advisor is not used.
 */
export interface ShadowDeps extends ReportDeps {
  /** `dispatch whoami`: its text, which names the session Dispatch records the runner's writes as. */
  dispatchWhoami: () => Promise<{ ok: boolean; text: string }>;
  dispatchRead: DispatchRead;
  /** `dispatch search`, in one project when `project` is set. */
  dispatchSearch: (query: string, project: string | null) => Promise<{ ok: boolean; text: string }>;
  /** Makes the day's record document when the records project holds none. */
  dispatchArtifact: RecordDeps["dispatchArtifact"];
  /** Inserts one entry into the day's record document. */
  dispatchDocEdit: RecordDeps["dispatchDocEdit"];
  judge: (request: { dir: string; prompt: string; model: string }) => Promise<JudgeRun>;
  /** Why the judge's effective settings, read in `dir`, are not isolated, or null when they are. */
  checkJudge: (dir: string) => Promise<string | null>;
  reference: () => Promise<string>;
  newId: () => string;
}

/** The judge's model when neither the config's `model` nor `--model` names one. */
export const DEFAULT_JUDGE_MODEL = "anthropic/claude-opus-5-5";

/** The session an entry names when the runner, not a judge, wrote it. */
const RUNNER_SESSION = "graph-shadow-runner";
/**
 * The ctx session of every call the runner makes, so a graph commit it made would carry
 * `Session: owner-proxy.graph_items.shadow-runner` and the audit's commit check would name it.
 */
export const RUNNER_CTX_SESSION = "owner-proxy.graph_items.shadow-runner";
const SEARCH_BYTES = 8_000;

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
  // The frontmatter is the graph's: a quote there is someone else's words, not the owner's edit.
  const body = record.replace(FRONTMATTER, "").split(/\r?\n/);
  return body.some((l) => l.trim().replace(/^[-*]\s+/, "") === line)
    ? null
    : `${claim}, but the record's body has no line "${line}"`;
}

/**
 * A line as the terminal gets it: a judge's or a record's text can hold escape sequences that move
 * the cursor or rewrite earlier output, so control characters other than tab and line feed go; and
 * bidirectional format characters, which reorder the text after them on screen, go too.
 */
function printable(line: string): string {
  return line.replace(/(?![\t\n])\p{Cc}|[\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/gu, "");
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
  // Read before any write, reconciliation's too: the audit names the runner's writes by this actor.
  const whoami = await deps.dispatchWhoami();
  const actor = whoami.ok ? actorOf(whoami.text) : null;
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
