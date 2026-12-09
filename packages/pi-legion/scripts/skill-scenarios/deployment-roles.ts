/**
 * The roles a deployment defines beyond Legion's own, as owner-cases gives them to a case of B3:
 * as a rebuilt case's world names them (`world.roles`, rebuild-case.ts) and an owner-cases run's
 * case.json records them (`DeploymentRole`), and as the owner's launch request takes them
 * (`OwnerCasesLaunchRequest` `roles`, each a `LaunchRole`), which owner-cases.sh's
 * owner_cases_launch adds to the request scored-runs-contracts.ts's LaunchRequest describes.
 */
import { isLegionRole, isStepRole } from "@legion/contracts/legion-roles";
import { z } from "zod";
import { nonEmpty } from "./record-values";
import { absolutePath, LaunchRequest } from "./scored-runs-contracts";

/** Legion's five types of a step, one of which each role of a deployment has (packages/daemon's
 * config/roles.go builtinTypes). */
const STEP_TYPES = ["design", "planning", "implementation", "testing", "review"] as const;
/** The names of the step grammar that Legion keeps for roles of its own beside its six
 * (isLegionRole): a task's sub-owner and the step role acceptance. No role of a deployment takes
 * one of them, nor one of the six (config/roles.go legionNames). */
const LEGION_STEP_NAMES: readonly string[] = ["sub-owner", "acceptance"];
/** The name of a role a deployment defines beyond Legion's own: a word of the step grammar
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

/** A role a deployment defines beyond Legion's own: its name, its type and the text of its prompt
 * file. */
export const DeploymentRole = z.strictObject({
  name: deploymentRoleName,
  type: z.enum(STEP_TYPES),
  prompt: nonEmpty,
});
export type DeploymentRole = z.infer<typeof DeploymentRole>;
/** A deployment's roles: at least one, each named once. */
export const DeploymentRoles = z
  .array(DeploymentRole)
  .nonempty()
  .refine(eachNamedOnce, { message: "the roles name each role once" });

/** A role of the deployment as the owner's launch takes it: its name, its type and its prompt
 * file by its absolute path, as `legion.yaml`'s `roles` gives a role its `prompt_file`. */
export const LaunchRole = z.strictObject({
  name: deploymentRoleName,
  type: z.enum(STEP_TYPES),
  promptFile: absolutePath,
});
export type LaunchRole = z.infer<typeof LaunchRole>;

/** The launch request of an owner-cases owner (owner-cases.sh owner_cases_launch): the rig's
 * LaunchRequest, and for a case of B3 `roles`, the roles its deployment defines, each named once,
 * which owner-cases-run.ts writes to `<run>/roles.json` (rolesFile). */
export const OwnerCasesLaunchRequest = LaunchRequest.extend({
  roles: z
    .array(LaunchRole)
    .min(1)
    .refine(eachNamedOnce, { message: "roles must name each role once" })
    .optional(),
});
export type OwnerCasesLaunchRequest = z.infer<typeof OwnerCasesLaunchRequest>;
