#!/usr/bin/env bun
/**
 * host-stub.ts — the Oh My Pi host package, for `scripts/smoke-role-takeover.sh`, for
 * `test/session-pod-process.ts`, the session pod's process the row `a process the session starts
 * gets the variables and claims nothing, since its session is another` of
 * `extensions/envoy.test.ts` starts, for `test/stopping-session.ts`, the process
 * `extensions/stopping-session.test.ts` starts and stops with a SIGTERM, and for
 * `scripts/e2e/lib/stale-plugin-background-host-stub.ts`, which loads it ahead of the old plugin
 * bundles `scripts/e2e/stale-plugin-background-host.ts` runs.
 *
 * `extensions/envoy.ts` imports `@oh-my-pi/pi-coding-agent`, which the host supplies at run time
 * and this workspace does not install; the package's own suite replaces it with
 * `@legion/pi-shared/test/host-registry` plus a clipboard, and `omp-client.ts` runs the real
 * extension against the same stand-in. A Bun runtime plugin is how a process that is not
 * `bun test` does that, so this module is loaded with `bun --preload` ahead of the client, before
 * the extension's own import of the package is resolved.
 */
import { hostAgentRegistryMock } from "@legion/pi-shared/test/host-registry";
import { plugin } from "bun";

plugin({
  name: "oh-my-pi-host-stand-in",
  setup(build) {
    build.module("@oh-my-pi/pi-coding-agent", () => ({
      exports: {
        copyToClipboard: async (): Promise<void> => undefined,
        ...hostAgentRegistryMock,
      },
      loader: "object",
    }));
  },
});
