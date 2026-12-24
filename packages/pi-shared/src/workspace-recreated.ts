export const WORKSPACE_RECREATED_VARIABLE = "LEGION_WORKSPACE_RECREATED";

export const WORKSPACE_AFTER_RELEASE =
  "Before the idle release deletes a pod's disk, it reads the workspace. " +
  "If that read finds a working-copy change or a commit under a working copy, bookmark, local tag " +
  "or side head left with jj new that no branch or tag on origin holds, the pod stays. " +
  "When the disk goes with the pod, the issue's working copy starts from its branch on origin, " +
  "or from the repository's default branch if origin lacks that branch. " +
  "A task's working copy comes back when you run your brief's command for it, from the task's branch on origin. " +
  "Fetch any recovery branch separately. " +
  "Use the repository, branch and commit you recorded before the replacement. " +
  "A commit that an origin fetch left visible after origin rewrote or deleted its branch may not be kept.";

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
      "Compare this workspace with the work you remember before continuing. " +
      "Legion recreated it after your last turn. " +
      `Read the latest handoff with \`dispatch handoff-read --issue ${issue} --phase <phase>\` (plan, implement, test, or review). ` +
      "Dispatch keeps the handoff regardless of what the workspace lost.\n\n" +
      `The issue branch is \`legion/${issue}\`. Check your task for its assigned branch. ${WORKSPACE_AFTER_RELEASE}\n\n` +
      "An eviction, pod update, reset, or idle release by an older Legion version can remove the disk. " +
      "If the disk is gone, so is work stored only on it. " +
      "Check scratch files and files Git ignores even if the disk was kept. " +
      "Processes from the old pod do not survive a pod replacement.",
  };
}
