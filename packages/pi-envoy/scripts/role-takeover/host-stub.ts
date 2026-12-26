#!/usr/bin/env bun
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
