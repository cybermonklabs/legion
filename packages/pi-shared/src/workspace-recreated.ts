/**
 * The notice a resumed agent gets when its role launcher found its workspace recreated since its
 * session was last written: `LEGION_WORKSPACE_RECREATED=true`, which the launcher sets on every
 * generation it starts (packages/daemon/internal/launcher, `WorkspaceRecreatedVariable`).
 * Provisioning built that workspace from the issue's branch as pushed, the repository's default
 * branch when nothing was, so what the session remembers doing there may be gone.
 *
 * The text and the identity of one process's notice live here because both harnesses tell a
 * worker the same thing (INFRA-220 D29): the Oh My Pi entry saves it as a custom message ahead of
 * the next turn, and the Claude Code pane's Legion server writes it into the session over the
 * bridge's inbox once its claim has booted. The helpers that read an Oh My Pi transcript branch
 * stay with that host (`packages/pi-legion/src/workspace-recreated.ts`), so neither host reaches
 * into the other's history model.
 */
export const WORKSPACE_RECREATED_VARIABLE = "LEGION_WORKSPACE_RECREATED";

/**
 * What the notice says of a workspace made again, in the words of the task the daemon gives a role
 * its idle release woke (`WorkspaceAfterRelease` in packages/daemon/internal/workflow/wake.go): what
 * the idle release protects when it would delete the disk, what a workspace made again holds, and
 * the work the release can take, a commit an origin fetch left visible. The daemon keeps no copy
 * of a workspace, so neither text says that unpushed work was kept, nor that nothing unpushed was
 * lost. The launcher cannot tell an idle release from another end of the pod, so the notice says
 * this beside what any other end costs.
 * `workspace-recreated.test.ts` holds this text to the daemon's data file
 * `packages/daemon/internal/workflow/workspace-after-release.txt`.
 */
export const WORKSPACE_AFTER_RELEASE =
  "Before the idle release deletes a pod's disk, it reads the workspace. " +
  "If that read finds a working-copy change or a commit under a working copy, bookmark, local tag " +
  "or side head left with jj new that no branch or tag on origin holds, the pod stays. " +
  "When the disk goes with the pod, each working copy is made again from what was pushed to its own branch " +
  "(the repository's default branch if nothing was). " +
  "A commit that an origin fetch left visible after origin rewrote or deleted its branch may not be kept.";

/**
 * One process's notice: its text, and the id every copy it sends carries (`details.id`), which
 * tells its copies from a notice an earlier recreation of the same session left in the history.
 */
export interface WorkspaceRecreatedNotice {
  readonly id: string;
  readonly content: string;
}

/** Whether the launcher of the process whose environment is `environment` recreated its
 * workspace. It decides this afresh for every launch. */
export function workspaceRecreated(
  environment: Readonly<Record<string, string | undefined>>
): boolean {
  return environment[WORKSPACE_RECREATED_VARIABLE] === "true";
}

/**
 * The notice for a Legion session on `issue` whose environment is `environment`, undefined when its
 * launcher said nothing was recreated.
 */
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
      `The issue branch is \`legion/${issue}\`. ${WORKSPACE_AFTER_RELEASE}\n\n` +
      "Unpushed work is gone if this Legion version's idle release did not end your pod. " +
      "That includes an eviction, pod update, reset, or idle release by an older Legion version. " +
      "Work that no commit held is gone with the disk. This includes your scratch directory and files Git ignores. " +
      "Processes you started in the old pod are gone.",
  };
}
