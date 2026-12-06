import { rebuiltRoles } from "./role-profile";

/**
 * Whether this process is a role the Legion daemon launched: a session carrying the daemon's boot
 * token beside a Legion role marker. The daemon hands the token only to the processes it starts,
 * and `legion controller start` drops it from what it inherits, so the operator's controller
 * reads false and keeps what a person's session has.
 */
export function daemonLaunchedRole(env: NodeJS.ProcessEnv): boolean {
  const set = (key: string): boolean => (env[key] ?? "") !== "";
  const booted = set("LEGION_BOOT_TOKEN_FILE") || set("LEGION_BOOT_TOKEN");
  // biome-ignore lint/complexity/useLiteralKeys: claude-envoy's tsconfig refuses dot access
  return booted && (set("LEGION_ROLE") || env["LEGION_CONTROLLER"] === "1");
}

/**
 * Whether this process is withheld the `dispatch-first` text pi-envoy injects into every session
 * with Dispatch, and claude-envoy's hook gives a Claude Code session: a role the daemon launched
 * under `role_profile: rebuilt` (`daemonLaunchedRole`), whose own prompt replaces it. Both plugins
 * read it.
 */
export function withholdsDispatchFirst(env: NodeJS.ProcessEnv): boolean {
  return rebuiltRoles(env) && daemonLaunchedRole(env);
}
