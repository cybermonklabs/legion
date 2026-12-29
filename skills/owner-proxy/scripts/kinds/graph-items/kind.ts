import type { ProxyConfig } from "../../lib/config.ts";
import { newEntry, type ProxyEntry } from "../../lib/entry.ts";
import type { Ledger } from "../../lib/ledger.ts";
import type { KindRegistration, SourceResult, SourceScope } from "../registry.ts";
import type { GraphDeps } from "./deps.ts";
import { claimGraphJudge, type GraphJudgeJob } from "./kind-judge.ts";
import { graphAskClaims, readGraphSource } from "./kind-source.ts";
import { GRAPH_MAX_RUNNING } from "./listing.ts";
import { graphReportSection } from "./report.ts";

export interface GraphKindDeps {
  graph: (config: ProxyConfig) => GraphDeps;
  ledger: (config: ProxyConfig) => Ledger;
  launch: (job: GraphJudgeJob, config: ProxyConfig) => Promise<{ pid: number }>;
  session: () => string;
  now: () => Date;
}

// The graph_items kind as the engine registers it (C-hooks): its source and the asks it
// claims, its own --no-tools packet judge, its report lines, its cap of 2 and its verdict
// deadline.
export function createGraphKind(deps: GraphKindDeps): KindRegistration {
  const reads = new WeakMap<SourceScope, Promise<SourceResult>>();
  const read = (scope: SourceScope) => {
    let result = reads.get(scope);
    if (result === undefined) {
      result = readGraphSource(scope.config, deps.graph(scope.config));
      reads.set(scope, result);
    }
    return result;
  };
  return {
    kind: "graph_items",
    source: {
      readWaiting: read,
      readFull: read,
      claimDispatchQuestions: (scope) => graphAskClaims(scope.config, deps.graph(scope.config)),
    },
    async judge(work, config) {
      const ledger = deps.ledger(config);
      const job = await claimGraphJudge(work, config, ledger, deps.session(), deps.now());
      try {
        const { pid } = await deps.launch(job, config);
        return { session: job.session, pid };
      } catch (error) {
        const { kind, item, revision, project, mode } = work;
        await ledger.append(
          newEntry({
            kind,
            item,
            revision,
            project,
            mode,
            session: job.session,
            actor: job.session,
            judge_session: job.session,
            type: "retry",
            state: "retry",
            reason: "The judgement process could not start",
            error: error instanceof Error ? error.message : String(error),
            finished: deps.now().toISOString(),
          }),
          { ifLatest: job.claim }
        );
        throw error;
      }
    },
    // The daily report passes the day it names (C-hooks).
    reportSection: (entries: readonly ProxyEntry[], config: ProxyConfig, day: string) =>
      graphReportSection(entries, config, deps.graph(config), day),
    verdictDueMs: (config) => config.graph.verdictDueMs,
    cap: GRAPH_MAX_RUNNING,
  };
}
