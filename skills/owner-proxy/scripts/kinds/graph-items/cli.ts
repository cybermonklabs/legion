import { ArgsError, parseFlags } from "./args.ts";
import type { GraphConfig, Mode } from "../../lib/graph-config.ts";
import { CoverageUnreadable, type GhGet, type PullRequest, reviewCoverage } from "./coverage.ts";
import type { RunCtx } from "./ctx.ts";
import type { GraphEntry } from "./entry.ts";
import type { DispatchGet } from "../../lib/commands.ts";
import { readCommand, writeCommand } from "./cli-write.ts";
import { settleCommand } from "./cli-settle.ts";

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
  confirmed: 0,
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

const PR = /^([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+)#(\d+)$/;

async function coveredCommand(
  argv: string[],
  deps: GraphCliDeps,
  configPath: string | undefined
): Promise<number> {
  const named = PR.exec(parseFlags(argv, ["--pr"]).one("--pr") ?? "");
  if (named === null) return usage("--pr <owner>/<repo>#<n> is required");
  const pr: PullRequest = {
    owner: named[1] as string,
    repo: named[2] as string,
    number: Number(named[3]),
  };
  const config = await deps.readConfig(configPath);
  try {
    const coverage = await reviewCoverage(
      pr,
      {
        orgs: deps.orgs,
        teams: deps.teams,
        ownerGithub: config.ownerGithub,
        ownerEmail: config.ownerEmail,
        recordsProject: config.recordsProject,
        modeOf: deps.modeOf,
      },
      deps.gh,
      deps.dispatchGet
    );
    return answer({ ...coverage }, 0);
  } catch (error) {
    if (!(error instanceof CoverageUnreadable)) throw error;
    return answer({ result: "unknown", error: error.message }, EXIT.unknown as number);
  }
}

export async function main(argv: string[], deps: GraphCliDeps): Promise<number> {
  const configPath = argv[0] === "--config" ? argv[1] : undefined;
  const rest = argv[0] === "--config" ? argv.slice(2) : argv;
  const [command, ...flags] = rest;
  try {
    if (command === "read") return await readCommand(flags, deps);
    if (command === "write") return await writeCommand(flags, deps, false);
    if (command === "reverse") return await writeCommand(flags, deps, true);
    if (command === "settle-unknown") return await settleCommand(flags, deps);
    if (command === "covered") return await coveredCommand(flags, deps, configPath);
  } catch (error) {
    if (!(error instanceof ArgsError)) throw error;
    return usage(error.message);
  }
  return usage(`unknown subcommand ${command ?? ""}`);
}
