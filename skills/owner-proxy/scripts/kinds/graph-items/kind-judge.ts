import { isDeepStrictEqual } from "node:util";
import type { ProxyConfig } from "../../lib/config.ts";
import { newEntry, type ProxyEntry } from "../../lib/entry.ts";
import { stopIsCurrent } from "../../lib/judge-work.ts";
import { type Ledger, LedgerConflictError } from "../../lib/ledger.ts";
import type { JsonValue, WorkItem } from "../registry.ts";
import type { GraphDeps } from "./deps.ts";
import type { GraphEntry } from "./entry.ts";
import { judgeGraphItem as judgeOne } from "./judging.ts";
import { graphItemPath } from "./keys.ts";
import { judgedAct } from "./kind-act.ts";
import { judgingDeps, type RunContext, readRunContext } from "./kind-run.ts";
import { engineRevision } from "./kind-source.ts";
import { graphCandidates, graphWorkOf } from "./listing.ts";

export interface GraphJudgeJob {
  session: string;
  work: WorkItem;
  configPath: string;
  claim: string;
  started: string;
}

const CLAIMABLE = ["found", "slot_free", "retry", "stale_caught", "cancelled"];

function engineFields(job: Pick<GraphJudgeJob, "session" | "work" | "started">) {
  const { kind, item, revision, project, mode, arrived, free_at, slot } = job.work;
  return {
    kind,
    item,
    revision,
    project,
    mode,
    arrived,
    free_at,
    slot,
    session: job.session,
    actor: job.session,
    judge_session: job.session,
    started: job.started,
  };
}

const sameItem = (entry: ProxyEntry, work: WorkItem) =>
  entry.kind === work.kind &&
  entry.item === work.item &&
  isDeepStrictEqual(entry.revision, work.revision);

// The engine's claim, as startJudge writes it for the other kinds: a judging entry on
// the item's latest entry, so a second wake neither lists the item nor starts a judge.
export async function claimGraphJudge(
  work: WorkItem,
  config: ProxyConfig,
  ledger: Ledger,
  session: string,
  now: Date
): Promise<GraphJudgeJob> {
  const records = await ledger.readDays();
  if (config.graph.mode === "off" || stopIsCurrent(records)) {
    throw new Error("This item is outside the running proxy's scope");
  }
  if (graphItemPath(config.graph.repository, work.item) === null) {
    throw new Error(`${work.item} names no record of ${config.graph.repository}`);
  }
  const history = records.filter((entry) => sameItem(entry, work));
  const latest = history.at(-1);
  if (latest && !CLAIMABLE.includes(latest.type)) {
    throw new LedgerConflictError(`Item already has a judge: ${work.item}`);
  }
  if (
    work.entry_id !== (latest?.id ?? null) &&
    !(latest?.type === "slot_free" && history.at(-2)?.id === work.entry_id)
  ) {
    throw new LedgerConflictError(`The work item is no longer current: ${work.item}`);
  }
  const started = now.toISOString();
  const job = { session, work, configPath: config.path, started };
  const claim = await ledger.append(
    newEntry({ ...engineFields(job), type: "judging", state: "judging" }),
    { ifLatest: latest?.id ?? null }
  );
  return { ...job, claim: claim.id };
}

// One judgement of one record. Only a decide judgement of a decide wake performs an act:
// performAct writes whatever it is given, so shadow must never reach it.
export async function runGraphJudge(
  job: GraphJudgeJob,
  config: ProxyConfig,
  deps: GraphDeps,
  ledger: Ledger
): Promise<string> {
  const graph = config.graph;
  const fields = engineFields(job);
  const close = (revision: JsonValue, reason: string) =>
    ledger.append(
      newEntry({
        ...fields,
        revision,
        type: "handled",
        state: "closed",
        reason,
        finished: deps.now().toISOString(),
      }),
      {
        ifLatest: isDeepStrictEqual(revision, job.work.revision) ? job.claim : null,
        ifRunning: true,
      }
    );
  try {
    const path = graphItemPath(graph.repository, job.work.item);
    if (path === null) throw new Error(`${job.work.item} names no record of ${graph.repository}`);
    const ctx: RunContext = await readRunContext(config, deps, ledger, path);
    if (ctx.item === undefined) {
      const reason = "the record is no longer open";
      await close(job.work.revision, reason);
      return reason;
    }
    const recorded: GraphEntry[] = [];
    const listed = graphCandidates({ ...ctx, items: [ctx.item], now: deps.now() });
    const candidate = listed.candidates[0];
    let reason = "the graph kind has no work for this record now";
    if (candidate !== undefined && graph.mode !== "off") {
      // Decide only when the wake that listed the item and the config read now both say
      // decide; otherwise the judgement is a shadow one, and its verdict is recorded.
      const mode = graph.mode === "decide" && job.work.mode === "decide" ? "decide" : "shadow";
      const work = graphWorkOf(candidate, mode, deps.newId);
      const judged = await judgeOne(work, judgingDeps(job, config, deps, ctx, recorded));
      reason = "the graph kind recorded its judgement";
      if (judged !== null) {
        reason = "shadow performs nothing, and keeps the act an earlier decide judgement began";
        if (work.mode === "decide") {
          const last = await judgedAct(judged, work, config, deps, ctx, recorded);
          reason = !recorded.includes(last)
            ? "graph_items left decide before the act, so nothing was written"
            : last.mode === "decide"
              ? `the graph kind recorded ${last.state} for the act`
              : "graph_items left decide before the act; its verdict is kept as a shadow one";
        }
      }
    }
    const entries = [...ctx.entries, ...recorded];
    const last = recorded.at(-1);
    const sha = last?.sha_after ?? ctx.item.sha256;
    const after = graphCandidates({
      ...ctx,
      entries,
      items: [{ ...ctx.item, sha256: sha }],
      now: deps.now(),
    }).candidates[0];
    const revision = engineRevision(sha, after, graph.mode);
    await close(after === undefined ? revision : job.work.revision, reason);
    return reason;
  } catch (error) {
    if (error instanceof LedgerConflictError) throw error;
    const reason = error instanceof Error ? error.message : String(error);
    await ledger.append(
      newEntry({
        ...fields,
        type: "retry",
        state: "retry",
        reason,
        finished: deps.now().toISOString(),
      }),
      { ifLatest: job.claim }
    );
    throw error;
  }
}
