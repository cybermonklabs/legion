import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import type { LegionSessionKind } from "./classify";

export function legionSessionTitle(
  session: LegionSessionKind,
  project: string | undefined
): string | undefined {
  switch (session.kind) {
    case "controller":
      return project ? `Legion controller · ${project.toUpperCase()}` : "Legion controller";
    case "root-architect":
      return `Legion architect · ${session.tree}`;
    case "phase-worker":
      return `Legion ${session.role} · ${session.issue}`;
    case "not-legion":
      return undefined;
  }
}

export async function applySessionTitle(
  pi: Pick<PiApi, "setSessionName">,
  context: SessionContext,
  title: string
): Promise<void> {
  const current = context.sessionManager.getSessionName?.();
  if (current === title) return;
  if (current && context.sessionManager.getHeader?.()?.titleSource !== "auto") return;
  await pi.setSessionName(title);
}
