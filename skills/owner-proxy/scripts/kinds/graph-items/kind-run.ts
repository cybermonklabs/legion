import type { DispatchGet } from "../../lib/commands.ts";
import { Unreadable } from "../../lib/commands.ts";
import { effectiveMode, type ProxyConfig } from "../../lib/config.ts";
import type { ProxyEntry } from "../../lib/entry.ts";
import { type Ledger, LedgerConflictError, stopIsCurrent } from "../../lib/ledger.ts";
import { performAct } from "./act.ts";
import { type AskState, readGraphAsks } from "./asks.ts";
import { type PullRequest, reviewCoverage } from "./coverage.ts";
import { inDayRecord } from "./daily-counts.ts";
import type { GraphDeps } from "./deps.ts";
import { type GraphEntry, latestEntries } from "./entry.ts";
import type { JudgingDeps } from "./judging.ts";
import type { GraphJudgeJob } from "./kind-judge.ts";
import type { GraphWorkItem } from "./listing.ts";
import type { PacketDeps } from "./packet.ts";
import { type ProjectMap, readProjectMap } from "./projects.ts";
import { appendGraphRecord, readGraphRecords } from "./records.ts";
import { type GraphOpenItem, readGraphItems } from "./source.ts";

export interface RunContext {
  entries: GraphEntry[];
  item: GraphOpenItem | undefined;
  asks: ReadonlyMap<string, AskState>;
  projects: ProjectMap;
  records: readonly ProxyEntry[];
  reference: string;
  ledger: Ledger;
}

// What one judgement reads before it starts: the kind's records, the record as the graph
// lists it now, the kind's asks, the project map and the engine's records for the modes.
export async function readRunContext(
  config: ProxyConfig,
  deps: GraphDeps,
  ledger: Ledger,
  path: string
): Promise<RunContext> {
  const graph = config.graph;
  const get: DispatchGet = deps.dispatchGet;
  const entries = await readGraphRecords(get, graph.recordsProject);
  const read = await readGraphItems(graph.person, deps.run, null);
  if (!read.ok) throw new Unreadable(read.reason);
  const asks = await readGraphAsks(graph, entries, get);
  if (!asks.ok) throw new Unreadable(asks.reason);
  return {
    entries,
    item: read.items.find((item) => item.path === path),
    asks: asks.asks,
    projects: await readProjectMap(get),
    records: await ledger.readDays(),
    reference: await deps.reference(),
    ledger,
  };
}

function packetDeps(config: ProxyConfig, deps: GraphDeps, ctx: RunContext): PacketDeps {
  const graph = config.graph;
  const { repoProjects } = ctx.projects;
  return {
    run: deps.run,
    dispatchRead: deps.dispatchRead,
    dispatchGet: deps.dispatchGet,
    gh: deps.gh,
    coverage: (pr: PullRequest) =>
      reviewCoverage(
        pr,
        {
          orgs: config.github.orgs,
          teams: config.github.teams,
          ownerGithub: graph.ownerGithub,
          ownerEmail: graph.ownerEmail,
          recordsProject: graph.recordsProject,
          modeOf: async (owner, repo) => {
            const project = repoProjects.get(`${owner}/${repo}`.toLowerCase()) ?? null;
            const kind = "code_owner_reviews";
            return {
              mode: effectiveMode(config, ctx.records, kind, project ?? undefined),
              project,
            };
          },
        },
        deps.gh,
        deps.dispatchGet
      ),
    projects: ctx.projects.projects,
    repoProjects,
    recordsProject: graph.recordsProject,
    owner: { person: graph.person, email: graph.ownerEmail, github: graph.ownerGithub },
    alwaysAsk: config.always_ask,
  };
}

// The engine's guard on judgement writes (ifRunning): a judge writes nothing, and acts on
// nothing, once the owner has stopped the proxy.
export async function whileRunning(ledger: Ledger, what: string): Promise<void> {
  if (stopIsCurrent(await ledger.readDays())) {
    throw new LedgerConflictError(`The proxy stopped before ${what}`);
  }
}

// A judgement's in_progress entry stays out of the day document unless it holds an act
// begun, as the removed runner kept it: the engine's judging entry already says a judge runs.
function recorder(config: ProxyConfig, deps: GraphDeps, ctx: RunContext, recorded: GraphEntry[]) {
  return async (entry: GraphEntry) => {
    if (inDayRecord(entry)) {
      await whileRunning(ctx.ledger, "the graph kind recorded its judgement");
      await appendGraphRecord(deps, config.graph.recordsProject, entry);
    }
    recorded.push(entry);
  };
}

export function judgingDeps(
  job: GraphJudgeJob,
  config: ProxyConfig,
  deps: GraphDeps,
  ctx: RunContext,
  recorded: GraphEntry[]
): JudgingDeps {
  return {
    state: deps.state,
    packet: packetDeps(config, deps, ctx),
    search: deps.dispatchSearch,
    judge: deps.judge,
    record: recorder(config, deps, ctx, recorded),
    reference: ctx.reference,
    session: job.session,
    acts: latestEntries(ctx.entries, (entry) => entry.state === "final"),
    now: deps.now,
  };
}

// The act of a decide judgement, through the act executor and the graph writer.
export function judgedAct(
  judged: GraphEntry,
  work: GraphWorkItem,
  config: ProxyConfig,
  deps: GraphDeps,
  ctx: RunContext,
  recorded: GraphEntry[]
): Promise<GraphEntry> {
  const actDeps = {
    graph: deps.graphCommand,
    dispatch: deps.dispatch,
    appendEntry: recorder(config, deps, ctx, recorded),
    now: deps.now,
    repoProjects: ctx.projects.repoProjects,
  };
  return performAct(judged, work, config.graph, actDeps, { dryRunAsks: false });
}
