/**
 * The roles a case's repository defines beyond Legion's own, as owner-cases gives them to a case of
 * B3: as a rebuilt case's world names them (`world.roles`, rebuild-case.ts) and an owner-cases run's
 * case.json records them (`DeploymentRole`), and as the case's checkout holds them, each a role file
 * `.legion/roles/<name>.md` (roleFileText), which the label's launch reads from the workspace and
 * tells the owner, and which its plan-check reads a role a plan names from (PlanRequest `rolesDir`).
 */
import { isLegionRole, isStepRole } from "@legion/contracts/legion-roles";
import { z } from "zod";
import { nonEmpty } from "./record-values";

/** Legion's five types of a step, one of which each role of a repository's file has (packages/daemon's
 * config/roles.go builtinTypes). */
const STEP_TYPES = ["design", "planning", "implementation", "testing", "review"] as const;
/** The names of the step grammar that Legion keeps for roles of its own beside its six
 * (isLegionRole): a task's sub-owner and the step role acceptance. A file named for one of them, or
 * for one of the six, adds to or replaces that role rather than defines one (plan.LegionNames). */
const LEGION_STEP_NAMES: readonly string[] = ["sub-owner", "acceptance"];
/** The name of a role a repository's file defines beyond Legion's own: a word of the step grammar
 * (isStepRole) that is none of Legion's own names. */
const deploymentRoleName = z
  .string()
  .refine(
    (name) => isStepRole(name) && !isLegionRole(name) && !LEGION_STEP_NAMES.includes(name),
    "a role's name is a word of the step grammar (^[a-z][a-z0-9-]{0,31}$) that names none of Legion's own roles"
  );
/** Roles, each named once. */
const eachNamedOnce = <T extends { name: string }>(roles: readonly T[]) =>
  new Set(roles.map((role) => role.name)).size === roles.length;

/** A role a repository's file defines beyond Legion's own: its name, its type and its prompt. */
export const DeploymentRole = z.strictObject({
  name: deploymentRoleName,
  type: z.enum(STEP_TYPES),
  prompt: nonEmpty,
});
export type DeploymentRole = z.infer<typeof DeploymentRole>;
/** A repository's roles: at least one, each named once. */
export const DeploymentRoles = z
  .array(DeploymentRole)
  .nonempty()
  .refine(eachNamedOnce, { message: "the roles name each role once" });

/** The directory of a checkout that holds its repository's role files. */
export const ROLES_DIR = ".legion/roles";

/** The text of `role`'s file, `.legion/roles/<name>.md`: front matter naming its type, then its
 * prompt, ending in a newline (prompts.ParseRepositoryRoleDefinition in packages/daemon). */
export function roleFileText({ type, prompt }: DeploymentRole): string {
  return `---\ntype: ${type}\n---\n${prompt.endsWith("\n") ? prompt : `${prompt}\n`}`;
}
