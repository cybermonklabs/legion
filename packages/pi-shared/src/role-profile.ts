/** The launch's project-resolved role catalog. An omitted setting preserves the legacy runtime. */
export type RoleProfile = "legacy" | "rebuilt";

/** Legacy-only task names. Rebuilt launches hide and refuse these through task.disabledAgents. */
export const LEGACY_ONLY_AGENTS = ["plan-gap-analyst"] as const;

export function roleProfile(env: NodeJS.ProcessEnv = process.env): RoleProfile {
  // biome-ignore lint/complexity/useLiteralKeys: claude-envoy's tsconfig refuses dot access
  const profile = env["LEGION_ROLE_PROFILE"];
  if (profile === undefined || profile === "" || profile === "legacy") return "legacy";
  if (profile === "rebuilt") return "rebuilt";
  throw new Error("LEGION_ROLE_PROFILE must be legacy or rebuilt");
}

export function rebuiltRoles(env: NodeJS.ProcessEnv = process.env): boolean {
  return roleProfile(env) === "rebuilt";
}
