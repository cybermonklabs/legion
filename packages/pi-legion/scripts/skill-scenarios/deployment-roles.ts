import { isLegionRole, isStepRole } from "@legion/contracts/legion-roles";
import { z } from "zod";
import { absolutePath, nonEmpty } from "./record-values";

const STEP_TYPES = ["design", "planning", "implementation", "testing", "review"] as const;
const LEGION_STEP_NAMES: readonly string[] = ["sub-owner", "acceptance"];
const deploymentRoleName = z
  .string()
  .refine(
    (name) => isStepRole(name) && !isLegionRole(name) && !LEGION_STEP_NAMES.includes(name),
    "a role's name is a word of the step grammar (^[a-z][a-z0-9-]{0,31}$) that names none of Legion's own roles"
  );
const eachNamedOnce = <T extends { name: string }>(roles: readonly T[]) =>
  new Set(roles.map((role) => role.name)).size === roles.length;

export const DeploymentRole = z.strictObject({
  name: deploymentRoleName,
  type: z.enum(STEP_TYPES),
  prompt: nonEmpty,
});
export type DeploymentRole = z.infer<typeof DeploymentRole>;
export const DeploymentRoles = z
  .array(DeploymentRole)
  .nonempty()
  .refine(eachNamedOnce, { message: "the roles name each role once" });

export const LaunchRole = z.strictObject({
  name: deploymentRoleName,
  type: z.enum(STEP_TYPES),
  promptFile: absolutePath,
});
export type LaunchRole = z.infer<typeof LaunchRole>;

export const LaunchRoles = z
  .array(LaunchRole)
  .min(1)
  .refine(eachNamedOnce, { message: "roles must name each role once" });
