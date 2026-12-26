#!/usr/bin/env bun
import {
  publishEnvoyPluginInterface,
  resetEnvoyPluginInterfaceForTests,
} from "@legion/pi-shared/interface";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import * as piUtils from "@oh-my-pi/pi-utils";
import { plugin } from "bun";

export const PACKED_CONTRACT_MARKER = "packed-contract ";

interface CommandHandler {
  readonly handler: (args: string, context: unknown) => Promise<void>;
}

interface PackedLegionEntry {
  readonly default: (pi: {
    readonly on: () => void;
    readonly registerCommand: (name: string, command: CommandHandler) => void;
  }) => void;
}

if (import.meta.main) {
  const [entry] = process.argv.slice(2);
  if (entry === undefined) throw new Error("packed-contract.ts needs the packed bundle path");

  // The packed plugin's own logging writes nowhere: this fixture owns no Oh My Pi log directory.
  piUtils.logger.setTransports({ console: false, file: false });

  plugin({
    name: "packed-contract-host",
    setup(build) {
      build.module("@oh-my-pi/pi-utils", () => ({
        exports: piUtils,
        loader: "object",
      }));
    },
  });

  for (const key of Object.keys(process.env)) {
    if (key.startsWith("LEGION_") || key.startsWith("ENVOY_") || key.startsWith("DISPATCH_")) {
      delete process.env[key];
    }
  }
  process.env.LEGION_CONTROLLER_SECRET = fixtureSecret("ctrl");
  process.env.LEGION_PROJECT = "legion";
  process.env.LEGION_DAEMON_URL = "http://daemon.test";

  resetEnvoyPluginInterfaceForTests();
  publishEnvoyPluginInterface("packed-contract-fixture");

  let observed: { readonly header: string | null; readonly body: unknown } | undefined;
  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    const pathname = new URL(input.toString()).pathname;
    if (pathname === "/healthz") return Response.json({ status: "ok", project: "legion" });
    if (pathname === "/legion/v1/claims/register") {
      const parsed: unknown = JSON.parse(String(init?.body));
      const pluginContract =
        typeof parsed === "object" && parsed !== null && "pluginContract" in parsed
          ? parsed.pluginContract
          : undefined;
      observed = {
        header: new Headers(init?.headers).get("Legion-Plugin-Contract"),
        body: pluginContract,
      };
      return Response.json(
        { error: "fixture stops registration after observing its contract" },
        { status: 403 }
      );
    }
    throw new Error(`unexpected daemon route ${pathname}`);
  }) as typeof fetch;

  const commands = new Map<string, CommandHandler>();
  // The unpacked tarball's bundle path is created at test run time, so it cannot be statically imported.
  const entryModule = (await import(entry)) as PackedLegionEntry;
  entryModule.default({
    on() {},
    registerCommand(name, command) {
      commands.set(name, command);
    },
  });

  const claimCommand = commands.get("legion-claim-controller");
  if (claimCommand === undefined) throw new Error("packed plugin registered no controller claim");
  try {
    await claimCommand.handler("", {
      sessionManager: {
        getSessionId: () => "packed-contract-session",
        ensureOnDisk: async () => undefined,
        getSessionFile: () => "/sessions/packed-contract/Agent.jsonl",
      },
      ui: { notify() {}, setWidget() {} },
    });
  } catch (error) {
    if (observed === undefined) throw error;
  }
  if (observed === undefined) throw new Error("packed plugin sent no daemon registration");
  process.stdout.write(`${PACKED_CONTRACT_MARKER}${JSON.stringify(observed)}\n`);
}
