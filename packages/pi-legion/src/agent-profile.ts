import { LEGACY_ONLY_AGENTS, type RoleProfile, roleProfile } from "@legion/pi-shared/role-profile";

/** Tracks only the disabled names this profile added, so restoring legacy cannot enable an
 * agent the operator disabled. All unrelated native task policy remains unchanged. */
export class AgentProfile {
  readonly #added = new Set<string>();

  disabled(profile: RoleProfile, current: readonly string[]): readonly string[] {
    if (profile === "legacy") {
      if (this.#added.size === 0) return current;
      const next = current.filter((name) => !this.#added.has(name));
      this.#added.clear();
      return next;
    }
    const missing = LEGACY_ONLY_AGENTS.filter((name) => !current.includes(name));
    if (missing.length === 0) return current;
    for (const name of missing) this.#added.add(name);
    return [...current, ...missing];
  }
}

const selection = new AgentProfile();
let applied = false;

/** Use the host's transient settings layer after launch overlays resolve. Both the advertised
 * task catalog and native spawn paths read this setting. Nothing writes the operator's files. */
export async function applyAgentProfile(): Promise<void> {
  const profile = roleProfile();
  if (profile === "legacy" && !applied) return;
  const [{ settings }, { cfgTaskDisabledAgents }] = await Promise.all([
    import("@oh-my-pi/pi-coding-agent/config/settings"),
    import("@oh-my-pi/pi-coding-agent/task/settings"),
  ]);
  const current = cfgTaskDisabledAgents.get(settings);
  const next = selection.disabled(profile, current);
  if (next !== current) settings.writeValue(cfgTaskDisabledAgents, next, "override");
  applied = profile === "rebuilt";
}
