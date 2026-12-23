export const WORKSPACE_RECREATED_VARIABLE = "LEGION_WORKSPACE_RECREATED";

export const WORKSPACE_AFTER_RELEASE =
  "Before the idle release deletes a pod's disk, it reads the workspace. " +
  "If that read finds a working-copy change or a commit under a working copy, bookmark, local tag " +
  "or side head left with jj new that no branch or tag on origin holds, the pod stays. " +
  "When the disk goes with the pod, each assigned working copy starts from its assigned branch " +
  "(the repository's default branch if nothing was pushed). Fetch any recovery branch separately. " +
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
      `Your workspace was recreated since your last turn. The issue branch is legion/${issue}. Your task can name a different assigned branch. ` +
      `${WORKSPACE_AFTER_RELEASE} ` +
      "If anything else ended your pod (an eviction, a pod update, a reset, or an idle release made by a " +
      "Legion release before this one), work you had not pushed is gone. " +
      "What no commit held is gone in every case: the files your scratch " +
      "directory held, files git ignores, and anything you started that was running. " +
      "Before you continue, check the workspace against what you remember doing and re-read the " +
      `last handoff recorded on ${issue} with \`dispatch handoff-read --issue ${issue} --phase <phase>\` ` +
      "(plan, implement, test or review); Dispatch keeps it, whatever the workspace lost.",
  };
}
