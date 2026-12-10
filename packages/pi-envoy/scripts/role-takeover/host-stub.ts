#!/usr/bin/env bun
/**
 * host-stub.ts — the Oh My Pi host package, for `scripts/smoke-role-takeover.sh`, for
 * `test/session-pod-process.ts`, the session pod's process the row `a process the session starts
 * gets the variables and claims nothing, since its session is another` of
 * `extensions/envoy.test.ts` starts, and for `test/stopping-session.ts`, the process
 * `extensions/stopping-session.test.ts` starts and stops with a SIGTERM.
 *
 * `extensions/envoy.ts` reads two modules of `@oh-my-pi/pi-coding-agent`, which the host supplies
 * at run time and this workspace does not install: the agent registry, imported once as the
 * extension loads, and the clipboard `/whoami` copies to. The package's own suite replaces them
 * with `@legion/pi-shared/test/host-registry` and a clipboard, and `omp-client.ts` runs the real
 * extension against the same stand-ins. A Bun runtime plugin is how a process that is not
 * `bun test` does that, so this module is loaded with `bun --preload` ahead of the client, before
 * the extension's own import of the registry is resolved.
 */
import { hostAgentRegistryMock } from "@legion/pi-shared/test/host-registry";
import { plugin } from "bun";

plugin({
  name: "oh-my-pi-host-stand-in",
  setup(build) {
    build.module("@oh-my-pi/pi-coding-agent/registry/agent-registry", () => ({
      exports: hostAgentRegistryMock,
      loader: "object",
    }));
    build.module("@oh-my-pi/pi-coding-agent/utils/clipboard", () => ({
      exports: { copyToClipboard: async (): Promise<void> => undefined },
      loader: "object",
    }));
  },
});
