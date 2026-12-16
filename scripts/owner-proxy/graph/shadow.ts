import { appendFile, mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { graphAskLine } from "./ask-marker.ts";
import {
  type GraphConfig,
  GraphConfigError,
  graphConfigOf,
  type Mode,
  parseDuration,
} from "./config.ts";
import { type GhGet, type PullRequest, reviewCoverage } from "./coverage.ts";
import type { RunCtx } from "./ctx.ts";
import { type GraphEntry, GraphEntryError, parseGraphEntry, renderGraphEntry } from "./entry.ts";
import { asObject, field, listField, stringField, stringsField } from "./json.ts";
import { answerOf, type JudgeRun } from "./judge.ts";
import { type GraphWorkItem, listGraphWork } from "./listing.ts";
import {
  buildPacket,
  type DispatchRead,
  issueText,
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
export interface WakeRecord {
  at: string;
  source: "graph_items";
  ok: boolean;
  reason?: string;
  owner?: string[];
  waiting_on?: string[];
  items?: number;
  listed?: string[];
  running?: number;
  waiting?: number;
}

/** The session an entry names when the runner, not a judge, wrote it. */
const RUNNER_SESSION = "graph-shadow-runner";
const MAX_SEARCHES = 3;
const MAX_NEEDED_ISSUES = 5;
const SEARCH_BYTES = 8_000;
const MODES: readonly Mode[] = ["off", "shadow", "decide"];

const USAGE = `usage:
  graph-shadow wake --config <owner-proxy.yaml> --state <dir> [--repeat <n>]
  graph-shadow report --state <dir>`;

function flag(argv: string[], name: string): string | undefined {
  const i = argv.indexOf(name);
  return i === -1 ? undefined : argv[i + 1];
}

async function readLines(path: string): Promise<unknown[]> {
  let text: string;
  try {
    text = await readFile(path, "utf8");
  } catch {
    return [];
  }
  return text
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => JSON.parse(line));
}

async function readEntries(state: string): Promise<GraphEntry[]> {
  return (await readLines(join(state, "entries.jsonl"))).map(parseGraphEntry);
}

async function readWakes(state: string): Promise<WakeRecord[]> {
  return (await readLines(join(state, "wakes.jsonl"))) as WakeRecord[];
}

function previousOf(wakes: readonly WakeRecord[]): GraphPrevious | null {
  const last = wakes.filter((w) => w.ok).at(-1);
  return last === undefined ? null : { owner: last.owner ?? [], waiting_on: last.waiting_on ?? [] };
}

/** The code-owner review kind's mode for a repository's project, as the owner's config sets it. */
function reviewModeOf(raw: Record<string, unknown>, project: string | null): Mode {
  const own =
    project === null
      ? undefined
      : field(field(field(raw.projects, project), "kinds"), "code_owner_reviews");
  const mode = own ?? field(raw.kinds, "code_owner_reviews") ?? "off";
  return MODES.includes(mode as Mode) ? (mode as Mode) : "off";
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
    for (const [i, query] of stringsField(needs, "search").slice(0, MAX_SEARCHES).entries()) {
      const r = await this.deps.dispatchSearch(query);
      await writeFile(
        join(dir, `search-${i + 1}.md`),
        `# dispatch search ${query}\n\n${r.text.slice(0, SEARCH_BYTES)}\n`
      );
    }
    const keys = stringsField(needs, "issues")
      .filter(
        (key) =>
          /^[A-Z][A-Z0-9]*-\d+$/.test(key) &&
          this.packetDeps.projects.has(key.split("-")[0] as string)
      )
      .slice(0, MAX_NEEDED_ISSUES);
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
        join(this.state, "judgements", `${work.entry_id}-round-${round}.json`),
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
      if (
        verdict === null &&
        round === 1 &&
        (stringsField(needs, "search").length > 0 || stringsField(needs, "issues").length > 0)
      ) {
        await this.serveNeeds(needs, packet.dir);
        continue;
      }
      if (verdict === null)
        return retry(stringField(answer, "reason") || "the judge chose no act", session);

      let act = answer.act;
      if (verdict === "ask") {
        act = {
          ...(asObject(act) ?? {}),
          ask_id: null,
          project: this.config.recordsProject,
          reused: false,
          tracked_by: null,
          question: withMarker(stringField(act, "question"), work.item),
        };
      }
      let entry: GraphEntry;
      try {
        entry = parseGraphEntry(
          this.entry(work, {
            state: "final",
            session,
            revision: packet.revision,
            verdict: verdict as GraphEntry["verdict"],
            act: act as GraphEntry["act"],
            evidence: stringsField(answer, "evidence"),
            reason: stringField(answer, "reason"),
          })
        );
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

  await mkdir(state, { recursive: true });
  const entries = await readEntries(state);
  const at = deps.now().toISOString();
  const unreadable = async (reason: string): Promise<number> => {
    const record: WakeRecord = { at, source: "graph_items", ok: false, reason };
    await appendFile(join(state, "wakes.jsonl"), `${JSON.stringify(record)}\n`);
    deps.out(`graph_items shadow wake ${at}: unreadable: ${reason}`);
    return 1;
  };

  const read = await readGraphItems(
    config,
    deps.ctx(config.server),
    previousOf(await readWakes(state))
  );
  if (!read.ok) return unreadable(read.reason);
  const asks = await readGraphAsks(config, entries, deps.dispatchGet);
  if (!asks.ok) return unreadable(asks.reason);
  let projectRows: unknown[];
  try {
    const body = await getOk(deps.dispatchGet, "/api/v1/projects");
    projectRows = Array.isArray(body) ? body : listField(body, "projects");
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
  const run = deps.ctx(config.server);
  const packetDeps: PacketDeps = {
    run,
    dispatchRead: deps.dispatchRead,
    dispatchGet: deps.dispatchGet,
    gh: deps.gh,
    coverage: (pr: PullRequest) =>
      reviewCoverage(
        pr,
        {
          orgs: stringsField(raw.github, "orgs"),
          teams: stringsField(raw.github, "teams"),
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
  await Promise.all(listing.work.map((work) => runner.judge(work)));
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
  const latest = new Map<string, GraphEntry>();
  for (const entry of entries) {
    if (entry.state === "in_progress") continue;
    const known = latest.get(entry.item);
    if (known === undefined || entry.at >= known.at) latest.set(entry.item, entry);
  }
  const judgements: unknown[] = [];
  try {
    for (const name of (await readdir(join(state, "judgements"))).sort()) {
      judgements.push(JSON.parse(await readFile(join(state, "judgements", name), "utf8")));
    }
  } catch {}
  const tools = judgements.flatMap((j) => stringsField(j, "tools"));
  const cost = judgements.reduce<number>((sum, j) => {
    const c = field(j, "cost");
    return sum + (typeof c === "number" ? c : 0);
  }, 0);

  const finals = [...latest.values()].filter((e) => e.state === "final");
  const retries = [...latest.values()].filter((e) => e.state === "retry");
  const count = (verdict: string) => finals.filter((e) => e.verdict === verdict).length;
  const lastOk = wakes.filter((w) => w.ok).at(-1);
  const lines = [`graph_items shadow log: ${state}`];
  if (lastOk === undefined) lines.push("No readable wake yet.");
  else {
    lines.push(
      `Latest readable wake ${lastOk.at}: owner ${lastOk.owner?.length ?? 0}, waiting_on ${lastOk.waiting_on?.length ?? 0}, ${lastOk.items ?? 0} items; listed ${lastOk.listed?.length ?? 0}, running ${lastOk.running ?? 0}, waiting ${lastOk.waiting ?? 0}`
    );
  }
  lines.push(
    `Wakes: ${wakes.length}, unreadable ${wakes.filter((w) => !w.ok).length}`,
    `${finals.length} items judged: close ${count("close")}, link ${count("link")}, hand_on ${count("hand_on")}, ask ${count("ask")}; retry ${retries.length}`,
    `Judge tools called: read ${tools.filter((t) => t === "read").length}; any other tool ${tools.filter((t) => t !== "read").length}`,
    `Judge cost: $${cost.toFixed(2)} over ${judgements.length} judge runs`,
    "Writes: none. In shadow the kind makes no ask, comment, issue or graph write.",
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
