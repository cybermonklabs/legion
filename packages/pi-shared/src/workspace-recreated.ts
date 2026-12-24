export const WORKSPACE_RECREATED_VARIABLE = "LEGION_WORKSPACE_RECREATED";

export interface WorkspaceRecreatedNotice {
  readonly id: string;
  readonly content: string;
}

export function workspaceRecreated(
  environment: Readonly<Record<string, string | undefined>>
): boolean {
  return environment[WORKSPACE_RECREATED_VARIABLE] === "true";
}

export function workspaceRecreatedNotice(
  environment: Readonly<Record<string, string | undefined>>,
  issue: string
): WorkspaceRecreatedNotice | undefined {
  if (!workspaceRecreated(environment)) return undefined;
  return {
    id: crypto.randomUUID(),
    content:
      `Your workspace was recreated since your last turn, from what was pushed to legion/${issue}. ` +
      "Whatever ended your pod (an eviction, a pod update or a reset), work you had not pushed is gone. " +
      "What no commit held is gone in every case: the files your scratch " +
      "directory held, files git ignores, and anything you started that was running. " +
      "Before you continue, check the workspace against what you remember doing and re-read the " +
      `last handoff recorded on ${issue} with \`dispatch handoff-read --issue ${issue} --phase <phase>\` ` +
      "(plan, implement, test or review); Dispatch keeps it, whatever the workspace lost.",
  };
}
