import { mock } from "bun:test";
import { hostAgentRegistryMock } from "@legion/pi-shared/test/host-registry";

mock.module("@oh-my-pi/pi-coding-agent/registry/agent-registry", () => hostAgentRegistryMock);
