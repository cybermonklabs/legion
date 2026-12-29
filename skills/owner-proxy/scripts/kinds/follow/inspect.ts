import type { ProxyConfig } from "../../lib/config.ts";
import type { SourceScope } from "../registry.ts";
import { inspectDispatch } from "./dispatch.ts";
import { inspectGitHub } from "./github.ts";
import type { FollowDue, FollowInspection } from "./types.ts";

export function inspectFollow(
  pending: FollowDue,
  mark: string,
  config: ProxyConfig,
  progressOnly = false,
  mode?: SourceScope["mode"]
): Promise<FollowInspection> {
  if (mode?.(pending.decision.project) === "off") return Promise.resolve({ outOfScope: true });
  switch (pending.decision.kind) {
    case "approvals":
    case "questions":
      return inspectDispatch(pending, mark, config, progressOnly);
    case "code_owner_reviews":
    case "deployments":
      return inspectGitHub(pending, mark, config, progressOnly, mode);
  }
}
