import type { DispatchGet } from "../../lib/commands.ts";
import type { Coverage, GhGet, PullRequest } from "./coverage.ts";
import type { RunCtx } from "./ctx.ts";

export type DispatchRead = (key: string) => Promise<{ ok: boolean; text: string }>;

export interface PacketDeps {
  run: RunCtx;
  dispatchRead: DispatchRead;
  dispatchGet: DispatchGet;
  gh: GhGet;
  coverage: (pr: PullRequest) => Promise<Coverage>;
  projects: ReadonlySet<string>;
  repoProjects: ReadonlyMap<string, string>;
  recordsProject: string;
  owner: { person: string; email: string; github: string };
  alwaysAsk: readonly string[];
}

export class PacketUnreadable extends Error {}
