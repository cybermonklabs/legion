import type { DispatchGet } from "../../lib/commands.ts";
import type { GraphConfig, Mode } from "../../lib/graph-config.ts";
import type { GhGet } from "./coverage.ts";
import type { RunCtx } from "./ctx.ts";
import type { GraphEntry } from "./entry.ts";

// What graph.ts's subcommands share: their deps, exit codes and the one JSON line each prints.
export interface GraphCliDeps {
  run: RunCtx;
  readConfig: (path?: string) => Promise<GraphConfig>;
  readEntry: (id: string) => Promise<GraphEntry[]>;
  appendEntry: (entry: GraphEntry) => Promise<void>;
  now: () => Date;
  gh: GhGet;
  dispatchGet: DispatchGet;
  modeOf: (owner: string, repo: string) => Promise<{ mode: Mode; project: string | null }>;
  orgs: readonly string[];
  teams: readonly string[];
}

export const EXIT: Record<string, number> = {
  written: 0,
  unchanged: 0,
  planned: 0,
  confirmed: 0,
  kept: 0,
  requeued: 0,
  usage: 2,
  stale: 3,
  refused: 4,
  not_written: 5,
  unknown: 6,
};

export function answer(out: Record<string, unknown>, code: number): number {
  console.log(JSON.stringify(out));
  return code;
}

export function usage(error: string): number {
  return answer({ result: "usage", error }, EXIT.usage as number);
}
