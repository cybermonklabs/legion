/**
 * stale-plugin-background-host-stub.ts — the Oh My Pi host modules for
 * `scripts/e2e/stale-plugin-background-host.ts`, the host that runs the old side's packed
 * `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` bundles for `stale-plugin-background.sh`.
 *
 * A packed bundle leaves four Oh My Pi packages external (`--external` in each plugin's build
 * script, `packages/pi-envoy/package.json` and `packages/pi-legion/package.json`): the host
 * supplies them at run time, and an unpacked bundle outside any install resolves none of them. A
 * Bun runtime plugin is how a process that is not Oh My Pi supplies them, so this module is loaded
 * with `bun --preload` ahead of the host, before either bundle is imported:
 *
 *   bun --preload scripts/e2e/lib/stale-plugin-background-host-stub.ts \
 *     scripts/e2e/stale-plugin-background-host.ts
 *
 * - `@oh-my-pi/pi-coding-agent` is the stand-in `packages/pi-envoy/scripts/role-takeover/host-stub.ts`
 *   gives `omp-client.ts`: a clipboard that copies nothing and the agent roster of
 *   `@legion/pi-shared/test/host-registry`, which the host fills with its one main session as
 *   Oh My Pi registers it before `session_start`.
 * - `@oh-my-pi/pi-utils` and `@oh-my-pi/pi-tui` are the real packages the checkout installs for
 *   pi-envoy, the copies `omp-client.ts` runs the source extension against: the logger, the exit
 *   callbacks (`postmortem`, which the old pi-legion's `ompHostStop` probes before a failed
 *   claim's exit) and the process manager the bundles call are Oh My Pi's own.
 * - `@oh-my-pi/pi-ai` and every subpath of `@oh-my-pi/pi-coding-agent` stay unresolved: the
 *   bundles import them only on demand, inside a `catch` or a failure path of their own (the
 *   host's built-in commands, AskGate's model, the capability report's host modules, the
 *   cyber-policy classifier), and none of those runs in the host's steps.
 */
import { resolve } from "node:path";
import { plugin } from "bun";
import { hostAgentRegistryMock } from "../../../packages/pi-shared/test/host-registry.ts";

/** The package whose installed dependencies are the real host modules supplied below. */
const piEnvoy = resolve(import.meta.dir, "../../../packages/pi-envoy");

/** The real module `name`, resolved from pi-envoy's install and imported when a bundle first
 *  imports it; its exports are handed over as they are. The import is by the path resolved at run
 *  time because these packages are pi-envoy's dependencies, which no specifier written here
 *  resolves from `scripts/e2e/lib`. */
function installed(
  name: string
): () => Promise<{ exports: Record<string, unknown>; loader: "object" }> {
  return async () => {
    const real: Record<string, unknown> = await import(Bun.resolveSync(name, piEnvoy));
    return { exports: { ...real }, loader: "object" };
  };
}

plugin({
  name: "stale-plugin-background-host",
  setup(build) {
    build.module("@oh-my-pi/pi-coding-agent", () => ({
      exports: {
        copyToClipboard: async (): Promise<void> => undefined,
        ...hostAgentRegistryMock,
      },
      loader: "object",
    }));
    build.module("@oh-my-pi/pi-utils", installed("@oh-my-pi/pi-utils"));
    build.module("@oh-my-pi/pi-tui", installed("@oh-my-pi/pi-tui"));
  },
});
