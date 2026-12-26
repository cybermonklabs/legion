#!/usr/bin/env bun
/**
 * host-stub.ts — the Oh My Pi host package, for each process outside `bun test` that loads a
 * plugin entry: the scripts `runReportingProcess` (`test/report-process.ts`) starts, among them
 * the import probe both plugins' lazy-schema checks run (`test/lazy-schemas-at-import.ts`), and
 * pi-envoy's other extension processes (its `scripts/role-takeover/omp-client.ts`,
 * `test/stopping-session.ts` and the PTY row of `extensions/envoy.test.ts`).
 *
 * pi-envoy's `extensions/envoy.ts` reads two modules of `@oh-my-pi/pi-coding-agent`, which the
 * host supplies at run time and this workspace does not install: the agent registry, imported
 * once as the extension loads, and the clipboard `/whoami` copies to. The plugins' suites replace
 * them with `test/host-registry.ts` and a clipboard, and pi-envoy's `omp-client.ts` runs the real
 * extension against the same stand-ins. A Bun runtime plugin is how a process that is not
 * `bun test` does that, so this module is loaded with `bun --preload` ahead of the entry, before
 * the extension's own import of the registry is resolved.
 */
import { plugin } from "bun";
import { hostAgentRegistryMock } from "./host-registry";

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
