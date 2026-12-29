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
      "Your workspace was recreated since your last turn. " +
      `The issue branch is \`legion/${issue}\`. The issue working copy starts from that branch on origin, ` +
      "or from the repository's default branch if origin lacks it. " +
      "Run the command in your brief to recreate your task's working copy from its assigned branch on origin. " +
      "Fetch any recovery branch separately. " +
      "Use the repository, full branch ref and exact commit you recorded on the Dispatch task. " +
      "Whatever ended your pod (an eviction, a pod update or a reset), if the disk is gone, work you had not pushed is gone. " +
      "That includes the files your scratch directory held and files git ignores. " +
      "If the volume was kept and the repository moved, check the old workspace for work you did not push. " +
      "Processes from the old pod do not survive a replacement. " +
      "Before you continue, check the workspace against what you remember doing and re-read the " +
      `last handoff recorded on ${issue} with \`dispatch handoff-read --issue ${issue} --phase <phase>\` ` +
      "(plan, implement, test or review); Dispatch keeps it, whatever the workspace lost.",
  };
}
