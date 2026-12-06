import { LEGACY_ONLY_AGENTS } from "@legion/pi-shared/role-profile";

/** Preserve the operator's disabled agents and always refuse legacy-only task names. */
export function disabledLegacyAgents(current: readonly string[]): readonly string[] {
  const missing = LEGACY_ONLY_AGENTS.filter((name) => !current.includes(name));
  return missing.length === 0 ? current : [...current, ...missing];
}

/** Use the host's transient settings layer after launch overlays resolve. Both the advertised
 * task catalog and native spawn paths read this setting. Nothing writes the operator's files. */
export async function applyAgentProfile(): Promise<void> {
  const [{ settings }, { cfgTaskDisabledAgents }] = await Promise.all([
    import("@oh-my-pi/pi-coding-agent/config/settings"),
    import("@oh-my-pi/pi-coding-agent/task/settings"),
  ]);
  const current = cfgTaskDisabledAgents.get(settings);
  const next = disabledLegacyAgents(current);
  if (next !== current) settings.writeValue(cfgTaskDisabledAgents, next, "override");
}
