import { rename, writeFile } from "node:fs/promises";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import {
  type CapabilityHost,
  measureCapabilities,
  ompCapabilityHost,
} from "../src/capability-report";

export const CAPABILITY_PROBE_OUT = "LEGION_TEST_CAPABILITY_PROBE_OUT";

export const CYBER_POLICY_PROBE_MESSAGES = {
  refusal: {
    role: "assistant",
    stopReason: "error",
    errorStatus: 503,
    errorMessage: "503 cyber_policy: This content was flagged for possible cybersecurity risk.",
  },
  other: {
    role: "assistant",
    stopReason: "error",
    errorStatus: 503,
    errorMessage: "503 Service Unavailable: the model is overloaded",
  },
} as const;

export interface ProbeFailure {
  readonly error: string;
}

export interface CapabilityProbeReport {
  readonly capabilities:
    | {
        readonly extensionPaths: readonly unknown[];
        readonly rows: {
          readonly "repository-extensions": unknown;
          readonly mcp: unknown;
        };
      }
    | ProbeFailure;
  readonly cyberPolicyRefusal:
    | { readonly [Name in keyof typeof CYBER_POLICY_PROBE_MESSAGES]: boolean }
    | ProbeFailure;
}

function probeHost(): CapabilityHost {
  const real = ompCapabilityHost();
  return {
    discoverAgents: async () => ({ agents: [] }),
    disabledAgents: async () => [],
    runSearchQuery: async () => ({}),
    loadMCPConfigs: real.loadMCPConfigs,
    discoverMCPServers: real.discoverMCPServers,
    discoverExtensionPaths: real.discoverExtensionPaths,
    loadSkills: real.loadSkills,
    namesIn: real.namesIn,
    kindOf: real.kindOf,
    run: async () => ({ code: 0, stdout: "", stderr: "" }),
  };
}

async function measured<T>(measure: () => Promise<T>): Promise<T | ProbeFailure> {
  try {
    return await measure();
  } catch (error) {
    return { error: error instanceof Error ? (error.stack ?? error.message) : String(error) };
  }
}

async function probe(context: SessionContext, out: string): Promise<void> {
  const report: CapabilityProbeReport = {
    capabilities: await measured(async () => {
      const host = probeHost();
      const extensionPaths = await host.discoverExtensionPaths(context.cwd);
      const capabilities = await measureCapabilities(host, {
        cwd: context.cwd,
        sessionId: context.sessionManager.getSessionId(),
        issue: "PROBE-1",
        promptAgents: [],
        activeTools: [],
        agentsExposed: false,
      });
      return {
        extensionPaths,
        rows: {
          "repository-extensions": capabilities.rows.find(
            (row) => row.name === "repository-extensions"
          ),
          mcp: capabilities.rows.find((row) => row.name === "mcp"),
        },
      };
    }),
    cyberPolicyRefusal: await measured(async () => {
      const { isCyberPolicyRefusal } = await import("@oh-my-pi/pi-ai/error");
      return {
        refusal: isCyberPolicyRefusal(CYBER_POLICY_PROBE_MESSAGES.refusal),
        other: isCyberPolicyRefusal(CYBER_POLICY_PROBE_MESSAGES.other),
      };
    }),
  };
  await writeFile(`${out}.partial`, JSON.stringify(report));
  await rename(`${out}.partial`, out);
}

export default function capabilityHostProbe(pi: PiApi): void {
  const out = process.env[CAPABILITY_PROBE_OUT];
  if (out === undefined) return;
  pi.on("session_start", async (_event, context) => {
    void probe(context, out);
  });
}
