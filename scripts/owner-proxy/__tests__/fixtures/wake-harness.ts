import type { GraphWakeDeps } from "../../../../skills/owner-proxy/scripts/kinds/graph-items/graph-wake.ts";
import type { DispatchGet } from "../../../../skills/owner-proxy/scripts/lib/commands.ts";
import { type CtxStub, graphCtx, NOW } from "./graph-kind.ts";

export const SESSION = "01930000-0000-7000-8000-0000000000aa";

export const PROJECTS = [
  { key: "ACME", default_repo: "acme/app" },
  { key: "REC", default_repo: null },
];

export function wakeGet(calls: string[], projects: { status: number; body: unknown }): DispatchGet {
  return async (path) => {
    calls.push(`GET ${path}`);
    if (path === "/api/v1/settings/project-default-assignees")
      return { status: 200, body: [{ project: "REC", assignee: "ada@example.org" }] };
    if (path.startsWith("/api/v1/asks/open")) return { status: 200, body: { asks: [] } };
    if (path === "/api/v1/projects") return projects;
    return { status: 404, body: {} };
  };
}

export function wakeDeps(
  state: string,
  ctx: CtxStub,
  over: Partial<GraphWakeDeps> = {}
): GraphWakeDeps & { calls: string[] } {
  const calls: string[] = [];
  let n = 0;
  return {
    calls,
    state,
    run: graphCtx(ctx, calls),
    get: wakeGet(calls, { status: 200, body: { projects: PROJECTS } }),
    whoami: async () => {
      calls.push("dispatch whoami");
      return { ok: true, text: `Session ${SESSION} acts for ada@example.org.` };
    },
    checkJudge: async (dir) => {
      calls.push(`check judge ${dir}`);
      return null;
    },
    now: () => NOW,
    newId: () => `id-${++n}`,
    ...over,
  };
}
